package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetEnabledKeepsSkillBodyAndProjectWins(t *testing.T) {
	dataDir, workDir := t.TempDir(), t.TempDir()
	if err := Save(dataDir, "", ScopeGlobal, "review", "global", "global body"); err != nil {
		t.Fatal(err)
	}
	if err := Save(dataDir, workDir, ScopeProject, "review", "project", "project body"); err != nil {
		t.Fatal(err)
	}
	globalPath := filepath.Join(GlobalDir(dataDir), "review", FileName)
	projectPath := filepath.Join(ProjectDir(workDir), "review", FileName)
	globalRaw, _ := os.ReadFile(globalPath)
	projectRaw, _ := os.ReadFile(projectPath)

	items, errs := Load(dataDir, workDir)
	if len(errs) != 0 || len(items) != 1 || items[0].Scope != ScopeProject || items[0].Body != "project body" {
		t.Fatalf("project skill should win: %#v, %v", items, errs)
	}
	if err := SetEnabled(dataDir, workDir, ScopeProject, "review", false); err != nil {
		t.Fatal(err)
	}
	items, errs = Load(dataDir, workDir)
	if len(errs) != 0 || len(items) != 0 {
		t.Fatalf("disabled project override must mask global skill: %#v, %v", items, errs)
	}
	configured, errs := LoadConfigured(dataDir, workDir)
	if len(errs) != 0 || len(configured) != 2 || configured[0].Scope != ScopeProject || !configured[0].Disabled {
		t.Fatalf("configured skills lost disabled project item: %#v, %v", configured, errs)
	}
	if err := SetEnabled(dataDir, workDir, ScopeProject, "review", true); err != nil {
		t.Fatal(err)
	}
	items, errs = Load(dataDir, workDir)
	if len(errs) != 0 || len(items) != 1 || items[0].Scope != ScopeProject {
		t.Fatalf("re-enabled project skill should win: %#v, %v", items, errs)
	}
	if got, _ := os.ReadFile(globalPath); string(got) != string(globalRaw) {
		t.Fatal("global skill body changed while toggling")
	}
	if got, _ := os.ReadFile(projectPath); string(got) != string(projectRaw) {
		t.Fatal("project skill body changed while toggling")
	}
}
