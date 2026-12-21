package fileops

import (
	"archive/zip"
	"bytes"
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
