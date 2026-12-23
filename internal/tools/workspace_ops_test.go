package tools

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceRenameMoveDeleteAndZipDownload(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	if err := os.Mkdir(filepath.Join(root, "box"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dest"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "box", "old.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := browser.Rename("box/old.txt", "new.txt"); err != nil {
		t.Fatal(err)
	}
	if err := browser.Move([]string{"box/new.txt"}, "dest"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "dest", "new.txt")); err != nil || string(got) != "hello" {
		t.Fatalf("moved file = %q, %v", got, err)
	}
	archive, err := browser.Download("dest")
	if err != nil {
		t.Fatal(err)
	}
	if archive.Name != "dest.zip" || archive.MimeType != "application/zip" {
		t.Fatalf("archive metadata = %+v", archive)
	}
	data, err := base64.StdEncoding.DecodeString(archive.Data)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "new.txt" {
		t.Fatalf("zip entries = %+v", zr.File)
	}
	reader, err := zr.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(got) != "hello" {
		t.Fatalf("zip content = %q, %v", got, err)
	}
	if err := browser.Delete([]string{"dest/new.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "dest", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("file still exists, err=%v", err)
	}
	if err := browser.Delete([]string{"."}); err == nil {
		t.Fatal("deleting workspace root should fail")
	}
}

func TestWorkspaceWriteTextChecksRevisionAndWorkspaceBoundary(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	path := filepath.Join(root, "Main.java")
	original := []byte("class Main {}\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	preview, err := browser.Read("Main.java")
	if err != nil || !preview.Editable || preview.Revision == "" {
		t.Fatalf("preview = %+v, err = %v", preview, err)
	}
	if _, err := browser.WriteText("Main.java", "class Main { int value; }\n", preview.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := browser.WriteText("Main.java", "stale", preview.Revision); err == nil {
		t.Fatal("stale revision must be rejected")
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := browser.WriteText(outside, "changed", ""); err == nil {
		t.Fatal("absolute path outside workspace must be rejected")
	}
	link := filepath.Join(root, "outside-link.txt")
	if err := os.Symlink(outside, link); err == nil {
		if _, err := browser.WriteText("outside-link.txt", "changed", preview.Revision); err == nil {
			t.Fatal("workspace symlink to outside file must be rejected")
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "outside" {
		t.Fatalf("outside file changed: %q, err=%v", data, err)
	}
}

func TestWorkspaceCreateFileAndDirectoryStayInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	createdDir, err := browser.CreateDirectory(".", "new-dir")
	if err != nil || createdDir != "new-dir" {
		t.Fatalf("created directory=%q err=%v", createdDir, err)
	}
	createdFile, err := browser.CreateFile(createdDir, "note.txt")
	if err != nil || createdFile != "new-dir/note.txt" {
		t.Fatalf("created file=%q err=%v", createdFile, err)
	}
	if info, err := os.Stat(filepath.Join(root, createdFile)); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("created file info=%v err=%v", info, err)
	}
	if _, err := browser.CreateFile(".", "../outside.txt"); err == nil {
		t.Fatal("expected path traversal name rejection")
	}
	if _, err := browser.CreateDirectory(".", "new-dir"); err == nil {
		t.Fatal("expected existing directory collision")
	}
}

func TestResolveWorkspaceEntryForFileManager(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	dir, err := browser.CreateDirectory(".", "代码 示例")
	if err != nil {
		t.Fatal(err)
	}
	file, err := browser.CreateFile(dir, "hello world.txt")
	if err != nil {
		t.Fatal(err)
	}
	// 文件与目录都要把条目本身交给系统定位，而不是传它的上级目录。
	for _, path := range []string{dir, file} {
		if got, err := browser.ResolveWorkspaceEntry(path); err != nil || got != filepath.Join(root, path) {
			t.Fatalf("resolve %q = %q, %v", path, got, err)
		}
	}
	outside := t.TempDir()
	invalid := []string{"", ".", dir + "/..", "..", outside, dir + "/missing"}
	if err := os.Symlink(outside, filepath.Join(root, "external")); err == nil {
		invalid = append(invalid, "external")
	}
	for _, path := range invalid {
		if got, err := browser.ResolveWorkspaceEntry(path); err == nil || got != "" {
			t.Fatalf("unexpected reveal target for %q: %q, %v", path, got, err)
		}
	}
}

func TestWorkspaceMoveIntoCurrentDirectoryIsNoop(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := browser.Move([]string{"note.txt"}, "."); err != nil {
		t.Fatalf("moving a file to its current directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "note.txt")); err != nil {
		t.Fatalf("file disappeared after no-op move: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := browser.Move([]string{"folder"}, "folder"); err != nil {
		t.Fatalf("moving a directory onto itself: %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, "folder")); err != nil || !info.IsDir() {
		t.Fatalf("directory changed after no-op move: info=%v err=%v", info, err)
	}
}

func TestWorkspaceMoveRejectsMovingDirectoryInsideItself(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	if err := os.MkdirAll(filepath.Join(root, "a", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := browser.Move([]string{"a"}, "a/child"); err == nil {
		t.Fatal("move into itself should fail")
	}
}

func TestDownloadPreviewSupportsOutsideFileAndRejectsDirectory(t *testing.T) {
	root := t.TempDir()
	browser := NewBrowser(root)
	outsideDir := t.TempDir()
	filePath := filepath.Join(outsideDir, "referenced.txt")
	if err := os.WriteFile(filePath, []byte("preview download"), 0o600); err != nil {
		t.Fatal(err)
	}
	item, err := browser.DownloadPreview(filePath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(item.Data)
	if err != nil || string(data) != "preview download" || item.Name != "referenced.txt" {
		t.Fatalf("download = %+v, decoded %q, err=%v", item, data, err)
	}
	if _, err := browser.DownloadPreview(outsideDir); err == nil {
		t.Fatal("preview directory must not be offered as a file download")
	}
}
