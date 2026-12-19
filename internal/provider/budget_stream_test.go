package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// 按实际发送的 stream 标志返回 JSON 或 SSE，不能只传 NonStreaming 却仍调用 Stream。
type anthropicBudgetStub struct {
	body chan map[string]any
}

func newAnthropicBudgetStub(t *testing.T) (*anthropicBudgetStub, *httptest.Server) {
	t.Helper()
	stub := &anthropicBudgetStub{body: make(chan map[string]any, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		select {
		case stub.body <- parsed:
		default:
		}

		if parsed["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			return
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

func sendBudgetRequest(t *testing.T, creds Credentials) {
	t.Helper()
	cm, err := NewChatModel(t.Context(), creds)
	if err != nil {
		t.Fatal(err)
	}
	input := []*schema.Message{schema.UserMessage("ping")}
	if creds.NonStreaming {
		if _, err := cm.Generate(t.Context(), input); err != nil {
			t.Fatalf("generate: %v", err)
		}
		return
	}
	reader, err := cm.Stream(t.Context(), input)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer reader.Close()
	if _, err := reader.Recv(); err != nil {
		t.Fatalf("read stream: %v", err)
	}
}

func TestAnthropicRequestSendsConfiguredOutputBudget(t *testing.T) {
	for _, tc := range []struct{ window, configured, want int }{
		{252000, 32000, 32000},
		{252000, 65536, 65536},
		{252000, 0, 32768},
		{4000, 65536, 4000},
	} {
		for _, sync := range []bool{false, true} {
			t.Run(fmt.Sprintf("window=%d/max=%d/sync=%t", tc.window, tc.configured, sync), func(t *testing.T) {
				stub, server := newAnthropicBudgetStub(t)
				sendBudgetRequest(t, Credentials{
					Protocol: config.ProtocolAnthropic, APIKey: "test", BaseURL: server.URL,
					ModelName: config.DefaultAnthropicModelName, Reasoning: config.ReasoningXHigh,
					ContextWindow: tc.window, MaxOutputTokens: tc.configured, NonStreaming: sync,
				})
				select {
				case body := <-stub.body:
					if (body["stream"] == true) != !sync || body["max_tokens"] != float64(tc.want) {
						t.Fatalf("stream=%v max_tokens=%v, want %t/%d", body["stream"], body["max_tokens"], !sync, tc.want)
					}
				default:
					t.Fatal("stub 没有收到请求")
				}
			})
		}
	}
}

func TestGeminiRequestSendsConfiguredOutputBudget(t *testing.T) {
	for _, tc := range []struct{ configured, want int }{{0, 32768}, {65536, 65536}} {
		for _, sync := range []bool{false, true} {
			t.Run(fmt.Sprintf("max=%d/sync=%t", tc.configured, sync), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						GenerationConfig struct {
							MaxOutputTokens int `json:"maxOutputTokens"`
						} `json:"generationConfig"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					} else if got := body.GenerationConfig.MaxOutputTokens; got != tc.want {
						t.Errorf("maxOutputTokens=%d, want %d", got, tc.want)
					}
					const result = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
					if sync {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, result)
					} else {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: %s\n\n", result)
					}
				}))
				defer server.Close()
				sendBudgetRequest(t, Credentials{Protocol: config.ProtocolGemini, BaseURL: server.URL,
					APIKey: "test", ModelName: "gemini-2.5-pro", MaxOutputTokens: tc.configured, NonStreaming: sync})
			})
		}
	}
}
