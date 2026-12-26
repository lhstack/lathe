package store

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestSessionExtrasIgnoreLegacyClockPreference(t *testing.T) {
	var prefs SessionPreferences
	if err := json.Unmarshal([]byte(`{"disableClockTool":true,"skillsOnDemand":true,"disabledTools":["edit"]}`), &prefs); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(prefs)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["disableClockTool"]; ok || !prefs.SkillsOnDemand || len(prefs.DisabledTools) != 1 || prefs.DisabledTools[0] != "edit" {
		t.Fatalf("legacy preference was retained or affected other settings: %s", data)
	}
}

func TestSessionExtrasUpgradeRestartAndBranch(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, m := seedProvider(t, db)
	_, err = db.CreateSession(ctx, Session{ID: "s", ProviderID: p, ModelID: m, Title: "original"})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := db.AppendMessage(ctx, Message{ID: "user", SessionID: "s", Role: "user", Content: "original"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the previous version in this fixture only.
	if _, err = db.db.ExecContext(ctx, `DROP TABLE session_extras`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetSessionPreferences(ctx, "s", SessionPreferences{SkillsOnDemand: true, DisabledTools: []string{"edit"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.SetDraft(ctx, "s", Draft{Text: "unsubmitted", Revision: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err = db.SetDefaultPolishModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if draft, err := db.Draft(ctx, "s"); err != nil || draft.Text != "unsubmitted" {
		t.Fatal(draft, err)
	}
	if got, err := db.DefaultPolishModel(ctx); err != nil || got != m {
		t.Fatal(got, err)
	}
	if _, err = db.BranchSession(ctx, "s", "s2", "branch", msg.Seq); err != nil {
		t.Fatal(err)
	}
	if d, err := db.Draft(ctx, "s2"); err != nil || d.Text != "" {
		t.Fatal(d, err)
	}
	if prefs, err := db.SessionPreferences(ctx, "s2"); err != nil || !prefs.SkillsOnDemand || len(prefs.DisabledTools) != 1 {
		t.Fatal(prefs, err)
	}
	if err = db.DeleteSession(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if err = db.SetDraft(ctx, "s", Draft{Text: "late"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("late draft: %v", err)
	}
	if d, err := db.Draft(ctx, "s"); err != nil || d.Text != "" {
		t.Fatal(d, err)
	}
}
