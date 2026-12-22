package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

// 覆盖真实 Agent 的两次工具请求，以及下一轮从 SQLite 重新构造上下文的路径。
func TestProtocolToolReplay(t *testing.T) {
	for _, protocol := range []string{config.ProtocolGemini, config.ProtocolOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			ctx := t.Context()
			service, st, _, modelID := newTestService(t)
			bus := newEventBus()
			service.emitter = bus
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				n := count.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == config.ProtocolGemini {
					if r.Header.Get("x-goog-api-key") != "test-key" || !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
						t.Errorf("bad Gemini request %s", r.URL)
					}
					if n == 1 {
						io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"glob","args":{"pattern":"*.go"}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}]}`+"\n\n")
						return
					}
					checkProtocolFields(t, request, `"thoughtSignature":"c2ln"`, `"functionResponse":`, `"name":"glob"`)
					io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`+"\n\n")
					return
				}
				if r.Header.Get("Authorization") != "Bearer test-key" || r.URL.Path != "/responses" {
					t.Errorf("bad Responses request %s", r.URL)
				}
				checkProtocolFields(t, request, `"store":false`, `"stream":true`, `"reasoning.encrypted_content"`, `"tools":[`)
				if n == 1 {
					io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque"}}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"glob","arguments":""}}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"pattern\":"}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"\"*.go\"}"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}

`)
					return
				}
				checkProtocolFields(t, request, `"encrypted_content":"opaque"`, `"id":"rs_1"`, `"type":"function_call_output"`, `"id":"fc_1"`, `"call_id":"call_1"`, `*.go`)
				io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"ok"}

data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}

`)
			}))
			t.Cleanup(server.Close)
			p := store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: protocol}
			if err := st.UpdateProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			settings, err := service.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.RetryMax = t.TempDir(), 0
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			for _, text := range []string{"find files", "continue"} {
				if err := service.Send(ctx, session.ID, text, "", nil); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, service, session.ID)
				payload, _ := bus.last(events.NameAgentDone)
				if done, ok := payload.(events.Done); !ok || done.Error != "" || done.Content != "ok" {
					t.Fatalf("done=%+v requests=%d events=%v", payload, count.Load(), bus.names())
				}
			}
			if count.Load() != 3 {
				t.Fatalf("requests = %d, want 3", count.Load())
			}
			if protocol == config.ProtocolOpenAIResponses {
				// 第一次请求回报 7，第二次不回报。工具续调和 SQLite 回放都应使用同一锚点。
				var estimates []logEntry
				for _, entry := range readRequestLog(t, service) {
					if entry.Kind == "estimate" {
						estimates = append(estimates, entry)
					}
				}
				if len(estimates) != 3 || estimates[0].BaseTokens != 0 || estimates[1].BaseTokens != 7 || estimates[2].BaseTokens != 7 || estimates[2].Estimated != estimates[1].Estimated+3 {
					t.Fatalf("usage anchors across tool and user turns: %+v", estimates)
				}
			}
			messages, err := st.ListMessages(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 6 || len(messages[1].ToolCalls) != 1 || messages[1].ToolCalls[0].Replay == nil {
				t.Fatalf("messages: %+v", messages)
			}
			if messages[1].ToolCalls[0].Name != "glob" || messages[2].ToolName != "glob" || messages[2].ToolCallID != messages[1].ToolCalls[0].ID {
				t.Fatalf("glob call and result not paired: %+v / %+v", messages[1], messages[2])
			}
			raw, err := json.Marshal(messages)
			if err != nil || strings.Contains(string(raw), "opaque") || strings.Contains(string(raw), "c2ln") {
				t.Fatalf("private metadata exported: %s, %v", raw, err)
			}
			p.Protocol = config.ProtocolOpenAIChat
			if err := st.UpdateProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			history, err := service.loadHistory(ctx, session.ID)
			if err != nil || history[1].ToolCalls[0].Extra != nil {
				t.Fatalf("replay crossed protocols: %v", err)
			}
		})
	}
}

func checkProtocolFields(t *testing.T, request []byte, fields ...string) {
	t.Helper()
	for _, field := range fields {
		if !strings.Contains(string(request), field) {
			t.Errorf("missing %s in request", field)
		}
	}
}
