package skills

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"lathe/internal/textfile"
)

func TestSkillPackageFilesRelativeDataDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0o700); err != nil {
		t.Fatal(err)
	}
	p := PackageFiles{DataDir: "data", Scope: ScopeGlobal, Directory: "relative"}
	if err := p.Create("# Entry\n"); err != nil {
		t.Fatal(err)
	}
	if file, err := p.Read(FileName); err != nil || file.Content != "# Entry\n" {
		t.Fatalf("relative data dir: %+v, %v", file, err)
	}
}

func TestSkillPackageFilesRoundTrip(t *testing.T) {
	base, workDir := t.TempDir(), t.TempDir()
	p := PackageFiles{DataDir: base, WorkDir: workDir, Scope: ScopeProject, Directory: "directory"}
	raw := "---\r\nname: logical-name\r\ndescription: original\r\nmetadata: keep this\r\n---\r\n\r\n# Body\r\n"
	if err := p.Create(raw); err != nil {
		t.Fatal(err)
	}
	if err := p.Create("do not overwrite"); err == nil {
		t.Fatal("creation should reject an existing directory")
	}
	entry, err := p.Read(FileName)
	if err != nil || entry.Content != raw || entry.Revision == "" {
		t.Fatalf("raw entry: %+v, %v", entry, err)
	}
	if err := SetEnabled(base, workDir, ScopeProject, "logical-name", false); err != nil {
		t.Fatal(err)
	}
	if err := p.CreateEntry("scripts", true); err != nil {
		t.Fatal(err)
	}
	if err := p.CreateEntry("scripts/run.sh", false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ProjectDir(workDir), p.Directory, "scripts", "run.sh")
	if err := os.Chmod(path, 0o751); err != nil {
		t.Fatal(err)
	}
	entries, err := p.List()
	want := []PackageEntry{{FileName, "text"}, {"scripts", "directory"}, {"scripts/run.sh", "text"}}
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("tree: %#v, %v", entries, err)
	}
	script, err := p.Read("scripts/run.sh")
	if err != nil || script.Content != "" {
		t.Fatalf("fresh script: %+v, %v", script, err)
	}
	const code = "#!/bin/sh\necho hello\n"
	rev, err := p.Save("scripts/run.sh", code, script.Revision)
	if err != nil || rev == script.Revision {
		t.Fatalf("save revision: %q, %v", rev, err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o751) {
		t.Fatalf("script permissions: %v, %v", info, err)
	}
	if _, err := p.Save("scripts/run.sh", "stale", script.Revision); err == nil {
		t.Fatal("stale revision overwrote a newer revision")
	}
	if err := p.CreateEntry("scripts/run.sh", false); err == nil {
		t.Fatal("file creation overwrote an existing file")
	}
	if err := p.RemoveEntry("scripts"); err == nil {
		t.Fatal("deleted a non-empty folder")
	}
	saved, err := p.Read("scripts/run.sh")
	if err != nil || saved.Content != code || saved.Revision != rev {
		t.Fatalf("saved script: %+v, %v", saved, err)
	}
	updated := strings.Replace(raw, "description: original", "description: updated", 1)
	if _, err := p.Save(FileName, updated, entry.Revision); err != nil {
		t.Fatal(err)
	}
	items, errs := LoadConfigured(base, workDir)
	if len(errs) != 0 || len(items) != 1 || !items[0].Disabled || items[0].Description != "updated" {
		t.Fatalf("entry/switch not refreshed: %+v, %v", items, errs)
	}
	if err := p.RemoveEntry("scripts/run.sh"); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveEntry("scripts"); err != nil {
		t.Fatal(err)
	}
}

func TestSkillPackageFilesProtectPackageBoundary(t *testing.T) {
	base := t.TempDir()
	p := PackageFiles{DataDir: base, Scope: ScopeGlobal, Directory: "safe"}
	if err := p.Create("# Entry\n"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside.md", "/outside.md", "a/../SKILL.md", "./SKILL.md", `..\escape.md`, `C:\outside.md`,
		".lathe-disabled", ".LATHE-DISABLED", "SKILL.md:stream", "skill.md", "file.", "file ", "a//b"} {
		if err := p.CreateEntry(path, false); err == nil {
			t.Errorf("created invalid path %q", path)
		}
		if _, err := p.Read(path); err == nil {
			t.Errorf("read invalid path %q", path)
		}
		if _, err := p.Save(path, "modified", ""); err == nil {
			t.Errorf("wrote invalid path %q", path)
		}
		if err := p.RemoveEntry(path); err == nil {
			t.Errorf("removed invalid path %q", path)
		}
	}
	if err := p.RemoveEntry(FileName); err == nil {
		t.Fatal("deleted the entry file")
	}
	if _, err := p.Save(FileName, "---\nname: safe\n---\n", ""); err == nil || !strings.Contains(err.Error(), "正文") {
		t.Fatalf("empty entry should be rejected, got %v", err)
	}
	broken := p
	broken.Directory = "../safe"
	if _, err := broken.List(); err == nil {
		t.Fatal("accepted a path in place of a package name")
	}
	root := filepath.Join(GlobalDir(base), p.Directory)
	for name, content := range map[string]string{"binary.dat": "\x00\xff", "large.txt": strings.Repeat("a", textfile.MaxBytes+1)} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Read(name); err == nil {
			t.Errorf("read a binary or overly large file: %s", name)
		}
	}
}

func TestSkillPackageFilesRejectSymlinks(t *testing.T) {
	outside := t.TempDir()
	const secret = "outside content"
	outsideFile := filepath.Join(outside, "outside.md")
	if err := os.WriteFile(outsideFile, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	p := PackageFiles{DataDir: t.TempDir(), Scope: ScopeGlobal, Directory: "safe"}
	if err := p.Create("# Entry\n"); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(GlobalDir(p.DataDir), p.Directory)
	if err := os.Symlink(outsideFile, filepath.Join(root, "file.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for target, link := range map[string]string{outside: filepath.Join(root, "folder"), root: filepath.Join(GlobalDir(p.DataDir), "alias")} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := p.List()
	want := []PackageEntry{{FileName, "text"}, {"file.md", "unsupported"}, {"folder", "unsupported"}}
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("tree followed links: %+v, %v", entries, err)
	}
	for _, path := range []string{"file.md", "folder/outside.md"} {
		if _, err := p.Read(path); err == nil {
			t.Errorf("read through link %q", path)
		}
		if _, err := p.Save(path, "escaped", textfile.Revision([]byte(secret))); err == nil {
			t.Errorf("wrote through link %q", path)
		}
		if err := p.RemoveEntry(path); err == nil {
			t.Errorf("removed a linked entry %q", path)
		}
	}
	if err := p.CreateEntry("folder/new.md", false); err == nil {
		t.Fatal("created a file through a linked directory")
	}
	alias := p
	alias.Directory = "alias"
	if _, err := alias.List(); err == nil {
		t.Fatal("opened a linked package directory")
	}
	project := PackageFiles{WorkDir: t.TempDir(), Scope: ScopeProject, Directory: "escape"}
	if err := os.Symlink(outside, filepath.Join(project.WorkDir, ".lathe")); err != nil {
		t.Fatal(err)
	}
	if err := project.Create("should not write outside"); err == nil {
		t.Fatal("created a package through a linked project scope")
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != secret {
		t.Fatalf("outside file changed: %q, %v", data, err)
	}
}

func TestHanSkillNameAndBodyRoundTrip(t *testing.T) {
	p := PackageFiles{DataDir: t.TempDir(), Scope: ScopeGlobal, Directory: "发布指南-go_1"}
	const text = "---\nname: 代码审查\ndescription: 检查代码\n---\n\n先阅读说明。\n"
	if err := p.Create(text); err != nil {
		t.Fatal(err)
	}
	entry, err := p.Read(FileName)
	if err != nil || entry.Content != text {
		t.Fatalf("%+v %v", entry, err)
	}
	if _, err := p.Save(FileName, text+"再执行检查。\n", entry.Revision); err != nil {
		t.Fatal(err)
	}
	items, errs := LoadConfigured(p.DataDir, "")
	if len(errs) != 0 || len(items) != 1 || items[0].Name != "代码审查" || !strings.Contains(items[0].Body, "再执行检查。") {
		t.Fatalf("%+v %v", items, errs)
	}
	for _, name := range []string{"中文/目录", `中文\路径`, "..", "大写A", strings.Repeat("字", 65)} {
		if _, err := validateName(name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}
