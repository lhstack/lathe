package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

const activeTerminal = `{"data":[{"itemId":"cmd","processId":"1234"}]}`

type terminalFixture struct {
	*codexTerminals
	t *testing.T
	bytes.Buffer
}

func (f *terminalFixture) Close() error { return nil }

func newTerminalFixture(t *testing.T) *terminalFixture {
	t.Helper()
	items := newCodexItems(&turn{ctx: t.Context(), native: &CodexSession{Tool: func(events.Tool) error { return nil }}})
	f := &terminalFixture{t: t}
	f.codexTerminals = &codexTerminals{items: items, p: &process{in: f}, thread: "thread", turn: "turn", commands: map[string]*codexCommand{}}
	items.terminals = f.codexTerminals
	t.Cleanup(func() { f.check(f.close()) })
	return f
}

func (f *terminalFixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *terminalFixture) command(phase, id, fields string) {
	f.t.Helper()
	f.check(f.items.observe("item/"+phase, gjson.Parse(`{"item":{"id":"`+id+`","type":"commandExecution","command":"same",`+fields+`}}`)))
}

func (f *terminalFixture) probe() string {
	f.t.Helper()
	cmd := f.commands["cmd"]
	if cmd == nil || cmd.action != "" || cmd.rpc != "" {
		f.t.Fatal("not a new terminal")
	}
	cmd.deadline = time.Now().Add(-time.Second)
	f.check(f.tick())
	if cmd.rpc == "" || !strings.Contains(f.String(), "thread/backgroundTerminals/list") {
		f.t.Fatal("missing probe")
	}
	return cmd.rpc
}

func (f *terminalFixture) respond(id, result string) {
	f.t.Helper()
	f.check(f.response(gjson.Parse(fmt.Sprintf(`{"id":%q,"result":%s}`, id, result))))
}

func (f *terminalFixture) beginCancel() (string, <-chan error) {
	f.t.Helper()
	f.command("started", "cmd", `"processId":"1234"`)
	id := f.probe()
	f.respond(id, activeTerminal)
	if c := f.items.cards["cmd"].Codex; c == nil || c.Action != events.CodexCancel {
		f.t.Fatal("missing capability")
	}
	req := codexCancel{callID: "codex:turn:cmd", result: make(chan error, 1)}
	f.check(f.cancel(req))
	if f.commands["cmd"].rpc == id || f.items.cards["cmd"].Codex.Action != events.CodexCancelling {
		f.t.Fatal("missing fresh lookup")
	}
	f.respond(id, activeTerminal) // replaying the discovery must not satisfy the new lookup
	return f.commands["cmd"].rpc, req.result
}

func TestCodexTerminalNeedsMatchingLiveHandle(t *testing.T) {
	for _, process := range []string{"null", `0`, `"-1"`, `"001234"`, `"2147483648"`} {
		f := newTerminalFixture(t)
		f.command("started", "cmd", `"processId":`+process)
		if len(f.commands) != 0 || f.items.cards["cmd"].Codex.Action != events.CodexStopTurn {
			t.Fatalf("accepted process %s", process)
		}
	}
	f := newTerminalFixture(t)
	f.command("started", "cmd", `"processId":null`)
	f.check(f.items.observe("item/commandExecution/terminalInteraction", gjson.Parse(`{"itemId":"foreign","processId":"1234"}`)))
	if len(f.commands) != 0 {
		t.Fatal("unrelated stdin poll adopted an item")
	}
	f.check(f.items.observe("item/commandExecution/terminalInteraction", gjson.Parse(`{"itemId":"cmd","processId":"1234"}`)))
	id := f.probe()
	f.check(f.response(gjson.Parse(fmt.Sprintf(`{"id":%q,"error":{"code":-32601}}`, id))))
	if c := f.items.cards["cmd"].Codex; c == nil || c.Action != events.CodexStopTurn {
		t.Fatal("unsupported method offered cancel")
	}
}

func TestCodexTerminalAppearsDuringStdinPoll(t *testing.T) {
	f := newTerminalFixture(t)
	f.command("started", "cmd", `"processId":"1234"`)
	probe := f.probe()
	f.respond(probe, `{"data":[]}`)
	if f.items.cards["cmd"].Codex.Action != events.CodexStopTurn {
		t.Fatal("missing terminal allowed cancellation")
	}
	f.check(f.items.observe("item/commandExecution/terminalInteraction", gjson.Parse(`{"itemId":"cmd","processId":"1234"}`)))
	id := f.commands["cmd"].rpc
	if id == "" || id == probe {
		t.Fatal("missing new lookup")
	}
	f.respond(id, activeTerminal)
	if f.items.cards["cmd"].Codex.Action != events.CodexCancel || strings.Contains(f.String(), "terminate") {
		t.Fatal("stdin poll must discover but never terminate a command")
	}
}

func TestCodexTerminalEndWithdrawsOnlyPendingReview(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started, withdrawn := make(chan struct{}), make(chan struct{})
	worker := &turn{ctx: ctx, native: &CodexSession{
		Cancels: make(CodexCancels), Tool: func(events.Tool) error { return nil },
		Approve: func(review context.Context, _, _ string) (bool, error) {
			close(started)
			<-review.Done()
			close(withdrawn)
			return false, review.Err()
		},
	}}
	out := &terminalFixture{t: t}
	p := &process{frames: make(chan []byte, 4), in: out}
	done := make(chan error, 1)
	go func() { done <- worker.codexEvents(p, "thread", "turn") }()
	p.frames <- []byte(`{"method":"item/started","params":{"threadId":"thread","turnId":"turn","item":{"id":"cmd","type":"commandExecution"}}}`)
	p.frames <- []byte(`{"id":77,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread","turnId":"turn","itemId":"cmd","command":"fixture"}}`)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("review did not start")
	}
	p.frames <- []byte(`{"method":"item/completed","params":{"threadId":"thread","turnId":"turn","item":{"id":"cmd","type":"commandExecution","status":"failed"}}}`)
	select {
	case <-withdrawn:
	case <-ctx.Done():
		t.Fatal("ended command left a pending approval")
	}
	p.frames <- []byte(`{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"turn","status":"completed"}}}`)
	if err := <-done; err != nil || out.Len() != 0 {
		t.Fatalf("unexpected reply %q or error %v", out.String(), err)
	}
}

func TestCodexTerminalRejectsStaleLookup(t *testing.T) {
	for _, scenario := range []string{"missing", "wrong-item", "wrong-process", "ambiguous", "cycle", "expired", "exited", "reuse", "changed", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newTerminalFixture(t)
			id, result := f.beginCancel()
			switch scenario {
			case "missing":
				f.respond(id, `{"data":[]}`)
			case "wrong-item":
				f.respond(id, `{"data":[{"itemId":"other","processId":"1234","command":"same"}]}`)
			case "wrong-process":
				f.respond(id, `{"data":[{"itemId":"cmd","processId":"5678"}]}`)
			case "ambiguous":
				f.respond(id, `{"data":[{"itemId":"cmd","processId":"1234"}],"nextCursor":"more"}`)
				f.respond(f.commands["cmd"].rpc, `{"data":[{"itemId":"new","processId":"1234"}]}`)
			case "cycle":
				f.respond(id, `{"data":[],"nextCursor":"loop"}`)
				f.respond(f.commands["cmd"].rpc, `{"data":[],"nextCursor":"loop"}`)
			case "expired":
				f.commands["cmd"].deadline = time.Now().Add(-time.Second)
				f.check(f.tick())
			case "exited":
				f.command("completed", "cmd", `"status":"completed","exitCode":0`)
			case "reuse":
				f.command("started", "other", `"processId":"1234"`)
			case "changed":
				f.command("started", "cmd", `"processId":"5678"`)
			case "malformed":
				f.respond(id, `{"data":[{"itemId":"cmd","processId":1234}]}`)
			}
			f.respond(id, activeTerminal)
			if len(result) != 1 || <-result == nil {
				t.Fatal("stale request was not rejected")
			}
			if strings.Contains(f.String(), "terminate") || strings.Contains(f.String(), "interrupt") {
				t.Fatalf("unexpected action %s", f.String())
			}
			if card := f.items.cards["cmd"]; card.Status == "cancelled" || card.Codex != nil && card.Codex.Action != events.CodexStopTurn {
				t.Fatalf("bad state: %+v", card)
			}
		})
	}
}

func TestCodexTerminalRequiresBothConfirmations(t *testing.T) {
	for _, tc := range []struct{ name, response, end, want string }{
		{"confirmed", `{"terminated":true}`, `"status":"failed","exitCode":137`, "cancelled"},
		{"false", `{"terminated":false}`, `"status":"failed","exitCode":137`, "error"},
		{"invalid", `{"terminated":"true"}`, `"status":"failed"`, "error"},
		{"natural", `{"terminated":true}`, `"status":"completed","exitCode":0`, "ok"},
		{"different", `{"terminated":true}`, `"processId":"5678","status":"failed"`, "error"},
		{"no-ack", "", `"status":"failed"`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTerminalFixture(t)
			id, result := f.beginCancel()
			f.respond(id, activeTerminal)
			cmd := f.commands["cmd"]
			ack := cmd.rpc
			if ack == "" || strings.Count(f.String(), "thread/backgroundTerminals/terminate") != 1 {
				t.Fatal("missing or repeated terminate")
			}
			if tc.response != "" {
				f.respond(ack, tc.response)
				if cmd.confirmed && len(result) != 0 {
					t.Fatal("resolved without an item end")
				}
			}
			f.command("completed", "cmd", tc.end)
			if tc.response == "" {
				cmd.deadline = time.Now().Add(-time.Second)
				f.check(f.tick())
			}
			f.respond(ack, `{"terminated":true}`)
			if len(result) != 1 || (<-result == nil) != (tc.want == "cancelled") {
				t.Fatal("wrong RPC outcome")
			}
			if card := f.items.cards["cmd"]; card.Status != tc.want || card.Codex != nil {
				t.Fatalf("wrong command outcome: %+v", card)
			}
		})
	}
}
