//go:build !web

package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"lathe/internal/config"
	"lathe/internal/provider"
)

func TestDesktopDownloadsRespectWorkspaceAndSaveToChosenDirectory(t *testing.T) {
	app, _ := newTestApp(t)
	if _, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	session, err := app.CreateSession("下载测试", root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "resource.dat")
	want := []byte{0, 0xff, '\r', '\n'}
	for _, path := range []string{outside, filepath.Join(root, "a.dat"), filepath.Join(root, "b.dat")} {
		if err := os.WriteFile(path, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	if _, err := app.SaveWorkspaceDownload(session.ID, []string{outside}, dest); err == nil {
		t.Fatal("session file browser must reject files outside its workspace")
	}
	archivePath, err := app.SaveWorkspaceDownload(session.ID, []string{"a.dat", "b.dat"}, dest)
	if err != nil || archivePath != filepath.Join(dest, "selected-items.zip") {
		t.Fatalf("archive path = %q, err = %v", archivePath, err)
	}
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	for _, name := range []string{"a.dat", "b.dat"} {
		file, err := archive.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
	for _, save := range []func() (string, error){
		func() (string, error) { return app.SavePreviewDownload(session.ID, outside, dest) },
		func() (string, error) { return app.SaveFileSystemDownload([]string{outside}, t.TempDir()) },
	} {
		path, err := save()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("download at %q = %v, err = %v", path, got, err)
		}
	}
}
