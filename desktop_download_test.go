//go:build !web

package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/attachments"
	"lathe/internal/config"
	"lathe/internal/fileops"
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
	result, err := app.SaveWorkspaceDownload(session.ID, []string{"a.dat", "b.dat"}, dest)
	archivePath := result.Path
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
	for _, save := range []func() (fileops.SaveResult, error){
		func() (fileops.SaveResult, error) { return app.SavePreviewDownload(session.ID, outside, dest) },
		func() (fileops.SaveResult, error) { return app.SaveFileSystemDownload([]string{outside}, t.TempDir()) },
	} {
		result, err := save()
		path := result.Path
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
	result, err := app.SaveSessionMarkdownDownload(session.ID, dest)
	path := result.Path
	if err != nil || path != filepath.Join(dest, "_周报_会话_.md") {
		t.Fatalf("export path = %q, err = %v", path, err)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), "## 用户\n\n中文正文") {
		t.Fatalf("export = %q, err = %v", got, err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflict, err := app.SaveSessionMarkdownDownload(session.ID, dest)
	if err != nil || conflict.Path != path || conflict.ConflictToken == "" {
		t.Fatalf("expected conflict: %+v, %v", conflict, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
		t.Fatalf("existing file changed: %q, %v", got, err)
	}
	if err := app.ResolveDownloadConflict(conflict.ConflictToken, true); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), "中文正文") {
		t.Fatalf("not replaced: %q, %v", got, err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatalf("workspace files: %v, %v", files, err)
	}
}

func TestDesktopModelCapabilityTemplateUsesSharedDownload(t *testing.T) {
	app, _ := newTestApp(t)
	dest := t.TempDir()
	result, err := app.SaveModelCapabilityTemplateDownload(dest)
	path := result.Path
	if err != nil || path != filepath.Join(dest, "model-capability-template.csv") {
		t.Fatalf("saved path = %q, %v", path, err)
	}
	export, err := app.DownloadModelCapabilityTemplate()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || base64.StdEncoding.EncodeToString(got) != export.Data {
		t.Fatalf("desktop and browser template differ: %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, overwrite := range []bool{false, true} {
		conflict, err := app.SaveModelCapabilityTemplateDownload(dest)
		if err != nil || conflict.Path != path || conflict.ConflictToken == "" {
			t.Fatalf("conflict: %+v, %v", conflict, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
			t.Fatalf("overwrote before confirmation: %q, %v", got, err)
		}
		if err := app.ResolveDownloadConflict(conflict.ConflictToken, overwrite); err != nil {
			t.Fatal(err)
		}
		if err := app.ResolveDownloadConflict(conflict.ConflictToken, true); err == nil {
			t.Fatal("reused token")
		}
	}
	if got, err := os.ReadFile(path); err != nil || base64.StdEncoding.EncodeToString(got) != export.Data {
		t.Fatalf("replacement: %q, %v", got, err)
	}
}

func TestDesktopAttachmentOriginalAndDraft(t *testing.T) {
	app, _ := newTestApp(t)
	dest := t.TempDir()
	data := bytes.Repeat([]byte{0, 1, 255}, 75000)
	item, err := attachments.NewStore(app.cfg.DataDir).Save(attachments.Input{Name: "原件.bin", Base64Data: base64.StdEncoding.EncodeToString(data)})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := app.SaveAttachmentDownload(item.Name, item.Path, "", dest)
	if err != nil || saved.Path != filepath.Join(dest, item.Name) {
		t.Fatalf("stored: %+v, %v", saved, err)
	}
	if got, err := os.ReadFile(saved.Path); err != nil || !bytes.Equal(got, data) {
		t.Fatal("stored attachment truncated")
	}
	conflict, err := app.SaveAttachmentDownload(item.Name, "", "data:text/plain;base64,ZHJhZnQ=", dest)
	if err != nil || conflict.ConflictToken == "" {
		t.Fatalf("draft: %+v, %v", conflict, err)
	}
	if err := app.ResolveDownloadConflict(conflict.ConflictToken, true); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(saved.Path); err != nil || string(got) != "draft" {
		t.Fatalf("draft bytes: %q, %v", got, err)
	}
	for _, rel := range []string{"../outside", "data.db", filepath.Join(app.cfg.DataDir, "attachments", "x")} {
		if _, err := app.SaveAttachmentDownload("x", rel, "", dest); err == nil {
			t.Errorf("invalid attachment: %s", rel)
		}
	}
	if _, err := app.SaveAttachmentDownload("../x", "", "ZHJhZnQ=", dest); err == nil {
		t.Fatal("accepted path as filename")
	}
}
