package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 走真实 SDK、重试装饰器和 ADK，而非只测试错误格式化函数。即使最终失败
// 被框架多次包装，日志也应保留第一次重试及最后一次尝试各自的服务端诊断。
func TestResponsesRequestErrorLog(t *testing.T) {
	const param = "reasoning.experimental.persistent.deadline"
	for _, mode := range []string{"http", "ws", "sse-error", "sse-failed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, modelID := newTestService(t)
			transport, retries := config.TransportSSE, 0
			if mode == "ws" {
				transport = config.TransportWS
			}
			if mode == "http" {
				retries = 1
			}
			message := "Unsupported parameter '" + param + "'.\n" + strings.Repeat("原因及说明。", 400) + "Try another model."
			payload, err := json.Marshal(map[string]any{
				"type": "invalid_request_error", "code": "unsupported_parameter", "param": param,
				"message": message + " key: test-key https://secret-gateway.test/v1?token=abc",
				"input":   "pending question", "extra": "secret-body",
			})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "ws" {
					conn, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					if _, _, err := conn.Read(r.Context()); err != nil {
						t.Error(err)
						return
					}
					frame := fmt.Sprintf(`{"type":"error","status":400,"request_id":"req-ws","error":%s}`, payload)
					if err := conn.Write(r.Context(), websocket.MessageText, []byte(frame)); err != nil {
						t.Error(err)
					}
					_, _, _ = conn.Read(r.Context())
					return
				}
				body, _ := io.ReadAll(r.Body)
				if gjson.GetBytes(body, param).String() != "24h" || gjson.GetBytes(body, "prompt_cache_options.ttl").String() != "12h" {
					t.Error("request did not use persistent reasoning and cache options")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch mode {
				case "http":
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Request-Id", fmt.Sprintf("req-%d", calls.Add(1)))
					w.Header().Set("Set-Cookie", "secret-cookie")
					w.WriteHeader(400)
					fmt.Fprintf(w, `{"error":%s,"debug":"secret-response"}`, payload)
				case "sse-error":
					fmt.Fprintf(w, "data: {\"type\":\"error\",\"error\":%s}\n\n", payload)
				case "sse-failed":
					fmt.Fprintf(w, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":%s}}\n\n", payload)
				}
			}))
			defer server.Close()
			options := config.ResponsesOptions{Transport: transport, CacheTTL: "12h", Diagnostics: true}
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL, Responses: options}); err != nil {
				t.Fatal(err)
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.RetryMax, settings.RetryDelayMs = t.TempDir(), retries, 1
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, db, modelID)
			if err := s.Send(ctx, session.ID, "pending question", config.ReasoningPersistent, nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, session.ID)
			var requests, failures int
			for _, entry := range requestLogEntries(t, s) {
				if entry.Phase == "request" {
					requests++
					if entry.ErrorDetail != nil || entry.Err != "" {
						t.Fatal("stale failure on request")
					}
				}
				if entry.Phase != "retry" && entry.Phase != "finish" {
					continue
				}
				failures++
				cfg, detail := entry.Responses, entry.ErrorDetail
				if entry.ProviderID != "p1" || entry.Reasoning != "persistent" || cfg == nil || !strings.HasPrefix(cfg.SDKVersion, "v4") || cfg.Transport != transport || cfg.CacheTTL != "12h" || !cfg.Diagnostics {
					t.Fatalf("incorrect request configuration: %+v %+v", entry, cfg)
				}
				if detail == nil || detail.Code != "unsupported_parameter" || detail.Type != "invalid_request_error" || detail.Param != param || !strings.Contains(detail.Message, message) || strings.Contains(detail.Message, "test-key") || strings.Contains(detail.Message, "https://") {
					t.Fatalf("missing or unsafe error detail on %s: %.260v", entry.Phase, detail)
				}
				if mode == "http" && (entry.Err != "http_400" || detail.Status != 400 || detail.RequestID != fmt.Sprintf("req-%d", failures)) {
					t.Errorf("wrong HTTP error: %s, %.220v", entry.Err, detail)
				}
				if mode == "ws" && (detail.Status != 400 || detail.RequestID != "req-ws" || detail.Event != "error") {
					t.Errorf("wrong WebSocket error: %.220v", detail)
				}
			}
			if requests != retries+1 || failures != requests {
				t.Fatalf("requests=%d failures=%d, expected %d each", requests, failures, retries+1)
			}
		})
	}
}

func TestRequestErrorLogRedaction(t *testing.T) {
	var trace requestTrace
	trace.configure("p", provider.Credentials{APIKey: "custom-provider-key", BaseURL: "https://gateway.example/v1"})
	err := errors.New("unexpected EOF at wss://gateway.example/token?key=private\ncustom-provider-key Bearer abc123\nX-API-Key: other\nrequest body: {\"input\":\"user prompt\"}")
	entry := trace.withError(err)
	if entry.Err != "request_failed" || entry.ErrorDetail == nil || !strings.Contains(entry.ErrorDetail.Message, "unexpected EOF") {
		t.Fatalf("error detail lost: %+v", entry)
	}
	for _, private := range []string{"gateway.example", "private", "custom-provider-key", "abc123", "other", "user prompt"} {
		if strings.Contains(entry.ErrorDetail.Message, private) {
			t.Errorf("not redacted: %q", private)
		}
	}
	if ok := trace.withError(nil); ok.ErrorDetail != nil || ok.Err != "" {
		t.Error("successful finish contains old error")
	}
}

// 用户可能在倒计时中点停止，后续不会再有失败的 finish。通知界面之前就要落盘。
func TestRequestRetryAlreadyLoggedBeforeWait(t *testing.T) {
	s, _, _, _ := newTestService(t)
	var trace requestTrace
	var notified bool
	policy := provider.RetryPolicy{OnRetry: func(_, _ int, _ error, _ time.Duration) {
		notified = true
		entries := requestLogEntries(t, s)
		entry := entries[len(entries)-1]
		if entry.Phase != "retry" || entry.Attempt != 1 || entry.ErrorDetail == nil || entry.ErrorDetail.Message != "connection reset by peer" {
			t.Errorf("missing retry error before notification: %+v", entry)
		}
	}}
	s.trackRequests(&policy, &trace, "p1", provider.Credentials{Protocol: config.ProtocolOpenAIResponses})
	policy.OnAttempt(1)
	policy.OnRetry(1, 3, errors.New("connection reset by peer"), time.Second)
	if !notified {
		t.Fatal("retry callback was not invoked")
	}
}
