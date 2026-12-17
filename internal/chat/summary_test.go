package chat

import (
	"encoding/json"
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

const summarySSE = `data: {"choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"不要回放"}}]}

data: {"choices":[{"index":0,"delta":{"content":"历史"}}]}

data: {"choices":[{"index":0,"delta":{"content":"摘要"},"finish_reason":"stop"}]}

data: [DONE]

`

// 主模型走 Responses，专用摘要走 Chat Completions。不能只检查模型选择字段，
// 还要确认打到网关的请求协议、推理档、输出预算和流式标志都对。
func TestDedicatedSummaryModes(t *testing.T) {
	for _, scenario := range []string{"manual", "automatic", "manual-sync", "automatic-sync", "turn-end", "turn-end-sync"} {
		t.Run(scenario, func(t *testing.T) {
			mode, synchronous := strings.CutSuffix(scenario, "-sync")
			ctx := t.Context()
			s, st, _, modelID := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			var summaries, chats atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Input    json.RawMessage `json:"input"`
					Messages json.RawMessage `json:"messages"`
					Stream   bool            `json:"stream"`
					Model    string          `json:"model"`
					Effort   string          `json:"reasoning_effort"`
					Limit    int             `json:"max_completion_tokens"`
				}
				wantStream := !synchronous || r.URL.Path == "/main/responses"
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Stream != wantStream {
					t.Errorf("expected stream=%v", wantStream)
					http.Error(w, "wrong mode", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch r.URL.Path {
				case "/summary/chat/completions":
					summaries.Add(1)
					if mode == "automatic" && strings.Contains(string(req.Messages), "继续本次请求") {
						t.Error("pending prompt was summarized")
					}
					if req.Model != "deepseek-flash" || req.Effort != "xhigh" || req.Limit != 32768 || r.Header.Get("Authorization") != "Bearer summary-key" {
						t.Errorf("wrong summary configuration: %+v", req)
					}
					if synchronous {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"历史摘要"},"finish_reason":"stop"}]}`)
						return
					}
					io.WriteString(w, summarySSE)
				case "/main/responses":
					chats.Add(1)
					if !strings.Contains(string(req.Input), "继续本次请求") {
						t.Error("main model missing pending user prompt")
					}
					if mode == "turn-end" {
						io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":94990,"output_tokens":10,"total_tokens":95000},"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
						return
					}
					io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			t.Cleanup(server.Close)
			if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "main", BaseURL: server.URL + "/main", Protocol: config.ProtocolOpenAIResponses}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateProvider(ctx, store.Provider{ID: "p2", Name: "summary", BaseURL: server.URL + "/summary", APIKey: "summary-key", Protocol: config.ProtocolOpenAIChat}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateModel(ctx, store.Model{ID: "m2", ProviderID: "p2", Name: "deepseek-flash", ContextWindow: 252000, MaxOutputTokens: 32768, Reasoning: "xhigh"}); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			if err := s.SetSessionModel(ctx, session.ID, "p1", modelID, "high"); err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionCompactionModel(ctx, session.ID, "p2", "m2"); err != nil {
				t.Fatal(err)
			}
			if synchronous {
				if err := s.SetSessionCompactionSync(ctx, session.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.ContextTokens, settings.RetryMax = t.TempDir(), 100000, 0
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			appendMessage(t, st, session.ID, "u", "user", strings.Repeat("内容", 120))
			// 新问题 6 tokens，恰好使预检达到 95%。
			var previous int64
			if mode == "automatic" {
				previous = 94993
			}
			if _, err := st.AppendMessage(ctx, store.Message{ID: "a", SessionID: session.ID, Role: "assistant", Content: "回答", PromptTokens: previous, CompletionTokens: 1}); err != nil {
				t.Fatal(err)
			}
			var wantChats int32
			if mode == "manual" {
				if _, err := s.Compact(ctx, session.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				wantChats = 1
				if err := s.Send(ctx, session.ID, "继续本次请求", "", nil); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, s, session.ID)
				if p, _ := bus.last(events.NameAgentDone); p == nil || p.(events.Done).Content != "ok" {
					t.Fatalf("done: %+v", p)
				}
			}
			if summaries.Load() != 1 || chats.Load() != wantChats {
				t.Fatalf("summary=%d chat=%d", summaries.Load(), chats.Load())
			}
			summary, err := st.LoadSummary(ctx, session.ID)
			if mode == "turn-end" && summary.SummarizedUntil != 4 {
				t.Fatalf("expected the newly completed reply to be compacted: %+v", summary)
			}
			if err != nil || !strings.Contains(summary.Summary, "历史摘要") || strings.Contains(summary.Summary, "不要回放") {
				t.Fatalf("summary: %+v, %v", summary, err)
			}
			first, _ := bus.find(events.NameAgentCompacting)
			last, _ := bus.last(events.NameAgentCompacting)
			if first == nil || first.(events.Compacting).Finished || first.(events.Compacting).Manual != (mode == "manual") || first.(events.Compacting).Model != "deepseek-flash" || first.(events.Compacting).StartedAt == 0 {
				t.Fatalf("start: %+v", first)
			}
			if first.(events.Compacting).Sync != synchronous {
				t.Errorf("wrong mode in %+v", first)
			}
			if last == nil || !last.(events.Compacting).Finished || last.(events.Compacting).Runes != 4 || s.SessionCompaction(session.ID) != nil {
				t.Fatalf("finish: %+v", last)
			}
		})
	}
}

func TestSummaryStreamFailureKeepsHistory(t *testing.T) {
	for _, mode := range []string{"truncated", "missing-finish", "empty", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, st, _, modelID := newTestService(t)
			s.emitter = newEventBus()
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				switch mode {
				case "cancel":
					io.WriteString(w, strings.Split(summarySSE, `data: {"choices":[{"index":0,"delta":{"content":"摘要"`)[0])
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(5 * time.Second):
						t.Error("cancel did not close stream")
					}
				case "empty":
					io.WriteString(w, strings.NewReplacer("历史", "  ", "摘要", " ").Replace(summarySSE))
				case "truncated":
					io.WriteString(w, strings.Replace(summarySSE, `"stop"`, `"length"`, 1))
				case "missing-finish":
					io.WriteString(w, strings.Replace(summarySSE, `,"finish_reason":"stop"`, "", 1))
				}
			}))
			t.Cleanup(server.Close)
			if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "main", BaseURL: server.URL, Protocol: config.ProtocolOpenAIChat}); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			appendMessage(t, st, session.ID, "u", "user", "问题")
			appendMessage(t, st, session.ID, "a", "assistant", "回答")
			result := make(chan error, 1)
			go func() { _, err := s.Compact(ctx, session.ID); result <- err }()
			if mode == "cancel" {
				deadline := time.Now().Add(3 * time.Second)
				for {
					if p := s.SessionCompaction(session.ID); p != nil && p.Runes == 2 {
						busy, state := s.RunProgress(session.ID)
						if !busy || state == nil || !state.Manual || state.Runes != 2 {
							t.Fatalf("bad snapshot: %+v", state)
						}
						break
					}
					if time.Now().After(deadline) {
						s.Stop(session.ID)
						t.Fatal("no streaming progress")
					}
					time.Sleep(time.Millisecond)
				}
				s.Stop(session.ID)
			}
			if err := <-result; err == nil {
				t.Fatal("invalid stream accepted")
			}
			if requests.Load() != 1 || s.SessionCompaction(session.ID) != nil {
				t.Fatalf("requests=%d, stale progress or replay", requests.Load())
			}
			summary, err := st.LoadSummary(ctx, session.ID)
			if err != nil || summary.SummarizedUntil != 0 || summary.Summary != "" {
				t.Fatalf("history changed: %+v, %v", summary, err)
			}
		})
	}
}
