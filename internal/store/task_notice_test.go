package store

import (
	"reflect"
	"testing"

	"lathe/internal/events"
)

func TestListMessagesPageCountsOnlyUserQuestions(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, m := seedProvider(t, s)
	if _, err := s.CreateSession(ctx, Session{ID: "s", ProviderID: p, ModelID: m}); err != nil {
		t.Fatal(err)
	}
	rows := []Message{
		{ID: "q1", Role: "user"}, {ID: "a1", Role: "assistant"},
		{ID: "q2", Role: "user"}, {ID: "guide", Role: RoleSteer}, {ID: "a2", Role: "assistant"},
		{ID: "cmd", Role: RoleTask, Task: &events.TaskNotice{ID: "c", Kind: "command", Status: "success"}},
		{ID: "inline", Role: RoleTaskResult, Task: &events.TaskNotice{ID: "i", Kind: "command", Status: "failed"}},
		{ID: "output", Role: "assistant"},
		{ID: "agent", Role: RoleTask, Task: &events.TaskNotice{ID: "r", Kind: "subagent", Status: "success"}},
		{ID: "review", Role: "assistant"}, {ID: "q3", Role: "user"},
	}
	for i := range rows {
		rows[i].SessionID = "s"
		rows[i], err = s.AppendMessage(ctx, rows[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(before int64, start, end, earlier int) int64 {
		t.Helper()
		page, err := s.ListMessagesPage(ctx, "s", before, 1)
		if err != nil || page.EarlierTurns != earlier || page.HasMore != (earlier > 0) || page.NextBeforeSeq != rows[start].Seq || len(page.Messages) != end-start {
			t.Fatalf("before=%d: page=%+v err=%v", before, page, err)
		}
		for i, row := range page.Messages {
			if row.ID != rows[start+i].ID {
				t.Fatalf("before=%d: row %d = %q, want %q", before, i, row.ID, rows[start+i].ID)
			}
		}
		return page.NextBeforeSeq
	}
	cursor := check(0, 10, 11, 2)
	cursor = check(cursor, 2, 10, 1)
	check(cursor, 0, 2, 0)
	// 旧游标落在引导、任务或回复上，都不能只返回该轮的前半部分。
	for _, row := range rows[3:10] {
		check(row.Seq, 0, 2, 0)
	}
}

func TestTaskBatchRollbackKeepsPreviousTurn(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, m := seedProvider(t, s)
	if _, err := s.CreateSession(ctx, Session{ID: "s", ProviderID: p, ModelID: m}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendMessage(ctx, Message{ID: "q", SessionID: "s", Role: "user", Content: "检查"}); err != nil {
		t.Fatal(err)
	}
	answer, err := s.AppendMessage(ctx, Message{ID: "a", SessionID: "s", Role: "assistant", Content: "等待结果"})
	if err != nil {
		t.Fatal(err)
	}
	// 让第二条与已有主键冲突，验证首条结果和接续标记在同一事务中回滚。
	batch := []Message{
		{ID: "notice", SessionID: "s", Role: RoleTask, Task: &events.TaskNotice{ID: "one", OriginID: "q", Kind: "command", Status: "success"}},
		{ID: "a", SessionID: "s", Role: RoleTaskResult, Task: &events.TaskNotice{ID: "two", OriginID: "q", Kind: "subagent", Status: "success"}},
	}
	if stored, err := s.AppendTurnBatch(ctx, batch, answer.Seq); err == nil || len(stored) != 0 {
		t.Fatalf("expected a failed batch, got %d rows, err=%v", len(stored), err)
	}
	rows, err := s.ListMessages(ctx, "s")
	if err != nil || len(rows) != 2 || rows[1].Continued {
		t.Fatalf("partial commit: rows=%d err=%v", len(rows), err)
	}
	batch[1].ID = "result"
	if _, err := s.AppendTurnBatch(ctx, batch, answer.Seq); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListMessages(ctx, "s")
	if err != nil || len(rows) != 4 || !rows[1].Continued || rows[2].ID != "notice" || rows[3].ID != "result" || rows[3].Role != RoleTaskResult {
		t.Fatalf("incorrect retry: rows=%d err=%v", len(rows), err)
	}
}

// 通知在重做、压缩和删除时是独立执行入口，分页时不是独立的用户轮次。
func TestTaskNoticeIsIndependentTurn(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, m := seedProvider(t, s)
	if _, err := s.CreateSession(ctx, Session{ID: "s", ProviderID: p, ModelID: m}); err != nil {
		t.Fatal(err)
	}
	// 模拟已有旧库，扩列不能丢掉历史。
	for _, row := range []Message{{ID: "q", Role: "user"}, {ID: "a", Role: "assistant", Content: "已启动"}} {
		row.SessionID = "s"
		if _, err := s.AppendMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("ALTER TABLE messages DROP COLUMN task_notice"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	exit := 7
	task := &events.TaskNotice{ID: "cmd1", OriginID: "q", Kind: "command", Name: "exit 7", Status: "failed", ExitCode: &exit, StartedAt: 10, FinishedAt: 20}
	msg, err := s.AppendMessage(ctx, Message{ID: "notice", Role: RoleTask, SessionID: "s", Task: task, Content: "failed"})
	if err != nil {
		t.Fatal(err)
	}
	if boundary, err := s.MarkSummarized(ctx, "s", "第一轮"); err != nil || boundary != 2 {
		t.Fatalf("unfinished notice must remain in replay: %v %v", boundary, err)
	}
	if err := s.SetEmptyTurnOutcome(ctx, "s", msg.Seq, false, false, "离线"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if summary, err := s.LoadSummary(ctx, "s"); err != nil || summary.SummarizedUntil != 2 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	page, err := s.ListMessagesPage(ctx, "s", 0, 1)
	if err != nil || page.HasMore || page.EarlierTurns != 0 || len(page.Messages) != 3 || page.Messages[0].ID != "q" || !reflect.DeepEqual(page.Messages[2].Task, task) || page.Messages[2].Error != "离线" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	if err := s.SetEmptyTurnOutcome(ctx, "s", msg.Seq, false, false, ""); err != nil {
		t.Fatal(err)
	}
	answer, err := s.AppendMessage(ctx, Message{ID: "reply", Role: "assistant", SessionID: "s", Content: "分析"})
	if err != nil {
		t.Fatal(err)
	}
	branch, err := s.BranchSession(ctx, "s", "b", "分支", answer.Seq)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListMessages(ctx, branch.ID)
	if err != nil || len(rows) != 4 || rows[0].ID == task.OriginID || rows[2].Role != RoleTask || rows[2].ID == "notice" {
		t.Fatalf("bad branch: %+v %v", rows, err)
	}
	want := *task
	want.OriginID = rows[0].ID
	if !reflect.DeepEqual(rows[2].Task, &want) || rows[2].Content != msg.Content {
		t.Fatalf("branch notice = %+v, want %+v with original output", rows[2], want)
	}
	if n, err := s.DeleteMessage(ctx, "s", answer.ID); err != nil || n != 2 {
		t.Fatalf("delete=%d err=%v", n, err)
	}
	if n, err := s.DeleteMessage(ctx, branch.ID, rows[2].ID); err != nil || n != 2 {
		t.Fatalf("delete branch=%d err=%v", n, err)
	}
	if rows, err := s.ListMessages(ctx, "s"); err != nil || len(rows) != 2 || rows[1].ID != "a" || rows[1].Task != nil {
		t.Fatalf("original turn damaged: %+v %v", rows, err)
	}
}
