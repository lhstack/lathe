package store

import (
	"errors"
	"testing"

	"lathe/internal/config"
)

func TestPromptMigrationAndSessionLifecycle(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	open := func() *Store {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	if _, err := s.CreateSession(ctx, Session{ID: "old", Title: "keep"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProvider(ctx, Provider{ID: "p", Name: "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TABLE prompts; ALTER TABLE sessions DROP COLUMN prompt_id; ALTER TABLE providers DROP COLUMN instruction_mode`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if sess, err := s.GetSession(ctx, "old"); err != nil || sess.Title != "keep" || sess.PromptID != "" {
		t.Fatalf("legacy session: %+v, %v", sess, err)
	}
	p, err := s.GetProvider(ctx, "p")
	if err != nil || p.Responses.InstructionMode != "" {
		t.Fatal("legacy provider", err)
	}
	p.Responses.InstructionMode = config.InstructionCompat
	if err := s.UpdateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	if ps, err := s.ListProviders(ctx); err != nil || len(ps) != 1 || ps[0].Responses.InstructionMode != config.InstructionCompat {
		t.Fatal("provider mode", err)
	}
	prompt, err := s.SavePrompt(ctx, Prompt{Name: "one", Content: "body"})
	if err != nil || prompt.ID == "" || prompt.CreatedAt <= 0 {
		t.Fatal(prompt, err)
	}
	if err := s.SetSessionPrompt(ctx, "old", prompt.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPrompt(ctx, "old", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if sessions, err := s.ListSessions(ctx); err != nil || len(sessions) != 1 || sessions[0].PromptID != prompt.ID {
		t.Fatal(sessions, err)
	}
	branch, err := s.BranchSession(ctx, "old", "fork", "branch", 0)
	if err != nil || branch.PromptID != prompt.ID {
		t.Fatal(branch, err)
	}
	if _, err := s.ClearMessages(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	updated, err := s.SavePrompt(ctx, Prompt{ID: prompt.ID, Name: "new", Content: "changed"})
	if err != nil || updated.CreatedAt != prompt.CreatedAt || updated.UpdatedAt < prompt.UpdatedAt {
		t.Fatal(updated, err)
	}
	if err := s.DeletePrompts(ctx, []string{prompt.ID, "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if text, err := s.SessionPrompt(ctx, "old"); err != nil || text != "changed" {
		t.Fatal(text, err)
	}
	if err := s.DeletePrompts(ctx, []string{prompt.ID}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old", "fork"} {
		if item, err := s.GetSession(ctx, id); err != nil || item.PromptID != "" {
			t.Fatal(item, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET prompt_id='dangling'`); err != nil {
		t.Fatal(err)
	}
	if text, err := s.SessionPrompt(ctx, "old"); err != nil || text != "" {
		t.Fatal(text, err)
	}
}

func TestPromptBatchAndPagination(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	items := []Prompt{{Name: "a", Content: "100%_"}, {Name: "b", Content: "100xx"}, {Name: "c", Content: "other"}}
	if err := s.ImportPrompts(ctx, items); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportPrompts(ctx, []Prompt{{Name: "extra", Content: "no"}, items[0]}); !errors.Is(err, ErrPromptNameTaken) {
		t.Fatal(err)
	}
	if result, err := s.ListPrompts(ctx, "%_", 1, 10); err != nil || result.Total != 1 || result.Items[0].Name != "a" {
		t.Fatal(result, err)
	}
	page, err := s.ListPrompts(ctx, "", 2, 2)
	if err != nil || page.Total != 3 || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	options, err := s.PromptOptions(ctx)
	if err != nil || len(options) != 3 || options[0].Name != "a" {
		t.Fatal(options, err)
	}
	ids := []string{options[1].ID, options[0].ID}
	if out, err := s.ExportPrompts(ctx, ids, 1024); err != nil || len(out) != 2 || out[0].Name != "b" || out[1].Content != "100%_" {
		t.Fatal(out, err)
	}
	if err := s.DeletePrompts(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if result, err := s.ListPrompts(ctx, "", 1, 10); err != nil || result.Total != 1 || result.Items[0].Name != "c" {
		t.Fatal(result, err)
	}
}
