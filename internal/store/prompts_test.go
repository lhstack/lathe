package store

import (
	"errors"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestPromptMigrationAndSessionLifecycle(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s := openPromptStore(t, dir)
	if _, err := s.CreateSession(ctx, Session{ID: "old", Title: "keep"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProvider(ctx, Provider{ID: "p", Name: "p", Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TABLE prompts; ALTER TABLE sessions DROP COLUMN prompt_id; ALTER TABLE providers DROP COLUMN instruction_mode`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPromptStore(t, dir)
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
	s = openPromptStore(t, dir)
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
	if err != nil || page.Total != 4 || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	options, err := s.PromptOptions(ctx)
	if err != nil || len(options) != 4 || options[0].Name != "a" || options[3].Name != "编程" {
		t.Fatal(options, err)
	}
	ids := []string{options[1].ID, options[0].ID}
	if out, err := s.ExportPrompts(ctx, ids, 1024); err != nil || len(out) != 2 || out[0].Name != "b" || out[1].Content != "100%_" {
		t.Fatal(out, err)
	}
	if err := s.DeletePrompts(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if left, err := s.PromptOptions(ctx); err != nil || len(left) != 2 || left[0].Name != "c" || left[1].Name != "编程" {
		t.Fatal(left, err)
	}
}

func TestProgrammingPromptInitialization(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s := openPromptStore(t, dir)
	page, err := s.ListPrompts(ctx, "", 1, 10)
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("initial prompts: total=%d, err=%v", page.Total, err)
	}
	p := page.Items[0]
	if p.Name != "编程" || p.ID == "" || p.Content != strings.TrimSpace(programmingPromptMarkdown) ||
		!strings.HasPrefix(p.Content, "# 通用编码任务执行规则\n") || !strings.HasSuffix(p.Content, "本轮无需更新 AGENTS.md。") {
		t.Fatal("missing or incomplete programming prompt")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPromptStore(t, dir)
	if got, err := s.GetPrompt(ctx, p.ID); err != nil || got != p {
		t.Fatalf("reopening changed the programming prompt: %v", err)
	}
	p.Name, p.Content = "我的规则", "修改后的内容"
	edited, err := s.SavePrompt(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPromptStore(t, dir)
	page, err = s.ListPrompts(ctx, "", 1, 10)
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0] != edited {
		t.Fatalf("reopening lost user edits or recreated the prompt: %v", err)
	}
}

func TestProgrammingPromptUpgrade(t *testing.T) {
	for _, name := range []string{"已有提示词", "编程"} {
		t.Run(name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			s := openPromptStore(t, dir)
			// 模拟已有提示词、但尚无初始化记录表的旧库。
			if _, err := s.db.ExecContext(ctx, `DROP TABLE prompt_seeds; DELETE FROM prompts`); err != nil {
				t.Fatal(err)
			}
			original, err := s.SavePrompt(ctx, Prompt{Name: name, Content: "保留用户原文"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openPromptStore(t, dir)
			if got, err := s.GetPrompt(ctx, original.ID); err != nil || got != original {
				t.Fatalf("upgrade changed an existing prompt: %v", err)
			}
			page, err := s.ListPrompts(ctx, "编程", 1, 10)
			if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Name != "编程" {
				t.Fatalf("programming prompt after upgrade: total=%d, err=%v", page.Total, err)
			}
			if err := s.DeletePrompts(ctx, []string{page.Items[0].ID}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openPromptStore(t, dir)
			if page, err := s.ListPrompts(ctx, "编程", 1, 10); err != nil || page.Total != 0 {
				t.Fatalf("deleted prompt recreated: total=%d, err=%v", page.Total, err)
			}
		})
	}
}

func TestProgrammingPromptSeedRollback(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM prompt_seeds; DELETE FROM prompts;
		CREATE TRIGGER fail_seed BEFORE INSERT ON prompts BEGIN SELECT RAISE(ABORT, 'seed failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := seedProgrammingPrompt(ctx, s.db); err == nil || !strings.Contains(err.Error(), "seed failed") {
		t.Fatalf("unexpected seed error: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER fail_seed`); err != nil {
		t.Fatal(err)
	}
	if err := seedProgrammingPrompt(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	if page, err := s.ListPrompts(ctx, "编程", 1, 10); err != nil || page.Total != 1 {
		t.Fatalf("failed seed prevented retry: total=%d, err=%v", page.Total, err)
	}
}

func openPromptStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
