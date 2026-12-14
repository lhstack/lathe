package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lathe/internal/config"
)

// probeRecorder 记录探测请求的路径与关键头，并返回给定的响应体。
type probeRecorder struct {
	path    string
	headers http.Header
}

// newProbeServer 启动一个按 anthropic 分支返回模型清单的 stub。
func newProbeServer(t *testing.T, body string) (*probeRecorder, *httptest.Server) {
	t.Helper()
	rec := &probeRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.path = r.URL.Path
		rec.headers = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return rec, server
}

// TestProbeModelsUsesAnthropicAuthAndPath 验证 Anthropic 探测走 /v1/models + x-api-key。
//
// Anthropic 不认 Authorization: Bearer，也不把清单挂在 /models 上；
// 用 OpenAI 的请求形状只会换来 401/404。
func TestProbeModelsUsesAnthropicAuthAndPath(t *testing.T) {
	rec, server := newProbeServer(t, `{"data":[{"id":"claude-sonnet-4-5"},{"id":"claude-haiku-4-5"}],"has_more":false}`)

	ids, err := ProbeModels(context.Background(), config.ProtocolAnthropic, server.URL, "sk-ant-test")
	if err != nil {
		t.Fatalf("probe models: %v", err)
	}
	if rec.path != "/v1/models" {
		t.Fatalf("path = %q, want /v1/models", rec.path)
	}
	if got := rec.headers.Get("x-api-key"); got != "sk-ant-test" {
		t.Fatalf("x-api-key = %q, want sk-ant-test", got)
	}
	if got := rec.headers.Get("Authorization"); got != "" {
		t.Fatalf("Authorization = %q, want empty for anthropic", got)
	}
	if got := rec.headers.Get("anthropic-version"); got == "" {
		t.Fatal("anthropic-version header is required")
	}
	// ProbeModels 会排序输出，这里只校内容完整。
	if len(ids) != 2 || !containsAll(strings.Join(ids, ","), "claude-sonnet-4-5", "claude-haiku-4-5") {
		t.Fatalf("ids = %v", ids)
	}
}

// TestProbeModelsKeepsOpenAIShape 验证 OpenAI 分支没被协议改动带偏。
func TestProbeModelsKeepsOpenAIShape(t *testing.T) {
	rec, server := newProbeServer(t, `{"data":[{"id":"gpt-4o-mini"}]}`)

	ids, err := ProbeModels(context.Background(), config.ProtocolOpenAIChat, server.URL, "sk-test")
	if err != nil {
		t.Fatalf("probe models: %v", err)
	}
	if rec.path != "/models" {
		t.Fatalf("path = %q, want /models", rec.path)
	}
	if got := rec.headers.Get("Authorization"); got != "Bearer sk-test" {
		t.Fatalf("Authorization = %q, want Bearer sk-test", got)
	}
	if got := rec.headers.Get("x-api-key"); got != "" {
		t.Fatalf("x-api-key = %q, want empty for openai", got)
	}
	if len(ids) != 1 || ids[0] != "gpt-4o-mini" {
		t.Fatalf("ids = %v", ids)
	}
}

// TestProbeModelsRejectsUnknownProtocol 验证未知协议不会被当成 OpenAI 兼容处理。
func TestProbeModelsRejectsUnknownProtocol(t *testing.T) {
	if _, err := ProbeModels(context.Background(), "openai-responses", "http://127.0.0.1:1", "sk-test"); err == nil {
		t.Fatal("unknown protocol should be rejected")
	}
}

// TestProbeModelsReportsServerError 验证非 2xx 时把服务端原文带回，不静默返回空清单。
func TestProbeModelsReportsServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"type": "authentication_error", "message": "invalid x-api-key"},
		})
	}))
	t.Cleanup(server.Close)

	_, err := ProbeModels(context.Background(), config.ProtocolAnthropic, server.URL, "sk-ant-bad")
	if err == nil {
		t.Fatal("401 should surface as an error")
	}
	if !containsAll(err.Error(), "401", "invalid x-api-key") {
		t.Fatalf("err = %v, want status and server message", err)
	}
}

// containsAll 判断 s 中是否包含全部子串。
func containsAll(s string, substrings ...string) bool {
	for _, sub := range substrings {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
