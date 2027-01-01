package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestControlAttachmentIndexUpgradeAndScope(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 仅在空的测试夹具模拟已有 control_turns、尚无附件索引的旧库。
	if _, err = s.db.ExecContext(ctx, "DROP TABLE control_attachments"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginControl(ctx, "old", "旧记录"); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishControl(ctx, "old", "ok", "ok", "old"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := s.BeginControl(ctx, "a", "附件")
	if err != nil {
		t.Fatal(err)
	}
	file := Attachment{ID: "x", Name: "a.txt", Path: "attachments/x.bin", WorkspacePath: ".lathe/attachments/y.txt", Bytes: 1, MimeType: "text/plain"}
	if err = s.SaveControlAttachments(ctx, "a", []Attachment{file}); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveControlAttachments(ctx, "a", []Attachment{file}); err == nil {
		t.Fatal("duplicate write")
	}
	if rows, e := s.ControlRecords(ctx, 0, 5, true); e != nil || len(rows) != 1 || len(rows[0].Attachments) != 0 {
		t.Fatal("running attachment visible", rows, e)
	}
	if err = s.FinishControl(ctx, "a", "ok", "ok", "摘要"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.ControlRecords(ctx, 0, 5, true)
	if err != nil || len(rows) != 2 || rows[1].Seq != seq || len(rows[1].Attachments) != 1 || rows[1].Attachments[0] != file || filepath.IsAbs(rows[1].Attachments[0].WorkspacePath) {
		t.Fatal("metadata did not survive reopen", rows, err)
	}
	if rows[0].Question != "旧记录" || rows[1].Question != "附件" || len(rows[0].Attachments) != 0 {
		t.Fatal("changed history", rows)
	}
	if page, e := s.ControlRecords(ctx, seq, 5, true); e != nil || len(page) != 1 || len(page[0].Attachments) != 0 {
		t.Fatal("invalid cursor", page, e)
	}
	if page, e := s.ControlRecords(ctx, 0, 5, false); e != nil || len(page) != 2 || len(page[1].Attachments) != 1 || page[1].Attachments[0].Path != file.Path || page[1].Attachments[0].WorkspacePath != "" {
		t.Fatal("exposed private storage metadata in UI history", page, e)
	}
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	if page, e := s.ControlRecords(ctx, 0, 5, true); e != nil || len(page) != 0 {
		t.Fatal("old thread visible", page, e)
	}
}

func TestControlReopenAndForget(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := s.BeginControl(ctx, "first", "记住代号苍穹")
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.BeginControl(ctx, "first", "重复发送"); e == nil {
		t.Fatal("duplicate accepted")
	}
	r := ControlReceipt{TurnID: "first", CallID: "c", Name: "session_append", Target: "s", Status: "ok"}
	if err = s.BeginControlAction(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.EndControlAction(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.BeginControlAction(ctx, r); err == nil {
		t.Fatal("duplicate action")
	}
	if err = s.FinishControl(ctx, "first", "ok", "苍穹", "代号"); err != nil {
		t.Fatal(err)
	}
	m, err := s.ChangeControlMemory(ctx, ControlMemory{Scope: "personal", Kind: "fact", Topic: "代号", Content: "苍穹", Source: seq, Pinned: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	records, err := s.ControlRecords(ctx, 0, 40, true)
	if err != nil || len(records) != 1 || len(records[0].Receipts) != 1 || records[0].Receipts[0].Status != "ok" {
		t.Fatal(records, err)
	}
	m.Pinned = false
	m.Source = 0
	m, err = s.ChangeControlMemory(ctx, m, false)
	if err != nil || m.Source != seq {
		t.Fatal("pinning lost source", err)
	}
	if source, e := s.ControlMemorySource(ctx, m.ID); e != nil || source != "记住代号苍穹" {
		t.Fatal("source", e)
	}
	old := m
	m.Content = "海洋"
	m, err = s.ChangeControlMemory(ctx, m, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeControlMemory(ctx, old, true); err == nil {
		t.Fatal("stale version accepted")
	}
	records, err = s.ControlRecords(ctx, 0, 40, true)
	if err != nil || len(records) != 0 {
		t.Fatal("recalled old source", records, err)
	}
	records, err = s.ControlRecords(ctx, 0, 40, false)
	if err != nil || len(records) != 1 {
		t.Fatal("deleted history", err)
	}
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	records, err = s.ControlRecords(ctx, 0, 40, false)
	if err != nil || len(records) != 0 {
		t.Fatal(records, err)
	}
	items, err := s.ControlMemories(ctx)
	if err != nil || len(items) != 1 || items[0].Content != "海洋" {
		t.Fatal(items, err)
	}
	if _, err = s.ChangeControlMemory(ctx, m, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ControlMemorySource(ctx, m.ID); err == nil {
		t.Fatal("forgotten source exposed")
	}
	if err = s.DistillControl(ctx, func(string) *ControlMemory { t.Fatal("forgotten source reprocessed"); return nil }); err != nil {
		t.Fatal(err)
	}
	if items, err = s.ControlMemories(ctx); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestControlToolDetailUpgradeAndRecallIsolation(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginControl(ctx, "before", "旧记录"); err != nil {
		t.Fatal(err)
	}
	legacy := ControlReceipt{TurnID: "before", CallID: "old", Name: "read", Status: "ok", Target: "a.txt"}
	if err = s.BeginControlAction(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if err = s.EndControlAction(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishControl(ctx, "before", "ok", "ok", ""); err != nil {
		t.Fatal(err)
	}
	// 在隔离夹具中模拟只有摘要的旧版回执。
	if _, err = s.db.ExecContext(ctx, "ALTER TABLE control_receipts DROP COLUMN tool_detail"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginControl(ctx, "after", "新记录"); err != nil {
		t.Fatal(err)
	}
	tool := ControlTool{CallID: "control-1", Name: "bash", Status: "error", DurationMs: 10, Arguments: "{}", Content: "测试输出"}
	r := ControlReceipt{TurnID: "after", CallID: "call", Name: "bash", Status: "error", Tool: &tool}
	if err = s.BeginControlAction(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.EndControlAction(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishControl(ctx, "after", "error", "", ""); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.ControlRecords(ctx, 0, 40, false)
	if err != nil || len(rows) != 2 || len(rows[0].Receipts) != 1 || len(rows[1].Receipts) != 1 {
		t.Fatal(rows, err)
	}
	old, saved := rows[0].Receipts[0], rows[1].Receipts[0].Tool
	if old.Target != "a.txt" || old.Tool != nil || saved == nil || *saved != tool {
		t.Fatal(rows)
	}
	replay, err := s.ControlRecords(ctx, 0, 40, true)
	if err != nil || len(replay) != 2 || len(replay[1].Receipts) != 1 || replay[1].Receipts[0].Tool != nil {
		t.Fatal(replay, err)
	}
}
