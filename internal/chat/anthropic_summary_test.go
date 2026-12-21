package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/reqlog"
	"lathe/internal/store"
)

// 在 95% 与硬上限之间触发压缩。摘要失败时即使原历史还发得出去也不能继续请求主模型。
func TestAnthropicSummaryBudgetAndFailure(t *testing.T) {
	for _, mode := range []string{"auto", "manual", "sync", "truncated", "empty-limit", "rejected", "turn-end"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, modelID := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			var chats, summaries atomic.Int32
			wantErr := ""
			switch mode {
			case "truncated", "empty-limit", "turn-end":
				wantErr = "stop_reason=max_tokens"
			case "rejected":
				wantErr = "http_400 max_tokens"
			}
			failed := wantErr != ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Stream    bool            `json:"stream"`
					MaxTokens int             `json:"max_tokens"`
					Messages  json.RawMessage `json:"messages"`
					Model     string          `json:"model"`
					Output    struct {
						Effort string `json:"effort"`
					} `json:"output_config"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if r.URL.Path == "/chat/completions" {
					chats.Add(1)
					if mode != "turn-end" {
						io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
						return
					}
					io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":239399,"completion_tokens":2,"total_tokens":239401}}`+"\n\ndata: [DONE]\n\n")
					return
				}
				summaries.Add(1)
				want := 32768
				if r.URL.Path != "/v1/messages" || body.Model != "deepseek-flash" || body.Output.Effort != "high" || body.Stream != (mode != "sync") || body.MaxTokens != want {
					t.Errorf("path=%s model=%s effort=%s stream=%t max_tokens=%d, want %d", r.URL.Path, body.Model, body.Output.Effort, body.Stream, body.MaxTokens, want)
				}
				if mode != "turn-end" && strings.Contains(string(body.Messages), "pending question") {
					t.Error("pending question sent to summary model")
				}
				switch mode {
				case "rejected":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens exceeds limit; secret-echo"}}`)
				case "sync":
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
				case "empty-limit":
					stream := strings.Replace(anthropicChatTestStream, `"end_turn"`, `"max_tokens"`, 1)
					io.WriteString(w, stream[:strings.Index(stream, "event: content_block_start")]+stream[strings.Index(stream, "event: message_delta"):])
				case "truncated", "turn-end":
					io.WriteString(w, strings.Replace(anthropicChatTestStream, `"end_turn"`, `"max_tokens"`, 1))
				default:
					io.WriteString(w, anthropicChatTestStream)
				}
			}))
			defer server.Close()
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "main", BaseURL: server.URL, Protocol: config.ProtocolOpenAIChat}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateProvider(ctx, store.Provider{ID: "p2", Name: "summary", BaseURL: server.URL, APIKey: "secret-key", Protocol: config.ProtocolAnthropic}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateModel(ctx, store.Model{ID: "m2", ProviderID: "p2", Name: "deepseek-flash", ContextWindow: 252000, MaxOutputTokens: 32768, Reasoning: "high"}); err != nil {
				t.Fatal(err)
			}
			id := newSession(t, db, modelID).ID
			if err := s.SetSessionCompactionModel(ctx, id, "p2", "m2"); err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionCompactionSync(ctx, id, mode == "sync"); err != nil {
				t.Fatal(err)
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.ContextTokens, settings.RetryMax = t.TempDir(), 252000, 0
			if mode == "rejected" {
				settings.RetryMax, settings.RetryDelayMs = 1, 1
			}
			if mode == "empty-limit" {
				// 没有正文也要按输出超限重试，每次都应记录 max_tokens，而不是空流中断。
				settings.RetryMax, settings.RetryDelayMs = 2, 1
			}
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			appendMessage(t, db, id, "u", "user", "secret-history")
			var previous int64 = 242348
			if mode == "turn-end" {
				previous = 100
			}
			if _, err := db.AppendMessage(ctx, store.Message{ID: "a", SessionID: id, Role: "assistant", Content: "previous", PromptTokens: previous}); err != nil {
				t.Fatal(err)
			}
			var wantChats int32
			if mode == "manual" || mode == "sync" {
				if _, err := s.Compact(ctx, id); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := s.Send(ctx, id, "pending question", "max", nil); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, s, id)
				payload, _ := bus.last(events.NameAgentDone)
				done := payload.(events.Done)
				if failed && mode != "turn-end" {
					if strings.Contains(done.Error, "secret-") || strings.Contains(done.Error, server.URL) || !strings.Contains(done.Error, "本轮已中止") {
						t.Errorf("wrong failure message: %s", done.Error)
					}
					if !strings.Contains(done.Error, "max_tokens") || done.Stopped || done.Content != "" || done.MessageID != "" {
						t.Errorf("failed summary did not stop the turn: %+v", done)
					}
					messages, err := db.ListMessages(ctx, id)
					if err != nil || len(messages) != 3 || messages[1].Error != "" || messages[2].Error != done.Error || messages[2].Content != "pending question" {
						t.Fatalf("wrong turn outcome: %+v, %v", messages, err)
					}
				} else {
					wantChats = 1
					if done.Content != "answer" || done.Error != "" || strings.Contains(done.CompactionError, "max_tokens") != failed {
						t.Errorf("unexpected reply: %+v", done)
					}
				}
			}
			wantRetries := 0
			if failed {
				wantRetries = settings.RetryMax
			}
			if got := len(s.SessionRetries(id)); got != wantRetries {
				t.Errorf("retried %d times, want %d", got, wantRetries)
			}
			wantAttempts := int32(1 + wantRetries)
			if summaries.Load() != wantAttempts || chats.Load() != wantChats {
				t.Errorf("summaries=%d chats=%d, want %d and %d", summaries.Load(), chats.Load(), wantAttempts, wantChats)
			}
			if running, progress := s.RunProgress(id); running || progress != nil {
				t.Fatalf("stale run: %v, %+v", running, progress)
			}
			if last, ok := bus.last(events.NameAgentCompacting); !ok || !last.(events.Compacting).Finished {
				t.Errorf("missing finished progress: %+v", last)
			}
			state, err := db.LoadSummary(ctx, id)
			if err != nil || (state.SummarizedUntil == 0) != failed || (state.Summary == "") != failed {
				t.Fatalf("summary changed incorrectly: %+v, %v", state, err)
			}
			var results, retries, chatRequests, summaryRequests int
			for _, entry := range requestLogEntries(t, s) {
				if entry.Kind == reqlog.KindRun && entry.Phase == "request" {
					chatRequests++
				}
				if entry.Kind != reqlog.KindSummarize {
					continue
				}
				if mode == "rejected" && (entry.Phase == "retry" || entry.Phase == "failed") {
					d := entry.ErrorDetail
					if entry.ProviderID != "p2" || d == nil || d.Status != 400 || d.Type != "invalid_request_error" || !strings.Contains(d.Message, "max_tokens exceeds limit") {
						t.Errorf("missing summary error detail: %+v, %+v", entry, d)
					}
				}
				switch entry.Phase {
				case "request":
					summaryRequests++
					if entry.Attempt != summaryRequests {
						t.Errorf("bad request attempt: %+v", entry)
					}
				case "retry":
					retries++
					if entry.Err != wantErr || entry.Attempt != retries {
						t.Errorf("bad retry: %+v", entry)
					}
				case "after", "failed":
					results++
					if (entry.Phase == "failed") != failed || entry.Err != wantErr || entry.Attempt != int(wantAttempts) ||
						entry.Model != "deepseek-flash" || entry.Protocol != "anthropic" || entry.Stream == nil || *entry.Stream != (mode != "sync") ||
						entry.MaxTokens != 32768 || entry.ConfiguredMaxTokens != 32768 {
						t.Errorf("bad summary outcome: %+v", entry)
					}
				}
			}
			if results != 1 || retries != wantRetries || chatRequests != int(wantChats) || summaryRequests != int(wantAttempts) {
				t.Errorf("logged %d results, %d retries, %d chat requests and %d summary requests", results, retries, chatRequests, summaryRequests)
			}
		})
	}
}

func requestLogEntries(t *testing.T, s *Service) []reqlog.Entry {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "logs", "requests-*.log"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("missing request log: %v", err)
	}
	var entries []reqlog.Entry
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret-") || strings.Contains(string(data), "http://") || strings.Contains(string(data), "pending question") {
			t.Error("request log contains private input, URL or upstream response")
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var entry reqlog.Entry
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, entry)
		}
	}
	return entries
}
