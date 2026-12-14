package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveThenLoadRoundTrip 验证界面上保存的技能能被同一个加载器读回。
func TestSaveThenLoadRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if err := Save(dataDir, workDir, ScopeGlobal, "code-review", "审查代码", "第一步：读 diff。\n第二步：找问题。"); err != nil {
		t.Fatalf("Save: %v", err)
	}

	items, errs := Load(dataDir, workDir)
	if len(errs) != 0 {
		t.Fatalf("Load errors: %v", errs)
	}
	got, ok := Find(items, "code-review")
	if !ok {
		t.Fatalf("saved skill not loaded: %+v", items)
	}
	if got.Description != "审查代码" {
		t.Fatalf("description = %q", got.Description)
	}
	if !strings.Contains(got.Body, "第二步") {
		t.Fatalf("body = %q", got.Body)
	}
	if got.Scope != ScopeGlobal {
		t.Fatalf("scope = %q", got.Scope)
	}
}

// TestSaveRejectsUnsafeName 验证技能名不能逃出技能目录。
func TestSaveRejectsUnsafeName(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	for _, name := range []string{"", "  ", "../escape", "a/b", "Upper", "with space"} {
		if err := Save(dataDir, workDir, ScopeGlobal, name, "", "正文"); err == nil {
			t.Fatalf("Save(%q) 应当失败", name)
		}
	}
}

// TestSaveRejectsEmptyBody 验证空技能被拒绝，而不是写出一个无效文件。
func TestSaveRejectsEmptyBody(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if err := Save(dataDir, workDir, ScopeGlobal, "empty", "", "   "); err == nil {
		t.Fatal("空正文应当被拒绝")
	}
}

// TestProjectScopeWithoutWorkDir 验证没有工作目录时明确报错。
func TestProjectScopeWithoutWorkDir(t *testing.T) {
	if err := Save(t.TempDir(), "", ScopeProject, "demo", "", "正文"); err == nil {
		t.Fatal("没有工作目录时保存项目技能应当失败")
	}
}

// TestDeleteRemovesSkill 验证删除会清掉含 SKILL.md 的目录。
func TestDeleteRemovesSkill(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if err := Save(dataDir, workDir, ScopeGlobal, "demo", "", "正文"); err != nil {
		t.Fatalf("Save: %v", err)
	}
	dir := filepath.Join(GlobalDir(dataDir), "demo")
	if err := Delete(dataDir, workDir, ScopeGlobal, "demo"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("技能目录仍然存在: %v", err)
	}
}

// TestDeleteRefusesNonSkillDir 验证不会把同名但非技能的目录删掉。
func TestDeleteRefusesNonSkillDir(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	dir := filepath.Join(GlobalDir(dataDir), "notes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := Delete(dataDir, workDir, ScopeGlobal, "notes"); err == nil {
		t.Fatal("没有 SKILL.md 的目录不应被删除")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("目录被误删: %v", err)
	}
}
