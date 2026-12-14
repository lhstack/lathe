package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/agent"
)

// runTool 取出工具并执行，返回结果。
func runTool(t *testing.T, workDir, name, args string) (string, error) {
	t.Helper()
	for _, tl := range Builtin(BuiltinOptions{WorkDir: workDir}) {
		if tl.Name == name {
			return tl.Run(context.Background(), args)
		}
	}
	t.Fatalf("tool %q not found", name)
	return "", nil
}

// toolPolicy 返回工具的声明策略。
func toolPolicy(t *testing.T, name string) string {
	t.Helper()
	for _, tl := range Builtin(BuiltinOptions{WorkDir: t.TempDir()}) {
		if tl.Name == name {
			return tl.Policy
		}
	}
	t.Fatalf("tool %q not found", name)
	return ""
}

func TestToolPoliciesAreDeclared(t *testing.T) {
	// 写与执行类工具必须声明非只读策略，否则审批会被绕过。
	cases := map[string]string{
		"read":  agent.PolicyRead,
		"write": agent.PolicyWrite,
		"edit":  agent.PolicyWrite,
		"find":  agent.PolicyRead,
		"grep":  agent.PolicyRead,
		"bash":  agent.PolicyExec,
	}
	for name, want := range cases {
		if got := toolPolicy(t, name); got != want {
			t.Errorf("tool %q policy = %q, want %q", name, got, want)
		}
	}
}

func TestWorkspaceRejectsEscape(t *testing.T) {
	dir := t.TempDir()
	// 工作区外的路径必须被拒绝，不能用 ../ 绕出去。
	outside := filepath.Join(dir, "..", "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatalf("seed outside file: %v", err)
	}
	defer os.Remove(outside)

	_, err := runTool(t, dir, "read", `{"path":"../secret.txt"}`)
	if err == nil {
		t.Fatal("reading outside the workspace should fail")
	}
	if !strings.Contains(err.Error(), "不在工作区") {
		t.Fatalf("err = %v, want 不在工作区", err)
	}
}

func TestWorkspaceRejectsAbsoluteOutside(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "other.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := runTool(t, dir, "read", `{"path":"`+filepath.ToSlash(outside)+`"}`)
	if err == nil {
		t.Fatal("absolute path outside workspace should fail")
	}
}

func TestReadFileSupportsLineRange(t *testing.T) {
	dir := t.TempDir()
	content := "line1\nline2\nline3\nline4\nline5"
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(content), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	out, err := runTool(t, dir, "read", `{"path":"f.txt","offset":2,"limit":2}`)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if out != "2→line2\n3→line3" {
		t.Fatalf("out = %q, want 带绝对行号的 line2/line3", out)
	}
}

func TestApplyPatchRequiresUniqueMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("dup\ndup\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := runTool(t, dir, "edit",
		`{"path":"f.txt","old_string":"dup","new_string":"x"}`)
	if err == nil {
		t.Fatal("ambiguous patch should fail")
	}
	if !strings.Contains(err.Error(), "出现了 2 次") {
		t.Fatalf("err = %v, want 出现了 2 次", err)
	}
}

func TestApplyPatchReplaceAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("dup\ndup\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := runTool(t, dir, "edit",
		`{"path":"f.txt","old_string":"dup","new_string":"x","replace_all":true}`); err != nil {
		t.Fatalf("patch: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(raw) != "x\nx\n" {
		t.Fatalf("content = %q, want x\\nx\\n", string(raw))
	}
}

func TestApplyPatchRejectsMissingString(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("abc"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := runTool(t, dir, "edit",
		`{"path":"f.txt","old_string":"zzz","new_string":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "找不到 old_string") {
		t.Fatalf("err = %v, want 找不到 old_string", err)
	}
}

func TestApplyPatchRejectsEmptyOldString(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("abc"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := runTool(t, dir, "edit", `{"path":"f.txt","old_string":"","new_string":"x"}`)
	if err == nil {
		t.Fatal("empty old_string should fail")
	}
}

func TestApplyPatchReplacesSingleOccurrence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("keep\ntarget\nkeep\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := runTool(t, dir, "edit",
		`{"path":"f.txt","old_string":"target","new_string":"done"}`); err != nil {
		t.Fatalf("patch: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "done") || strings.Contains(string(raw), "target") {
		t.Fatalf("content = %q, want target replaced", string(raw))
	}
}

func TestGlobMatchesRecursively(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"a.go", "sub/b.go", "sub/deep/c.go", "note.md"} {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	out, err := runTool(t, dir, "find", `{"pattern":"**/*.go"}`)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	for _, want := range []string{"a.go", "sub/b.go", "sub/deep/c.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("out missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "note.md") {
		t.Errorf("out should not include note.md:\n%s", out)
	}
}

func TestGlobSkipsHeavyDirs(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"keep.go", "node_modules/dep/x.go", ".git/hooks/y.go"} {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	out, err := runTool(t, dir, "find", `{"pattern":"**/*.go"}`)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if !strings.Contains(out, "keep.go") {
		t.Errorf("out missing keep.go:\n%s", out)
	}
	if strings.Contains(out, "node_modules") || strings.Contains(out, ".git") {
		t.Errorf("out should skip heavy dirs:\n%s", out)
	}
}

func TestGrepReturnsFileLineContent(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nfunc Target() {}\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.go"), []byte("// Target here\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	out, err := runTool(t, dir, "grep", `{"pattern":"Target","glob":"**/*.go"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "a.go:2:") {
		t.Errorf("out missing a.go:2:\n%s", out)
	}
	if !strings.Contains(out, "sub/b.go:1:") {
		t.Errorf("out missing sub/b.go:1:\n%s", out)
	}
}

func TestGrepIgnoreCase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("HELLO\nworld\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	out, err := runTool(t, dir, "grep", `{"pattern":"hello","ignore_case":true}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "a.txt:1:HELLO") {
		t.Fatalf("out = %q, want case-insensitive match", out)
	}
}

func TestGrepRejectsInvalidRegex(t *testing.T) {
	dir := t.TempDir()
	if _, err := runTool(t, dir, "grep", `{"pattern":"[unclosed"}`); err == nil {
		t.Fatal("invalid regex should fail")
	}
}

func TestGrepReportsNoMatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("abc\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	out, err := runTool(t, dir, "grep", `{"pattern":"zzz"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if !strings.Contains(out, "没有匹配") {
		t.Fatalf("out = %q, want no-match message", out)
	}
}

func TestWithinScope(t *testing.T) {
	root := filepath.Clean("/work")
	if !withinScope(root, filepath.Join(root, "a.txt")) {
		t.Error("child should be in scope")
	}
	if !withinScope(root, root) {
		t.Error("root itself should be in scope")
	}
	if withinScope(root, filepath.Clean("/work2/a.txt")) {
		t.Error("sibling prefix must not be treated as a child")
	}
	if withinScope(root, filepath.Clean("/etc/passwd")) {
		t.Error("/etc/passwd must be out of scope")
	}
}
