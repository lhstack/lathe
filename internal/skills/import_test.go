package skills

import (
	"os"
	"path/filepath"
	"testing"
)

// writeSkill 在 root 下造一个技能目录，可附带额外文件。
func writeSkill(t *testing.T, root, name, description, body string, extra map[string]string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	for relative, data := range extra {
		path := filepath.Join(dir, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write extra: %v", err)
		}
	}
}

// TestImportCopiesWholeDirectory 验证导入是整目录复制，脚本与子目录都跟着走。
func TestImportCopiesWholeDirectory(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "release", "发布流程", "第一步：跑测试", map[string]string{
		"scripts/pack.sh":   "#!/bin/sh\necho pack\n",
		"references/faq.md": "# FAQ\n",
	})

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportImported {
		t.Fatalf("results = %+v", results)
	}

	dir := filepath.Join(workDir, ".lathe", "skills", "release")
	for _, relative := range []string{"SKILL.md", "scripts/pack.sh", "references/faq.md"} {
		if _, err := os.Stat(filepath.Join(dir, relative)); err != nil {
			t.Fatalf("%s 未复制: %v", relative, err)
		}
	}
}

// TestImportIgnoresNonSkillDirs 验证来源里的杂目录被忽略而不是当成失败。
func TestImportIgnoresNonSkillDirs(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "real", "真技能", "正文", nil)
	if err := os.MkdirAll(filepath.Join(source, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Name != "real" {
		t.Fatalf("results = %+v", results)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "skills", ".git")); !os.IsNotExist(err) {
		t.Fatal(".git 被误复制进技能目录")
	}
}

// TestImportSkipsExisting 验证重名一律跳过，绝不覆盖。
func TestImportSkipsExisting(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	if err := Save(dataDir, workDir, ScopeProject, "review", "原有描述", "原有正文"); err != nil {
		t.Fatalf("Save: %v", err)
	}
	writeSkill(t, source, "review", "新描述", "新正文", nil)

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportSkipped {
		t.Fatalf("results = %+v", results)
	}

	items, errs := Load(dataDir, workDir)
	if len(errs) != 0 {
		t.Fatalf("Load errors: %v", errs)
	}
	got, ok := Find(items, "review")
	if !ok {
		t.Fatalf("技能丢失: %+v", items)
	}
	if got.Description != "原有描述" {
		t.Fatalf("已有技能被覆盖: %q", got.Description)
	}
}

// TestImportReportsInvalidName 验证非法名字只失败它自己，不影响同批其它技能。
func TestImportReportsInvalidName(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "Bad Name", "非法名字", "正文", nil)
	writeSkill(t, source, "good", "合法名字", "正文", nil)

	results, err := Import(dataDir, workDir, ScopeGlobal, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	status := map[string]string{}
	for _, item := range results {
		status[item.Name] = item.Status
	}
	if status["Bad Name"] != ImportFailed {
		t.Fatalf("非法名字未被拒绝: %+v", results)
	}
	if status["good"] != ImportImported {
		t.Fatalf("好技能被连带失败: %+v", results)
	}
}

// TestImportLeavesNoPartialDir 验证失败时不留下半成品目录。
//
// 先复制普通文件，再遇到不支持的符号链接，确保失败发生在复制进行中。
func TestImportLeavesNoPartialDir(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "broken", "含不支持文件", "正文", map[string]string{"a.txt": "先复制这个文件"})
	if err := os.Symlink(
		filepath.Join(source, "broken", FileName),
		filepath.Join(source, "broken", "z-link.md"),
	); err != nil {
		t.Skipf("当前平台不支持符号链接: %v", err)
	}

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportFailed {
		t.Fatalf("results = %+v", results)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "skills", "broken")); !os.IsNotExist(err) {
		t.Fatal("失败后留下了半成品目录")
	}
}

func TestImportAllowsSkillDirectoryOverEightMiB(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "large", "大技能", "正文", nil)
	big := make([]byte, (8<<20)+1024)
	if err := os.WriteFile(filepath.Join(source, "large", "blob.bin"), big, 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil || len(results) != 1 || results[0].Status != ImportImported {
		t.Fatalf("results = %+v, error = %v", results, err)
	}
	info, err := os.Stat(filepath.Join(workDir, ".lathe", "skills", "large", "blob.bin"))
	if err != nil || info.Size() != int64(len(big)) {
		t.Fatalf("large file was not imported: %v, info = %v", err, info)
	}
}

// TestImportRejectsSymlink 验证技能包里的符号链接被拒绝（可能指到目录外）。
func TestImportRejectsSymlink(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkill(t, source, "withlink", "含符号链接", "正文", nil)
	if err := os.Symlink(
		filepath.Join(source, "withlink", FileName),
		filepath.Join(source, "withlink", "link.md"),
	); err != nil {
		t.Skipf("当前平台不支持符号链接: %v", err)
	}

	results, err := Import(dataDir, workDir, ScopeProject, source)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportFailed {
		t.Fatalf("results = %+v", results)
	}
}

// TestImportSingleSkillDir 验证直接指向一个技能目录时按单技能安装。
//
// 用户把某个技能目录拖过来是最自然的用法：不能要求他先找一个「合集根目录」，
// 更不能不声不响地返回空结果。
func TestImportSingleSkillDir(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	// 来源目录本身就是技能目录：它含 SKILL.md，也有自己的父目录。
	parent := t.TempDir()
	single := filepath.Join(parent, "solo")
	if err := os.MkdirAll(single, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\nname: solo\ndescription: 单个技能\n---\n\n正文\n"
	if err := os.WriteFile(filepath.Join(single, FileName), []byte(content), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	results, err := Import(dataDir, workDir, ScopeProject, single)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportImported || results[0].Name != "solo" {
		t.Fatalf("results = %+v", results)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "skills", "solo", FileName)); err != nil {
		t.Fatalf("未安装: %v", err)
	}
}

// TestImportRejectsMissingSource 验证来源目录不存在时明确报错。
func TestImportRejectsMissingSource(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if _, err := Import(dataDir, workDir, ScopeProject, ""); err == nil {
		t.Fatal("空来源目录应当报错")
	}
	if _, err := Import(dataDir, workDir, ScopeProject, filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatal("不存在的来源目录应当报错")
	}
}

// TestImportProjectNeedsWorkDir 验证没有工作目录时不能导入项目级技能。
func TestImportProjectNeedsWorkDir(t *testing.T) {
	dataDir := t.TempDir()
	source := t.TempDir()
	writeSkill(t, source, "demo", "演示", "正文", nil)

	if _, err := Import(dataDir, "", ScopeProject, source); err == nil {
		t.Fatal("没有工作目录时导入项目级技能应当失败")
	}
}
