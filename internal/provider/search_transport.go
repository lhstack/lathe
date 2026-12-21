package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"lathe/internal/config"
)

// 仅给开启搜索的客户端安装。Eino 的 Claude 适配器拒绝 web_search_tool_result，
// Chat 适配器丢弃 annotations；在协议边界提取结构化搜索记录，不往正文注入文字。
type searchTransport struct {
	protocol string
	base     http.RoundTripper
}

func searchClient(protocol string, base http.RoundTripper) *http.Client {
	return &http.Client{Transport: searchTransport{protocol, base}}
}

func (t searchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost {
		return t.base.RoundTrip(req)
	}
	if t.protocol != config.ProtocolOpenAIChat {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("provider: read search request: %w", err)
		}
		body, err = t.enable(body)
		if err != nil {
			return nil, fmt.Errorf("provider: configure search: %w", err)
		}
		req = req.Clone(req.Context())
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		req.Header.Del("Content-Length")
	}
	res, err := t.base.RoundTrip(req)
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		return res, err
	}
	state := &searchReply{protocol: t.protocol, refs: newWebSources(req.Context())}
	res.Header.Del("Content-Length")
	res.ContentLength = -1
	if strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") || req.URL.Query().Get("alt") == "sse" {
		res.Body = &searchStream{ReadCloser: res.Body, reader: bufio.NewReader(res.Body), reply: state}
		return res, nil
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("provider: read search reply: %w", err)
	}
	text, err := state.convert(string(payload), false)
	if err != nil {
		return nil, fmt.Errorf("provider: search reply: %w", err)
	}
	res.Body = io.NopCloser(strings.NewReader(text))
	return res, nil
}

func (t searchTransport) enable(body []byte) ([]byte, error) {
	switch t.protocol {
	case config.ProtocolAnthropic:
		if gjson.GetBytes(body, "tool_choice.type").String() == "none" {
			return body, nil
		}
		return sjson.SetRawBytes(body, "tools.-1", []byte(`{"type":"web_search_20250305","name":"web_search"}`))
	case config.ProtocolGemini:
		// Gemini 3 组合原生工具和函数时需要显式启用服务端调用。
		if gjson.GetBytes(body, "tools.#(functionDeclarations)").Exists() {
			return sjson.SetBytes(body, "toolConfig.includeServerSideToolInvocations", true)
		}
	}
	return body, nil
}

// 每个 HTTP 响应独有状态。按 SSE 事件读取，关闭/取消直接传给底层连接，不预读整个流。
type searchStream struct {
	io.ReadCloser
	reader  *bufio.Reader
	reply   *searchReply
	pending strings.Reader
}

func (s *searchStream) Read(p []byte) (int, error) {
	for s.pending.Len() == 0 {
		event, err := s.next()
		if err != nil {
			return 0, err
		}
		s.pending.Reset(event)
	}
	return s.pending.Read(p)
}

func (s *searchStream) next() (string, error) {
	var fields, lines []string
	for {
		line, err := s.reader.ReadString('\n')
		if err == io.EOF && len(line) == 0 && len(fields)+len(lines) == 0 && s.reply.protocol == config.ProtocolGemini {
			// 部分网关没有 finishReason；正常读完时收尾搜索记录。
			s.reply.refs.finish()
		}
		if err != nil && (err != io.EOF || (len(line) == 0 && len(fields)+len(lines) == 0)) {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(value, " "))
		} else {
			fields = append(fields, line)
		}
		if err == io.EOF {
			break
		}
	}
	if len(lines) == 0 {
		return strings.Join(fields, "\n") + "\n\n", nil
	}
	raw := strings.Join(lines, "\n")
	if raw == "[DONE]" && s.reply.protocol == config.ProtocolOpenAIChat {
		s.reply.refs.finish()
	}
	converted, err := s.reply.convert(raw, true)
	if err != nil {
		return "", err
	}
	if converted == "" {
		return "", nil
	}
	for _, line := range strings.Split(converted, "\n") {
		fields = append(fields, "data: "+line)
	}
	return strings.Join(fields, "\n") + "\n\n", nil
}

type searchReply struct {
	protocol string
	refs     webSources
	hidden   map[int64]*strings.Builder
	chatText citationText
}

func (r *searchReply) convert(raw string, stream bool) (string, error) {
	obj := gjson.Parse(raw)
	if !obj.IsObject() || obj.Get("error").Exists() {
		return raw, nil
	}
	defer r.refs.publish("running")
	switch r.protocol {
	case config.ProtocolOpenAIChat:
		choice := obj.Get("choices.0")
		key := "message"
		if stream {
			key = "delta"
		}
		r.chatText.append(choice.Get(key + ".content").String())
		for _, a := range choice.Get(key + ".annotations").Array() {
			c := a.Get("url_citation")
			ref := r.chatText.ref(c)
			if ref == "" {
				ref = explicitRef(a)
			}
			r.refs.cite(c.Get("title").String(), c.Get("url").String(), ref)
		}
		if !stream || choice.Get("finish_reason").String() != "" {
			r.refs.finish()
		}
	case config.ProtocolGemini:
		// Gemini 3 可先返回服务端工具调用，groundingMetadata 则通常到最后一包才有。
		for _, part := range obj.Get("candidates.0.content.parts").Array() {
			call := part.Get("toolCall")
			if call.Get("toolType").String() != "GOOGLE_SEARCH_WEB" {
				continue
			}
			r.refs.searched = true
			r.refs.queries(call.Get("args"))
		}
		meta := obj.Get("candidates.0.groundingMetadata")
		for _, q := range meta.Get("webSearchQueries").Array() {
			r.refs.step("search", q.String(), "")
		}
		chunks := meta.Get("groundingChunks").Array()
		for _, chunk := range chunks {
			r.refs.page(chunk.Get("web.title").String(), chunk.Get("web.uri").String(), explicitRef(chunk.Get("web")))
		}
		for _, support := range meta.Get("groundingSupports").Array() {
			for _, ref := range support.Get("groundingChunkIndices").Array() {
				if i := ref.Int(); ref.Type == gjson.Number && i >= 0 && i < int64(len(chunks)) {
					web := chunks[i].Get("web")
					r.refs.cite(web.Get("title").String(), web.Get("uri").String(), explicitRef(web))
				}
			}
		}
		if !stream || obj.Get("candidates.0.finishReason").String() != "" {
			r.refs.finish()
		}
	case config.ProtocolAnthropic:
		if stream {
			return r.claudeEvent(raw, obj)
		}
		var blocks []json.RawMessage
		for _, block := range obj.Get("content").Array() {
			hide, err := r.claudeBlock(block)
			if err != nil {
				return "", err
			}
			if !hide {
				blocks = append(blocks, json.RawMessage(block.Raw))
			}
		}
		if obj.Get("stop_reason").String() == "pause_turn" {
			return "", fmt.Errorf("Claude 联网搜索暂停，请继续提问")
		}
		r.refs.finish()
		if obj.Get("content").IsArray() {
			return sjson.Set(raw, "content", blocks)
		}
	}
	return raw, nil
}

func (r *searchReply) claudeBlock(block gjson.Result) (bool, error) {
	switch block.Get("type").String() {
	case "server_tool_use":
		if block.Get("name").String() != "web_search" {
			return false, nil
		}
		r.refs.searched = true
		r.refs.step("search", block.Get("input.query").String(), "")
		return true, nil
	case "web_search_tool_result":
		r.refs.searched = true
		if code := block.Get("content.error_code").String(); code != "" {
			r.refs.Error = "Claude 联网搜索失败：" + code
			r.refs.publish("error")
			return true, fmt.Errorf("Claude 联网搜索失败：%s", code)
		}
		for _, item := range block.Get("content").Array() {
			r.refs.page(item.Get("title").String(), item.Get("url").String(), explicitRef(item))
		}
		return true, nil
	case "text":
		for _, c := range block.Get("citations").Array() {
			r.refs.cite(c.Get("title").String(), c.Get("url").String(), explicitRef(c))
		}
	}
	return false, nil
}

func (r *searchReply) claudeEvent(raw string, obj gjson.Result) (string, error) {
	i := obj.Get("index").Int()
	switch obj.Get("type").String() {
	case "content_block_start":
		hide, err := r.claudeBlock(obj.Get("content_block"))
		if err != nil {
			return "", err
		}
		if hide {
			if r.hidden == nil {
				r.hidden = make(map[int64]*strings.Builder)
			}
			r.hidden[i] = nil
			if obj.Get("content_block.type").String() == "server_tool_use" {
				r.hidden[i] = new(strings.Builder)
			}
			return "", nil
		}
	case "content_block_delta", "content_block_stop":
		// 搜索的 input_json_delta 不能流入普通本地函数调用的参数。
		if input, hidden := r.hidden[i]; hidden {
			if obj.Get("type").String() == "content_block_stop" {
				delete(r.hidden, i)
				if input != nil && gjson.Valid(input.String()) {
					r.refs.step("search", gjson.Get(input.String(), "query").String(), "")
				}
			} else if input != nil && obj.Get("delta.type").String() == "input_json_delta" {
				part := obj.Get("delta.partial_json").String()
				if input.Len()+len(part) <= 64<<10 {
					input.WriteString(part)
				} else {
					r.hidden[i] = nil
				}
			}
			return "", nil
		}
		if c := obj.Get("delta.citation"); c.Exists() {
			r.refs.cite(c.Get("title").String(), c.Get("url").String(), explicitRef(c))
		}
	case "message_delta":
		if obj.Get("delta.stop_reason").String() == "pause_turn" {
			return "", fmt.Errorf("Claude 联网搜索暂停，请继续提问")
		}
		r.refs.finish()
	}
	return raw, nil
}
