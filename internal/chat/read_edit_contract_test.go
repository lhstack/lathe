package chat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/agent"
	"lathe/internal/tools"
	"lathe/internal/tools/hashline"
)

// TestReadTagFeedsEdit 守跨工具链路：read 返回的 tag 能直接喂给 edit。
//
// 这条链路断掉的话，模型会拿到一个「格式正确但本会话不认识」的 tag，
// 表现为每次改文件前都必须重新 read，而报错文本看起来像 tag 写错了。
func TestReadTagFeedsEdit(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "f.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	sessionID := "s-read-edit"
	snapshots := hashline.NewStore()
	builtin := tools.Builtin(tools.BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: snapshots,
		SessionID: sessionID,
	})

	readOut, err := runBuiltin(t, builtin, "read", `{"path":"f.txt"}`)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	tag := sectionTagOf(t, readOut)

	editOut, err := runBuiltin(t, builtin, "edit",
		`{"path":"f.txt","tag":"`+tag+`","ops":"PUT 2.=2:\n+TWO\n"}`)
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if !strings.Contains(editOut, "[f.txt#") {
		t.Fatalf("out = %q, want 新 tag 回传", editOut)
	}

	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if string(raw) != "one\nTWO\nthree\n" {
		t.Fatalf("content = %q", string(raw))
	}

	// 写入后返回的 tag 必须是**落盘内容**的指纹，否则下一次 edit 会失败。
	newTag := sectionTagOf(t, editOut)
	file := hashline.NormalizeFile(raw)
	if got := hashline.TagOfText(file.Text); got != newTag {
		t.Fatalf("回传 tag = %s, 盘上内容算出 %s", newTag, got)
	}
}

// TestWriteTagFeedsEditImmediately 守 write 之后不需要先 read。
func TestWriteTagFeedsEditImmediately(t *testing.T) {
	workDir := t.TempDir()
	sessionID := "s-write-edit"
	snapshots := hashline.NewStore()
	builtin := tools.Builtin(tools.BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: snapshots,
		SessionID: sessionID,
	})

	writeOut, err := runBuiltin(t, builtin, "write",
		`{"path":"new.txt","content":"a\nb\n"}`)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	tag := sectionTagOf(t, writeOut)

	if _, err := runBuiltin(t, builtin, "edit",
		`{"path":"new.txt","tag":"`+tag+`","ops":"PUT 1.=1:\n+A\n"}`); err != nil {
		t.Fatalf("edit after write: %v", err)
	}

	raw, readErr := os.ReadFile(filepath.Join(workDir, "new.txt"))
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if string(raw) != "A\nb\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// TestWriteStripsPastedReadMarkup 守「把 read 输出整段粘进 content」。
func TestWriteStripsPastedReadMarkup(t *testing.T) {
	workDir := t.TempDir()
	builtin := tools.Builtin(tools.BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: hashline.NewStore(),
		SessionID: "s-strip",
	})

	if _, err := runBuiltin(t, builtin, "write",
		`{"path":"pasted.txt","content":"[a.go#A1B2]\n1:package main\n2:\n"}`); err != nil {
		t.Fatalf("write: %v", err)
	}
	raw, readErr := os.ReadFile(filepath.Join(workDir, "pasted.txt"))
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if string(raw) != "package main\n\n" {
		t.Fatalf("content = %q, want 剥掉头与行号", string(raw))
	}
}

// TestGrepTagFeedsEdit 守跨工具链路：grep 返回的 tags 能直接喂给 edit。
//
// 这是 grep 铸造 tag 的全部意义：模型不用先 read 一遍就能改文件。
// 链路断掉的表现是「tag 格式正确但本会话不认识」，
// 于是每次改文件都得重新 read。
func TestGrepTagFeedsEdit(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "f.txt")
	if err := os.WriteFile(path, []byte("one\ntwo needle\nthree\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	snapshots := hashline.NewStore()
	builtin := tools.Builtin(tools.BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: snapshots,
		SessionID: "s-grep-edit",
	})

	grepOut, err := runBuiltin(t, builtin, "grep", `{"pattern":"needle"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	tag := grepTagOf(t, grepOut, "f.txt")

	editOut, err := runBuiltin(t, builtin, "edit",
		`{"path":"f.txt","tag":"`+tag+`","ops":"PUT 2.=2:\n+TWO\n"}`)
	if err != nil {
		t.Fatalf("edit with grep tag: %v", err)
	}
	if !strings.Contains(editOut, "[f.txt#") {
		t.Fatalf("out = %q, want 新 tag 回传", editOut)
	}

	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if string(raw) != "one\nTWO\nthree\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// TestGrepFilesWithMatchesTagBlocksEdit 守另一面：filesWithMatches 的 tag
// 只能做版本校验，不能锚定任何行（那些行从未展示过）。
func TestGrepFilesWithMatchesTagBlocksEdit(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "f.txt"), []byte("one\ntwo needle\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	builtin := tools.Builtin(tools.BuiltinOptions{
		WorkDir:   workDir,
		Snapshots: hashline.NewStore(),
		SessionID: "s-grep-files",
	})

	grepOut, err := runBuiltin(t, builtin, "grep",
		`{"pattern":"needle","outputMode":"filesWithMatches"}`)
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	tag := grepTagOf(t, grepOut, "f.txt")

	if _, err := runBuiltin(t, builtin, "edit",
		`{"path":"f.txt","tag":"`+tag+`","ops":"PUT 2.=2:\n+TWO\n"}`); err == nil {
		t.Fatal("filesWithMatches 的出处是空集，任何锚点都应当被拒")
	} else if !strings.Contains(err.Error(), "EDIT_LINES_UNSEEN") {
		t.Fatalf("err = %v, want EDIT_LINES_UNSEEN", err)
	}
}

// runBuiltin 取出指定工具并执行。
func runBuiltin(t *testing.T, builtin []agent.Tool, name, args string) (string, error) {
	t.Helper()
	for _, item := range builtin {
		if item.Name == name {
			return item.Run(context.Background(), args)
		}
	}
	t.Fatalf("tool %q not found", name)
	return "", nil
}

// sectionTagOf 从工具输出的 `[path#TAG]` 头里取 tag。
func sectionTagOf(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if _, tag, ok := hashline.ParseSectionHeader(line); ok {
			return tag
		}
	}
	t.Fatalf("out = %q, want [path#TAG] header", out)
	return ""
}

// grepTagOf 从 grep 的结构化输出里取出指定路径的 tag。
func grepTagOf(t *testing.T, out, path string) string {
	t.Helper()
	var parsed struct {
		Tags map[string]string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("grep 输出不是合法 JSON：%v\n%s", err, out)
	}
	tag, ok := parsed.Tags[path]
	if !ok || tag == "" {
		t.Fatalf("grep 输出里没有 %s 的 tag：%s", path, out)
	}
	return tag
}
