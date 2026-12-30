//go:build web

package fileops

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareWebCancellationAndLimits(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, dir)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	plan := StreamDownload("file.txt", "text/plain", func(w io.Writer) error {
		if _, err := io.WriteString(w, "started"); err != nil {
			return err
		}
		cancel()
		_, err := io.WriteString(w, "cancelled")
		return err
	})
	if _, err := plan.PrepareWeb(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("left temporary files", err)
	}
	name := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(name, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, plan := range []Download{FileDownload(name, 3), NamedFileDownload("../unsafe", name, 0), ZipDownload("limited.zip", []string{name}, false, 1, 0)} {
		if f, err := plan.PrepareWeb(t.Context()); err == nil {
			f.Cleanup()
			t.Fatal("invalid download accepted")
		}
	}
	f, err := FileDownload(name, 4).PrepareWeb(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "source.txt" {
		t.Fatal("incorrect cleanup", err)
	}
}
