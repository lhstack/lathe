package store

import (
	"context"
	"testing"
)

func TestSummaryPrefixLifecycle(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	if _, err := s.CreateSession(ctx, Session{ID: "s", Title: "source"}); err != nil {
		t.Fatal(err)
	}
	appendRow := func(m Message) int64 {
		t.Helper()
		m.SessionID = "s"
		row, err := s.AppendMessage(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return row.Seq
	}
	appendRow(Message{ID: "u", Role: "user"})
	appendRow(Message{ID: "a", Role: "assistant", Content: "early"})
	if _, err := s.MarkSummarized(ctx, "s", "old"); err != nil {
		t.Fatal(err)
	}
	// 在临时库模拟升级，旧摘要不能因新列默认为 0 而重复回放或被向前推。
	if _, err := s.db.Exec(`ALTER TABLE sessions DROP COLUMN summary_through; ALTER TABLE messages DROP COLUMN context_tokens`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if state, err := s.LoadSummary(ctx, "s"); err != nil || state.Summary != "old" || state.CoveredUntil() != 2 {
		t.Fatalf("old summary=%+v err=%v", state, err)
	}
	// 非连续 seq，两个批次复用相同调用 ID；候选生成后的回答不能被 MAX(seq) 吞掉。
	q := appendRow(Message{ID: "q", Role: "user", Seq: 6})
	call := []ToolCall{{ID: "c", Name: "read", Arguments: "{}"}}
	appendRow(Message{ID: "ask", Role: "assistant", ToolCalls: call, PromptTokens: 400})
	first := appendRow(Message{ID: "tool", Role: "tool", ToolCallID: "c", Content: "old result"})
	prefix := SummaryPrefix{TurnSeq: q, PendingSeq: q, ToolSeq: first}
	if _, err := s.MarkAutoSummary(ctx, "s", "first", prefix); err != nil {
		t.Fatal(err)
	}
	appendRow(Message{ID: "ask2", Role: "assistant", ToolCalls: call})
	prefix.ToolSeq = appendRow(Message{ID: "tool2", Role: "tool", ToolCallID: "c", Content: "other result"})
	anchor := 123
	last := appendRow(Message{ID: "answer", Role: "assistant", Content: "final", ContextTokens: &anchor})
	state, err := s.MarkAutoSummary(ctx, "s", "second", prefix)
	if err != nil || state.SummarizedUntil != 2 || state.CoveredUntil() != last-1 {
		t.Fatalf("wrong prefix: %+v %v", state, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.MarkAutoSummary(canceled, "s", "discard", prefix); err == nil {
		t.Fatal("canceled summary committed")
	}
	if _, err := s.MarkSummarySnapshot(ctx, "s", "incorrect", first); err == nil {
		t.Fatal("accepted a stale snapshot after the final answer")
	}
	if err := s.DeleteMessagesAfter(ctx, "s", q); err == nil {
		t.Fatal("truncated through an active handoff")
	}
	prefix.ToolSeq = last + 100
	if _, err := s.MarkAutoSummary(ctx, "s", "future", prefix); err == nil {
		t.Fatal("accepted a non-existent result as prefix")
	}
	prefix.ToolSeq = first
	if _, err := s.MarkAutoSummary(ctx, "s", "stale", prefix); err == nil {
		t.Fatal("older prefix overwrote new summary")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if got, err := s.LoadSummary(ctx, "s"); err != nil || got != state {
		t.Fatalf("reopen: %+v %v", got, err)
	}
	rows, err := s.ListMessagesAfter(ctx, "s", state.CoveredUntil())
	if err != nil || len(rows) != 1 || rows[0].Content != "final" || rows[0].ContextTokens == nil || *rows[0].ContextTokens != anchor {
		t.Fatalf("lost final/anchor: %+v %v", rows, err)
	}
	if _, err := s.BranchSession(ctx, "s", "full", "full", last); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadSummary(ctx, "full"); err != nil || got.SummarizedUntil != 2 || got.CoveredUntil() != 7 || got.Summary != "second" {
		t.Fatalf("wrong remapped summary: %+v %v", got, err)
	}
	if _, err := s.BranchSession(ctx, "s", "partial", "partial", first-1); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadSummary(ctx, "partial"); err != nil || got != (SessionSummary{}) {
		t.Fatalf("branch includes later summary: %+v %v", got, err)
	}
	if rows, err := s.ListMessages(ctx, "partial"); err != nil || len(rows) != 5 || rows[4].Content != "old result" || rows[3].ContextTokens == nil || *rows[3].ContextTokens != 0 {
		t.Fatalf("branch cut a pair or kept an unrelated anchor: %+v %v", rows, err)
	}
	if _, err := s.DeleteMessage(ctx, "s", "answer"); err != nil {
		t.Fatal(err)
	}
	if seq := appendRow(Message{ID: "next", Role: "user"}); seq <= state.CoveredUntil() {
		t.Fatalf("deleted seq reused inside handoff: %d", seq)
	}
	if _, err := s.ClearMessages(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadSummary(ctx, "s"); err != nil || got != (SessionSummary{}) {
		t.Fatalf("clear: %+v %v", got, err)
	}
	if appendRow(Message{ID: "again", Role: "user"}) != 1 {
		t.Fatal("clear left the context boundary behind")
	}
}

func TestSummaryPendingInputsAndDeleteAnchor(t *testing.T) {
	ctx, s := t.Context(), newTestStore(t)
	if _, err := s.CreateSession(ctx, Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "u", Role: "user"}, {SessionID: "s", ID: "a", Role: "assistant"},
		{SessionID: "s", ID: "task", Role: RoleTask}, {SessionID: "s", ID: "part", Role: RoleTaskResult},
		{SessionID: "s", ID: "answer", Role: "assistant"}, {SessionID: "s", ID: "steer", Role: RoleSteer},
		{SessionID: "s", ID: "after", Role: "assistant", PromptTokens: 50},
		{SessionID: "s", ID: "q", Role: "user"}, {SessionID: "s", ID: "final", Role: "assistant", PromptTokens: 100},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	prefix := SummaryPrefix{TurnSeq: 3, PendingSeq: 3}
	if state, err := s.MarkAutoSummary(ctx, "s", "pre", prefix); err != nil || state.CoveredUntil() != 2 {
		t.Fatalf("pending task split: %+v %v", state, err)
	}
	prefix.PendingSeq = 6
	if state, err := s.MarkAutoSummary(ctx, "s", "mid", prefix); err != nil || state.SummarizedUntil != 2 || state.CoveredUntil() != 5 {
		t.Fatalf("pending steer lost: %+v %v", state, err)
	}
	if _, err := s.DeleteMessage(ctx, "s", "a"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ListMessagesAfter(ctx, "s", 5); err != nil || len(rows) != 4 || rows[3].ContextTokens != nil {
		t.Fatal("deleting hidden history invalidated a good anchor")
	}
	if _, err := s.DeleteMessage(ctx, "s", "steer"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ListMessagesAfter(ctx, "s", 5); err != nil || len(rows) != 2 || rows[1].ContextTokens == nil || *rows[1].ContextTokens != 0 || rows[1].PromptTokens != 100 {
		t.Fatalf("deleted visible history retained a stale anchor or changed billing: %+v %v", rows, err)
	}
}

func TestAutoSummaryRequiresIntactPrefix(t *testing.T) {
	ctx, s := t.Context(), newTestStore(t)
	if _, err := s.CreateSession(ctx, Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "q", Role: "user"},
		{SessionID: "s", ID: "ask", Role: "assistant", ToolCalls: []ToolCall{{ID: "a"}, {ID: "b"}}},
		{SessionID: "s", ID: "first", Role: "tool", ToolCallID: "a"},
		{SessionID: "s", ID: "second", Role: "tool", ToolCallID: "b"},
		{SessionID: "s", ID: "answer", Role: "assistant", Content: "done"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	prefix := SummaryPrefix{TurnSeq: 1, PendingSeq: 1, ToolSeq: 3}
	if _, err := s.MarkAutoSummary(ctx, "s", "partial", prefix); err == nil {
		t.Error("accepted a prefix that splits one tool batch")
	}
	if seq, err := s.MarkSummarySnapshot(ctx, "s", "whole", 5); err != nil || seq != 5 {
		t.Fatalf("whole snapshot: %d %v", seq, err)
	}
	prefix.ToolSeq = 4
	if _, err := s.MarkAutoSummary(ctx, "s", "stale", prefix); err == nil {
		t.Error("an older tool prefix borrowed the newer whole-turn boundary")
	}
	if state, err := s.LoadSummary(ctx, "s"); err != nil || state.Summary != "whole" || state.CoveredUntil() != 5 {
		t.Fatalf("snapshot was overwritten: %+v %v", state, err)
	}
	// 回合末压缩后仍可在原轮内引导，不能只看旧的 TurnSeq 就拒绝新批次。
	_, err = s.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "guide", Role: RoleSteer},
		{SessionID: "s", ID: "ask-again", Role: "assistant", ToolCalls: []ToolCall{{ID: "a"}}},
		{SessionID: "s", ID: "third", Role: "tool", ToolCallID: "a"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	prefix.PendingSeq, prefix.ToolSeq = 6, 8
	if state, err := s.MarkAutoSummary(ctx, "s", "fresh", prefix); err != nil || state.SummarizedUntil != 5 || state.CoveredUntil() != 8 {
		t.Fatalf("fresh steering summary: %+v %v", state, err)
	}
}
