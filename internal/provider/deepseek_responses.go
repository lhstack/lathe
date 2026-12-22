package provider

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

// DeepSeek 的 Chatbot 联网工具不在 OpenAI SDK 的工具类型枚举内。
func deepSeekWebTool(kind string) responses.ToolUnionParam {
	return param.Override[responses.ToolUnionParam](map[string]string{"type": kind})
}

const (
	deepSeekReasoning = "deepseek_reasoning"
	deepSeekWebCall   = "deepseek_web_search_call"
	deepSeekMessage   = "deepseek_message"
)

func filterResponseTail(tail []store.ResponseReasoningItem, deepSeek bool) []store.ResponseReasoningItem {
	return slices.DeleteFunc(slices.Clone(tail), func(item store.ResponseReasoningItem) bool {
		return strings.HasPrefix(item.Type, "deepseek_") != deepSeek
	})
}

func deepSeekReasoningText(item responses.ResponseOutputItemUnion) string {
	var text strings.Builder
	for _, part := range item.AsReasoning().Content {
		text.WriteString(part.Text)
	}
	return text.String()
}

func deepSeekPreferDone(item, done responses.ResponseOutputItemUnion) bool {
	switch item.Type {
	case "message":
		text, complete := deepSeekStoredText([]byte(item.RawJSON())), deepSeekStoredText([]byte(done.RawJSON()))
		return len(complete) > len(text) && strings.HasPrefix(complete, text)
	case "reasoning":
		return deepSeekReasoningText(item) == "" && deepSeekReasoningText(done) != ""
	case "web_search_call":
		raw, final := gjson.Parse(item.RawJSON()), gjson.Parse(done.RawJSON())
		return (!raw.Get("action").Exists() && final.Get("action").Exists()) ||
			(raw.Get("signature").String() == "" && final.Get("signature").String() != "")
	}
	return false
}

// DeepSeek 回放明文推理与网页工具输出，不使用 OpenAI 的加密推理格式。
// 保留工具历史与原文片段的顺序，网页结果要原样带回 kind 和 signature。
func deepSeekResponseMessage(result *responses.Response) (*schema.Message, error) {
	msg, err := responseMessage(result, false)
	if err != nil {
		return nil, err
	}
	var pending []store.ResponseReasoningItem
	var thinking []string
	var hasWebCall bool
	for _, item := range result.Output {
		if item.Type == "web_search_call" {
			hasWebCall = true
			break
		}
	}
	callIndex := 0
	for _, item := range result.Output {
		switch item.Type {
		case "reasoning":
			if text := deepSeekReasoningText(item); text != "" {
				thinking = append(thinking, text)
				pending = append(pending, store.ResponseReasoningItem{Type: deepSeekReasoning, DeepSeekPayload: json.RawMessage(item.RawJSON())})
			}
		case "web_search_call":
			pending = append(pending, store.ResponseReasoningItem{Type: deepSeekWebCall, DeepSeekPayload: json.RawMessage(item.RawJSON())})
		case "message":
			var size int
			for _, part := range item.Content {
				size += len(part.Text) + len(part.Refusal)
			}
			if size != 0 {
				segment := store.ResponseReasoningItem{Type: deepSeekMessage, TextBytes: size}
				if hasWebCall {
					segment.DeepSeekPayload = json.RawMessage(item.RawJSON())
				}
				pending = append(pending, segment)
			}
		case "function_call":
			msg.ToolCalls[callIndex].Extra = map[string]any{responseReplayKey: store.ToolReplay{
				Protocol: config.ProtocolDeepSeekResponses, ResponseItemID: item.ID, Reasoning: pending,
			}}
			callIndex++
			pending = nil
		}
	}
	msg.ReasoningContent = strings.Join(thinking, "\n")
	if len(pending) > 0 {
		msg.Extra[responseTailKey] = pending
	}
	u := msg.Extra[responseUsageKey].(responseUsage)
	if hasWebCall {
		stats := &NativeOutput{TextBytes: len(msg.Content)}
		for _, item := range result.Output {
			stats.EndsWithMessage = item.Type == "message"
			switch item.Type {
			case "message":
				stats.Messages++
			case "web_search_call":
				stats.WebItems++
				if gjson.Get(item.RawJSON(), "kind").String() == "read_link" {
					stats.ReadItems++
				}
			}
		}
		u.nativeOutput = stats
	}
	setDeepSeekToolUsage(&u.counters, result)
	msg.Extra[responseUsageKey] = u
	return msg, nil
}

// 只读取终态累计数；未上报与上报 0 不同，不能按事件、链接或查询词推算。
func setDeepSeekToolUsage(c *store.ResponseCounters, result *responses.Response) {
	server := gjson.Get(result.Usage.RawJSON(), "server_tool_use")
	count := func(key string) *int64 {
		n := server.Get(key)
		return reported(n.Int(), n.Type == gjson.Number)
	}
	c.WebSearchRequests = count("tool_search")
	c.WebFetchRequests = count("tool_fetch")
	c.ImageSearchRequests = count("tool_image_search")
}

type failedToolUsageKey struct{}

// WithFailedToolUsage 接收未能生成完整助手消息的请求用量，成功响应仍只随消息保存。
func WithFailedToolUsage(ctx context.Context, observe func(store.ResponseCounters)) context.Context {
	return context.WithValue(ctx, failedToolUsageKey{}, observe)
}

func (m *responsesModel) reportFailedToolUsage(ctx context.Context, result *responses.Response) {
	if !m.deepSeek || !(m.webSearch || m.readURL) || result == nil {
		return
	}
	if observe, _ := ctx.Value(failedToolUsageKey{}).(func(store.ResponseCounters)); observe != nil {
		var c store.ResponseCounters
		setDeepSeekToolUsage(&c, result)
		if c != (store.ResponseCounters{}) {
			observe(c)
		}
	}
}

func deepSeekAssistantInput(msg *schema.Message) []responses.ResponseMediaInputItemUnionParam {
	var items []responses.ResponseMediaInputItemUnionParam
	add := func(item responses.ResponseInputItemUnionParam) {
		items = append(items, responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &item})
	}
	assistant := func(text string) responses.ResponseInputItemUnionParam {
		return responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant)
	}
	text := msg.Content
	replay := func(records []store.ResponseReasoningItem) {
		for _, r := range records {
			switch r.Type {
			case deepSeekReasoning, deepSeekWebCall:
				if len(r.DeepSeekPayload) > 0 {
					items = append(items, param.Override[responses.ResponseMediaInputItemUnionParam](r.DeepSeekPayload))
				}
			case deepSeekMessage:
				if r.TextBytes > 0 && r.TextBytes <= len(text) && utf8.ValidString(text[:r.TextBytes]) {
					chunk := text[:r.TextBytes]
					if len(r.DeepSeekPayload) > 0 && deepSeekStoredText(r.DeepSeekPayload) == chunk {
						items = append(items, param.Override[responses.ResponseMediaInputItemUnionParam](r.DeepSeekPayload))
					} else {
						add(assistant(chunk))
					}
					text = text[r.TextBytes:]
				}
			}
		}
	}
	for _, call := range msg.ToolCalls {
		item := responses.ResponseInputItemParamOfFunctionCall(call.Function.Arguments, call.ID, call.Function.Name)
		if meta, ok := call.Extra[responseReplayKey].(store.ToolReplay); ok && meta.Protocol == config.ProtocolDeepSeekResponses {
			replay(meta.Reasoning)
			if meta.ResponseItemID != "" {
				item.OfFunctionCall.ID = param.NewOpt(meta.ResponseItemID)
			}
		}
		add(item)
	}
	replay(ResponseTail(msg))
	if text != "" {
		if text == msg.Content && len(msg.ToolCalls) > 0 {
			// 其它协议的历史没有 DeepSeek 分段记录，沿用正文在工具之前的顺序。
			item := assistant(text)
			items = slices.Insert(items, 0, responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &item})
		} else {
			add(assistant(text))
		}
	}
	return items
}

func deepSeekStoredText(raw json.RawMessage) string {
	var text strings.Builder
	for _, part := range gjson.GetBytes(raw, "content").Array() {
		text.WriteString(part.Get("text").String())
		text.WriteString(part.Get("refusal").String())
	}
	return text.String()
}
