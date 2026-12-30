//go:build web

package main

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// Exercise the actual plans rather than replacing them with the browser fixtures.
func TestWebDownloadSources(t *testing.T) {
	app, st := newTestApp(t)
	if _, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	session, err := app.CreateSession("ticket-session", root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(app.ctx, store.Message{ID: "msg", SessionID: session.ID, Role: "assistant", Content: "导出正文", Reasoning: "非导出内容"}); err != nil {
		t.Fatal(err)
	}
	prompt, err := app.SavePrompt(store.Prompt{Name: "下载测试", Content: "选中的提示词"})
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "external.txt")
	attachments := filepath.Join(app.cfg.DataDir, "attachments")
	if err := os.MkdirAll(attachments, 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		filepath.Join(root, "a.txt"):              "workspace-original",
		filepath.Join(root, "b.txt"):              "workspace-second",
		outside:                                   "preview-only",
		filepath.Join(attachments, "fixture.bin"): "stored-original",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h, err := webHandler(app, "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.closeWebDownloads)
	for _, tc := range []struct {
		in             downloadRequest
		name, contains string
	}{
		{downloadRequest{Scope: "workspace", SessionID: session.ID, Paths: []string{"a.txt"}}, "a.txt", "workspace-original"},
		{downloadRequest{Scope: "workspace", SessionID: session.ID, Paths: []string{"a.txt", "b.txt"}}, "selected-items.zip", "PK"},
		{downloadRequest{Scope: "preview", SessionID: session.ID, Paths: []string{outside}}, "external.txt", "preview-only"},
		{downloadRequest{Scope: "attachment", Name: "原始.txt", Paths: []string{"attachments/fixture.bin"}}, "原始.txt", "stored-original"},
		{downloadRequest{Scope: "markdown", SessionID: session.ID}, "ticket-session.md", "导出正文"},
		{downloadRequest{Scope: "prompts", IDs: []string{prompt.ID}}, "prompts.json", "选中的提示词"},
		{downloadRequest{Scope: "model-template"}, "model-capability-template.csv", "\ufeffmodel_id,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := postDownload(t, h, tc.in, "fixture-secret", http.StatusOK)
			if link.Name != tc.name {
				t.Fatalf("filename = %q", link.Name)
			}
			var result bytes.Buffer
			var etag string
			for _, span := range []string{"bytes=0-2", "bytes=3-"} {
				req := httptest.NewRequest(http.MethodGet, link.URL, nil)
				req.Header.Set("Range", span)
				if etag != "" {
					req.Header.Set("If-Range", etag)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusPartialContent || w.Header().Get("ETag") == "" {
					t.Fatalf("status = %d", w.Code)
				}
				etag = w.Header().Get("ETag")
				result.Write(w.Body.Bytes())
			}
			if !strings.Contains(result.String(), tc.contains) || strings.Contains(result.String(), "非导出内容") {
				t.Fatal("wrong payload")
			}
			if tc.name == "selected-items.zip" {
				z, err := zip.NewReader(bytes.NewReader(result.Bytes()), int64(result.Len()))
				if err != nil || len(z.File) != 2 || z.File[0].Name != "a.txt" || z.File[1].Name != "b.txt" {
					t.Fatal("wrong ZIP entries", err)
				}
			}
		})
	}
	for _, in := range []downloadRequest{
		{Scope: "workspace", SessionID: session.ID, Paths: []string{outside}},
		{Scope: "preview", SessionID: session.ID, Paths: []string{root}},
		{Scope: "attachment", Name: "bad.txt", Paths: []string{"../fixture.bin"}},
		{Scope: "attachment", Name: "draft.txt"},
	} {
		postDownload(t, h, in, "fixture-secret", http.StatusBadRequest)
	}
}
