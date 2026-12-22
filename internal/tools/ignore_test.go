package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedFile 在 dir 下创建文件（含父目录）。
func seedFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// TestGrepRespectsGitignore 验证 grep 跳过被 .gitignore 忽略的文件。
//
// rg 与纯 Go 兜底的结果集必须一致：同一台机器装/卸 rg
// 不该改变「搜索看得到哪些文件」。
func TestGrepRespectsGitignore(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "secret.txt\nlogs/\n")
	seedFile(t, dir, "keep.txt", "needle here\n")
	seedFile(t, dir, "secret.txt", "needle hidden\n")
	seedFile(t, dir, "logs/app.log", "needle in log\n")

	out, err := runTool(t, dir, "grep", `{"pattern":"needle"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "keep.txt") {
		t.Fatalf("out 缺少 keep.txt：\n%s", out)
	}
	if strings.Contains(out, "secret.txt") {
		t.Fatalf("secret.txt 被 .gitignore 忽略，不应出现：\n%s", out)
	}
	if strings.Contains(out, "logs/") {
		t.Fatalf("logs/ 被 .gitignore 忽略，不应出现：\n%s", out)
	}
}

// TestGlobRespectsGitignore 验证 glob 与 grep 看到同一批文件。
func TestGlobRespectsGitignore(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "*.log\n")
	seedFile(t, dir, "keep.go", "package a\n")
	seedFile(t, dir, "debug.log", "x\n")

	out, err := runTool(t, dir, "glob", `{"pattern":"**/*"}`)
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if !strings.Contains(out, "keep.go") {
		t.Fatalf("out 缺少 keep.go：\n%s", out)
	}
	if strings.Contains(out, "debug.log") {
		t.Fatalf("debug.log 被忽略，不应出现：\n%s", out)
	}
}

// TestGitignoreNegationStillMatches 验证 ! 反选不被误伤。
//
// 只实现「跳过」而忽略反选会让 `*.log` + `!keep.log` 这类常见写法
// 把需要看的文件也一起藏掉。
func TestGitignoreNegationStillMatches(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "*.log\n!keep.log\n")
	seedFile(t, dir, "keep.log", "needle kept\n")
	seedFile(t, dir, "drop.log", "needle dropped\n")

	out, err := runTool(t, dir, "grep", `{"pattern":"needle"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "keep.log") {
		t.Fatalf("keep.log 被 ! 反选保留，应当出现：\n%s", out)
	}
	if strings.Contains(out, "drop.log") {
		t.Fatalf("drop.log 应当被忽略：\n%s", out)
	}
}

// TestGitignoreInSubdirectoryIsRelative 验证子目录 .gitignore 的基准目录。
//
// 子目录规则相对它自己解析：`gen/` 写在 sub/.gitignore 里
// 只应影响 sub/gen，不应把根部的同名目录一起藏掉。
// 这里刻意不用 build/：它属于「未指定 path 时恒跳过的构建目录」，
// 用它当例子会让这条规则与默认目录跳过混为一谈。
func TestGitignoreInSubdirectoryIsRelative(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "sub/.gitignore", "gen/\n")
	seedFile(t, dir, "gen/root.txt", "needle root\n")
	seedFile(t, dir, "sub/gen/inner.txt", "needle inner\n")

	out, err := runTool(t, dir, "grep", `{"pattern":"needle"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "gen/root.txt") {
		t.Fatalf("根部 gen/ 不应被子目录规则影响：\n%s", out)
	}
	if strings.Contains(out, "sub/gen") {
		t.Fatalf("sub/gen 应被子目录规则忽略：\n%s", out)
	}
}

// TestGrepWithoutGitignoreIsUnaffected 验证没有 .gitignore 时行为不变。
func TestGrepWithoutGitignoreIsUnaffected(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.txt", "needle\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	if got := grepMatchPaths(payload); len(got) != 1 || got[0] != "a.txt:1" {
		t.Fatalf("matches = %v, want a.txt:1", got)
	}
}

// TestIgnoreIndexCachesPerCall 验证同一目录只编译一次 .gitignore。
func TestIgnoreIndexCachesPerCall(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "skip.txt\n")
	seedFile(t, dir, "skip.txt", "x\n")
	seedFile(t, dir, "keep.txt", "y\n")

	index := newIgnoreIndex(dir)
	if !index.ignored(filepath.Join(dir, "skip.txt"), false) {
		t.Fatal("skip.txt 应当被忽略")
	}
	if index.ignored(filepath.Join(dir, "keep.txt"), false) {
		t.Fatal("keep.txt 不应被忽略")
	}
	if len(index.byDir) == 0 {
		t.Fatal(".gitignore 应当已被缓存")
	}
}

// TestIgnoreIndexIgnoresOutsidePath 验证工作区外的路径不被误判。
func TestIgnoreIndexIgnoresOutsidePath(t *testing.T) {
	dir := t.TempDir()
	index := newIgnoreIndex(dir)
	if index.ignored(filepath.Join(dir, "..", "elsewhere.txt"), false) {
		t.Fatal("工作区外路径不应参与判定")
	}
}

// TestShouldSkipDirCoversDependencyDirs 验证依赖目录始终跳过。
//
// 这些目录即便没写进 .gitignore 也要跳：遍历它们只会拖慢搜索。
func TestShouldSkipDirCoversDependencyDirs(t *testing.T) {
	for _, name := range []string{".git", "node_modules", "dist", "build", "vendor", "__pycache__", ".venv", "target"} {
		if !shouldSkipDir(name) {
			t.Fatalf("%q 应当被跳过", name)
		}
	}
	if shouldSkipDir("internal") {
		t.Fatal("normal 目录不应被跳过")
	}
}
