package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/scheduler"
	"lathe/internal/store"
)

func TestScheduledLLMAndSelectedTools(t *testing.T) {
	var calls atomic.Int32
	s, id, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := string(raw)
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(body, "scheduled-query") || !strings.Contains(body, "scheduled-prompt") || strings.Contains(body, `"name":"bash"`) {
			t.Error("unexpected request")
		}
		switch calls.Add(1) {
		case 1:
			if strings.Contains(body, `"tools"`) {
				t.Error("pure model received tools")
			}
		case 2:
			if !strings.Contains(body, `"name":"read"`) || strings.Contains(body, `"name":"glob"`) {
				t.Error("agent selection not enforced")
			}
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"not-final","tool_calls":[{"id":"read-1","type":"function","function":{"name":"read","arguments":"{\"path\":\"fixture.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`)
			return
		case 3:
			if !strings.Contains(body, "tool-private") {
				t.Error("agent did not read fixture")
			}
		default:
			t.Error("unexpected model retry")
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"final-only","reasoning_content":"private"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)
	})
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("tool-private"), 0600); err != nil {
		t.Fatal(err)
	}
	task := store.ScheduledTask{Name: "model", Type: "llm", Config: store.ScheduleDefinition{ProviderID: "p1", ModelID: "m1", Requirement: "scheduled-query", Instruction: "scheduled-prompt", WorkDir: dir, MaxIterations: 4}}
	for _, mode := range []bool{false, true} {
		task.Config.Agent = mode
		if mode {
			task.Config.Tools = []string{"read"}
		}
		if err := s.ValidateSchedule(ctx, task); err != nil {
			t.Fatal(err)
		}
		out, err := s.ExecuteScheduleLLM(ctx, task, "r")
		if err != nil || out.Text != "final-only" || out.PromptTokens < 9 {
			t.Fatalf("agent=%t output=%+v err=%v", mode, out, err)
		}
		if mode && (len(out.Tools) != 1 || out.Tools[0] != "read" || out.CompletionTokens != 6) {
			t.Fatal(out)
		}
	}
	task.Config.Tools = []string{"bash"}
	if err := s.ValidateSchedule(ctx, task); err == nil {
		t.Fatal("unattended exec granted")
	}
	task.Config.Tools = nil
	task.Config.ProviderID = "sum"
	if err := s.ValidateSchedule(ctx, task); err == nil {
		t.Fatal("provider mismatch accepted")
	}
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) != 0 {
		t.Fatal("leaked into session", err)
	}
}

func scheduledInput(t *testing.T, s *Service, target string) (store.ScheduledTask, store.ScheduleDelivery) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UnixMilli()
	task, err := s.store.SaveSchedule(ctx, store.ScheduledTask{Name: "report", Config: store.ScheduleDefinition{ControlModelID: "m1"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.store.ClaimSchedule(ctx, task, "manual", "test", now, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	d := store.ScheduleDelivery{ID: uuid.NewString(), RunID: r.Run.ID, Target: target, Status: "sending", Content: "scheduled-input 我偏好蓝色"}
	r.Run.Status = "succeeded"
	r.Run.FinishedAt = now
	r.Deliveries = []store.ScheduleDelivery{d}
	if err := s.store.FinishSchedule(ctx, r); err != nil {
		t.Fatal(err)
	}
	return task, d
}
func checkScheduledReceipt(t *testing.T, s *Service, d store.ScheduleDelivery, status string) {
	t.Helper()
	r, err := s.store.ScheduleRun(t.Context(), d.RunID)
	if err != nil || len(r.Deliveries) != 1 || r.Deliveries[0].Status != status {
		t.Fatalf("want %s: %+v %v", status, r, err)
	}
}

func TestScheduledInputPreservesVisibleQueueOrder(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, db, model).ID
	_, d := scheduledInput(t, s, id)
	s.queue[id] = []QueuedMessage{
		{Steer: true, LocalID: "first"},
		{Steer: true, scheduleID: d.ID, Content: d.Content},
		{Steer: true, LocalID: "second"},
		{LocalID: "next-turn"},
	}
	if err := s.MoveQueued(t.Context(), id, "first", 1); err != nil {
		t.Fatal(err)
	}
	q, _, _, _ := s.RunSnapshot(id)
	if q.Pending != 3 || s.PendingMessages(id) != 3 || len(q.Items) != 3 || q.Items[0].LocalID != "second" || q.Items[1].LocalID != "first" || q.Items[2].LocalID != "next-turn" || s.queue[id][1].scheduleID != d.ID {
		t.Fatalf("automatic input displaced a visible item: %+v", q)
	}
	if err := s.MoveQueued(t.Context(), id, "first", 1); err == nil {
		t.Fatal("steering moved into ordinary queue")
	}
}

func TestScheduledSessionIdleBusyAndStop(t *testing.T) {
	for _, mode := range []string{"idle", "busy", "stop"} {
		t.Run(mode, func(t *testing.T) {
			var inject func()
			s, _, session, calls := newTaskSession(t, func(n int, body string) string {
				if n == 1 && mode != "idle" {
					inject()
				} else if strings.Count(body, "scheduled-input") != 1 {
					t.Error("lost or duplicated scheduled input")
				}
				return anthropicChatTestStream
			})
			ctx := t.Context()
			id := session.ID
			task, d := scheduledInput(t, s, id)
			inject = func() {
				if status, err := s.DeliverSchedule(ctx, task, d); err != nil || status != "accepted" {
					t.Errorf("submit: %s %v", status, err)
				}
				if q, _, _, _ := s.RunSnapshot(id); q.Pending != 0 {
					t.Error("scheduled input exposed as ordinary queue item")
				}
				if mode == "stop" {
					if err := s.Stop(id); err != nil {
						t.Error(err)
					}
				}
			}
			if mode == "idle" {
				inject()
			} else if err := s.Send(ctx, id, "original", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			rows, err := s.store.ListMessages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "stop" {
				checkScheduledReceipt(t, s, d, "failed")
				if calls.Load() != 1 {
					t.Fatal("stop launched another turn")
				}
				return
			}
			index, role, receipt := 0, "user", "started"
			if mode == "busy" {
				index, role, receipt = 2, store.RoleSteer, "appended"
			}
			checkScheduledReceipt(t, s, d, receipt)
			if len(rows) <= index || rows[index].Role != role || !strings.Contains(rows[index].Content, "定时任务 · report") || len(rows[index].ScheduleSources) != 1 || rows[index].ScheduleSources[0].DeliveryID != d.ID || rows[index].ScheduleSources[0].TaskID != task.ID || rows[index].ScheduleSources[0].RunID != d.RunID {
				t.Fatalf("source/replay missing: %+v", rows)
			}
			if mode == "busy" && calls.Load() != 2 {
				t.Fatal("did not resume same turn")
			}
		})
	}
}

// Exercise the real streaming and tool boundaries independently of the
// Anthropic adapter. A scheduled input must not resolve a pending interaction.
func TestScheduledOpenAISessionInteractions(t *testing.T) {
	for _, mode := range []string{"idle", "approval", "ask", "stop"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			ask := mode == "ask" || mode == "stop"
			s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				n := calls.Add(1)
				want := 1
				if n == 1 && mode != "idle" {
					want = 0
				}
				if strings.Count(string(data), "scheduled-input") != want {
					t.Errorf("unexpected scheduled input in request %d", n)
				}
				if n == 1 {
					name, args := "bash", `{"command":"printf blocked"}`
					if ask {
						name, args = "ask_user", `{"question":"continue?"}`
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"interaction","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", name, args)
					return
				}
				writeContextAnswer(w, config.ProtocolOpenAIChat, "received", 120)
			})
			// contextGateway swaps the service emitter, while the interaction
			// requesters keep the timeline created by NewService.
			bus := s.emitter.(*eventBus)
			s.timeline.next = bus
			if err := s.SetSessionApproval(ctx, id, config.ApprovalSuggest); err != nil {
				t.Fatal(err)
			}
			task, d := scheduledInput(t, s, id)
			submit := func() {
				t.Helper()
				if status, err := s.DeliverSchedule(ctx, task, d); err != nil || status != "accepted" {
					t.Fatal(status, err)
				}
			}
			if mode == "idle" {
				submit()
			} else if err := s.Send(ctx, id, "original", "", nil); err != nil {
				t.Fatal(err)
			}
			var requestID string
			if ask {
				requestID = bus.waitFor(t, events.NameAgentAsk).(events.Ask).RequestID
			} else {
				requestID = bus.waitFor(t, events.NameAgentApproval).(events.Approval).RequestID
			}
			if mode != "idle" {
				submit()
				checkScheduledReceipt(t, s, d, "sending")
			}
			if q, _, _, _ := s.RunSnapshot(id); q.Pending != 0 || s.PendingMessages(id) != 0 || calls.Load() != 1 {
				t.Fatal("scheduled input queued or interrupted the tool")
			}
			pending := s.liveInteractions(id)
			if ask {
				if len(pending.Asks) != 1 || pending.Asks[0].RequestID != requestID {
					t.Fatal("question was consumed")
				}
				if mode == "stop" {
					if err := s.Stop(id); err != nil {
						t.Fatal(err)
					}
				} else if err := s.ResolveAsk(ctx, requestID, "manual-answer"); err != nil {
					t.Fatal(err)
				}
			} else {
				if len(pending.Approvals) != 1 || pending.Approvals[0].RequestID != requestID {
					t.Fatal("approval was consumed")
				}
				if err := s.ResolveApproval(ctx, requestID, false, false, "manual-denial"); err != nil {
					t.Fatal(err)
				}
			}
			waitIdleSession(t, s, id)
			rows, err := s.store.ListMessages(ctx, id)
			if err != nil || len(rows) < 3 || rows[2].Role != "tool" {
				t.Fatalf("missing tool result: %+v %v", rows, err)
			}
			if mode == "stop" {
				checkScheduledReceipt(t, s, d, "failed")
				if calls.Load() != 1 || len(rows) != 3 {
					t.Fatalf("stopped input carried over: %+v", rows)
				}
				return
			}
			index, role, receipt := 3, store.RoleSteer, "appended"
			if mode == "idle" {
				index, role, receipt = 0, "user", "started"
			}
			checkScheduledReceipt(t, s, d, receipt)
			if calls.Load() != 2 || len(rows) <= index || rows[index].Role != role || len(rows[index].ScheduleSources) != 1 || rows[index].ScheduleSources[0].DeliveryID != d.ID || rows[len(rows)-1].Content != "received" {
				t.Fatalf("unexpected input order or provenance: %+v", rows)
			}
		})
	}
}

func TestScheduledControlKeepsManualAndScheduledInputsSeparate(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	task, d := scheduledInput(t, s, "control")
	in := ControlRequest{Personal: true, ModelID: "m1", Text: "original"}
	runCtx, err := s.beginPersonal(ctx, &in, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.releasePersonal(in.personal)
	if _, err := s.DeliverSchedule(ctx, task, d); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	if err := in.personal.offer(controlAppend{text: "manual", done: done}); err != nil {
		t.Fatal(err)
	}
	turn := controlDispatch{service: s, personal: in.personal}
	inputs, err := turn.takeControlAppends(runCtx, true)
	if err != nil || len(inputs) != 2 || inputs[1].Content != "manual" || !in.personal.hasScheduledInput || !strings.Contains(inputs[0].Content, "scheduled-input") {
		t.Fatalf("CLI mixed inputs: %+v, %v", inputs, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("manual input not acknowledged")
	}
	checkScheduledReceipt(t, s, d, "appended")
	if _, err := turn.memoryCommand(ctx, controlArgs{Action: "save", Text: "我偏好蓝色", Topic: "test", Kind: "preference", Scope: "personal"}); err == nil {
		t.Fatal("automation became a user quote")
	}
}

func TestScheduledControlAndManualAppend(t *testing.T) {
	var count atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	s, _, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		switch count.Add(1) {
		case 1:
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
		case 2:
			if !strings.Contains(string(body), "manual-addition") || !strings.Contains(string(body), "scheduled-input") || !strings.Contains(string(body), `"name":"session_append"`) || !strings.Contains(string(body), `"name":"bash"`) {
				t.Error("missing appends or receiver tools were revoked")
			}
		default:
			t.Error("unexpected turn")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"reply"},"finish_reason":"stop"}]}`)
	})
	task, d := scheduledInput(t, s, "control")
	finished := make(chan error, 1)
	go func() {
		_, err := s.DesktopControl(ctx, ControlRequest{Personal: true, ModelID: "m1", Text: "我偏好蓝色"})
		finished <- err
	}()
	select {
	case <-entered:
	case err := <-finished:
		t.Fatalf("ended early: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	state, err := s.ControlStatus(ctx)
	if err != nil || state.PersonalID == "" {
		t.Fatal(state, err)
	}
	if err := s.AppendControl(ctx, "wrong", "bad", true); err == nil {
		t.Fatal("stale turn accepted")
	}
	if err := s.AppendControl(ctx, state.PersonalID, "bad", false); err == nil {
		t.Fatal("web appended to desktop")
	}
	if _, err = s.DeliverSchedule(ctx, task, d); err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 1)
	go func() { added <- s.AppendControl(ctx, state.PersonalID, "manual-addition", true) }()
	for {
		s.mu.Lock()
		ready := s.personalActive != nil && len(s.personalActive.inbox) == 2
		s.mu.Unlock()
		if ready {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := <-added; err != nil {
		t.Fatal(err)
	}
	checkScheduledReceipt(t, s, d, "appended")
	rows, err := s.ControlHistory(ctx, 0)
	if err != nil || len(rows) != 1 || len(rows[0].ScheduleSources) != 1 || rows[0].ScheduleSources[0].DeliveryID != d.ID || !strings.Contains(rows[0].Question, "manual-addition") || !strings.Contains(rows[0].Question, "scheduled-input") || count.Load() != 2 {
		t.Fatal(rows, err)
	}
	memory, err := s.ControlMemories(ctx)
	if err != nil || len(memory) != 0 {
		t.Fatal("automation distilled into memory", memory, err)
	}
}

func TestScheduledControlIdle(t *testing.T) {
	s, _, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "scheduled-input") || strings.Contains(string(data), `"name":"bash"`) || !strings.Contains(string(data), `"name":"control_memory"`) {
			t.Error("incorrect automatic control tools or input")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "received", 120)
	})
	task, d := scheduledInput(t, s, "control")
	if _, err := s.DeliverSchedule(t.Context(), task, d); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	done := s.personalDone
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("automatic control stuck")
		}
	}
	checkScheduledReceipt(t, s, d, "started")
	changes := 0
	for _, name := range s.emitter.(*eventBus).names() {
		if name == events.NameControlHistoryChanged {
			changes++
		}
	}
	if changes != 2 {
		t.Fatalf("expected start and finish notifications, got %d", changes)
	}
	rows, err := s.ControlHistory(t.Context(), 0)
	if err != nil || len(rows) != 1 || len(rows[0].ScheduleSources) != 1 || rows[0].ScheduleSources[0].TaskID != task.ID || rows[0].Answer != "received" || rows[0].Status != "ok" {
		t.Fatal(rows, err)
	}
}

func TestScheduledFanoutThroughEngine(t *testing.T) {
	var taskCalls, receiverCalls atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream   bool
			Messages []struct{ Content any }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
			t.Errorf("request: %v", err)
			return
		}
		if !req.Stream {
			taskCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"one-result"},"finish_reason":"stop"}]}`)
			return
		}
		if !strings.Contains(fmt.Sprint(req.Messages[len(req.Messages)-1].Content), "one-result") {
			t.Error("receiver missing task result")
		}
		receiverCalls.Add(1)
		writeContextAnswer(w, config.ProtocolOpenAIChat, "receipt", 120)
	})
	ctx := t.Context()
	engine := scheduler.Start(ctx, s.store, s)
	defer engine.Close()
	task, err := engine.Save(ctx, store.ScheduledTask{Name: "integrated", Type: "llm", Config: store.ScheduleDefinition{Trigger: store.ScheduleTrigger{Kind: "interval", Seconds: 3600}, TimeoutSeconds: 10, ModelID: "m1", ProviderID: "p1", Requirement: "calculate once", Condition: "success", ControlModelID: "m1", Targets: []store.ScheduleTarget{{ID: id}, {ID: "control", Template: "control {{result}}"}}}})
	if err != nil {
		t.Fatal(err)
	}
	runID, err := engine.Run(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		r, err := s.store.ScheduleRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if r.Run.Status != "running" && r.Run.Pending == 0 {
			if r.Run.Status != "succeeded" || r.Output.Text != "one-result" || len(r.Deliveries) != 2 || r.Deliveries[0].Status != "started" || r.Deliveries[1].Status != "started" {
				t.Fatalf("unexpected receipts %+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivering: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitIdleSession(t, s, id)
	s.mu.Lock()
	done := s.personalDone
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("control still running")
		}
	}
	if taskCalls.Load() != 1 || receiverCalls.Load() != 2 {
		t.Fatal("unexpected calls", taskCalls.Load(), receiverCalls.Load())
	}
	msgs, err := s.store.ListMessages(ctx, id)
	if err != nil || len(msgs) != 2 || len(msgs[0].ScheduleSources) != 1 || msgs[0].ScheduleSources[0].RunID != runID {
		t.Fatal(msgs, err)
	}
	records, err := s.ControlHistory(ctx, 0)
	if err != nil || len(records) != 1 || len(records[0].ScheduleSources) != 1 || records[0].ScheduleSources[0].RunID != runID || !strings.Contains(records[0].Question, "control one-result") {
		t.Fatal(records, err)
	}
}
