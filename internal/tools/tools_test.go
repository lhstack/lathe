package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newWorkDir 创建临时工作目录。
func newWorkDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	return dir
}

// lookupTool 按名字取出内置工具。
func lookupTool(t *testing.T, workDir, name string) agentTool {
	t.Helper()
	for _, tl := range Builtin(BuiltinOptions{WorkDir: workDir}) {
		if tl.Name == name {
			return agentTool{run: tl.Run}
		}
	}
	t.Fatalf("tool %q not found", name)
	return agentTool{}
}

// agentTool 只暴露测试需要的执行入口。
type agentTool struct {
	run func(ctx context.Context, arguments string) (string, error)
}

func TestReadListsDirectoryInsteadOfFailing(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "read")

	// 路径是目录时不再报错，而是列目录：模型看到 path 就想读，
	// 让它先猜「这是文件还是目录」只会多一轮往返。
	out, err := tool.run(context.Background(), `{"path":"."}`)
	if err != nil {
		t.Fatalf("read on directory: %v", err)
	}
	if !strings.Contains(out, "是目录") {
		t.Fatalf("out = %q, want directory marker", out)
	}
}

func TestReadFileTruncatesLargeContent(t *testing.T) {
	dir := newWorkDir(t)
	path := filepath.Join(dir, "big.txt")
	// 造 2000 行、每行 100 字节：总量远超 read 的字节预算，
	// 但单行都不超长，因此只会触发预算截断。
	content := strings.Repeat(strings.Repeat("a", 99)+"\n", 2000)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	tool := lookupTool(t, dir, "read")
	out, err := tool.run(context.Background(), `{"path":"big.txt"}`)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if !strings.Contains(out, "字节上限") {
		t.Fatalf("output should be marked truncated:\n%s", out)
	}
	if len(out) >= len(content) {
		t.Fatalf("output len = %d, want less than %d", len(out), len(content))
	}
}

func TestWriteFileCreatesParentDirs(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "write")

	if _, err := tool.run(context.Background(), `{"path":"a/b/c.txt","content":"hello"}`); err != nil {
		t.Fatalf("write file: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "a", "b", "c.txt"))
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(raw) != "hello" {
		t.Fatalf("content = %q, want hello", string(raw))
	}
}

func TestWriteFileOverwritesExisting(t *testing.T) {
	dir := newWorkDir(t)
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("old content"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	tool := lookupTool(t, dir, "write")
	if _, err := tool.run(context.Background(), `{"path":"f.txt","content":"new"}`); err != nil {
		t.Fatalf("write file: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(raw) != "new" {
		t.Fatalf("content = %q, want new (should overwrite)", string(raw))
	}
}

func TestReadDirectoryReportsEmptyAndEntries(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "read")

	out, err := tool.run(context.Background(), ``)
	if err != nil {
		t.Fatalf("list empty dir: %v", err)
	}
	if !strings.Contains(out, "没有条目") {
		t.Fatalf("out = %q, want 没有条目", out)
	}

	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("abc"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("seed dir: %v", err)
	}

	out, err = tool.run(context.Background(), `{"path":"."}`)
	if err != nil {
		t.Fatalf("list dir: %v", err)
	}
	if !strings.Contains(out, "sub/") {
		t.Fatalf("out = %q, want directory marker", out)
	}
	if !strings.Contains(out, "x.txt") {
		t.Fatalf("out = %q, want x.txt", out)
	}
}

func TestWorkspaceResolveRejectsEmptyPath(t *testing.T) {
	w := &workspace{root: t.TempDir()}
	if _, err := w.resolve("   "); err == nil {
		t.Fatal("empty path should fail")
	}
}

func TestWorkspaceResolveHandlesRelativeAndAbsolute(t *testing.T) {
	root := t.TempDir()
	w := &workspace{root: root}

	rel, err := w.resolve("a.txt")
	if err != nil {
		t.Fatalf("relative path: %v", err)
	}
	if rel != filepath.Join(root, "a.txt") {
		t.Fatalf("resolved = %q, want under root", rel)
	}

	abs, err := w.resolve(filepath.Join(root, "b.txt"))
	if err != nil {
		t.Fatalf("absolute path inside root: %v", err)
	}
	if !filepath.IsAbs(abs) {
		t.Fatalf("resolved %q, want absolute", abs)
	}
}

func TestWorkspaceResolveRequiresRoot(t *testing.T) {
	w := &workspace{}
	if _, err := w.resolve("a.txt"); err == nil {
		t.Fatal("missing root should fail")
	}
}
func TestDecodeArgsRejectsEmptyAndInvalid(t *testing.T) {
	var target struct {
		Path string `json:"path"`
	}
	if err := decodeArgs("", &target); err == nil {
		t.Fatal("empty arguments should fail")
	}
	if err := decodeArgs("{oops", &target); err == nil {
		t.Fatal("invalid JSON should fail")
	}
	if err := decodeArgs(`{"path":"a"}`, &target); err != nil {
		t.Fatalf("valid arguments: %v", err)
	}
	if target.Path != "a" {
		t.Fatalf("path = %q, want a", target.Path)
	}
}

func TestTruncateKeepsShortString(t *testing.T) {
	if got := truncate("abc", 10); got != "abc" {
		t.Fatalf("truncate = %q, want abc", got)
	}
	long := strings.Repeat("x", 20)
	got := truncate(long, 5)
	if !strings.HasPrefix(got, "xxxxx") || !strings.Contains(got, "已截断") {
		t.Fatalf("truncate = %q, want prefix and marker", got)
	}
}

func TestRunCommandReturnsOutputOnSuccess(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "bash")

	out, err := tool.run(context.Background(), `{"command":"echo hello"}`)
	if err != nil {
		t.Fatalf("run command: %v", err)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("out = %q, want hello", out)
	}
}

func TestRunCommandReportsFailureAsText(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "bash")

	// 命令失败属于模型需要知道的信息，不应返回宿主错误。
	out, err := tool.run(context.Background(), `{"command":"exit 3"}`)
	if err != nil {
		t.Fatalf("command failure should not be a host error: %v", err)
	}
	if !strings.Contains(out, "命令失败") {
		t.Fatalf("out = %q, want failure marker", out)
	}
}

func TestRunCommandRequiresCommand(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "bash")

	if _, err := tool.run(context.Background(), `{"command":"  "}`); err == nil {
		t.Fatal("empty command should fail")
	}
}

func TestRunCommandRespectsCanceledContext(t *testing.T) {
	dir := newWorkDir(t)
	tool := lookupTool(t, dir, "bash")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// 上下文已取消，命令不应真正执行完毕。
	//
	// 取消必须回传 error 而不是一段「命令失败」文本：
	// 回文本会被当成正常结果落库，用户点取消后看到的就是
	// `[命令失败：exit status 1]`，而且那张卡片会显示「完成」。
	// 语义（单次取消 / 整轮停止）由 agent 层按 context 判定，不由工具猜。
	out, err := tool.run(ctx, `{"command":"Start-Sleep -Seconds 5"}`)
	if err == nil {
		t.Fatalf("canceled command must return an error, got output %q", out)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
