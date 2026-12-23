package filesystem

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListPreviewRenameMoveAndDownload(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "folder")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "note.txt")
	if err := os.WriteFile(file, []byte("hello\nworld\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := List(root)
	if err != nil || len(listing.Entries) != 2 || !listing.Entries[0].IsDir {
		t.Fatalf("listing=%+v err=%v", listing, err)
	}
	preview, err := ReadPreview(file)
	if err != nil || preview.Content != "hello\nworld\n" || preview.TotalLines != 2 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	newPath, err := Rename(file, "renamed.txt")
	if err != nil || filepath.Base(newPath) != "renamed.txt" {
		t.Fatalf("rename=%q err=%v", newPath, err)
	}
	if err := Move([]string{newPath}, sub); err != nil {
		t.Fatal(err)
	}
	result, err := CreateDownload([]string{sub})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(decoded), int64(len(decoded)))
	if err != nil {
		t.Fatalf("zip decode: %v", err)
	}
	found := false
	for _, item := range archive.File {
		if item.Name == "folder/renamed.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("zip entries missing moved file")
	}
}

func TestFileSystemSaveTextRequiresAnExplicitAbsolutePathAndRevision(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.md")
	original := []byte("# Original\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	preview, err := ReadPreview(path)
	if err != nil || !preview.Editable || preview.Revision == "" {
		t.Fatalf("preview = %+v, err = %v", preview, err)
	}
	revision, err := SaveText(path, "# Edited\n", preview.Revision)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(path)
	if err != nil || string(updated) != "# Edited\n" || revision == preview.Revision {
		t.Fatalf("updated = %q, revision = %q, err = %v", updated, revision, err)
	}
	if _, err := SaveText(path, "stale", preview.Revision); err == nil {
		t.Fatal("stale preview must not overwrite a newer file")
	}
	if _, err := SaveText("relative.txt", "content", preview.Revision); err == nil {
		t.Fatal("relative external path must be rejected")
	}
}

func TestFileSystemListMarksOnlySmallRegularTextFilesEditable(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"values.csv": "a,b\n1,2\n",
		"image.png":  "not an image",
		"large.txt":  strings.Repeat("x", 200*1024+1),
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	editable := map[string]bool{}
	for _, entry := range listing.Entries {
		editable[entry.Name] = entry.Editable
	}
	if !editable["values.csv"] || editable["image.png"] || editable["large.txt"] {
		t.Fatalf("editable flags = %+v", editable)
	}
}

func TestDeleteRemovesFileAndDirectoryTree(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "remove.txt")
	directory := filepath.Join(root, "remove-dir")
	nested := filepath.Join(directory, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "child.txt"), []byte("child"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Delete([]string{file, directory}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, directory} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("deleted path still exists or stat failed: %s: %v", path, err)
		}
	}
}

func TestDeleteRejectsFilesystemRootAndMissingPathBeforeDeleting(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	volumeRoot := filepath.VolumeName(root) + string(filepath.Separator)
	if err := Delete([]string{file, volumeRoot}); err == nil {
		t.Fatal("expected filesystem root deletion rejection")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("prevalidation should not partially delete selections: %v", err)
	}
	if err := Delete([]string{filepath.Join(root, "missing")}); err == nil {
		t.Fatal("expected missing path error")
	}
}

func TestDeleteRemovesSymlinkWithoutFollowingTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target.txt")
	link := filepath.Join(root, "link")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := Delete([]string{link}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists or stat failed: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatalf("symlink target was affected: data=%q err=%v", data, err)
	}
}

func TestCreateFileCreatesWithoutOverwriting(t *testing.T) {
	root := t.TempDir()
	path, err := CreateFile(root, "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("created file info=%v err=%v", info, err)
	}
	if _, err := CreateFile(root, "note.txt"); err == nil {
		t.Fatal("expected existing file collision")
	}
}

func TestCopyEntryCopiesDirectoryTreeAndPreservesSymlinks(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "a.txt"), []byte("payload"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "nested", "b.txt"), []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(source, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	target := filepath.Join(root, "target")
	if err := copyEntry(source, target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "nested", "b.txt")); err != nil || string(data) != "nested" {
		t.Fatalf("copied nested file=%q err=%v", data, err)
	}
	if link, err := os.Readlink(filepath.Join(target, "link")); err != nil || link != "a.txt" {
		t.Fatalf("copied link=%q err=%v", link, err)
	}
}

func TestMoveIntoCurrentDirectoryIsNoop(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "note.txt")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Move([]string{file}, root); err != nil {
		t.Fatalf("moving a file to its current directory: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("file disappeared after no-op move: %v", err)
	}
	directory := filepath.Join(root, "folder")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Move([]string{directory}, directory); err != nil {
		t.Fatalf("moving a directory onto itself: %v", err)
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		t.Fatalf("directory changed after no-op move: info=%v err=%v", info, err)
	}
}

func TestMoveRejectsMovingDirectoryIntoItself(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Move([]string{root}, child); err == nil {
		t.Fatal("expected self-descendant move rejection")
	}
}

func TestDownloadRejectsTopLevelSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := CreateDownload([]string{link}); err == nil {
		t.Fatal("expected symlink rejection")
	}
}
