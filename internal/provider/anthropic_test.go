package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// 切换协议仍沿用网关地址。用真实 SDK 校验探测与两种消息请求，并覆盖 WithTools 返回的新实例。
func TestAnthropicGatewayReplay(t *testing.T) {
	for _, suffix := range []string{"", "/v1/", "/v1/messages", "/v1/models"} {
		t.Run("gateway"+suffix, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Api-Key") != "test-key" || r.Header.Get("Anthropic-Version") == "" {
					t.Error("missing Anthropic headers")
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == "/gateway/v1/models" {
					io.WriteString(w, `{"data":[{"id":"deepseek-flash"}]}`)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/gateway/v1/messages" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var body struct {
					Stream   bool `json:"stream"`
					Messages []struct {
						Role    string `json:"role"`
						Content []struct {
							Type      string `json:"type"`
							ID        string `json:"id"`
							ToolUseID string `json:"tool_use_id"`
							Text      string `json:"text"`
						} `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				var call, result bool
				for _, msg := range body.Messages {
					for _, block := range msg.Content {
						switch block.Type {
						case "text":
							if block.Text == "" {
								t.Error("empty text in replay")
							}
						case "tool_use":
							call = msg.Role == "assistant" && block.ID == "call_1"
						case "tool_result":
							result = call && msg.Role == "user" && block.ToolUseID == "call_1"
						}
					}
				}
				if !result {
					t.Error("tool call and result lost or out of order")
				}
				if body.Stream {
					writeRetryTestReply(w, config.ProtocolAnthropic)
					return
				}
				io.WriteString(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
			}))
			defer server.Close()
			ctx := t.Context()
			base := server.URL + "/gateway" + suffix
			ids, err := ProbeModels(ctx, config.ProtocolAnthropic, base, "test-key")
			if err != nil || len(ids) != 1 {
				t.Fatalf("probe: %v, %v", ids, err)
			}
			cm, err := NewChatModel(ctx, Credentials{Protocol: config.ProtocolAnthropic, BaseURL: base, ModelName: ids[0], APIKey: "test-key"})
			if err != nil {
				t.Fatal(err)
			}
			empty := schema.AssistantMessage("", nil)
			empty.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 123}}
			input := []*schema.Message{schema.UserMessage("question"), empty, schema.UserMessage("try again"),
				schema.AssistantMessage("", []schema.ToolCall{{ID: "call_1", Type: "function", Function: schema.FunctionCall{Name: "read", Arguments: `{}`}}}),
				schema.ToolMessage("result", "call_1")}
			if msg, err := cm.Generate(ctx, input); err != nil || msg.Content != "ok" {
				t.Fatalf("generate: %v, %v", msg, err)
			}
			bound, err := cm.WithTools([]*schema.ToolInfo{{Name: "read", Desc: "Read a file", ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{"path": {Type: schema.String}})}})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := bound.Stream(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if msg, err := stream.Recv(); err != nil || msg.Content != "ok" {
				t.Fatalf("stream: %v, %v", msg, err)
			}
			if input[1] != empty || empty.Content != "" || empty.ResponseMeta.Usage.PromptTokens != 123 {
				t.Fatal("modified original replay")
			}
		})
	}
}
