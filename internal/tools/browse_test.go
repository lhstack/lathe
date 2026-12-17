package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newBrowser 在临时目录创建浏览器，并写入固定的测试目录结构。
func newBrowser(t *testing.T) (*Browser, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "chat"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# 标题\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "chat", "service.go"),
		[]byte("package chat\n"), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	return NewBrowser(root), root
}

func TestBrowserListSortsDirsFirst(t *testing.T) {
	browser, _ := newBrowser(t)

	listing, err := browser.List("")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if listing.Path != "." {
		t.Fatalf("path = %q, want .", listing.Path)
	}
	if listing.Parent != "" {
		t.Fatalf("parent = %q, want empty at root", listing.Parent)
	}
	if len(listing.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(listing.Entries))
	}
	if !listing.Entries[0].IsDir || listing.Entries[0].Name != "internal" {
		t.Fatalf("first entry = %+v, want internal dir", listing.Entries[0])
	}
	if listing.Entries[1].IsDir || listing.Entries[1].Path != "README.md" {
		t.Fatalf("second entry = %+v, want README.md file", listing.Entries[1])
	}
}

func TestBrowserListNestedDirectory(t *testing.T) {
	browser, _ := newBrowser(t)

	listing, err := browser.List("internal/chat")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if listing.Parent != "internal" {
		t.Fatalf("parent = %q, want internal", listing.Parent)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].Path != "internal/chat/service.go" {
		t.Fatalf("entries = %+v, want service.go", listing.Entries)
	}
}

func TestBrowserRejectsEscapingWorkspace(t *testing.T) {
	browser, root := newBrowser(t)

	// 工作区外的绝对路径必须被拒绝（Windows 下 " /etc/passwd" 会被当作盘符相对路径，
	// 因此用父目录拼出真正越界的绝对路径）。
	outside := filepath.Join(root, "..", "outside.txt")
	for _, target := range []string{"../..", "internal/../../outside.txt", outside} {
		if _, err := browser.List(target); err == nil {
			t.Fatalf("listing %q should be rejected", target)
		} else if !strings.Contains(err.Error(), "不在工作区") {
			t.Fatalf("listing %q: err = %v, want 不在工作区", target, err)
		}
	}
}

func TestBrowserReadReportsLanguage(t *testing.T) {
	browser, _ := newBrowser(t)

	file, err := browser.Read("internal/chat/service.go")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if file.Language != "go" {
		t.Fatalf("language = %q, want go", file.Language)
	}
	if file.Content != "package chat\n" {
		t.Fatalf("content = %q", file.Content)
	}
	if file.Binary || file.Truncated {
		t.Fatalf("file = %+v, want plain text", file)
	}
	if file.Path != "internal/chat/service.go" {
		t.Fatalf("path = %q", file.Path)
	}
}

func TestBrowserReadRejectsDirectory(t *testing.T) {
	browser, _ := newBrowser(t)

	if _, err := browser.Read("internal"); err == nil {
		t.Fatal("reading a directory should fail")
	} else if !strings.Contains(err.Error(), "目录") {
		// 文案已改为直接进界面的中文（「是目录，无法作为文件预览」）：
		// 用户看到的就是这一句，不能再回到 `is a directory` 的内部诊断口吻。
		t.Fatalf("err = %v, want 目录", err)
	}
}

func TestBrowserReadDetectsBinary(t *testing.T) {
	browser, root := newBrowser(t)
	if err := os.WriteFile(filepath.Join(root, "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatalf("write binary: %v", err)
	}

	file, err := browser.Read("blob.bin")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !file.Binary {
		t.Fatal("binary file should be flagged")
	}
	if file.Content != "" {
		t.Fatalf("content = %q, want empty for binary", file.Content)
	}
}

func TestBrowserReadTruncatesLargeFile(t *testing.T) {
	browser, root := newBrowser(t)
	large := strings.Repeat("a", maxBrowseBytes+1024)
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(large), 0o644); err != nil {
		t.Fatalf("write large file: %v", err)
	}

	file, err := browser.Read("big.txt")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !file.Truncated {
		t.Fatal("large file should be truncated")
	}
	if len(file.Content) != maxBrowseBytes {
		t.Fatalf("content length = %d, want %d", len(file.Content), maxBrowseBytes)
	}
}

func TestBrowserPreviewUTF8Boundary(t *testing.T) {
	browser, root := newBrowser(t)
	prefix := strings.Repeat("a", maxBrowseBytes-1)
	for _, test := range []struct {
		input  string
		want   string
		binary bool
	}{
		{prefix + "好", prefix, false},
		{"abc\xffxyz", "", true},
		{"\xff" + prefix + "好", "", true},
	} {
		if err := os.WriteFile(filepath.Join(root, "test.txt"), []byte(test.input), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := browser.Read("test.txt")
		if err != nil || file.Content != test.want || file.Binary != test.binary {
			t.Fatalf("preview: binary=%v len=%d err=%v", file.Binary, len(file.Content), err)
		}
	}
}

func TestBrowserPreviewMedia(t *testing.T) {
	browser, root := newBrowser(t)
	for name, mime := range map[string]string{
		"a.PNG": "image/png", "b.ico": "image/x-icon", "c.pdf": "application/pdf",
		"d.aac": "audio/aac", "e.avi": "video/x-msvideo", "f.opus": "audio/ogg",
		"g.ogv": "video/ogg", "h.m4v": "video/mp4", "i.oga": "audio/ogg",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := browser.ReadBinary(name)
		if err != nil || file.MimeType != mime || file.DataURL != "data:"+mime+";base64,aW1n" || file.Truncated {
			t.Fatalf("preview %s: %+v, %v", name, file, err)
		}
	}
}

func TestBrowserRequiresPath(t *testing.T) {
	browser, _ := newBrowser(t)
	if _, err := browser.Read("   "); err == nil {
		t.Fatal("empty path should be rejected")
	}
}

// TestResolveStripsFileURI 验证 file:/// 前缀被剥掉。
//
// 模型照抄 Markdown 时经常写出 `file:///D:/x/y.png`；
// 不剥就会当成相对路径拼到工作目录下，得到一个必然不存在的路径。
func TestResolveStripsFileURI(t *testing.T) {
	root := t.TempDir()
	w := &workspace{root: root}
	target := filepath.Join(root, "a.png")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// 用工作区内路径构造 file URI，避免依赖盘符。
	uri := "file:///" + filepath.ToSlash(target)
	got, err := w.resolve(uri)
	if err != nil {
		t.Fatalf("resolve(%q): %v", uri, err)
	}
	if got != filepath.Clean(target) {
		t.Fatalf("resolved = %q, want %q", got, filepath.Clean(target))
	}
}

// TestResolveRejectsAbsoluteOutsideWorkspace 验证绝对路径不能越界。
//
// 这是「相对路径 / 绝对路径都能读」与「不能读宿主任意文件」的分界线：
// 绝对路径只有落在工作区内才允许。
func TestResolveRejectsAbsoluteOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	w := &workspace{root: root}
	if _, err := w.resolve(outside); err == nil {
		t.Fatal("工作区外的绝对路径必须被拒绝")
	}
}
