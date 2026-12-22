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

	"github.com/tidwall/gjson"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestPersistentReasoningRenewalAndReplay(t *testing.T) {
	ctx := t.Context()
	s, st, _, model := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const first = "2020-01-02T00:00:00Z" // 已过的截止点：等待工具仍可主动续期。
	const updated = "2030-05-06T07:08:09Z"
	resume := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		n := calls.Add(1)
		inputs := req.Get("input").Array()
		last := inputs[len(inputs)-1]
		updates := req.Get(`input.#(type=="configuration_update")#`).Array()
		clock := req.Get(`tools.#(type=="clock")`).Exists()
		if n < 6 && (!clock || req.Get("reasoning.effort").Exists() || req.Get("reasoning.experimental.persistent.deadline").String() != "24h" || req.Get("store").Raw != "false") {
			t.Errorf("request %d: missing persistent contract", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		finish := func(output string) {
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[%s]}}\n\n", output)
		}
		const reply = `{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"完成"}]}`
		switch n {
		case 1:
			if len(updates) != 0 {
				t.Error("automatic renewal on initial request")
			}
			fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"rd1\",\"type\":\"reasoning_deadline\",\"reason\":\"activated\",\"deadline\":%q}}\n\n", first)
			w.(http.Flusher).Flush()
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				t.Error("timed out before tool continuation")
				return
			}
			finish(`{"type":"function_call","id":"fc1","call_id":"c1","name":"read","arguments":"{\"path\":\".\"}"}`)
		case 2, 3:
			if len(updates) != 1 || last.Get("reasoning.experimental.persistent.deadline").String() != "24h" || last.Get("id").Exists() || last.Get("reasoning.effort").Exists() || inputs[len(inputs)-2].Get("call_id").String() != "c1" || !req.Get(`input.#(id=="rd1")`).Exists() {
				t.Errorf("request %d: bad continuation %s", n, last)
			}
			snapshot, _, _, _ := s.RunSnapshot("s1")
			if c := snapshot.Persistent; c == nil || c.Renewal != "submitted" || c.Deadline != first {
				t.Errorf("request %d: premature confirmation %+v", n, c)
			}
			if n == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			finish(`{"type":"configuration_update","id":"cnfu_1","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}},` +
				`{"type":"reasoning_deadline","reason":"updated","deadline":"` + updated + `","id":"rd2"},` +
				`{"type":"reasoning","id":"rs2","encrypted_content":"private"},` +
				`{"type":"function_call","id":"fc2","call_id":"c2","name":"read","arguments":"{\"path\":\".\"}"}`)
		case 4, 5:
			// 分别从 ADK 内存、SQLite 重建，不能把旧更新挪到输入末尾再次续期。
			var sequence []string
			for _, item := range inputs {
				sequence = append(sequence, item.Get("type").String())
			}
			if len(updates) != 1 || updates[0].Get("id").String() != "cnfu_1" || !strings.Contains(strings.Join(sequence, ","), "function_call_output,configuration_update,reasoning_deadline,reasoning,function_call,function_call_output") {
				t.Errorf("request %d: replay %v %v", n, updates, sequence)
			}
			snapshot, _, _, _ := s.RunSnapshot("s1")
			if c := snapshot.Persistent; c == nil || (n == 4 && (c.Renewal != "confirmed" || c.Deadline != updated)) || (n == 5 && (c.Renewal != "" || c.Deadline != "")) {
				t.Errorf("request %d: wrong live clock %+v", n, c)
			}
			if n == 5 {
				finish(`{"type":"reasoning_deadline","reason":"turn_start","deadline":"2031-05-06T07:08:09Z","id":"rd3"},` + reply)
				return
			}
			finish(reply)
		case 6:
			if clock || len(updates) != 0 || req.Get(`input.#(type=="reasoning_deadline")`).Exists() || req.Get("reasoning.effort").String() != "low" {
				t.Error("persistent fields leaked into regular reasoning")
			}
			finish(reply)
		default:
			t.Errorf("unexpected request %d", n)
			finish(reply)
		}
	}))
	defer server.Close()
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax, settings.RetryDelayMs = t.TempDir(), 1, 100
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, st, model).ID
	for i, effort := range []string{config.ReasoningPersistent, config.ReasoningPersistent, "low"} {
		if err := s.SendWithOptions(ctx, id, "检查", effort, "", nil, TurnOptions{}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			deadline := time.Now().Add(3 * time.Second)
			for {
				q, _, _, _ := s.RunSnapshot(id)
				if c := q.Persistent; c != nil && c.Deadline == first {
					if err := s.RenewPersistentReasoning(id, c.RunID, first); err != nil {
						t.Fatal(err)
					}
					if err := s.RenewPersistentReasoning(id, c.RunID, first); err == nil || c.Renewal != "" {
						t.Fatal("duplicate renewal accepted or previous snapshot mutated")
					}
					close(resume)
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no streamed deadline: %+v", q.Persistent)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		waitIdleSession(t, s, id)
		payload, _ := bus.last(events.NameAgentDone)
		done := payload.(events.Done)
		q, _, _, _ := s.RunSnapshot(id)
		if done.Error != "" || done.Content != "完成" || (i == 2) != (q.Persistent == nil) {
			t.Fatalf("turn %d: %+v %+v", i, done, q.Persistent)
		}
		if c := q.Persistent; i != 2 && (done.Persistent == nil || *c != *done.Persistent || c.Status != "completed" || (i == 0 && c.Renewal != "confirmed") || (i == 1 && c.Reason != "turn_start")) {
			t.Fatalf("turn %d: terminal %+v", i, c)
		}
	}
	history, err := st.ListMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	visible, _ := json.Marshal(history)
	if calls.Load() != 6 || strings.Contains(string(visible), "cnfu_1") || strings.Contains(string(visible), "private") {
		t.Fatalf("calls=%d, expected private replay metadata", calls.Load())
	}
}

func TestPersistentReasoningRunIsolation(t *testing.T) {
	s, _, _, _ := newTestService(t)
	start := func(id string) *reasoningClock {
		if _, err := s.claimRunWithOptions(t.Context(), id, &TurnOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		c := &reasoningClock{service: s, state: events.PersistentReasoning{SessionID: id}}
		c.start()
		return c
	}
	first, other := start("one"), start("other")
	if first.Begin() || s.RenewPersistentReasoning("one", first.state.RunID, "") == nil {
		t.Fatal("missing deadline should not permit renewal")
	}
	const deadline = "2026-02-03T04:05:06Z"
	first.Observe(deadline, "activated")
	first.Complete(true)
	if err := s.RenewPersistentReasoning("one", first.state.RunID, deadline); err != nil {
		t.Fatal(err)
	}
	if !first.Begin() || first.state.Renewal != "submitted" || other.Begin() {
		t.Fatal("wrong continuation")
	}
	first.Complete(true)
	if first.state.Renewal != "unconfirmed" || first.state.Deadline != deadline || first.Begin() {
		t.Fatal("unconfirmed renewal treated as successful or repeated")
	}
	if err := s.StopPersistentReasoning("one", first.state.RunID); err != nil || !s.takeStopped("one") || other.state.Status != "running" {
		t.Fatalf("wrong stop target: %v", err)
	}
	s.finishRun("one", t.Context())
	next := start("one")
	first.Observe(deadline, "updated")
	if next.state.Deadline != "" || !errors.Is(s.StopPersistentReasoning("one", first.state.RunID), errClockChanged) || !errors.Is(s.RenewPersistentReasoning("one", first.state.RunID, deadline), errClockChanged) {
		t.Fatal("stale action crossed a handoff")
	}
	next.Begin()
	next.Observe(deadline, "turn_start")
	if err := s.RenewPersistentReasoning("one", next.state.RunID, deadline); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	expired := s.finishClockLocked("one", false, provider.ErrResponsesReasoningDeadline)
	failed := s.finishClockLocked("other", false, errors.Join(agent.ErrAutoSummary, provider.ErrResponsesReasoningDeadline))
	s.mu.Unlock()
	if expired.Status != "expired" || expired.Renewal != "unused" {
		t.Fatalf("expiry %+v", expired)
	}
	if failed.Status != "failed" {
		t.Fatalf("summary expiration changed the main clock: %+v", failed)
	}
	s.finishRun("one", t.Context())
	s.finishRun("other", t.Context())
}

// 失败尝试可能已预览截止点，重试首个请求和自然回答后的新引导都不能消费续期。
func TestPersistentReasoningNoRenewalWithoutToolBatch(t *testing.T) {
	s, _, _, _ := newTestService(t)
	const id, first = "s", "2030-05-06T07:08:09Z"
	if _, err := s.claimRunWithOptions(t.Context(), id, &TurnOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, t.Context())
	c := &reasoningClock{service: s, state: events.PersistentReasoning{SessionID: id}}
	c.start()
	c.Begin()
	c.Observe(first, "activated")
	if err := s.RenewPersistentReasoning(id, c.state.RunID, first); err != nil {
		t.Fatal(err)
	}
	if c.Begin() || c.state.Renewal != "queued" {
		t.Fatalf("renewal on initial request retry: %+v", c.state)
	}
	c.Observe(first, "activated")
	c.Complete(false)
	if c.Begin() || c.state.Deadline != "" || c.state.Renewal != "" {
		t.Fatalf("clock leaked into post-answer steering: %+v", c.state)
	}
}
