package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPreviewReadsOutsideWorkspace 验证预览允许工作区外的绝对路径。
//
// 这是界面「点开看一眼」的边界：只读、不进模型上下文，因此放开到任意存在的文件。
// 与之相对，Agent 工具仍走 workspace.resolve（见 TestWorkspaceRejectsEscape）。
func TestPreviewReadsOutsideWorkspace(t *testing.T) {
	workspaceDir := t.TempDir()
	outsideDir := t.TempDir()
	target := filepath.Join(outsideDir, "note.txt")
	if err := os.WriteFile(target, []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	browser := NewBrowser(workspaceDir)
	file, err := browser.Read(filepath.ToSlash(target))
	if err != nil {
		t.Fatalf("工作区外绝对路径应当可预览：%v", err)
	}
	if file.TotalLines != 3 {
		t.Fatalf("TotalLines = %d, want 3（末尾换行不额外算一行）", file.TotalLines)
	}
	// 工作区外的文件用绝对路径展示，否则用户不知道它指的是哪。
	if !filepath.IsAbs(filepath.FromSlash(file.Path)) {
		t.Fatalf("Path = %q，工作区外文件应当用绝对路径", file.Path)
	}
}

// TestPreviewReadsFileURI 验证 file:/// 写法也被接受。
func TestPreviewReadsFileURI(t *testing.T) {
	browser := NewBrowser(t.TempDir())
	dir := t.TempDir()
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package a\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	uri := "file:///" + filepath.ToSlash(target)
	if _, err := browser.Read(uri); err != nil {
		t.Fatalf("file:/// 写法应当可预览：%v", err)
	}
}

// TestPreviewRelativeStillUsesWorkspace 验证相对路径语义没变。
func TestPreviewRelativeStillUsesWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	browser := NewBrowser(dir)

	file, err := browser.Read("in.txt")
	if err != nil {
		t.Fatalf("相对路径应当按工作区解析：%v", err)
	}
	if file.Path != "in.txt" {
		t.Fatalf("Path = %q, want in.txt", file.Path)
	}
}

// TestPreviewRejectsDirectoryAndMissing 验证两类拒绝文案可读。
//
// 这两条是用户实际会遇到的情形，文案必须说清是哪条路径、什么问题，
// 不能是「is a directory」这种内部诊断口吻。
func TestPreviewRejectsDirectoryAndMissing(t *testing.T) {
	browser := NewBrowser(t.TempDir())

	if _, err := browser.Read(t.TempDir()); err == nil {
		t.Fatal("目录应当被拒绝")
	} else if !strings.Contains(err.Error(), "目录") {
		t.Fatalf("err = %v，应当说明是目录", err)
	}

	missing := filepath.Join(t.TempDir(), "nope.go")
	if _, err := browser.Read(filepath.ToSlash(missing)); err == nil {
		t.Fatal("不存在的文件应当被拒绝")
	} else if !strings.Contains(err.Error(), "找不到文件") {
		t.Fatalf("err = %v，应当说明文件不存在", err)
	}
}

// TestCountLines 验证行数统计规则。
func TestCountLines(t *testing.T) {
	cases := map[string]int{
		"":           0,
		"a":          1,
		"a\n":        1,
		"a\nb":       2,
		"a\nb\n":     2,
		"a\n\nb":     3,
		"a\r\nb\r\n": 2,
	}
	for content, want := range cases {
		if got := countLines(content); got != want {
			t.Errorf("countLines(%q) = %d, want %d", content, got, want)
		}
	}
}

// TestPreviewRejectsRemoteURL 验证网络地址被明确拒绝。
//
// 不拦的话它会被当成相对路径拼到工作目录下，
// 报错长成 `D:\workspace\https:\host\path`——用户完全看不懂哪里错了。
func TestPreviewRejectsRemoteURL(t *testing.T) {
	browser := NewBrowser(t.TempDir())
	for _, url := range []string{
		"https://picsum.photos/seed/brain/600/400",
		"http://example.com/a.png",
		"HTTPS://EXAMPLE.COM/a.png",
	} {
		if _, err := browser.Read(url); err == nil {
			t.Fatalf("%s 应当被拒绝", url)
		} else if !strings.Contains(err.Error(), "网络地址") {
			t.Fatalf("err = %v，应当说明是网络地址", err)
		}
	}
}

func TestPreviewVersionTracksFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preview.png")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	b := NewBrowser(dir)
	img, err := b.ReadBinary("preview.png")
	if err != nil {
		t.Fatal(err)
	}
	info, err := b.InspectPreviewPath("preview.png")
	if err != nil || img.Version == "" || info.Version != img.Version {
		t.Fatalf("read and stat disagree: %+v %v", info, err)
	}
	stamp := time.Unix(1234, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	info, err = b.InspectPreviewPath("preview.png")
	if err != nil || info.Version == img.Version {
		t.Fatalf("same-size change not detected: %+v %v", info, err)
	}
}
