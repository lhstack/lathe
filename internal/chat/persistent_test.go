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
	started, resume := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		n := calls.Add(1)
		inputs := req.Get("input").Array()
		last := inputs[len(inputs)-1]
		clock := req.Get(`tools.#(name=="clock")`)
		if req.Get(`tools.#(type=="clock")`).Exists() || req.Get("reasoning.experimental").Exists() || req.Get(`input.#(type=="configuration_update")`).Exists() || req.Get(`input.#(type=="reasoning_deadline")`).Exists() {
			t.Errorf("request %d: hosted protocol leaked", n)
		}
		if n < 6 && (req.Get("reasoning.effort").Str != "disabled" || req.Get("store").Raw != "false" || clock.Get("type").Str != "namespace" || clock.Get("tools.#").Int() != 2 ||
			clock.Get(`tools.#(name=="curr_time").type`).Str != "function" || clock.Get(`tools.#(name=="sleep").parameters.required.0`).Str != "duration_ms" ||
			clock.Get(`tools.#(name=="curr_time").output_schema.properties.current_time.type`).Str != "string" ||
			last.Get("role").Str != "developer" || !strings.Contains(last.Get("content").Str, "<current_time_reminder>") || strings.Count(req.Get("input").Raw, "The task deadline is ") != 1) {
			t.Errorf("request %d: missing persistent contract: %s %s %s", n, req.Get("reasoning"), clock, last)
		}
		if n >= 2 {
			// 同轮续跑、重试和从 SQLite 回放都应发送 JSON 字符串，而不是英文时间或内容数组。
			output := req.Get(`input.#(type=="function_call_output")#`).Get(`#(call_id=="c1").output`)
			_, err := time.Parse(provider.UTCClockFormat, gjson.Get(output.Str, "current_time").Str)
			if output.Type != gjson.String || !gjson.Valid(output.Str) || err != nil {
				t.Errorf("request %d: invalid clock output %s", n, output.Raw)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		finish := func(output string) {
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[%s]}}\n\n", output)
		}
		const reply = `{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"完成"}]}`
		switch n {
		case 1:
			close(started)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				t.Error("timed out before tool continuation")
				return
			}
			finish(`{"type":"function_call","id":"fc1","call_id":"c1","namespace":"clock","name":"curr_time","arguments":"{}"}`)
		case 2, 3:
			call, out := inputs[len(inputs)-3], inputs[len(inputs)-2]
			if call.Get("namespace").Str != "clock" || call.Get("name").Str != "curr_time" || call.Get("call_id").Str != "c1" || out.Get("call_id").Str != "c1" {
				t.Errorf("request %d: bad continuation %s %s", n, call, out)
			}
			if n == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			finish(`{"type":"reasoning","id":"rs2","encrypted_content":"private"},` +
				`{"type":"function_call","id":"fc2","call_id":"c2","namespace":"clock","name":"sleep","arguments":"{\"duration_ms\":1}"}`)
		case 4, 5:
			// ADK 内存和 SQLite 重建的调用都必须保留命名空间、密文及工具结果顺序。
			var sequence []string
			for _, item := range inputs {
				sequence = append(sequence, item.Get("type").String())
			}
			if !strings.Contains(strings.Join(sequence, ","), "function_call_output,reasoning,function_call,function_call_output") || req.Get(`input.#(id=="fc2").namespace`).Str != "clock" || req.Get(`input.#(id=="fc2").name`).Str != "sleep" || req.Get(`input.#(id=="rs2").encrypted_content`).Str != "private" || !strings.Contains(req.Get("input").Raw, "Sleep completed.") {
				t.Errorf("request %d: replay %v", n, sequence)
			}
			finish(reply)
		case 6:
			if clock.Exists() || strings.Contains(req.Get("input").Raw, "The task deadline is ") || req.Get("reasoning.effort").String() != "low" {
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
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not start")
			}
			q, _, _, _ := s.RunSnapshot(id)
			c := q.Persistent
			if c == nil || c.Deadline == "" || c.Reason != "turn_start" {
				t.Fatalf("missing initial deadline: %+v", c)
			}
			if err := s.RenewPersistentReasoning(id, c.RunID, c.Deadline); err != nil {
				t.Fatal(err)
			}
			close(resume)
			if err := s.RenewPersistentReasoning(id, c.RunID, c.Deadline); !errors.Is(err, errClockChanged) || c.Reason != "turn_start" {
				t.Fatal("duplicate refresh accepted or previous snapshot mutated")
			}
		}
		waitIdleSession(t, s, id)
		payload, _ := bus.last(events.NameAgentDone)
		done := payload.(events.Done)
		q, _, _, _ := s.RunSnapshot(id)
		if done.Error != "" || done.Content != "完成" || (i == 2) != (q.Persistent == nil) {
			t.Fatalf("turn %d: %+v %+v", i, done, q.Persistent)
		}
		if c := q.Persistent; i != 2 && (done.Persistent == nil || *c != *done.Persistent || c.Status != "completed" || (i == 0 && c.Reason != "manual") || (i == 1 && c.Reason != "turn_start")) {
			t.Fatalf("turn %d: terminal %+v", i, c)
		}
	}
	history, err := st.ListMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	visible, _ := json.Marshal(history)
	if calls.Load() != 6 || strings.Contains(string(visible), "The task deadline is ") || strings.Contains(string(visible), "private") {
		t.Fatalf("calls=%d, expected private replay metadata", calls.Load())
	}
}

func TestPersistentReasoningRunIsolation(t *testing.T) {
	s, _, _, _ := newTestService(t)
	start := func(id string) *reasoningClock {
		if _, err := s.claimRunWithOptions(t.Context(), id, &TurnOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		c := newReasoningClock(s, id)
		c.start()
		return c
	}
	first, other := start("one"), start("other")
	if _, err := first.Begin(); err != nil || s.RenewPersistentReasoning("one", first.state.RunID, "") == nil {
		t.Fatal("missing deadline should not permit renewal")
	}
	deadline := first.state.Deadline
	first.Complete(true)
	if err := s.RenewPersistentReasoning("one", first.state.RunID, deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Begin(); err != nil || first.state.Reason != "manual" || other.state.Reason != "turn_start" {
		t.Fatalf("wrong continuation: %v", err)
	}
	if err := s.StopPersistentReasoning("one", first.state.RunID); err != nil || !s.takeStopped("one") || other.state.Status != "running" {
		t.Fatalf("wrong stop target: %v", err)
	}
	s.finishRun("one", t.Context())
	next := start("one")
	first.Complete(true)
	if next.state.Status != "running" || !errors.Is(s.StopPersistentReasoning("one", first.state.RunID), errClockChanged) || !errors.Is(s.RenewPersistentReasoning("one", first.state.RunID, deadline), errClockChanged) {
		t.Fatal("stale action crossed a handoff")
	}
	if err := s.RenewPersistentReasoning("one", next.state.RunID, next.state.Deadline); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	expired := s.finishClockLocked("one", false, provider.ErrResponsesReasoningDeadline)
	failed := s.finishClockLocked("other", false, errors.Join(agent.ErrAutoSummary, provider.ErrResponsesReasoningDeadline))
	s.mu.Unlock()
	if expired.Status != "expired" {
		t.Fatalf("expiry %+v", expired)
	}
	if failed.Status != "failed" {
		t.Fatalf("summary expiration changed the main clock: %+v", failed)
	}
	s.finishRun("one", t.Context())
	s.finishRun("other", t.Context())
}

func TestPersistentReasoningAutomaticRefresh(t *testing.T) {
	s, _, _, _ := newTestService(t)
	const id = "s"
	if _, err := s.claimRunWithOptions(t.Context(), id, &TurnOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, t.Context())
	start := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	now := start
	c := newReasoningClock(s, id)
	c.now = func() time.Time { return now }
	c.start()
	for _, hours := range []int{0, 11, 12, 13, 23, 24, 50} {
		now = start.Add(time.Duration(hours) * time.Hour)
		budget, err := c.Begin()
		want := start.Add(time.Duration(24+hours/12*12) * time.Hour)
		if hours == 50 {
			want = now.Add(24 * time.Hour)
		}
		if err != nil || !budget.Current.Equal(now) || !budget.Deadline.Equal(want) || c.state.Deadline != want.Format(time.RFC3339) || (c.state.Reason == "automatic") != (hours >= 12) {
			t.Fatalf("hour %d: %v, %+v, %v", hours, budget, c.state, err)
		}
		c.Complete(true)
	}
}

func TestClockToolsFollowEffortForQueueRetryAndRegenerate(t *testing.T) {
	ctx := t.Context()
	s, st, _, modelID := newTestService(t)
	s.emitter = newEventBus()
	started, resume := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		n := calls.Add(1)
		wantClock := n == 1 || n == 5
		wantEffort := "low"
		if wantClock {
			wantEffort = "disabled"
		}
		if req.Get(`tools.#(name=="clock")`).Exists() != wantClock || !req.Get(`tools.#(name=="read")`).Exists() || req.Get("reasoning.experimental").Exists() || req.Get("reasoning.effort").Str != wantEffort {
			t.Errorf("wrong persistent contract at request %d, want clock=%t", n, wantClock)
		}
		switch n {
		case 1:
			close(started)
			select {
			case <-resume:
			case <-time.After(5 * time.Second):
				t.Error("timeout waiting for queue")
				return
			}
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning_deadline","id":"rd","reason":"activated","deadline":"2031-01-02T00:00:00Z"},{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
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
	id := newSession(t, st, modelID).ID
	if err := s.SetSessionModel(ctx, id, "p1", modelID, config.ReasoningPersistent); err != nil {
		t.Fatal(err)
	}
	if err := s.SendWithOptions(ctx, id, "first", "", "one", nil, TurnOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not start")
	}
	if err := s.SendWithOptions(ctx, id, "queued", "low", "two", nil, TurnOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.EditQueued(ctx, id, "two", "edited", nil); err != nil {
		t.Fatal(err)
	}
	close(resume)
	waitIdleSession(t, s, id)
	for _, effort := range []string{"low", config.ReasoningPersistent} {
		if err := s.SetSessionModel(ctx, id, "p1", modelID, effort); err != nil {
			t.Fatal(err)
		}
		if err := s.Regenerate(ctx, id); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, id)
	}
	q, _, _, _ := s.RunSnapshot(id)
	if calls.Load() != 5 || q.Persistent == nil || q.Persistent.Deadline == "" || q.Persistent.Deadline == "2031-01-02T00:00:00Z" || q.Persistent.Status != "completed" {
		t.Fatalf("calls=%d; missing local budget or accepted a server deadline: %+v", calls.Load(), q.Persistent)
	}
}
