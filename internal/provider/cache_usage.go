package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

// 只有数字才表示上报了用量。尤其不能让缺字段、null 或非法值覆盖明确的 0。
func cacheNumber(usage gjson.Result, names ...string) *int64 {
	for _, name := range names {
		value := usage.Get(name)
		if value.Type == gjson.Number {
			if n, err := strconv.ParseInt(value.Raw, 10, 64); err == nil && n >= 0 {
				return &n
			}
		}
	}
	return nil
}

// 两种 Responses 都优先使用标准字段；仅在缺失时兼容网关的 Chat 命名。
func responseCache(usage responses.ResponseUsage) (read, write *int64) {
	input := usage.InputTokensDetails
	read = reported(input.CachedTokens, input.JSON.CachedTokens.Valid())
	write = reported(input.CacheWriteTokens, input.JSON.CacheWriteTokens.Valid())
	raw := gjson.Parse(usage.RawJSON())
	if read == nil {
		read = cacheNumber(raw, "prompt_tokens_details.cached_tokens", "prompt_cache_hit_tokens", "cache_read_input_tokens", "cached_tokens")
	}
	if write == nil {
		write = cacheNumber(raw, "prompt_tokens_details.cache_write_tokens", "cache_creation_input_tokens", "cache_write_tokens")
	}
	return read, write
}

func promptDetails(read, write *int64) (details schema.PromptTokenDetails) {
	if read != nil {
		details.CachedTokens = int(*read)
	}
	if write != nil {
		details.CacheWriteTokens = int(*write)
	}
	return details
}

// Eino 的三个适配器将缺字段和明确上报的零都解码成 int(0)。在协议边界
// 仅提取本次尝试的缓存数字，不改写请求、响应或正文，不在模型实例上共享状态。
type cacheUsageKey struct{}

type cacheUsage struct {
	mu          sync.Mutex
	read, write *int64
	stream      bool
}

func (c *cacheUsage) observe(protocol string, raw []byte) {
	if !bytes.Contains(raw, []byte(`"usage`)) {
		return
	}
	var read, write *int64
	switch protocol {
	case config.ProtocolAnthropic:
		u := gjson.GetBytes(raw, "usage")
		if !u.IsObject() {
			u = gjson.GetBytes(raw, "message.usage")
		}
		read = cacheNumber(u, "cache_read_input_tokens")
		write = cacheNumber(u, "cache_creation_input_tokens")
	case config.ProtocolGemini:
		read = cacheNumber(gjson.GetBytes(raw, "usageMetadata"), "cachedContentTokenCount")
	case config.ProtocolOpenAIChat:
		u := gjson.GetBytes(raw, "usage")
		read = cacheNumber(u, "prompt_tokens_details.cached_tokens", "prompt_cache_hit_tokens", "input_tokens_details.cached_tokens", "cache_read_input_tokens", "cached_tokens")
		write = cacheNumber(u, "prompt_tokens_details.cache_write_tokens", "cache_creation_input_tokens", "cache_write_tokens")
	}
	// SSE 首尾可能重复回报，也可能只在首包给输入明细，不能相加或清零。
	c.mu.Lock()
	defer c.mu.Unlock()
	if read != nil && (c.read == nil || *read > *c.read) {
		c.read = read
	}
	if write != nil && (c.write == nil || *write > *c.write) {
		c.write = write
	}
}

func (c *cacheUsage) apply(msg *schema.Message) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if msg == nil || (c.read == nil && c.write == nil) {
		return false
	}
	if msg.ResponseMeta == nil {
		msg.ResponseMeta = &schema.ResponseMeta{}
	}
	if msg.ResponseMeta.Usage == nil {
		msg.ResponseMeta.Usage = &schema.TokenUsage{}
	}
	details := &msg.ResponseMeta.Usage.PromptTokenDetails
	if c.read != nil {
		details.CachedTokens = int(*c.read)
	}
	if c.write != nil {
		details.CacheWriteTokens = int(*c.write)
	}
	if msg.Extra == nil {
		msg.Extra = make(map[string]any)
	}
	u := responseUsage{cachedReported: c.read != nil}
	u.counters.CacheWriteTokens = c.write
	msg.Extra[responseUsageKey] = u
	return true
}

type cacheUsageModel struct{ model.ToolCallingChatModel }

func (m *cacheUsageModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.ToolCallingChatModel.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &cacheUsageModel{bound}, nil
}

func (m *cacheUsageModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	usage := &cacheUsage{}
	msg, err := m.ToolCallingChatModel.Generate(context.WithValue(ctx, cacheUsageKey{}, usage), input, opts...)
	if err == nil {
		usage.apply(msg)
	}
	return msg, err
}

func (m *cacheUsageModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	usage := &cacheUsage{stream: true}
	reader, err := m.ToolCallingChatModel.Stream(context.WithValue(ctx, cacheUsageKey{}, usage), input, opts...)
	if err != nil || reader == nil {
		return reader, err
	}
	// 流结束才知道字段是否缺失。只补一个无正文的元数据片段，Eino 按字段取最大值。
	return schema.StreamReaderWithConvert(reader, func(msg *schema.Message) (*schema.Message, error) {
		return msg, nil
	}, schema.WithOnEOF(func() (any, error) {
		msg := schema.AssistantMessage("", nil)
		if !usage.apply(msg) {
			return nil, io.EOF
		}
		return msg, nil
	})), nil
}

type cacheTransport struct {
	protocol string
	base     http.RoundTripper
}

func modelHTTPClient(creds Credentials, search bool, base http.RoundTripper) *http.Client {
	protocol := config.Protocol(creds.Protocol)
	if base == nil {
		base = http.DefaultTransport
	}
	// 搜索适配器先改写请求，再由提示词传输层记录最终正文。
	base = newPromptTransport(creds, "http", base)
	if search {
		base = searchTransport{protocol, base}
	}
	client := &http.Client{Transport: cacheTransport{protocol: protocol, base: base}}
	if creds.SingleUpload {
		client.Transport = &singleUploadTransport{base: client.Transport}
		client.CheckRedirect = rejectUploadRedirect
	}
	return client
}

func rejectUploadRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// 即使 SDK 内部决定重试，客户端也只能发出一次请求。
type singleUploadTransport struct {
	base http.RoundTripper
	sent atomic.Bool
}

func (t *singleUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.sent.Swap(true) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("provider: refused to repeat private upload")
	}
	return t.base.RoundTrip(req)
}

func (t cacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	usage, _ := req.Context().Value(cacheUsageKey{}).(*cacheUsage)
	if err != nil || usage == nil || req.Method != http.MethodPost || resp.StatusCode/100 != 2 {
		return resp, err
	}
	resp.Body = &cacheBody{ReadCloser: resp.Body, usage: usage, protocol: t.protocol, stream: usage.stream}
	return resp, nil
}

// 旁路读取，不预读下一包，不改变 SSE 边界、关闭和错误语义。仅暂存一个事件，
// 超大包放弃补充字段，已由 SDK 解码的非零用量仍保留。
type cacheBody struct {
	io.ReadCloser
	usage            *cacheUsage
	protocol         string
	stream, overflow bool
	pending          []byte
	data             []byte // 跨多行的 SSE data
}

func (b *cacheBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	for rest := p[:n]; len(rest) != 0; {
		part, next, end := rest, []byte(nil), false
		if b.stream {
			part, next, end = bytes.Cut(rest, []byte{'\n'})
		}
		if len(b.pending)+len(b.data)+len(part) > 8<<20 {
			b.overflow = true
		}
		if !b.overflow {
			b.pending = append(b.pending, part...)
		} else if len(part) > 0 && !bytes.Equal(part, []byte{'\r'}) {
			// 丢弃超大事件直到空行，不把同一事件的后半部分当作下一条回报。
			b.pending = []byte{'-'}
		}
		if end {
			b.flush()
		}
		rest = next
	}
	// 同步 JSON 解码器可能在读到完整对象后直接返回，不再读 EOF。
	if err == io.EOF || (!b.stream && !b.overflow && n > 0 && bytes.HasSuffix(bytes.TrimSpace(p[:n]), []byte("}")) && gjson.ValidBytes(b.pending)) {
		b.flush()
		if b.stream && !b.overflow && len(b.data) > 0 {
			b.usage.observe(b.protocol, b.data)
			b.data = b.data[:0]
		}
	}
	return n, err
}

func (b *cacheBody) flush() {
	line := bytes.TrimSuffix(b.pending, []byte{'\r'})
	b.pending = b.pending[:0]
	if !b.stream {
		if !b.overflow {
			b.usage.observe(b.protocol, line)
		}
		return
	}
	if len(line) == 0 {
		if !b.overflow {
			b.usage.observe(b.protocol, b.data)
		}
		b.data, b.overflow = b.data[:0], false
	} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && !b.overflow {
		b.data = append(b.data, data...)
		b.data = append(b.data, '\n')
	}
}
