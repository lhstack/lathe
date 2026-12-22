package textfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveReplacesTextAndPreservesPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Main.java")
	original := []byte("class Main {}\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	// Windows 和进程的 umask 都可能改变创建时的权限，以保存前的实际值为准。
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	revision, err := Save(path, "class Main { /* edited */ }\n", Revision(original))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "class Main { /* edited */ }\n" {
		t.Fatalf("saved content = %q, err = %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := info.Mode().Perm(), before.Mode().Perm(); got != want {
		t.Fatalf("saved permissions = %#o, want %#o", got, want)
	}
	if revision != Revision(got) {
		t.Fatalf("revision = %q, want hash of saved content %q", revision, Revision(got))
	}
}

func TestSaveRejectsChangedFileWithoutOverwriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("external edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(path, "my edit", Revision([]byte("original"))); err == nil || !strings.Contains(err.Error(), "外部修改") {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "external edit" {
		t.Fatalf("external content was overwritten: %q, err = %v", got, err)
	}
}

func TestSaveRejectsUnsupportedBinaryOversizedAndSymlinkFiles(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "image.png")
	if err := os.WriteFile(binary, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(binary, "text", Revision([]byte("image"))); err == nil {
		t.Fatal("expected unsupported extension rejection")
	}

	path := filepath.Join(root, "data.csv")
	if err := os.WriteFile(path, []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(path, "new", Revision([]byte{0, 1, 2})); err == nil {
		t.Fatal("expected binary file rejection")
	}

	if err := os.WriteFile(path, []byte("small"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(path, strings.Repeat("x", MaxBytes+1), Revision([]byte("small"))); err == nil {
		t.Fatal("expected oversized content rejection")
	}

	link := filepath.Join(root, "linked.txt")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := Save(link, "new", Revision([]byte("small"))); err == nil {
		t.Fatal("expected symlink rejection")
	}
}

func TestEditablePathIncludesCommonTextFormatsOnly(t *testing.T) {
	for _, path := range []string{"data.csv", "notes.txt", "README.md", "Main.java", "app.js", "source.tsx", "config.yaml", "Dockerfile", ".gitignore"} {
		if !IsEditablePath(path) {
			t.Errorf("%q should be editable", path)
		}
	}
	for _, path := range []string{"photo.png", "movie.mp4", "report.pdf", "archive.zip"} {
		if IsEditablePath(path) {
			t.Errorf("%q should not be editable", path)
		}
	}
}
