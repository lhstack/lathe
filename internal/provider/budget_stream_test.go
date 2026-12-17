package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// anthropicStreamStub 记录收到的最后一个请求体，并按 SSE 回一段最小流。
//
// 用流式而不是非流式：真实对话走 Stream，且 Anthropic SDK 会对非流式请求
// 按 max_tokens 估算耗时，预算一大就直接拒绝发送（见 client.go 的 expectedTime®）。
type anthropicStreamStub struct {
	body chan map[string]any
}

func newAnthropicStreamStub(t *testing.T) (*anthropicStreamStub, *httptest.Server) {
	t.Helper()
	stub := &anthropicStreamStub{body: make(chan map[string]any, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		select {
		case stub.body <- parsed:
		default:
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(event, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
			if flusher != nil {
				flusher.Flush()
			}
		}
		write("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":0}}}`)
		write("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
		write("content_block_stop", `{"type":"content_block_stop","index":0}`)
		write("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`)
		write("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(server.Close)
	return stub, server
}

// streamOnce 用给定窗口与输出预算发一次流式请求，返回请求体。
func streamOnce(t *testing.T, window, maxOutput int, nonStreaming bool) map[string]any {
	t.Helper()
	stub, server := newAnthropicStreamStub(t)

	cm, err := NewChatModel(context.Background(), Credentials{
		ProviderName:    "anthropic",
		BaseURL:         server.URL,
		APIKey:          "sk-ant-test",
		ModelName:       config.DefaultAnthropicModelName,
		Reasoning:       config.ReasoningXHigh,
		ContextWindow:   window,
		MaxOutputTokens: maxOutput,
		NonStreaming:    nonStreaming,
		Protocol:        config.ProtocolAnthropic,
	})
	if err != nil {
		t.Fatalf("new anthropic model: %v", err)
	}
	reader, err := cm.Stream(context.Background(), []*schema.Message{schema.UserMessage("ping")})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	reader.Close()

	select {
	case body := <-stub.body:
		return body
	default:
		t.Fatal("stub 没有收到请求")
		return nil
	}
}

// TestAnthropicRequestSendsConfiguredOutputBudget 钉住「模型登记的输出预算真的进请求体」。
//
// 这条链路的失效方式很隐蔽：预算读不进 Credentials 时会静默回落到 8192，
// 请求照发、不报错，只是长思考的模型持续只产出思考，症状与「参数没改」完全一样。
func TestAnthropicRequestSendsConfiguredOutputBudget(t *testing.T) {
	cases := []struct {
		name      string
		window    int
		maxOut    int
		nonStream bool
		want      float64
	}{
		{name: "登记 32000", window: 252000, maxOut: 32000, want: 32000},
		{name: "登记 65536", window: 252000, maxOut: 65536, want: 65536},
		// 未登记时回落保守默认值，而不是变成 0（0 会被服务端拒）。
		{name: "未登记回落默认", window: 252000, maxOut: 0, want: anthropicMaxOutputTokens},
		// 预算超过窗口时用窗口封顶。
		{name: "超过窗口封顶", window: 4000, maxOut: 65536, want: 4000},
		// 摘要实例即使走 Stream 也沿用保守预算。
		{name: "非流式夹回上限", window: 252000, maxOut: 65536, nonStream: true, want: anthropicMaxOutputTokens},
	}
	for _, item := range cases {
		body := streamOnce(t, item.window, item.maxOut, item.nonStream)
		got, ok := body["max_tokens"].(float64)
		if !ok {
			t.Fatalf("%s: max_tokens missing from request body: %v", item.name, body)
		}
		if got != item.want {
			t.Fatalf("%s: max_tokens = %v, want %v", item.name, got, item.want)
		}
	}
}
