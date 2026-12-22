package fileops

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveDownloadPreservesBytesAndDoesNotOverwrite(t *testing.T) {
	source := filepath.Join(t.TempDir(), "原始资源.bin")
	want := []byte{0, 0xff, 'a', '\r', '\n'}
	if err := os.WriteFile(source, want, 0o600); err != nil {
		t.Fatal(err)
	}
	download := FileDownload(source, 0)
	dest := t.TempDir()
	path, err := download.SaveTo(dest)
	if err != nil || path != filepath.Join(dest, "原始资源.bin") {
		t.Fatalf("path = %q, err = %v", path, err)
	}
	if err := os.WriteFile(source, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := download.SaveTo(dest); err == nil {
		t.Fatal("second save overwrote the first")
	}
	if _, err := download.SaveTo("relative"); err == nil {
		t.Fatal("accepted a relative directory")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("saved bytes = %v, err = %v", got, err)
	}
}

func TestSaveArchiveInsideSourceSkipsTemporaryOutput(t *testing.T) {
	source := filepath.Join(t.TempDir(), "notes")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := ZipDownload("notes.zip", []string{source}, false, 0, 0).SaveTo(source)
	if err != nil {
		t.Fatal(err)
	}
	var saver DownloadSaver
	conflict, err := saver.Save(ZipDownload("notes.zip", []string{source}, false, 0, 0), source)
	if err != nil || conflict.ConflictToken == "" {
		t.Fatalf("archive conflict: %+v, %v", conflict, err)
	}
	if err := saver.Resolve(conflict.ConflictToken, true); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var names []string
	for _, item := range archive.File {
		names = append(names, item.Name)
	}
	if got := strings.Join(names, ","); got != "notes/,notes/note.txt" {
		t.Fatalf("unexpected ZIP entries: %s", got)
	}
}

func TestFailedDownloadLeavesNoPartialFile(t *testing.T) {
	source := filepath.Join(t.TempDir(), "oversize.bin")
	if err := os.WriteFile(source, []byte("oversize"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	for _, download := range []Download{
		FileDownload(source, 1),
		ZipDownload("oversize.zip", []string{source}, false, 1, 0),
	} {
		if _, err := download.SaveTo(dest); err == nil {
			t.Fatal("expected size limit to fail")
		}
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 0 {
		t.Fatalf("destination entries = %v, err = %v", entries, err)
	}
}

func TestDownloadConfirmationProtectsOriginalAndRechecksAtPublish(t *testing.T) {
	var saver DownloadSaver
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("got %q, want %q, err=%v", got, want, err)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Fatalf("leftovers: %v, %v", files, err)
		}
	}
	confirm := func(d Download) string {
		t.Helper()
		result, err := saver.Save(d, dir)
		if err != nil || result.ConflictToken == "" || result.Path != path {
			t.Fatalf("conflict: %+v, %v", result, err)
		}
		return result.ConflictToken
	}
	d := TextDownload("report.md", "text/plain", "new")
	stale := confirm(d)
	token := confirm(d)
	if err := saver.Resolve(stale, true); err == nil {
		t.Fatal("old token was accepted")
	}
	if err := saver.Resolve(token, false); err != nil {
		t.Fatal(err)
	}
	check("original")
	failed := confirm(StreamDownload("report.md", "", func(w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		return errors.New("failed")
	}))
	if err := saver.Resolve(failed, true); err == nil {
		t.Fatal("failed writer reported success")
	}
	check("original")
	token = confirm(d)
	if err := os.WriteFile(path, []byte("changed before confirm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saver.Resolve(token, true); !errors.Is(err, errDownloadChanged) {
		t.Fatalf("changed file: %v", err)
	}
	check("changed before confirm")
	token = confirm(StreamDownload("report.md", "", func(w io.Writer) error {
		return os.WriteFile(path, []byte("newer"), 0o600)
	}))
	if err := saver.Resolve(token, true); !errors.Is(err, errDownloadChanged) {
		t.Fatalf("changed during write: %v", err)
	}
	check("newer")
	if err := saver.Resolve(confirm(d), true); err != nil {
		t.Fatal(err)
	}
	check("new")
}

func TestDownloadRejectsSelfDirectoryAndSymlink(t *testing.T) {
	var saver DownloadSaver
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []Download{FileDownload(path, 0), ZipDownload("source", []string{path}, false, 0, 0), TextDownload("folder", "", "x")} {
		if result, err := saver.Save(d, dir); err == nil || result.ConflictToken != "" {
			t.Fatalf("unexpected confirmation: %+v, %v", result, err)
		}
	}
	if err := os.Symlink(path, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if _, err := saver.Save(TextDownload("link", "", "x"), dir); err == nil {
		t.Fatal("accepted symlink")
	}
}
