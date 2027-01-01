package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestScheduleRoundTripPagesRevisionAndRecovery(t *testing.T) {
	ctx, db := t.Context(), newTestStore(t)
	var task ScheduledTask
	for i := range 12 {
		var err error
		task, err = db.SaveSchedule(ctx, ScheduledTask{Type: "script", Name: fmt.Sprintf("Task%02d", i), Enabled: true, NextAt: 100, Config: ScheduleDefinition{Trigger: ScheduleTrigger{Kind: "interval", Seconds: 60}, Script: "printf ok", Env: map[string]string{"A": "not-in-snapshot"}, Targets: []ScheduleTarget{{ID: "control"}}}}, int64(i))
		if err != nil {
			t.Fatal(err)
		}
	}
	found, err := db.Schedule(ctx, task.ID)
	if err != nil || found.Config.Script != "printf ok" || found.Config.Env["A"] != "not-in-snapshot" {
		t.Fatalf("roundtrip: %+v %v", found, err)
	}
	page, err := db.ListSchedules(ctx, "task", "script", 2, 10)
	if err != nil || page.Total != 12 || len(page.Items) != 2 || page.Items[0].Name != "Task01" || page.Items[0].TargetCount != 1 {
		t.Fatalf("page %+v: %v", page, err)
	}
	if _, err := db.ListSchedules(ctx, "", "", 0, 10); err == nil {
		t.Fatal("accepted invalid page")
	}
	stale := task
	task, err = db.SaveSchedule(ctx, task, 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSchedule(ctx, stale, 21); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("stale revision: %v", err)
	}
	r, err := db.ClaimSchedule(ctx, task, "timer", "one", 100, 60100, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimSchedule(ctx, task, "timer", "two", 100, 60100, ""); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("duplicated tick: %v", err)
	}
	task.NextAt = 60100
	skip, err := db.ClaimSchedule(ctx, task, "timer", "two", 60100, 120100, "")
	if err != nil || skip.Run.Status != "skipped" {
		t.Fatalf("overlap: %+v %v", skip, err)
	}
	if err := db.ArchiveSchedule(ctx, task.ID, task.Revision); err == nil {
		t.Fatal("archived running task")
	}
	if err := db.RenewScheduleRuns(ctx, "two", 121000); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.ScheduleRun(ctx, r.Run.ID)
	if err != nil || recovered.Run.Status != "interrupted" || recovered.Snapshot.Config.Env != nil {
		t.Fatalf("lease recovery: %+v %v", recovered, err)
	}
	if err := db.FinishSchedule(ctx, r); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("late owner committed: %v", err)
	}
	for i := range 10 {
		r, err := db.ClaimSchedule(ctx, task, "manual", "one", int64(200000+i), 0, "")
		if err != nil {
			t.Fatal(err)
		}
		r.Run.Status = "succeeded"
		r.Run.FinishedAt = r.Run.StartedAt + 1
		r.Output.Text = "saved"
		if err := db.FinishSchedule(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.ArchiveSchedule(ctx, task.ID, task.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Schedule(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("archived still selectable")
	}
	history, err := db.ListScheduleRuns(ctx, task.ID, 2, 10)
	if err != nil || history.Total != 12 || len(history.Items) != 2 || history.Items[1].ID != r.Run.ID {
		t.Fatalf("history: %+v %v", history, err)
	}
}

func TestScheduleInterruptedWriteReleasesOnlyOwnedRun(t *testing.T) {
	ctx, db := t.Context(), newTestStore(t)
	task, err := db.SaveSchedule(ctx, ScheduledTask{Name: "report", Type: "llm"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	r, err := db.ClaimSchedule(ctx, task, "manual", "owner", 2, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	// A duplicate delivery key forces the result transaction to roll back.
	r.Run.Status, r.Run.FinishedAt = "succeeded", 3
	r.Deliveries = []ScheduleDelivery{{ID: "dup", Target: "one", Status: "pending"}, {ID: "dup", Target: "two", Status: "pending"}}
	if err := db.FinishSchedule(ctx, r); err == nil {
		t.Fatal("invalid delivery batch committed")
	}
	if err := db.InterruptSchedule(ctx, r.Run.ID, "other", 4); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("non-owner released run: %v", err)
	}
	if err := db.InterruptSchedule(ctx, r.Run.ID, "owner", 4); err != nil {
		t.Fatal(err)
	}
	saved, err := db.ScheduleRun(ctx, r.Run.ID)
	if err != nil || saved.Run.Status != "interrupted" || saved.Run.FinishedAt != 4 || saved.Error == "" || len(saved.Deliveries) != 0 {
		t.Fatalf("partial write or missing interruption: %+v %v", saved, err)
	}
	if _, err := db.ClaimSchedule(ctx, task, "manual", "owner", 5, 0, ""); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleDeliveryRecoveryAndTransaction(t *testing.T) {
	ctx, db := t.Context(), newTestStore(t)
	session, err := db.CreateSession(ctx, Session{ID: "dest", Title: "target"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.SaveSchedule(ctx, ScheduledTask{Name: "task"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	r, err := db.ClaimSchedule(ctx, task, "manual", "offline", 1000, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	r.Run.FinishedAt = 1001
	r.Run.Status = "succeeded"
	r.Deliveries = []ScheduleDelivery{{ID: "first", Target: session.ID, Status: "sending"}, {ID: "second", Target: "control", Status: "accepted"}, {ID: "third", Target: "other", Status: "pending"}}
	if err := db.FinishSchedule(ctx, r); err != nil {
		t.Fatal(err)
	}
	m := Message{ID: "input", SessionID: session.ID, Role: "user", Content: "result", ScheduleDeliveryID: "second"}
	if _, err := db.AppendAfterTurn(ctx, m, 0); err == nil {
		t.Fatal("committed wrong destination")
	}
	m.ScheduleDeliveryID = "first"
	if _, err := db.AppendAfterTurn(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	m.ID = "duplicate"
	if _, err := db.AppendAfterTurn(ctx, m, 0); err == nil {
		t.Fatal("delivered twice")
	}
	msgs, err := db.ListMessages(ctx, session.ID)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("rollback: %+v %v", msgs, err)
	}
	if err = db.RenewScheduleRuns(ctx, "replacement", 123000); err != nil {
		t.Fatal(err)
	}
	detail, err := db.ScheduleRun(ctx, r.Run.ID)
	if err != nil || detail.Run.Pending != 0 || detail.Run.Failed != 2 || detail.Run.Status != "succeeded" || detail.Deliveries[0].Status != "started" || detail.Deliveries[1].Status != "unknown" || detail.Deliveries[2].Status != "failed" {
		t.Fatalf("receipts: %+v %v", detail, err)
	}
}

func TestScheduleLegacyColumns(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "agent.db")))
	if err != nil {
		t.Fatal(err)
	}
	legacy := strings.NewReplacer("schedule_sources TEXT NOT NULL DEFAULT '',", "", "schedule_sources TEXT NOT NULL DEFAULT '[]',", "", "owner TEXT NOT NULL DEFAULT '',\n UNIQUE (run_id,target)", "UNIQUE (run_id,target)").Replace(schema)
	if strings.Contains(legacy, "schedule_sources") {
		t.Fatal("invalid legacy fixture")
	}
	if _, err = old.ExecContext(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err = old.ExecContext(ctx, `INSERT INTO control_turns(id,epoch,question,status,created) VALUES('original',1,'before','ok',1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.ControlRecords(ctx, 0, 10, false)
	if err != nil || len(rows) != 1 || rows[0].Question != "before" || len(rows[0].ScheduleSources) != 0 {
		t.Fatal(rows, err)
	}
	for _, item := range []struct{ table, column string }{{"messages", "schedule_sources"}, {"control_turns", "schedule_sources"}, {"schedule_deliveries", "owner"}} {
		var n int
		if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, item.table, item.column).Scan(&n); err != nil || n != 1 {
			t.Fatal(item, n, err)
		}
	}
}
