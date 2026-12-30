package store

import (
	"testing"

	"lathe/internal/events"
)

func TestCodexAccountingAndCheckpoints(t *testing.T) {
	ctx := t.Context()
	db := newTestStore(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := db.CreateSession(ctx, Session{ID: "source", Title: "fixture"})
	check(err)
	add := func(session, id, role string) Message {
		t.Helper()
		m, err := db.AppendMessage(ctx, Message{SessionID: session, ID: id, Role: role, Content: id})
		check(err)
		return m
	}
	first := add("source", "one", "user")
	b := CodexBinding{ThreadID: "parent", TurnID: "t1", FirstTurnID: "t1", Fingerprint: "shape"}
	check(db.BindCodexTurn(ctx, first, b))
	full := events.CodexTokens{Input: 91, Output: 9, Total: 100, Cached: 18, CacheWrite: 22, Reasoning: 5}
	// Simulate the exact failure between updating the input and committing the cursor.
	_, err = db.db.ExecContext(ctx, `CREATE TRIGGER reject_cursor BEFORE UPDATE ON session_extras WHEN NEW.kind='codex:head:one' BEGIN SELECT RAISE(ABORT,'fixture'); END`)
	check(err)
	if _, _, err = db.SettleCodex(ctx, first, b, full, 100, 1000); err == nil {
		t.Fatal("write failure hidden")
	}
	got, err := db.UsageTotals(ctx, "source")
	check(err)
	if got.PromptTokens != 0 {
		t.Fatal("transaction leaked a charge")
	}
	_, err = db.db.ExecContext(ctx, `DROP TRIGGER reject_cursor`)
	check(err)
	b1, delta, err := db.SettleCodex(ctx, first, b, full, 100, 1000)
	check(err)
	if delta != full || b1.Reasoning != 5 {
		t.Fatalf("bad first delta: %+v", delta)
	}
	_, delta, err = db.SettleCodex(ctx, first, b, full, 100, 1000)
	check(err)
	if delta != (events.CodexTokens{}) {
		t.Fatal("duplicate charge with old in-memory cursor")
	}
	if _, _, err := db.SettleCodex(ctx, first, b, events.CodexTokens{}, 0, 0); err == nil {
		t.Fatal("accepted counter regression")
	}
	check(db.SetEmptyTurnOutcome(ctx, "source", 1, true, false, ""))
	check(db.SaveCodexCards(ctx, first, []events.Tool{{CallID: "codex:t1:id", ToolName: "codex_command", SessionID: "source", UserSeq: first.Seq, Status: "interrupted"}}))
	page, err := db.ListMessagesPage(ctx, "source", 0, 5)
	check(err)
	if len(page.Messages) != 1 || len(page.Messages[0].NativeItems) != 1 || len(page.Messages[0].ToolCalls) != 0 || !page.Messages[0].Stopped {
		t.Fatal("native history not recovered")
	}
	second := add("source", "two", RoleTask)
	b2, err := db.CodexCheckpoint(ctx, second, true)
	check(err)
	if b2.Total != full || b2.FirstTurnID != "" {
		t.Fatalf("bad inherited checkpoint: %+v", b2)
	}
	b2.TurnID, b2.FirstTurnID, b2.Before = "t2", "t2", b2.Total
	check(db.BindCodexTurn(ctx, second, b2))
	more := full
	more.Input += 10
	more.Output += 2
	more.Total += 12
	b2, delta, err = db.SettleCodex(ctx, second, b2, more, 12, 0)
	check(err)
	if delta.Input != 10 || delta.Output != 2 || delta.Cached != 0 || b2.Window != 1000 {
		t.Fatalf("second delta %+v", delta)
	}
	got, err = db.UsageTotals(ctx, "source")
	check(err)
	if got.PromptTokens != 101 || got.CompletionTokens != 11 || got.CachedTokens != 18 || got.CacheWriteTokens == nil || *got.CacheWriteTokens != 22 || got.WebSearchRequests != nil {
		t.Fatalf("totals: %+v", got)
	}
	session, err := db.GetSession(ctx, "source")
	check(err)
	if session.ContextUsed != 12 {
		t.Fatalf("context = %d, want last request", session.ContextUsed)
	}
	_ = add("source", "response", "assistant")
	_, err = db.BranchSession(ctx, "source", "fork", "fork", first.Seq)
	check(err)
	rows, err := db.ListMessages(ctx, "fork")
	check(err)
	if len(rows) != 1 || len(rows[0].NativeItems) != 1 || rows[0].NativeItems[0].SessionID != "fork" {
		t.Fatal("branch display lost")
	}
	forkInput := add("fork", "branch-input", "user")
	branch, err := db.CodexCheckpoint(ctx, forkInput, true)
	check(err)
	if branch.ForkThrough != "t1" || branch.Total != full {
		t.Fatalf("fork %+v", branch)
	}
	branch.ForkThrough, branch.ThreadID, branch.FirstTurnID, branch.TurnID = "", "forked", "t3", "t3"
	check(db.BindCodexTurn(ctx, forkInput, branch))
	_, delta, err = db.SettleCodex(ctx, forkInput, branch, more, 12, 1000)
	check(err)
	if delta.Total != 12 {
		t.Fatalf("charged parent usage %+v", delta)
	}
	got, err = db.UsageTotalsAll(ctx)
	check(err)
	if got.PromptTokens != 111 || got.CompletionTokens != 13 {
		t.Fatalf("all = %+v", got)
	}
	check(db.ResetLastTurn(ctx, "source", second.Seq, second.Seq))
	redo, err := db.CodexCheckpoint(ctx, second, false)
	check(err)
	if redo.ForkBefore != "t2" || redo.Total != full || redo.ForkThrough != "" {
		t.Fatalf("bad reset %+v", redo)
	}
	if _, _, err := db.SettleCodex(ctx, second, b2, more, 12, 0); err == nil {
		t.Fatal("stale callback accepted")
	}
	_, err = db.DeleteMessage(ctx, "source", first.ID)
	check(err)
	after, err := db.CodexCheckpoint(ctx, second, false)
	check(err)
	if after.ThreadID != "" {
		t.Fatal("resurrected deleted history")
	}
	_, err = db.ClearMessages(ctx, "fork")
	check(err)
	after, err = db.CodexCheckpoint(ctx, forkInput, false)
	check(err)
	if after.ThreadID != "" {
		t.Fatal("clear did not clear checkpoint")
	}
}
