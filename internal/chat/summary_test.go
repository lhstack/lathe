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

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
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
	const marker = "仅主会话可见的提示词"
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
					Input       json.RawMessage `json:"input"`
					Messages    json.RawMessage `json:"messages"`
					Instruction string          `json:"instructions"`
					CacheKey    string          `json:"prompt_cache_key"`
					Stream      bool            `json:"stream"`
					Model       string          `json:"model"`
					Effort      string          `json:"reasoning_effort"`
					Limit       int             `json:"max_completion_tokens"`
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
					if !strings.HasPrefix(req.CacheKey, "lathe:summary:") || strings.Contains(string(req.Messages), marker) || strings.Contains(string(req.Messages), strings.TrimSpace(provider.InstructionPrefix)) {
						t.Error("summary inherited chat instructions or cache key")
					}
					messages := gjson.ParseBytes(req.Messages)
					if messages.Get(`#(role=="system")`).Exists() || messages.Get(`#(role=="developer")`).Exists() || messages.Get("0.role").String() != "user" {
						t.Error("compatible summary request must not send system or developer messages")
					}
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
					if !strings.HasPrefix(req.CacheKey, "lathe:chat:") || !strings.Contains(req.Instruction, marker) {
						t.Error("main request lost chat instructions or cache key")
					}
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
			if _, err := st.CreateProvider(ctx, store.Provider{ID: "p2", Name: "summary", BaseURL: server.URL + "/summary", APIKey: "summary-key", Protocol: config.ProtocolOpenAIChat,
				Responses: config.ResponsesOptions{InstructionMode: config.InstructionCompat}}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateModel(ctx, store.Model{ID: "m2", ProviderID: "p2", Name: "deepseek-flash", ContextWindow: 252000, MaxOutputTokens: 32768, Reasoning: "xhigh"}); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			prompt, err := s.SavePrompt(ctx, store.Prompt{Name: "main", Content: marker})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionPrompt(ctx, session.ID, prompt.ID); err != nil {
				t.Fatal(err)
			}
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
				assertManualCompactionSnapshots(t, bus, session.ID)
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

func assertManualCompactionSnapshots(t *testing.T, bus *eventBus, sessionID string) {
	t.Helper()
	first, _ := bus.find(events.NameAgentQueued)
	last, _ := bus.last(events.NameAgentQueued)
	start, ok := first.(events.Queued)
	if !ok || start.SessionID != sessionID || !start.Running || start.Pending != 0 {
		t.Fatalf("manual compaction did not notify the sidebar of start: %+v", first)
	}
	end, ok := last.(events.Queued)
	if !ok || end.SessionID != sessionID || end.Running || end.QueueRevision <= start.QueueRevision {
		t.Fatalf("missing idle snapshot after revision %d: %+v", start.QueueRevision, last)
	}
}

func TestSummaryStreamFailureKeepsHistory(t *testing.T) {
	for _, mode := range []string{"truncated", "missing-finish", "empty", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, st, _, modelID := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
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
			// 这里验证禁止重试时的失败原子性；有重试额度的路径另测。
			cfg, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.RetryMax, cfg.WorkDir = 0, t.TempDir()
			if err := s.SaveSettings(ctx, cfg); err != nil {
				t.Fatal(err)
			}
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
						// 切走时侧栏没有详情页的进度订阅，停止前就必须收到开始快照。
						live, _ := bus.last(events.NameAgentQueued)
						if q, ok := live.(events.Queued); !ok || !q.Running || q.SessionID != session.ID {
							s.Stop(session.ID)
							t.Fatalf("missing running snapshot during compaction: %+v", live)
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
			assertManualCompactionSnapshots(t, bus, session.ID)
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

// 手动压缩已经结束的工具轮后，下一条短消息不应再触发一次压缩。
// 旧轮的实际用量接近阈值，保留其任一用量锚点都会让预检误判。
func TestManualCompactAfterToolTurn(t *testing.T) {
	for _, outcome := range []string{"stopped", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			s, st, _, modelID := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			var summaries, chats atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Tools    []json.RawMessage `json:"tools"`
					Messages json.RawMessage   `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					http.Error(w, "bad request", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				body := string(req.Messages)
				if len(req.Tools) == 0 {
					summaries.Add(1)
					if !strings.Contains(body, "末次工具结果") {
						t.Error("摘要请求缺少最后的工具结果")
					}
					io.WriteString(w, strings.Replace(anthropicChatTestStream, `"text":"ok"`, `"text":"工具轮摘要"`, 1))
					return
				}
				chats.Add(1)
				if !strings.Contains(body, "继续") || strings.Contains(body, "末次工具结果") {
					t.Error("主模型收到错误的回放范围")
				}
				io.WriteString(w, anthropicChatTestStream)
			}))
			t.Cleanup(server.Close)
			if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolAnthropic}); err != nil {
				t.Fatal(err)
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.ContextTokens, settings.RetryMax = t.TempDir(), 252000, 0
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			id := newSession(t, st, modelID).ID
			if outcome == "stopped" {
				appendMessage(t, st, id, "u0", "user", "早先的问题")
				appendMessage(t, st, id, "a0", "assistant", "早先的回复")
			}
			appendMessage(t, st, id, "u", "user", "查看文件")
			if _, err := st.AppendMessage(ctx, store.Message{SessionID: id, ID: "a", Role: "assistant", PromptTokens: 232596, CompletionTokens: 4981, ToolCalls: []store.ToolCall{{ID: "call", Name: "read", Arguments: `{}`}}}); err != nil {
				t.Fatal(err)
			}
			last, err := st.AppendMessage(ctx, store.Message{SessionID: id, ID: "t", Role: "tool", ToolName: "read", ToolCallID: "call", Content: "末次工具结果" + strings.Repeat("字", 2000)})
			if err != nil {
				t.Fatal(err)
			}
			if outcome == "stopped" {
				err = st.SetMessageStopped(ctx, "a", true)
			} else {
				err = st.SetMessageError(ctx, "a", "请求失败")
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.Compact(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if result.SummarizedUntil != last.Seq {
				t.Errorf("手动压缩边界=%d，期望覆盖至 %d", result.SummarizedUntil, last.Seq)
			}
			replay, err := s.loadHistory(ctx, id)
			if err != nil || len(replay) != 1 || !strings.Contains(replay[0].Content, "工具轮摘要") {
				t.Errorf("压缩后应只回放摘要：消息数=%d err=%v", len(replay), err)
			}
			if err := s.Send(ctx, id, "继续", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			done, _ := bus.last(events.NameAgentDone)
			if done == nil || done.(events.Done).Error != "" || done.(events.Done).Content != "ok" || summaries.Load() != 1 || chats.Load() != 1 {
				t.Fatalf("摘要请求=%d，对话请求=%d，done=%+v", summaries.Load(), chats.Load(), done)
			}
		})
	}
}

func TestReplayAfterDeletingSummarizedTail(t *testing.T) {
	for _, tools := range []bool{false, true} {
		s, db, _, model := newTestService(t)
		id := newSession(t, db, model).ID
		ctx := t.Context()
		appendMessage(t, db, id, "u1", "user", "old1")
		appendMessage(t, db, id, "a1", "assistant", "answer1")
		appendMessage(t, db, id, "u2", "user", "old2")
		if !tools {
			appendMessage(t, db, id, "a2", "assistant", "answer2")
		} else {
			for _, m := range []store.Message{{ID: "a2", Role: "assistant", Stopped: true, ToolCalls: []store.ToolCall{{ID: "c1", Name: "read", Arguments: "{}"}}}, {ID: "t2", Role: "tool", ToolCallID: "c1", Content: "abc"}} {
				m.SessionID = id
				if _, err := db.AppendMessage(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
		}
		b, err := db.MarkSummarized(ctx, id, "old summary")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteMessage(ctx, id, "a2"); err != nil {
			t.Fatal(err)
		}
		u := appendMessage(t, db, id, "u3", "user", "new user")
		a := appendMessage(t, db, id, "a3", "assistant", "new reply")
		hist, err := s.loadHistory(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if u.Seq <= b || a.Seq <= u.Seq || len(hist) != 3 || hist[1].Content != u.Content || hist[2].Content != a.Content {
			t.Fatalf("tools=%v boundary=%d new=%d,%d history=%v", tools, b, u.Seq, a.Seq, hist)
		}
	}
}

func TestCompactionRetryResetsProgress(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	bus := newEventBus()
	s.emitter = bus
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"旧的进度不可复用"}}]}`+"\n\ndata: invalid-json\n\n")
			return
		}
		io.WriteString(w, summarySSE)
	}))
	defer server.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIChat}); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WorkDir = t.TempDir()
	cfg.RetryMax = 1
	cfg.RetryDelayMs = 1
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, db, id, "u", "user", "question")
	appendMessage(t, db, id, "a", "assistant", "answer")
	if _, err := s.Compact(ctx, id); err != nil {
		t.Fatal(err)
	}
	var preview, reset, finished bool
	bus.mu.Lock()
	defer bus.mu.Unlock()
	for _, e := range bus.events {
		if v, ok := e.payload.(events.Compacting); ok {
			if v.Attempt == 1 && v.Runes > 0 {
				preview = true
			}
			if preview && v.Attempt == 2 && v.Runes == 0 {
				reset = true
			}
			if reset && v.Finished && v.Attempt == 2 && v.Runes == 4 {
				finished = true
			}
		}
	}
	if !finished {
		t.Fatalf("progress events: %+v", bus.events)
	}
}
