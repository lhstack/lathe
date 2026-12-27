package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
)

func TestClockToolParametersAndInputBoundary(t *testing.T) {
	s, _, _, _ := newTestService(t)
	const id = "s"
	if _, err := s.claimRunWithOptions(t.Context(), id, &TurnOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, t.Context())
	clock := newReasoningClock(s, id)
	clock.now = func() time.Time { return time.Date(2031, 1, 2, 12, 30, 0, 0, time.FixedZone("local", 3600)) }
	clock.start()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if result, err := clock.currentTime(ctx, `{}`); err != nil || result != `{"current_time":"2031-01-02 11:30:00 UTC"}` {
		t.Fatalf("UTC: %q %v", result, err)
	}
	if _, err := clock.currentTime(ctx, `{"timezone":123}`); err == nil {
		t.Error("curr_time accepted unknown arguments")
	}
	for _, arg := range []string{`null`, `{}`, `{"duration_ms":0}`, `{"duration_ms":-1}`, `{"duration_ms":43200001}`, `{"duration_ms":2.5}`, `{"duration_ms":1,"other":1}`} {
		if _, err := clock.sleep(ctx, arg); err == nil {
			t.Errorf("sleep accepted %s", arg)
		}
	}
	// 普通排队不属于本轮。转为引导后，同批订阅者及尚未启动的 sleep 都应被唤醒。
	if _, err := s.enqueueOrClaim(ctx, id, QueuedMessage{Content: "next"}); err != nil {
		t.Fatal(err)
	}
	if result, err := clock.sleep(ctx, `{"duration_ms":1}`); err != nil || !strings.Contains(result, "Sleep completed.") {
		t.Fatalf("queue interrupted current turn: %q %v", result, err)
	}
	activity, err := clock.waitForInput()
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	err = s.queueSteeringLocked(id, s.queue[id][0], 0)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-activity:
	case <-ctx.Done():
		t.Fatal("lost steering signal")
	}
	if result, err := clock.sleep(ctx, `{"duration_ms":43200000}`); err != nil || !strings.Contains(result, "interrupted by new input") {
		t.Fatalf("missed pending steering: %q %v", result, err)
	}
	if batch := s.takeSteering(id, 0, false, false); len(batch) != 1 || batch[0].Content != "next" {
		t.Fatalf("sleep consumed queue: %+v", batch)
	}
	cancel()
	if result, err := clock.currentTime(ctx, `{}`); !errors.Is(err, context.Canceled) || result != "" {
		t.Fatalf("curr_time ignored cancellation: %q %v", result, err)
	}
	if _, err := clock.sleep(ctx, `{"duration_ms":43200000}`); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep ignored cancellation: %v", err)
	}
}

func TestClockTaskWakeAfterQueueCancellation(t *testing.T) {
	s, st, _, model := newTestService(t)
	id := newSession(t, st, model).ID
	ctx := t.Context()
	if _, err := s.claimRunWithOptions(ctx, id, &TurnOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, ctx)
	clock := newReasoningClock(s, id)
	clock.start()
	activity, err := clock.waitForInput()
	if err != nil {
		t.Fatal(err)
	}
	task := &events.TaskNotice{ID: "waiting-result"}
	for _, item := range []QueuedMessage{{LocalID: "next", Content: "next"}, {task: task, originID: "origin"}} {
		if _, err := s.enqueueOrClaim(ctx, id, item); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-activity:
		t.Fatal("background result bypassed a queued user message")
	default:
	}
	if err := s.CancelQueued(ctx, id, "next"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-activity:
	default:
		t.Fatal("sleep missed the new head of the queue")
	}
	if q := s.taskPrefix(id); len(q) != 1 || q[0].task != task {
		t.Fatal("wake consumed the task")
	}
}

func TestClockSleepInterruptions(t *testing.T) {
	for _, mode := range []string{"steer", "cancel", "stop"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			s, id, _ := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","namespace":"clock","name":"sleep","id":"fc","call_id":"c","arguments":"{\"duration_ms\":43200000}"}]}}`+"\n\n")
					return
				}
				input := gjson.GetBytes(body, "input")
				out := input.Get(`#(type=="function_call_output")`)
				if out.Get("call_id").Str != "c" || input.Get(`#(id=="fc").namespace`).Str != "clock" {
					t.Error("lost clock tool identity")
				}
				if mode == "steer" && (!strings.Contains(out.Get("output").Str, "interrupted by new input") || !strings.Contains(input.Raw, "guide-probe")) {
					t.Errorf("steering not delivered: %s", out)
				}
				if mode == "cancel" && out.Get("output").Str != agent.CancelledOutput {
					t.Errorf("not a normal cancellation: %s", out)
				}
				writeContextAnswer(w, config.ProtocolOpenAIResponses, "done", 100)
			})
			bus := newEventBus()
			s.emitter = bus
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			if err := s.Send(ctx, id, "sleep", config.ReasoningPersistent, nil); err != nil {
				t.Fatal(err)
			}
			started := bus.waitFor(t, events.NameAgentTool).(events.Tool)
			if started.CallID != "c" || started.ToolName != provider.ClockSleepTool || started.Status != events.ToolStatusRunning {
				t.Fatal(started)
			}
			var err error
			switch mode {
			case "steer":
				err = s.SendTracked(ctx, id, "guide-probe", "", "steer", nil, true)
			case "cancel":
				err = s.CancelTool(id, started.CallID)
			case "stop":
				q, _, _, _ := s.RunSnapshot(id)
				err = s.StopPersistentReasoning(id, q.Persistent.RunID)
			}
			if err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			last, ok := bus.last(events.NameAgentTool)
			wantStatus := map[string]string{"steer": events.ToolStatusOK, "cancel": events.ToolStatusCancelled, "stop": events.ToolStatusInterrupted}[mode]
			if !ok || last.(events.Tool).CallID != started.CallID || last.(events.Tool).Status != wantStatus {
				t.Fatalf("expected tool status %s, got %+v", wantStatus, last)
			}
			payload, _ := bus.last(events.NameAgentDone)
			done := payload.(events.Done)
			if done.Error != "" || done.Stopped != (mode == "stop") || (mode == "stop" && calls.Load() != 1) || (mode != "stop" && (calls.Load() != 2 || done.Content != "done")) {
				t.Fatalf("requests=%d done=%+v", calls.Load(), done)
			}
		})
	}
}
