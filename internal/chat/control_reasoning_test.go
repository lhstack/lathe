package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

const controlRunID = "1234567890abcdef1234567890abcdef"
const controlResponseText = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"完成"}]}`

func writeControlResponse(w http.ResponseWriter, output string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"status":"completed","output":[%s]}`, output)
}

func TestControlReasoningWireAndPreset(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int32
			s, session, _ := contextGateway(t, protocol, 64000, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				req := gjson.ParseBytes(body)
				want, field := "medium", "reasoning_effort"
				if calls.Add(1) > 1 {
					want = "high"
				}
				if protocol == config.ProtocolOpenAIResponses {
					field = "reasoning.effort"
				}
				if req.Get(field).Str != want || strings.Contains(string(body), "current_time_reminder") || req.Get(`tools.#(name=="clock")`).Exists() {
					t.Errorf("unexpected ordinary effort/tools: %s=%s, want %s", field, req.Get(field), want)
				}
				if protocol == config.ProtocolOpenAIResponses {
					writeControlResponse(w, controlResponseText)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"完成"},"finish_reason":"stop"}]}`)
			})
			ctx := t.Context()
			m, err := s.store.CreateModel(ctx, store.Model{ID: "control-only", ProviderID: "p1", Name: "cc-wire-fixture", ContextWindow: 64000, Reasoning: "medium"})
			if err != nil {
				t.Fatal(err)
			}
			ask := func(level string) error {
				reply, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, Text: "问", Reasoning: level})
				if err == nil && (reply.Text != "完成" || reply.Stopped) {
					t.Fatalf("reply=%+v", reply)
				}
				return err
			}
			for _, level := range []string{"", "high"} {
				if err := ask(level); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.CreateModelCapabilityPreset(ctx, store.ModelCapabilityPreset{ModelID: m.Name, Label: "fixture", ContextWindow: 64000, Capabilities: "text", ReasoningLevels: "high"}); err != nil {
				t.Fatal(err)
			}
			for _, level := range []string{"", "medium", "wrong", "persistent", " "} {
				if err := ask(level); err == nil || !strings.Contains(err.Error(), "推理级别") {
					t.Fatalf("invalid %q: %v", level, err)
				}
			}
			if err := ask("high"); err != nil || calls.Load() != 3 {
				t.Fatal("valid override with stale default", err, calls.Load())
			}
			if got, err := s.store.GetModel(ctx, m.ID); err != nil || got.Reasoning != "medium" {
				t.Fatal("mutated model default", err)
			}
			if msgs, err := s.store.ListMessages(ctx, session); err != nil || len(msgs) != 0 {
				t.Fatal("wrote to project conversation", err)
			}
		})
	}
}

func TestControlPersistentWireAndSingleUpload(t *testing.T) {
	var calls atomic.Int32
	wav := controlSilence(3244)
	s, in := controlAudioGateway(t, config.ProtocolOpenAIResponses, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		n := calls.Add(1)
		clock := req.Get(`tools.#(name=="clock")`)
		if req.Get("reasoning.effort").Str != "disabled" || req.Get("reasoning.summary").Str != "auto" || clock.Get("type").Str != "namespace" || clock.Get("tools.#").Int() != 2 || req.Get("store").Raw != "false" || strings.Count(string(body), "The task deadline is ") != 1 || !strings.Contains(req.Get("input").Raw, "current_time_reminder") || strings.Contains(string(body), controlRunID) {
			t.Errorf("step %d, missing clock contract: %s %s", n, req.Get("reasoning"), clock)
		}
		if (n == 1 && strings.Count(string(body), wav) != 1) || (n > 1 && strings.Contains(string(body), wav)) {
			t.Error("missing or replayed audio")
		}
		switch n {
		case 1:
			writeControlResponse(w, `{"type":"function_call","id":"fc1","call_id":"c1","namespace":"clock","name":"curr_time","arguments":"{}"}`)
		case 2:
			out := req.Get(`input.#(type=="function_call_output").output`).Str
			if _, err := time.Parse(provider.UTCClockFormat, gjson.Get(out, "current_time").Str); err != nil || req.Get(`input.#(id=="fc1").namespace`).Str != "clock" {
				t.Error("invalid time continuation", err)
			}
			writeControlResponse(w, `{"type":"function_call","id":"fc2","call_id":"c2","namespace":"clock","name":"sleep","arguments":"{\"duration_ms\":1}"}`)
		case 3:
			if !strings.Contains(req.Get("input").Raw, "Sleep completed.") || req.Get(`input.#(id=="fc2").name`).Str != "sleep" {
				t.Error("missing wait continuation")
			}
			writeControlResponse(w, controlResponseText)
		default:
			t.Error("extra request")
		}
	})
	m, err := s.store.GetModel(t.Context(), in.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Reasoning = config.ReasoningPersistent
	if err := s.UpdateModel(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	in.RunID = controlRunID // 使用模型默认，未提供显式覆盖。
	reply, err := s.ControlChat(t.Context(), in)
	if err != nil || reply.Text != "完成" || calls.Load() != 3 || s.StopControlReasoning(in.RunID) == nil {
		t.Fatal(reply.Text, err, calls.Load())
	}
}

func TestControlPersistentRetryRetainsClock(t *testing.T) {
	var calls atomic.Int32
	s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		if req.Get("reasoning.effort").Str != "disabled" || req.Get(`tools.#(name=="clock").tools.#`).Int() != 2 || strings.Count(req.Get("input").Raw, "The task deadline is ") != 1 {
			t.Error("missing or duplicated clock during retry")
		}
		switch calls.Add(1) {
		case 1:
			writeControlResponse(w, `{"type":"function_call","id":"fc1","call_id":"c1","namespace":"clock","name":"curr_time","arguments":"{}"}`)
		case 2:
			http.Error(w, "temporary failure", http.StatusBadRequest)
		case 3:
			outputs := req.Get(`input.#(type=="function_call_output")#`).Array()
			if len(outputs) != 1 || outputs[0].Get("call_id").Str != "c1" || gjson.Get(outputs[0].Get("output").Str, "current_time").Str == "" {
				t.Error("clock result missing or replayed twice on retry")
			}
			writeControlResponse(w, controlResponseText)
		default:
			t.Error("unexpected extra request")
		}
	})
	ctx := t.Context()
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 5
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	reply, err := s.ControlChat(ctx, ControlRequest{ModelID: "m1", Text: "重试", Reasoning: "persistent", RunID: controlRunID})
	if err != nil || reply.Text != "完成" || calls.Load() != 3 || len(s.controlClocks) != 0 {
		t.Fatal(reply.Text, err, calls.Load())
	}
}

func TestControlClockStrictAndInterruptible(t *testing.T) {
	call := func(name, args string) schema.ToolCall {
		return schema.ToolCall{ID: "clock-1", Type: "function", Function: schema.FunctionCall{Name: name, Arguments: args}}
	}
	read := call(provider.ClockTimeTool, `{}`)
	for _, args := range []string{`{}`, `null`, `{"duration_ms":null}`, `{"duration_ms":0}`, `{"duration_ms":43200001}`, `{"duration_ms":-1}`, `{"duration_ms":1.5}`, `{"duration_ms":"1"}`, `{"duration_ms":1,"duration_ms":2}`, `{"duration_ms":1,"more":1}`, `{"duration_ms":1} {}`} {
		if _, err := runControlClock(t.Context(), call(provider.ClockSleepTool, args), nil); !errors.Is(err, errControlAction) {
			t.Fatalf("accepted %s: %v", args, err)
		}
	}
	badType := read
	badType.Type = "custom"
	for _, batch := range [][]schema.ToolCall{{badType}, {call(provider.ClockTimeTool, `{"x":0}`)}, {read, call("control", `{"command":"help"}`)}} {
		if _, err := (&controlDispatch{timed: true}).dispatch(t.Context(), batch); !errors.Is(err, errControlAction) {
			t.Fatal("accepted invalid batch", err)
		}
	}
	if _, err := (&controlDispatch{}).dispatch(t.Context(), []schema.ToolCall{read}); !errors.Is(err, errControlAction) {
		t.Fatal("ordinary control accepted clock", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := runControlClock(ctx, call(provider.ClockSleepTool, `{"duration_ms":43200000}`), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("sleep did not respect cancellation", err)
	}
}

func TestControlClockBudgetAndIsolation(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	ordinary := provider.Credentials{Protocol: config.ProtocolOpenAIResponses, Reasoning: "high"}
	ctx, cancel, err := s.controlTurnContext(t.Context(), "", &ordinary, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Minute || ordinary.Clock != nil {
		t.Fatal("ordinary timeout changed")
	}
	if _, _, err := s.controlTurnContext(t.Context(), controlRunID, &ordinary, false); err == nil {
		t.Fatal("unexpected run ID")
	}
	creds := provider.Credentials{Protocol: config.ProtocolOpenAIResponses, Reasoning: config.ReasoningPersistent}
	for _, id := range []string{"", "s1", strings.Repeat("g", 32)} {
		if _, _, err := s.controlTurnContext(t.Context(), id, &creds, false); err == nil {
			t.Fatal("accepted malformed ID")
		}
	}
	mock := creds
	mock.ProviderName = provider.MockProviderName
	if _, _, err := s.controlTurnContext(t.Context(), "", &mock, false); err == nil {
		t.Fatal("silent mock fallback")
	}
	first, finish, err := s.controlTurnContext(t.Context(), controlRunID, &creds, false)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if _, ok := first.Deadline(); ok {
		t.Fatal("inherited two minute timeout")
	}
	if _, _, err := s.controlTurnContext(t.Context(), controlRunID, &creds, false); err == nil {
		t.Fatal("duplicate ID replaced active run")
	}
	clock := creds.Clock.(*controlClock)
	before := clock.anchor
	budget, err := clock.Begin()
	if err != nil || budget.Deadline.Sub(before) != 24*time.Hour {
		t.Fatal("incorrect initial budget", err)
	}
	clock.anchor = before.Add(-12 * time.Hour)
	budget, err = clock.Begin()
	if err != nil || budget.Deadline.Before(before.Add(turnBudget)) {
		t.Fatal("budget was not refreshed", err)
	}
	other, done, err := s.controlTurnContext(t.Context(), strings.Repeat("b", 32), &creds, false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if s.StopControlReasoning("s1") == nil || first.Err() != nil || s.StopControlReasoning(controlRunID) != nil || s.StopControlReasoning(controlRunID) == nil || !errors.Is(context.Cause(first), errControlStopped) || other.Err() != nil || ctx.Err() != nil {
		t.Fatal("stop not scoped to one turn")
	}
}

func TestControlPersistentStop(t *testing.T) {
	for _, phase := range []string{"model", "sleep", "bash-followup", "shutdown"} {
		t.Run(phase, func(t *testing.T) {
			if phase == "bash-followup" && runtime.GOOS == "windows" {
				t.Skip("POSIX fixture")
			}
			ready := make(chan struct{}, 1)
			var calls atomic.Int32
			s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				n := calls.Add(1)
				if phase == "bash-followup" && n == 1 {
					writeControlResponse(w, `{"type":"function_call","id":"fc1","call_id":"c1","name":"bash","arguments":"{\"command\":\"printf '%s%s' LOCAL_ RESULT\"}"}`)
					return
				}
				if (phase == "bash-followup") != strings.Contains(string(body), "LOCAL_RESULT") {
					t.Error("incorrect command output in followup")
				}
				if phase == "sleep" {
					writeControlResponse(w, `{"type":"function_call","id":"fc1","call_id":"c1","namespace":"clock","name":"sleep","arguments":"{\"duration_ms\":43200000}"}`)
					w.(http.Flusher).Flush()
					ready <- struct{}{}
					return
				}
				ready <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
					t.Error("upstream was not cancelled")
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			in := ControlRequest{ModelID: "m1", Text: "核对结果", Reasoning: "persistent", RunID: controlRunID}
			run := s.ControlChat
			if phase == "bash-followup" {
				grant, err := s.EnableControlBash(ctx, in.ModelID)
				if err != nil {
					t.Fatal(err)
				}
				defer s.DisableControlBash(grant.ID)
				run = func(ctx context.Context, req ControlRequest) (ControlReply, error) {
					return s.ControlChatWithBash(ctx, grant.ID, req)
				}
			}
			done := make(chan struct{})
			var reply ControlReply
			var runErr error
			go func() { defer close(done); reply, runErr = run(ctx, in) }()
			select {
			case <-ready:
			case <-done:
				t.Fatal("ended early", runErr)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if phase == "sleep" {
				select {
				case <-done:
					t.Fatal("did not enter wait", runErr)
				case <-time.After(60 * time.Millisecond):
				}
			}
			if phase == "shutdown" {
				s.Close()
			} else if err := s.StopControlReasoning(in.RunID); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("stop did not return")
			}
			if phase == "shutdown" {
				if !errors.Is(runErr, context.Canceled) {
					t.Fatal("shutdown failed", runErr)
				}
			} else if runErr != nil || !reply.Stopped || reply.Text != "" || reply.Proposal != "" {
				t.Fatal("stop result", reply, runErr)
			}
			if phase == "bash-followup" && (reply.Progress == nil || len(reply.Progress.Tools) != 1 || reply.Progress.Tools[0].Content != "LOCAL_RESULT" || reply.Progress.Tools[0].Status != "ok") {
				t.Fatal("lost executed command result")
			}
			if s.StopControlReasoning(in.RunID) == nil || len(s.controlClocks) != 0 || len(s.sessions) != 0 {
				t.Fatal("stale control state or occupied project slot")
			}
		})
	}
}
