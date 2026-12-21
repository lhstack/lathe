//go:build !web

package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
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

func TestDesktopMarkdownExportSavesOnlyInChosenDirectory(t *testing.T) {
	app, st := newTestApp(t)
	root, dest := t.TempDir(), t.TempDir()
	session, err := st.CreateSession(app.ctx, store.Session{ID: "markdown-test", Title: "../周报:会话?", WorkDir: root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveSessionMarkdownDownload(session.ID, dest); err == nil || !strings.Contains(err.Error(), "没有可导出") {
		t.Fatalf("empty session: %v", err)
	}
	if _, err := st.AppendMessage(app.ctx, store.Message{ID: "msg", SessionID: session.ID, Role: "user", Content: "中文正文"}); err != nil {
		t.Fatal(err)
	}
	path, err := app.SaveSessionMarkdownDownload(session.ID, dest)
	if err != nil || path != filepath.Join(dest, "_周报_会话_.md") {
		t.Fatalf("export path = %q, err = %v", path, err)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), "## 用户\n\n中文正文") {
		t.Fatalf("export = %q, err = %v", got, err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveSessionMarkdownDownload(session.ID, dest); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("duplicate save: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
		t.Fatalf("existing file changed: %q, %v", got, err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatalf("workspace files: %v, %v", files, err)
	}
}
