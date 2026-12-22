package chat

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

// 工具结果只进入摘要，主请求和它的重试仍是本轮同一次工具续跑。
func TestPersistentReasoningRenewalSurvivesAutoSummary(t *testing.T) {
	for _, steer := range []bool{false, true} {
		t.Run(fmt.Sprintf("steer=%t", steer), func(t *testing.T) {
			ctx := t.Context()
			s, db, _, model := newTestService(t)
			bus := newEventBus()
			id := newSession(t, db, model).ID
			const first = "2030-05-06T07:08:09Z"
			const updated = "2030-05-07T07:08:09Z"
			s.emitter = queueHook(func(name string, payload any) {
				bus.Emit(name, payload)
				if q, ok := payload.(events.Queued); ok && q.Persistent != nil {
					c := q.Persistent
					if c.Deadline == first && c.Renewal == "" && c.Status == "tools" {
						if err := s.RenewPersistentReasoning(id, c.RunID, first); err != nil {
							t.Error(err)
						}
					}
				}
			})
			var chats, summaries atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				req := gjson.ParseBytes(body)
				hasTool := req.Get(`input.#(type=="function_call_output")`).Exists()
				updates := req.Get(`input.#(type=="configuration_update")#`).Array()
				q, _, _, _ := s.RunSnapshot(id)
				if !req.Get("stream").Bool() {
					summaries.Add(1)
					if !hasTool || len(updates) != 0 || q.Persistent == nil || q.Persistent.Renewal != "queued" {
						t.Errorf("summary must consume tools but not the renewal: tool=%t updates=%v clock=%+v", hasTool, updates, q.Persistent)
					}
					if steer {
						if err := s.SendTracked(ctx, id, "steer-probe", "", "guide", nil, true); err != nil {
							t.Error(err)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"SUMMARY-PROBE 已读取目录，继续回答。"}]}]}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch n := chats.Add(1); n {
				case 1:
					fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning_deadline","id":"rd1","reason":"activated","deadline":%q},{"type":"function_call","id":"fc1","call_id":"c1","name":"read","arguments":"{\"path\":\".\"}"}],"usage":{"input_tokens":94990,"output_tokens":10,"total_tokens":95000}}}`+"\n\n", first)
				case 2, 3:
					if hasTool || !strings.Contains(string(body), "SUMMARY-PROBE") || strings.Contains(string(body), "steer-probe") != steer {
						t.Errorf("request %d: expected handoff instead of raw tools (steer=%t)", n, steer)
					}
					inputs := req.Get("input").Array()
					if len(updates) != 1 || inputs[len(inputs)-1].Get("reasoning.experimental.persistent.deadline").String() != "24h" ||
						q.Persistent == nil || q.Persistent.Renewal != "submitted" || q.Persistent.Deadline != first {
						t.Errorf("request %d: updates=%v clock=%+v", n, updates, q.Persistent)
					}
					if n == 2 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"configuration_update","id":"cnfu_1","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}},{"type":"reasoning_deadline","reason":"updated","deadline":%q,"id":"rd2"},{"type":"message","phase":"final_answer","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}`+"\n\n", updated)
				default:
					t.Error("Unexpected extra request")
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			t.Cleanup(s.Close)
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL}); err != nil {
				t.Fatal(err)
			}
			cfg, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.WorkDir, cfg.ContextTokens = t.TempDir(), 100000
			cfg.RetryMax, cfg.RetryDelayMs = 1, 100
			if err := s.SaveSettings(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionCompactionSync(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			if err := s.Send(ctx, id, "检查目录", config.ReasoningPersistent, nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			payload, ok := bus.last(events.NameAgentDone)
			if !ok {
				t.Fatal("no done")
			}
			done := payload.(events.Done)
			if done.Persistent == nil || done.Error != "" || done.Content != "done" {
				t.Fatalf("unexpected end: done=%q error=%q, compactErr=%q", done.Content, done.Error, done.CompactionError)
			}
			if chats.Load() != 3 || summaries.Load() != 1 || done.Persistent.Renewal != "confirmed" || done.Persistent.Deadline != updated {
				t.Fatalf("chats=%d summaries=%d clock=%+v", chats.Load(), summaries.Load(), done.Persistent)
			}
		})
	}
}
