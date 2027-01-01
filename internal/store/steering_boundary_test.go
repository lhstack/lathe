package store

import (
	"testing"

	"lathe/internal/events"
)

func TestSteeringBoundaryUpgradeReopenBranch(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := Open(dir)
	check(err)
	_, err = db.CreateSession(ctx, Session{ID: "s", Title: "追加"})
	check(err)
	_, err = db.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "u", Role: "user", Content: "开始"},
		{SessionID: "s", ID: "old", Role: RoleSteer, Content: "旧追加"},
	}, 0)
	check(err)
	// 仅在隔离的临时库模拟旧结构。
	_, err = db.db.ExecContext(ctx, "ALTER TABLE messages DROP COLUMN steering_before")
	check(err)
	check(db.Close())
	db, err = Open(dir)
	check(err)
	want := events.SteeringBoundary{Content: 4, Reasoning: 2, Tools: 1, Searches: 2}
	saved, err := db.AppendTurnBatch(ctx, []Message{
		{SessionID: "s", ID: "early", Role: RoleSteer, Content: "流开始", SteeringBefore: &events.SteeringBoundary{}},
		{SessionID: "s", ID: "guide", Role: RoleSteer, Content: "中间", SteeringBefore: &want},
		{SessionID: "s", ID: "a", Role: "assistant", Content: "开头🧩结尾"},
	}, 0)
	check(err)
	_, err = db.BranchSession(ctx, "s", "fork", "分支", saved[2].Seq)
	check(err)
	check(db.Close())
	db, err = Open(dir)
	check(err)
	defer db.Close()
	for _, id := range []string{"s", "fork"} {
		page, err := db.ListMessagesPage(ctx, id, 0, 1)
		check(err)
		rows := page.Messages
		if len(rows) != 5 || rows[1].SteeringBefore != nil || rows[2].SteeringBefore == nil || *rows[2].SteeringBefore != (events.SteeringBoundary{}) || rows[3].SteeringBefore == nil || *rows[3].SteeringBefore != want || rows[4].SteeringBefore != nil {
			t.Fatalf("%s lost a boundary: %+v", id, rows)
		}
	}
}
