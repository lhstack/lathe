package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/provider"
)

func TestMediaPreviewRangeAndLimit(t *testing.T) {
	app := NewApp(nil, nil)
	t.Cleanup(app.media.close)
	path := filepath.Join(t.TempDir(), "长视频.mp4")
	if err := os.WriteFile(path, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxMediaPreviewSize); err != nil {
		t.Fatal(err)
	}
	in := MediaPreviewRequest{Scope: "filesystem", Path: path}
	preview, err := app.OpenMediaPreview(in)
	if err != nil || preview.Size != 200<<20 || preview.MimeType != "video/mp4" || !strings.HasPrefix(preview.StreamURL, "http://127.0.0.1:") || strings.Contains(preview.StreamURL, "长视频") {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	request := func(url, method, span string, status int) http.Header {
		t.Helper()
		r, err := http.NewRequest(method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if span != "" {
			r.Header.Set("Range", span)
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s %q: %s", method, span, resp.Status)
		}
		if status == http.StatusPartialContent {
			data, err := io.ReadAll(io.LimitReader(resp.Body, 10))
			if err != nil || string(data) != "3456" || resp.Header.Get("Content-Range") != "bytes 3-6/209715200" {
				t.Fatalf("range: %q %v %v", data, resp.Header, err)
			}
		}
		return resp.Header
	}
	h := request(preview.StreamURL, "HEAD", "", 200)
	if h.Get("Content-Length") != "209715200" || h.Get("Content-Type") != "video/mp4" || h.Get("Accept-Ranges") != "bytes" {
		t.Fatal(h)
	}
	request(preview.StreamURL, "GET", "bytes=3-6", 206)
	request(preview.StreamURL, "GET", "bytes=209715200-", 416)
	request(preview.StreamURL+"x", "GET", "", 404)
	if err := os.Truncate(path, maxMediaPreviewSize+1); err != nil {
		t.Fatal(err)
	}
	request(preview.StreamURL, "GET", "bytes=3-6", 410)
	if _, err := app.OpenMediaPreview(in); err == nil || !strings.Contains(err.Error(), "200 MB") {
		t.Fatalf("missing size error: %v", err)
	}
}

func TestMediaPreviewRejectsInvalidSource(t *testing.T) {
	app := NewApp(nil, nil)
	t.Cleanup(app.media.close)
	path := filepath.Join(t.TempDir(), "empty.wav")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, req := range []MediaPreviewRequest{
		{Scope: "filesystem", Path: path},
		{Scope: "filesystem", Path: "relative.mp3"},
		{Scope: "filesystem", Path: filepath.Join(t.TempDir(), "doc.pdf"), MimeType: "audio/mpeg"},
		{Scope: "attachment", Path: path, MimeType: "text/html"},
		{Scope: "workspace", Path: path, SessionID: "missing"},
	} {
		if _, err := app.OpenMediaPreview(req); err == nil {
			t.Fatalf("accepted %+v", req)
		}
	}
}

func TestMediaPreviewWorkspaceAndAttachment(t *testing.T) {
	app, _ := newTestApp(t)
	t.Cleanup(app.service.Close)
	t.Cleanup(app.media.close)
	if _, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat); err != nil {
		t.Fatal(err)
	}
	session, err := app.CreateSession("", app.cfg.WorkDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(app.cfg.DataDir, "attachments"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		root string
		in   MediaPreviewRequest
	}{
		{app.cfg.WorkDir, MediaPreviewRequest{Scope: "workspace", SessionID: session.ID, Path: "音频.wav"}},
		{app.cfg.DataDir, MediaPreviewRequest{Scope: "attachment", Path: "attachments/sound.bin", MimeType: "audio/wav"}},
	} {
		if err := os.WriteFile(filepath.Join(item.root, item.in.Path), []byte("RIFF"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := app.OpenMediaPreview(item.in)
		if err != nil || out.Size != 4 || out.MimeType != "audio/wav" || out.StreamURL == "" {
			t.Fatalf("%s: %+v %v", item.in.Scope, out, err)
		}
	}
	if _, err := app.OpenMediaPreview(MediaPreviewRequest{Scope: "attachment", Path: "../音频.wav", MimeType: "audio/wav"}); err == nil {
		t.Fatal("invalid attachment path accepted")
	}
}
