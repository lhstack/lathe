package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func TestControlChatIsolated(t *testing.T) {
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(data)
		if req.Get("messages.#").Int() != 4 || req.Get("messages.1.content").String() != "上个问题" || req.Get("messages.2.content").String() != "上个回答" || req.Get("messages.3.content").String() != "再说一句" || req.Get("tools.#").Int() != 17 || req.Get("tools.0.function.name").String() != "control" {
			t.Error("unexpected control context or tools")
		}
		for _, name := range []string{"read", "bash", "read_img", "read_audio", "ask_user"} {
			if !req.Get(`tools.#(function.name=="` + name + `")`).Exists() {
				t.Errorf("missing control tool %s", name)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"主控回答"},"finish_reason":"stop"}]}`)
	})
	ctx := t.Context()
	reply, err := s.ControlChat(ctx, ControlRequest{ModelID: "m1", Text: "再说一句", History: []ControlTurn{{"上个问题", "上个回答"}}})
	if err != nil || reply.Text != "主控回答" || reply.Proposal != "" {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	if sessions, err := s.ListSessions(ctx); err != nil || len(sessions) != 1 || sessions[0].Running {
		t.Fatalf("sessions changed: %+v %v", sessions, err)
	}
	if msgs, err := s.store.ListMessages(ctx, id); err != nil || len(msgs) != 0 {
		t.Fatalf("project history changed: %d %v", len(msgs), err)
	}
}

func TestControlProposalsOnly(t *testing.T) {
	dispatch := func(calls []schema.ToolCall) (ControlReply, error) {
		turn := controlDispatch{}
		_, err := turn.dispatch(t.Context(), calls)
		return turn.reply, err
	}
	call := func(name, args string) schema.ToolCall {
		return schema.ToolCall{Type: "function", ID: "call-1", Function: schema.FunctionCall{Name: name, Arguments: args}}
	}
	good := call("chat", `{"command":"delete"}`)
	for _, calls := range [][]schema.ToolCall{
		{call("DeleteSession", `{"id":"s1"}`)}, {call("propose_action", `{"action":"ResolveApproval"}`)},
		{call("propose_action", `{"action":"delete","id":"s1"}`)}, {good, good},
		{call("propose_action", `{"action":"__proto__"}`)}, {call("propose_action", `{"action":"terminal"} trailing`)},
		{call("tasks", `{"command":"approve"}`)}, {call("chat", `{"command":"delete","ref":"S1"}`)},
		{call("chat", `{"command":"delete","command":"open"}`)}, {call("settings", `{"command":"open"} {}`)},
		{call("terminal", `{"command":"request","args":"echo no"}`)}, {call("tasks", `{"command":"stop","ref":null}`)},
	} {
		if _, err := dispatch(calls); err == nil {
			t.Fatalf("accepted invalid calls: %v", calls)
		}
	}
	if out, err := dispatch([]schema.ToolCall{good}); err != nil || out.Proposal != "delete" || out.Text != "" {
		t.Fatalf("unexpected proposal: %+v %v", out, err)
	}
	for _, in := range []ControlRequest{{}, {ModelID: "m", Text: strings.Repeat("字", 8193)}, {ModelID: "m", Text: "x", History: make([]ControlTurn, 9)}} {
		if _, err := controlMessages(in); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestControlStatusNoArguments(t *testing.T) {
	s, st, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, st, model).ID
	s.approver.pending["r"] = &pendingApproval{sessionID: id, toolName: "bash", arguments: "secret", reply: make(chan agent.Decision, 1)}
	s.asker.pending["q"] = &askRequest{sessionID: id, question: "secret", options: []string{"secret"}, reply: make(chan string, 1)}
	snapshot, err := s.ControlStatus(t.Context())
	if err != nil || len(snapshot.Approvals) != 1 || snapshot.Approvals[0].RequestID != "r" || len(s.procs) != 0 {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	if len(snapshot.Asks) != 1 || snapshot.Asks[0].RequestID != "q" {
		t.Fatal("missing question")
	}
	data, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(data), "secret") {
		t.Fatal("unsafe control snapshot")
	}
}

func TestControlCommandRequiresFreshApproval(t *testing.T) {
	for _, outcome := range []string{"deny", "allow", "stop", "disable"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			s, st, _, model := newTestService(t)
			defer s.Close()
			bus := newEventBus()
			s.approver.emitter = bus
			dir := t.TempDir()
			session, err := st.CreateSession(ctx, store.Session{ID: "target", ProviderID: "p1", ModelID: model, WorkDir: dir, Approval: config.ApprovalFullAuto})
			if err != nil {
				t.Fatal(err)
			}
			id := session.ID
			s.approver.alwaysAllow[allowKey(id, "run_command_background")] = struct{}{}
			type result struct {
				started bool
				err     error
			}
			finished := make(chan result, 1)
			go func() {
				started, err := s.RequestControlCommand(ctx, id, "echo control-test")
				finished <- result{started, err}
			}()
			req := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
			if !req.Once || !strings.Contains(req.Arguments, "echo control-test") || !strings.Contains(req.Arguments, "Shell") || req.SessionID != id {
				t.Fatal("missing one-time target")
			}
			if len(s.processManagerFor(id).List()) != 0 || !s.PendingInteractions(id).Approvals[0].Once {
				t.Fatal("unexpected launch before approval")
			}
			if err := s.ResolveApproval(ctx, req.RequestID, true, true, ""); err == nil {
				t.Fatal("permanent approval accepted")
			}
			if outcome == "disable" {
				prefs, err := s.sessionPreferences(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				// 新会话未保存规则，界面提交时会带上 resolveRules 展示的两项默认规则。
				prefs.Rules = []store.InstructionFile{{Kind: "global", Enabled: true}, {Kind: "project", Enabled: true}}
				prefs.DisabledTools = append(prefs.DisabledTools, "run_command_background")
				if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "stop" {
				err = s.Stop(id)
			} else {
				err = s.ResolveApproval(ctx, req.RequestID, outcome != "deny", false, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-finished:
				if got.started != (outcome == "allow") || (got.err != nil) != (outcome == "stop" || outcome == "disable") {
					t.Fatalf("unexpected result: %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("control request not released")
			}
			if s.IsRunning(id) || len(s.PendingInteractions(id).Approvals) != 0 {
				t.Fatal("leaked run or approval")
			}
			if _, ok := bus.last(events.NameAgentApprovalClosed); !ok {
				t.Fatal("missing close event")
			}
			audit, err := s.ListApprovals(ctx, id, 10)
			if err != nil {
				t.Fatal(err)
			}
			if outcome == "stop" {
				if len(audit) != 0 {
					t.Fatal("stopping a pending approval must not invent a decision")
				}
			} else if len(audit) != 1 || audit[0].Approved != (outcome != "deny") || audit[0].AlwaysAllow ||
				audit[0].RequestID != req.RequestID || audit[0].Arguments != req.Arguments || audit[0].ToolName != "run_command_background" {
				t.Fatal("missing or incomplete one-time approval audit")
			}
			manager := s.processManagerFor(id)
			list := manager.List()
			if outcome == "allow" {
				if len(list) != 1 {
					t.Fatal("expected one task")
				}
				task, err := manager.Wait(ctx, list[0].ID, 5*time.Second)
				if err != nil || task.Status != "success" || !strings.Contains(task.Output, "control-test") {
					t.Fatalf("task failed: %v %s", err, task.Status)
				}
			} else if len(list) != 0 {
				t.Fatal("launched without approval")
			}
			if msgs, err := s.ListMessages(ctx, id); err != nil || len(msgs) != 0 {
				t.Fatal("unexpected chat history", err)
			}
		})
	}
}
