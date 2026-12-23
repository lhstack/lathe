package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// anthropicStub 记录收到的最后一个请求体，并按 Anthropic Messages 的最小合法响应回复。
type anthropicStub struct {
	mu   sync.Mutex
	body map[string]any
	// path 是最后一次请求的路径，用来确认走的是 /v1/messages。
	path string
}

func newAnthropicStub(t *testing.T) (*anthropicStub, *httptest.Server) {
	t.Helper()
	stub := &anthropicStub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		stub.mu.Lock()
		stub.body = parsed
		stub.path = r.URL.Path
		stub.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_test",
			"type": "message",
			"role": "assistant",
			"model": "claude-sonnet-4-5",
			"content": [{"type": "text", "text": "ok"}],
			"stop_reason": "end_turn",
			"usage": {"input_tokens": 1, "output_tokens": 1}
		}`))
	}))
	t.Cleanup(server.Close)
	return stub, server
}

// lastBody 返回最近一次请求体与路径。
func (s *anthropicStub) lastBody() (map[string]any, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body, s.path
}

// generateOnce 用给定推理级别向 stub 发一次请求，返回 stub 收到的请求体。
func generateOnce(t *testing.T, level string) (map[string]any, string) {
	t.Helper()
	stub, server := newAnthropicStub(t)

	cm, err := NewChatModel(context.Background(), Credentials{
		ProviderName: "anthropic",
		BaseURL:      server.URL,
		APIKey:       "sk-ant-test",
		ModelName:    config.DefaultAnthropicModelName,
		Reasoning:    level,
		Protocol:     config.ProtocolAnthropic,
	})
	if err != nil {
		t.Fatalf("new anthropic model: %v", err)
	}
	if _, err := cm.Generate(context.Background(), []*schema.Message{
		schema.UserMessage("ping"),
	}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	return stub.lastBody()
}

// TestAnthropicRequestShapeDisabled 验证 none 只发 thinking=disabled，不带 output_config。
func TestAnthropicRequestShapeDisabled(t *testing.T) {
	body, path := generateOnce(t, config.ReasoningNone)
	if path != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", path)
	}

	thinking, ok := body["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking missing from request body: %v", body)
	}
	if thinking["type"] != "disabled" {
		t.Fatalf("thinking.type = %v, want disabled", thinking["type"])
	}
	if _, exists := body["output_config"]; exists {
		t.Fatalf("output_config should be absent for none, got %v", body["output_config"])
	}
	// MaxTokens 必填，必须真的下发。
	if _, ok := body["max_tokens"]; !ok {
		t.Fatalf("max_tokens missing from request body: %v", body)
	}
}

// TestAnthropicRequestShapeAdaptive 验证其余档位发 thinking=adaptive + output_config.effort。
func TestAnthropicRequestShapeAdaptive(t *testing.T) {
	for _, level := range []string{
		config.ReasoningLow, config.ReasoningMedium,
		config.ReasoningHigh, config.ReasoningXHigh, config.ReasoningMax,
	} {
		body, _ := generateOnce(t, level)

		thinking, ok := body["thinking"].(map[string]any)
		if !ok {
			t.Fatalf("level %s: thinking missing from request body: %v", level, body)
		}
		if thinking["type"] != "adaptive" {
			t.Fatalf("level %s: thinking.type = %v, want adaptive", level, thinking["type"])
		}

		output, ok := body["output_config"].(map[string]any)
		if !ok {
			t.Fatalf("level %s: output_config missing from request body: %v", level, body)
		}
		if output["effort"] != level {
			t.Fatalf("level %s: output_config.effort = %v, want %s", level, output["effort"], level)
		}
	}
}

// TestAnthropicRequestShapeEmptyReasoning 验证空档位按关闭思考处理。
func TestAnthropicRequestShapeEmptyReasoning(t *testing.T) {
	body, _ := generateOnce(t, "")
	thinking, ok := body["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking missing from request body: %v", body)
	}
	if thinking["type"] != "disabled" {
		t.Fatalf("thinking.type = %v, want disabled for empty level", thinking["type"])
	}
}

// TestOpenAIChatRequestShapeUsesReasoningEffort 验证 OpenAI 分支不会被协议改动带偏：
// 仍然走 chat completions 的 reasoning_effort，不发 thinking / output_config。
func TestOpenAIChatRequestShapeUsesReasoningEffort(t *testing.T) {
	var body map[string]any
	var path string
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		mu.Lock()
		body = parsed
		path = r.URL.Path
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-test",
			"object": "chat.completion",
			"created": 1,
			"model": "gpt-4o-mini",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}
		}`))
	}))
	t.Cleanup(server.Close)

	cm, err := NewChatModel(context.Background(), Credentials{
		ProviderName: "openai",
		BaseURL:      server.URL,
		APIKey:       "sk-test",
		ModelName:    config.DefaultModelName,
		Reasoning:    config.ReasoningHigh,
		Protocol:     config.ProtocolOpenAIChat,
	})
	if err != nil {
		t.Fatalf("new openai model: %v", err)
	}
	if _, err := cm.Generate(context.Background(), []*schema.Message{
		schema.SystemMessage("仅回复 ok"),
		schema.UserMessage("ping"),
	}); err != nil {
		t.Fatalf("generate: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if path != "/chat/completions" {
		t.Fatalf("path = %q, want /chat/completions", path)
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 2 || messages[0].(map[string]any)["role"] != "system" || messages[0].(map[string]any)["content"] != "仅回复 ok" {
		t.Fatalf("unexpected Chat Completions messages: %v", messages)
	}
	if body["reasoning_effort"] != config.ReasoningHigh {
		t.Fatalf("reasoning_effort = %v, want %s", body["reasoning_effort"], config.ReasoningHigh)
	}
	if _, exists := body["thinking"]; exists {
		t.Fatalf("openai request should not carry thinking, got %v", body["thinking"])
	}
	if _, exists := body["output_config"]; exists {
		t.Fatalf("openai request should not carry output_config, got %v", body["output_config"])
	}
}
