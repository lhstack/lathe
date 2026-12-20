package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func TestConversationAndSubAgentUseGlobalRetry(t *testing.T) {
	for _, mode := range []string{"conversation", "subagent"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			service, st, _, modelID := newTestService(t)
			bus := newEventBus()
			service.emitter = bus
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					http.NotFound(w, r)
					return
				}
				if requests.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(524)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"Cloudflare 524"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, anthropicChatTestStream)
			}))
			t.Cleanup(server.Close)
			if err := st.UpdateProvider(ctx, store.Provider{
				ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolAnthropic,
			}); err != nil {
				t.Fatal(err)
			}
			settings, err := service.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir = t.TempDir()
			settings.RetryMax = 1
			settings.RetryDelayMs = 2
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			if mode == "subagent" {
				def, err := service.SaveSubAgent(ctx, store.SubAgent{
					Name: "helper", ProviderID: session.ProviderID, ModelID: modelID,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := service.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
					t.Fatal(err)
				}
				target := taskTarget{service: service, sessionID: session.ID}
				for _, tool := range service.subAgentTools(ctx, target, settings.WorkDir, "", settings) {
					if tool.Name != "run_subagent" {
						continue
					}
					result, err := tool.Run(ctx, `{"name":"helper","prompt":"test"}`)
					if err != nil || !strings.HasSuffix(result, "\nok") || requests.Load() != 2 {
						t.Fatalf("result=%q err=%v requests=%d, want recovered answer with 2 attempts", result, err, requests.Load())
					}
					if _, exists := bus.find(events.NameAgentRetry); exists {
						t.Fatal("subagent retry must not overwrite the main conversation drawer")
					}
					return
				}
				t.Fatal("run_subagent not registered")
			}

			if err := service.Send(ctx, session.ID, "test", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, service, session.ID)
			payload, _ := bus.last(events.NameAgentDone)
			done, ok := payload.(events.Done)
			if !ok || done.Error != "" || done.Content != "ok" || requests.Load() != 2 {
				t.Fatalf("done=%+v requests=%d events=%v", payload, requests.Load(), bus.names())
			}
			payload, _ = bus.find(events.NameAgentRetry)
			retry, ok := payload.(events.Retry)
			if !ok || retry.Attempt != 1 || retry.MaxAttempts != 1 || retry.DelayMs != 2 || !strings.Contains(retry.Error, "524") {
				t.Fatalf("retry = %+v, want 524 and global policy", payload)
			}
			if _, ok := bus.find(events.NameAgentRetryOK); !ok {
				t.Fatal("retry recovery was not emitted")
			}
			if got := service.SessionRetries(session.ID); len(got) != 0 {
				t.Fatalf("recovered request left retries: %+v", got)
			}
			first, _ := bus.find(events.NameAgentUsage)
			delta, _ := bus.find(events.NameAgentDelta)
			last, _ := bus.last(events.NameAgentUsage)
			if first == nil || delta == nil || last == nil || first.(events.Usage).ContextUsed <= 0 || delta.(events.Delta).ContextUsed <= first.(events.Usage).ContextUsed || last.(events.Usage).ContextUsed != 2 {
				t.Fatalf("expected request estimate, live output and calibrated usage: %+v, %+v, %+v", first, delta, last)
			}
			messages, err := st.ListMessages(ctx, session.ID)
			if err != nil || len(messages) != 2 || messages[1].Content != "ok" {
				t.Fatalf("messages=%+v err=%v, want one user message and one reply", messages, err)
			}
		})
	}
}

func TestRetrySnapshotIsSessionScoped(t *testing.T) {
	service, _, _, _ := newTestService(t)
	a := service.modelRetryPolicy("a", store.Settings{})
	b := service.modelRetryPolicy("b", store.Settings{})
	a.OnRetry(1, 20, io.EOF, 0)
	b.OnRetry(1, 20, io.EOF, 0)
	a.OnRetry(2, 20, io.EOF, 0)
	items := service.SessionRetries("a")
	if len(items) != 2 || items[1].Attempt != 2 {
		t.Fatalf("missing retries: %+v", items)
	}
	items[0].Attempt = 8
	if service.SessionRetries("a")[0].Attempt != 1 {
		t.Fatal("snapshot aliases live state")
	}
	a.OnRecovered()
	if len(service.SessionRetries("a")) != 0 || len(service.SessionRetries("b")) != 1 {
		t.Fatal("recovery leaked across sessions")
	}
	b.OnRetry(1, 20, io.ErrUnexpectedEOF, 0)
	if got := service.SessionRetries("b"); len(got) != 1 || got[0].Error != io.ErrUnexpectedEOF.Error() {
		t.Fatalf("new retry mixed with old errors: %+v", got)
	}
}

// 前一次请求已完成工具调用。接下来的两次尝试分别在思考和正文阶段失败。
// 直到界面收到思考预览，服务端才会发出第一次错误，防止退化为整轮缓冲。
func TestInterruptedResponsesTurn(t *testing.T) {
	ctx := t.Context()
	service, st, _, modelID := newTestService(t)
	bus := newEventBus()
	service.emitter = bus
	var requests atomic.Int32
	const failure = `data: {"type":"error","code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}` + "\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		if n > 1 && (!strings.Contains(string(body), `"type":"function_call_output"`) || strings.Contains(string(body), "discard")) {
			t.Error("retry lost tool result or replayed discarded text")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"prefix:"}

data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"find","arguments":"{\"pattern\":\"*.go\"}"}]}}

`)
		case 2:
			io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"discard thought"}`+"\n\n")
			w.(http.Flusher).Flush()
			deadline := time.Now().Add(3 * time.Second)
			for {
				if ev, ok := bus.last(events.NameAgentDelta); ok && ev.(events.Delta).Reasoning == "discard thought" {
					break
				}
				if time.Now().After(deadline) {
					t.Error("no live preview before failure")
					break
				}
				time.Sleep(time.Millisecond)
			}
			io.WriteString(w, failure)
		case 3:
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"discard answer"}`+"\n\n"+failure)
		case 4:
			io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"final thought"}

data: {"type":"response.output_text.delta","delta":"final answer"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}}

`)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	settings, err := service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax, settings.RetryDelayMs = t.TempDir(), 2, 1
	if err := service.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	session := newSession(t, st, modelID)
	if err := service.Send(ctx, session.ID, "query", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, service, session.ID)
	result, _ := bus.last(events.NameAgentDone)
	done, ok := result.(events.Done)
	if !ok || done.Error != "" || done.Content != "prefix:final answer" || requests.Load() != 4 {
		t.Fatalf("done=%+v requests=%d events=%v", result, requests.Load(), bus.names())
	}
	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 4 || messages[1].Content != "prefix:" || messages[2].Role != "tool" || messages[3].Content != "final answer" || messages[3].Reasoning != "final thought" || messages[3].CompletionTokens != 4 {
		t.Fatalf("history=%+v err=%v", messages, err)
	}
	var content, reasoning string
	var resets, retries, recovered int
	bus.mu.Lock()
	defer bus.mu.Unlock()
	for _, ev := range bus.events {
		switch d := ev.payload.(type) {
		case events.Delta:
			if d.Replace {
				resets++
				content, reasoning = "", ""
				if d.Content != "prefix:" || d.Reasoning != "" {
					t.Errorf("bad rollback: %+v", d)
				}
			}
			content += d.Content
			reasoning += d.Reasoning
		case events.Retry:
			retries++
			if d.Attempt != retries || !strings.Contains(d.Error, "upstream_http2_stream_error") {
				t.Errorf("retry=%+v", d)
			}
		case events.RetryOK:
			recovered++
		}
	}
	if resets != 2 || retries != 2 || recovered != 1 || content != done.Content || reasoning != "final thought" {
		t.Fatalf("resets=%d retries=%d recovered=%d content=%q reasoning=%q", resets, retries, recovered, content, reasoning)
	}
}
