package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"lathe/internal/agent"
	"lathe/internal/tools/hashline"
)

// testSnapshots 是测试共用的快照存储：它按 sessionID 隔离，
// 因此每个用例用自己的 t.Name() 作用域就不会串扰。
var testSnapshots = hashline.NewStore()

// runTool 取出工具并执行，返回结果。
//
// 必须带上 Snapshot/SessionID：tag 与出处校验都靠会话级快照，
// 不传的话 read 不会登记已见行，edit 永远查不到 tag。
func runTool(t *testing.T, workDir, name, args string) (string, error) {
	t.Helper()
	for _, tl := range Builtin(BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: testSnapshots,
		SessionID: t.Name(),
	}) {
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
		"glob":  agent.PolicyRead,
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
	// 输出是 `[path#TAG]` 头 + 绝对行号：行号不能随 offset 重新编号，
	// 否则 edit 的定位符会指到别的地方。
	if !strings.HasPrefix(out, "[f.txt#") {
		t.Fatalf("out = %q, want [path#TAG] header", out)
	}
	if !strings.Contains(out, "2:line2\n3:line3") {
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

// TestEditByTagAndLineOps 是行锚定契约的主路径：只给位置与新内容。
func TestEditByTagAndLineOps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	tag := readTagOf(t, dir, "f.txt")

	out, err := runTool(t, dir, "edit", editArgs("f.txt", tag, "PUT 2.=2:\n+TWO\nPUT >$:\n+four\n"))
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if !strings.Contains(out, "[f.txt#") {
		t.Fatalf("out = %q, want 新 tag 回传", out)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if string(raw) != "one\nTWO\nthree\nfour\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// TestEditRejectsStaleTag 守「tag 证明改的是刚看过的那一版」。
func TestEditRejectsStaleTag(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	tag := readTagOf(t, dir, "f.txt")
	// 外部改动让 tag 失效：版本对不上就不能写。
	if err := os.WriteFile(path, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}

	_, err := runTool(t, dir, "edit", editArgs("f.txt", tag, "PUT 1.=1:\n+A\n"))
	if err == nil || !strings.Contains(err.Error(), "EDIT_TAG_MISMATCH") {
		t.Fatalf("err = %v, want EDIT_TAG_MISMATCH", err)
	}
}

// TestEditAllowsStaleTagAtFileTail 守 position-stable 分支：
// 追加到末尾不会被内容漂移挪走位置，旧 tag 不应致命。
func TestEditAllowsStaleTagAtFileTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	tag := readTagOf(t, dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}

	out, err := runTool(t, dir, "edit", editArgs("f.txt", tag, "PUT >$:\n+tail\n"))
	if err != nil {
		t.Fatalf("edit at tail: %v", err)
	}
	if !strings.Contains(out, "警告") {
		t.Fatalf("out = %q, want stale tag warning", out)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "a\nb\nc\ntail\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// TestEditRejectsUnseenAnchor 守出处校验：没读过那几行就不能改。
func TestEditRejectsUnseenAnchor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("a\nb\nc\nd\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// 只读前两行，第 3 行从未展示过。
	tag := readTagOfRange(t, dir, "f.txt", 1, 2)

	_, err := runTool(t, dir, "edit", editArgs("f.txt", tag, "PUT 3.=3:\n+C\n"))
	if err == nil || !strings.Contains(err.Error(), "EDIT_LINES_UNSEEN") {
		t.Fatalf("err = %v, want EDIT_LINES_UNSEEN", err)
	}
}

// TestEditAcceptsLegacyOldString 守旧字段降级：历史会话与旧习惯仍能改文件。
func TestEditAcceptsLegacyOldString(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("keep\ntarget\nkeep\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := runTool(t, dir, "edit",
		`{"path":"f.txt","old_string":"target","new_string":"done"}`); err != nil {
		t.Fatalf("legacy edit: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "keep\ndone\nkeep\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// readTagOf 读文件并取出返回的 tag。
func readTagOf(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := runTool(t, dir, "read", `{"path":"`+name+`"}`)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return tagFromRead(t, out)
}

// readTagOfRange 只读指定行区间，使其余行不出现在 seen_lines 里。
func readTagOfRange(t *testing.T, dir, name string, offset, limit int) string {
	t.Helper()
	out, err := runTool(t, dir, "read",
		fmt.Sprintf(`{"path":%q,"offset":%d,"limit":%d}`, name, offset, limit))
	if err != nil {
		t.Fatalf("read range: %v", err)
	}
	return tagFromRead(t, out)
}

// tagFromRead 从 `[path#TAG]` 头里取 tag。
func tagFromRead(t *testing.T, out string) string {
	t.Helper()
	line, _, _ := strings.Cut(out, "\n")
	_, tag, ok := hashline.ParseSectionHeader(line)
	if !ok {
		t.Fatalf("out = %q, want [path#TAG] header", out)
	}
	return tag
}

// editArgs 构造新契约的参数 JSON。
func editArgs(path, tag, ops string) string {
	payload, err := json.Marshal(map[string]string{"path": path, "tag": tag, "ops": ops})
	if err != nil {
		panic(err)
	}
	return string(payload)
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

	// 既没 old_string 也没 tag/ops：必须拒绝，不能用空替换装作成功。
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

	out, err := runTool(t, dir, "glob", `{"pattern":"**/*.go"}`)
	if err != nil {
		t.Fatalf("glob: %v", err)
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

	out, err := runTool(t, dir, "glob", `{"pattern":"**/*.go"}`)
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if !strings.Contains(out, "keep.go") {
		t.Errorf("out missing keep.go:\n%s", out)
	}
	if strings.Contains(out, "node_modules") || strings.Contains(out, ".git") {
		t.Errorf("out should skip heavy dirs:\n%s", out)
	}
}

// TestGrepReturnsFileLineContent 验证 content 模式给出 文件/行号/内容。
//
// 输出现在是结构化 JSON（对齐 PI 的 Grep），旧写法里的文本行不再出现；
// 这里断言的是同一份信息在 JSON 里的形状，并顺带覆盖 `glob` 旧参数名。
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

	payload := runGrep(t, dir, map[string]any{"pattern": "Target", "glob": "**/*.go"})
	got := grepMatchPaths(payload)
	if !reflect.DeepEqual(got, []string{"a.go:2", "sub/b.go:1"}) {
		t.Fatalf("matches = %v, want a.go:2 与 sub/b.go:1", got)
	}
	rows, _ := payload["matches"].([]any)
	row, _ := rows[0].(map[string]any)
	if text, _ := row["text"].(string); !strings.Contains(text, "Target") {
		t.Fatalf("text = %q, want 命中行正文", text)
	}
}

// TestGrepIgnoreCase 验证 `ignore_case` 旧名仍然生效（历史回放）。
func TestGrepIgnoreCase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("HELLO\nworld\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	payload := runGrep(t, dir, map[string]any{"pattern": "hello", "ignore_case": true})
	if got := grepMatchPaths(payload); !reflect.DeepEqual(got, []string{"a.txt:1"}) {
		t.Fatalf("matches = %v, want 忽略大小写命中", got)
	}
}

func TestGrepRejectsInvalidRegex(t *testing.T) {
	dir := t.TempDir()
	if _, err := runTool(t, dir, "grep", `{"pattern":"[unclosed"}`); err == nil {
		t.Fatal("invalid regex should fail")
	}
}

// TestGrepReportsNoMatch 验证无命中时给出空结果而不是错误。
func TestGrepReportsNoMatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("abc\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	payload := runGrep(t, dir, map[string]any{"pattern": "zzz"})
	if payload["count"] != float64(0) {
		t.Fatalf("count = %v, want 0", payload["count"])
	}
	if payload["truncated"] != false {
		t.Fatalf("truncated = %v, want false", payload["truncated"])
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
