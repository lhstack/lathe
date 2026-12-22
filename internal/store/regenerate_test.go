package store

import (
	"reflect"
	"strings"
	"testing"

	"lathe/internal/events"
)

func TestResetLastTurnIsAtomic(t *testing.T) {
	for _, role := range []string{"user", RoleTask} {
		t.Run(role, func(t *testing.T) {
			ctx, s := t.Context(), newTestStore(t)
			if _, err := s.CreateSession(ctx, Session{ID: "s"}); err != nil {
				t.Fatal(err)
			}
			search, fetch, image := int64(2), int64(3), int64(0)
			rows := []Message{
				{ID: "q", Role: "user", Content: "上一轮"},
				{ID: "a", Role: "assistant", Content: "原回答", Continued: true, PromptTokens: 100,
					ResponseCounters: ResponseCounters{WebSearchRequests: &search}},
				{ID: "head", Role: role, Content: "原始输入", Error: "首字前失败", Stopped: true, Continued: true,
					Searches:         []events.SearchRecord{{ID: "old", Status: "error"}},
					ResponseCounters: ResponseCounters{WebSearchRequests: &search, WebFetchRequests: &fetch, ImageSearchRequests: &image}},
			}
			if role == RoleTask {
				rows[2].Task = &events.TaskNotice{ID: "one", OriginID: "q", Kind: "command", Status: "failed"}
				rows = append(rows, Message{ID: "part", Role: RoleTaskResult, Content: "同批结果",
					Task: &events.TaskNotice{ID: "two", OriginID: "q", Kind: "subagent", Status: "success"}})
			} else {
				rows[2].Attachments = []Attachment{{ID: "img", Name: "示例.png", Path: "files/img.png", MimeType: "image/png", Bytes: 42}}
			}
			keep := len(rows)
			rows = append(rows, Message{ID: "guide", Role: RoleSteer, Content: "失败收尾时追加的引导"})
			for i := range rows {
				rows[i].SessionID = "s"
			}
			if _, err := s.AppendTurnBatch(ctx, rows, 0); err != nil {
				t.Fatal(err)
			}
			before, err := s.ListMessages(ctx, "s")
			if err != nil || len(before) != len(rows) {
				t.Fatalf("seed history: %+v, %v", before, err)
			}
			reset := func() error { return s.ResetLastTurn(ctx, "s", before[2].Seq, before[keep-1].Seq) }
			// 强制第二次写入失败；已删除的引导和轮首的完整旧结局都要恢复。
			if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_reset BEFORE UPDATE OF error ON messages
				WHEN OLD.id = 'head' BEGIN SELECT RAISE(ABORT, 'reset rejected'); END`); err != nil {
				t.Fatal(err)
			}
			if err := reset(); err == nil || !strings.Contains(err.Error(), "reset rejected") {
				t.Fatalf("expected trigger failure, got %v", err)
			}
			if got, err := s.ListMessages(ctx, "s"); err != nil || !reflect.DeepEqual(got, before) {
				t.Fatalf("history changed on rollback: %+v, %v", got, err)
			}
			if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_reset`); err != nil {
				t.Fatal(err)
			}
			if err := reset(); err != nil {
				t.Fatal(err)
			}
			want := before[:keep]
			want[2].Stopped, want[2].Continued, want[2].Error = false, false, ""
			want[2].Searches, want[2].ResponseCounters = nil, ResponseCounters{}
			if got, err := s.ListMessages(ctx, "s"); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("unexpected reset: got %+v, want %+v, %v", got, want, err)
			}
		})
	}
}

func TestResetLastTurnRejectsChangedOrSummarizedTurn(t *testing.T) {
	ctx, s := t.Context(), newTestStore(t)
	if _, err := s.CreateSession(ctx, Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "q", Role: "user"}, {SessionID: "s", ID: "a", Role: "assistant"},
		{SessionID: "s", ID: "task", Role: RoleTask, Error: "旧错误"}, {SessionID: "s", ID: "part", Role: RoleTaskResult},
		{SessionID: "s", ID: "guide", Role: RoleSteer},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.ListMessages(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResetLastTurn(ctx, "s", 1, 1); err == nil {
		t.Fatal("accepted a stale turn before a newer task")
	}
	state, err := s.MarkAutoSummary(ctx, "s", "交接", SummaryPrefix{TurnSeq: 3, PendingSeq: 5})
	if err != nil || state.CoveredUntil() != 4 {
		t.Fatalf("summary: %+v, %v", state, err)
	}
	// 普通裁剪可以保留到摘要边界，重做还会改写已被覆盖的轮首，必须拒绝。
	if err := s.ResetLastTurn(ctx, "s", 3, 4); err == nil {
		t.Fatal("reset a summarized task")
	}
	if got, err := s.ListMessages(ctx, "s"); err != nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("history changed on rejection: %+v, %v", got, err)
	}
	if err := s.DeleteMessagesAfter(ctx, "s", 4); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListMessages(ctx, "s"); err != nil || !reflect.DeepEqual(got, before[:4]) {
		t.Fatalf("ordinary truncation changed the retained prefix: %+v, %v", got, err)
	}
}
