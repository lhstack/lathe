package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/process"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
	"lathe/internal/store"
	"lathe/internal/tools"
)

// 走真实 SDK、重试装饰器和 ADK，而非只测试错误格式化函数。即使最终失败
// 被框架多次包装，日志也应保留第一次重试及最后一次尝试各自的服务端诊断。
func TestResponsesRequestErrorLog(t *testing.T) {
	const param = "reasoning.effort"
	for _, mode := range []string{"http", "ws", "sse-error", "sse-failed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, modelID := newTestService(t)
			s.emitter = newEventBus() // 重试通知与用量事件可以并发到达。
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
				if gjson.GetBytes(body, param).String() != "disabled" || gjson.GetBytes(body, "prompt_cache_options.ttl").String() != "12h" {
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

func TestModelAttemptDiagnostics(t *testing.T) {
	var calls atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"PRIVATE-error echoed from request", "type":"invalid_request_error"}}`)
			return
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "PRIVATE-answer", 42)
	})
	settings, err := s.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 1
	if err := s.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(t.Context(), id, "PRIVATE-question", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	entries := readDiagnostics(t, s)
	var attempts, results []reqlog.DiagnosticEntry
	for _, e := range entries {
		if e.SessionID != id || e.RequestID == "" || e.TurnSeq <= 0 {
			t.Fatalf("missing correlation: %+v", e)
		}
		switch e.Phase {
		case "request":
			attempts = append(attempts, e)
		case "result":
			results = append(results, e)
		}
	}
	if len(attempts) != 2 || len(results) != 2 || attempts[0].RequestID == attempts[1].RequestID || results[0].ErrorCode == "" {
		t.Fatal(entries)
	}
	for i, outcome := range []string{"failed", "success"} {
		if results[i].Outcome != outcome || results[i].RequestID != attempts[i].RequestID || results[i].Attempt != i+1 {
			t.Fatal(entries)
		}
	}
	if entries[0].Phase != "start" || entries[len(entries)-1].Phase != "finish" || entries[0].RequestID != entries[len(entries)-1].RequestID {
		t.Fatal(entries)
	}
}

func TestBackgroundDiagnostics(t *testing.T) {
	s, _, _, _ := newTestService(t)
	t.Cleanup(s.Close)
	m := s.processManagerFor("session")
	completed := make(chan process.Task, 1)
	background := tools.BackgroundToolsWithDiagnostics(t.TempDir(), "", m, "origin", func(task process.Task) {
		completed <- task
	}, "session", 11, s.logCommandDiagnostic)
	if _, err := background[0].Run(t.Context(), `{"command":"echo PRIVATE-command-output"}`); err != nil {
		t.Fatal(err)
	}
	var result process.Task
	select {
	case result = <-completed:
	case <-time.After(5 * time.Second):
		t.Fatal("missing notification")
	}
	if result.Status != process.StatusOK || !strings.Contains(result.Output, "PRIVATE-command-output") {
		t.Fatal(result)
	}
	entries := readDiagnostics(t, s)
	var phases []string
	for _, e := range entries {
		if e.Kind != "command" || !e.Background || e.SessionID != "session" || e.TurnSeq != 11 || e.RequestID != result.ID {
			t.Fatalf("missing command correlation: %+v", e)
		}
		phases = append(phases, e.Phase)
	}
	if strings.Join(phases, ",") != "start,tree_bind,wait,tree_cleanup,exit" {
		t.Fatal(phases)
	}
	exit := entries[len(entries)-1]
	if exit.ExitCode == nil || *exit.ExitCode != 0 || exit.TreeAttached == nil || !*exit.TreeAttached || exit.Outcome != process.StatusOK {
		t.Fatal(exit)
	}
}

func readDiagnostics(t *testing.T, s *Service) []reqlog.DiagnosticEntry {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "logs", "diagnostics-*.log"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("missing diagnostics: %v", err)
	}
	var entries []reqlog.DiagnosticEntry
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"PRIVATE-", "test-key", "gateway-private-key", "errorDetail", "http://", "attachments", "arguments"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("diagnostics leaked %q", forbidden)
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var e reqlog.DiagnosticEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, e)
		}
	}
	return entries
}

func TestShutdownReapsBackgroundBeforeClosingLogs(t *testing.T) {
	s, _, _, _ := newTestService(t)
	t.Cleanup(s.Close)
	m := s.processManagerFor("session")
	command := "sleep 15"
	if runtime.GOOS == "windows" {
		command = "Start-Sleep -Seconds 15"
	}
	background := tools.BackgroundToolsWithDiagnostics(t.TempDir(), "", m, "origin", nil, "session", 9, s.logCommandDiagnostic)
	if _, err := background[0].Run(t.Context(), `{"command":"`+command+`"}`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	snapshots := m.List()
	if len(snapshots) != 1 || snapshots[0].Status != process.StatusStopped || snapshots[0].ManualStop {
		t.Fatal(snapshots)
	}
	entries := readDiagnostics(t, s)
	last := entries[len(entries)-1]
	if last.Phase != "exit" || last.Outcome != process.StatusStopped || last.RequestID != snapshots[0].ID {
		t.Fatal(entries)
	}
}

func TestResponsesRejectionDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		err        error
		code, hint string
	}{
		{&responses.Error{StatusCode: 502, Message: "upstream 400 Unsupported tool type: clock PRIVATE"}, "unsupported_clock_tool", "命名空间"},
		{&provider.ResponsesEventError{Event: "response.failed", Code: "upstream_error", Message: `Unsupported tool type: "clock"`}, "unsupported_clock_tool", "命名空间"},
		{&responses.Error{StatusCode: 400, Param: "reasoning.effort", Message: "Unsupported value: 'disabled'"}, "unsupported_disabled_effort", "disabled"},
		{&provider.ResponsesEventError{Event: "error", Message: "Unsupported tool type: namespace"}, "unsupported_tool_namespace", "namespace"},
		{&responses.Error{StatusCode: 400, Param: "tools[4].type", Message: "Invalid value: 'namespace'. Supported values: 'function'"}, "unsupported_tool_namespace", "namespace"},
		{&responses.Error{StatusCode: 400, Param: "tools[4].type", Message: "Invalid value: 'other'. Supported values: 'namespace'"}, "http_400", ""},
		{&responses.Error{StatusCode: 400, Param: "reasoning.effort", Message: "Invalid value: 'low'. Supported: 'disabled'"}, "http_400", ""},
		{&provider.ResponsesEventError{Event: "response.failed", Code: "upstream_error", Type: "invalid_request_error", Message: "PRIVATE"}, "upstream_error", ""},
		{&provider.ResponsesEventError{Event: "error", Code: "PRIVATE", Message: "clock timeout"}, "responses_event_error", ""},
		{&responses.Error{StatusCode: 400, Message: "Unsupported tool type: clockwork"}, "http_400", ""},
		{&responses.Error{StatusCode: 400, Code: "unsupported_parameter", Param: "reasoning.experimental.persistent"}, "unsupported_persistent_reasoning", "persistent"},
	} {
		if code := diagnosticErrorCode(tc.err); code != tc.code {
			t.Errorf("got code %q, want %q", code, tc.code)
		}
		if hint := modelErrorHint(tc.err); (tc.hint == "") != (hint == "") || !strings.Contains(hint, tc.hint) || strings.Contains(hint, "PRIVATE") {
			t.Errorf("wrong hint %q for %s", hint, tc.code)
		}
	}
}

func TestCodexRetryDiagnosticIsNotAHostRetry(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	var trace requestTrace
	trace.Kind, trace.Detail = reqlog.KindRun, "chat"
	policy := provider.RetryPolicy{OnRetry: func(int, int, error, time.Duration) { t.Fatal("replayed CLI request") }}
	s.trackRequests(&policy, &trace, "p1", provider.Credentials{Protocol: config.ProtocolCodexCLI, ModelName: "gpt-6.1-sol", APIKey: "synthetic-private"})
	policy.OnAttempt(1)
	if policy.OnCodexRetry == nil {
		t.Fatal("missing CLI observer")
	}
	policy.OnCodexRetry(&cli.CodexError{Event: "error", Type: "responseStreamDisconnected", Code: "connection_failed"})
	entries := requestLogEntries(t, s)
	if len(entries) != 2 || entries[1].Phase != "retry" || entries[1].Attempt != 1 || entries[1].RequestID == "" || entries[1].RequestID != entries[0].RequestID || entries[1].Err != "connection_failed" || entries[1].ErrorDetail == nil || !strings.Contains(entries[1].ErrorDetail.Message, "连接失败") {
		t.Fatalf("missing client retry: %+v", entries)
	}
	if next := trace.withError(nil); next.ErrorDetail != nil || next.Err != "" {
		t.Fatal("recovered retry persisted on success")
	}
	err := fmt.Errorf("wrapped: %w", &cli.CodexError{Status: 403, Event: "turn/completed", Type: "httpConnectionFailed", RequestID: "req_abc"})
	failed := trace.withError(err)
	if failed.Err != "http_403" || failed.ErrorDetail == nil || failed.ErrorDetail.Status != 403 || failed.ErrorDetail.RequestID != "req_abc" || !strings.Contains(errorText(err), "权限") {
		t.Fatal(failed)
	}
}
