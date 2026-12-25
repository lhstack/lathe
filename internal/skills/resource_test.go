package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSkillResources(t *testing.T) {
	data, work := t.TempDir(), t.TempDir()
	writeSkill(t, GlobalDir(data), "demo", "global", "old", map[string]string{"docs/a.txt": "global"})
	writeSkill(t, ProjectDir(work), "demo", "project", "entry", map[string]string{"docs/a.txt": "resource"})
	items, errs := LoadConfigured(data, work)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	tool := Tool(Active(items))
	for input, want := range map[string]string{`{"name":"demo"}`: "entry", `{"name":"demo","path":""}`: "entry", `{"name":"demo","path":"docs/a.txt"}`: "resource"} {
		got, err := tool.Run(t.Context(), input)
		if err != nil || got != want {
			t.Errorf("%s => %q, %v", input, got, err)
		}
	}
	for _, path := range []string{"../another/SKILL.md", "/tmp/file", "docs/../SKILL.md", "docs", "docs/missing.txt"} {
		if _, err := tool.Run(t.Context(), `{"name":"demo","path":"`+path+`"}`); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	if err := os.Symlink(filepath.Join(ProjectDir(work), "demo", "docs"), filepath.Join(ProjectDir(work), "demo", "link")); err == nil {
		if _, err := tool.Run(t.Context(), `{"name":"demo","path":"link/a.txt"}`); err == nil {
			t.Fatal("followed link")
		}
	}
}

func TestReadSkillRelativeRoots(t *testing.T) {
	t.Chdir(t.TempDir())
	writeSkill(t, GlobalDir("data"), "general", "global", "global body", map[string]string{"docs/a.txt": "global resource"})
	writeSkill(t, ProjectDir("work"), "local", "project", "project body", map[string]string{"docs/a.txt": "project resource"})
	items, errs := Load("data", "work")
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	tool := Tool(items)
	for name, want := range map[string]string{"general": "global resource", "local": "project resource"} {
		got, err := tool.Run(t.Context(), `{"name":"`+name+`","path":"docs/a.txt"}`)
		if err != nil || got != want {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}
}
