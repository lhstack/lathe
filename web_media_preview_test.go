//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebMediaPreviewTicket(t *testing.T) {
	app := NewApp(nil, nil)
	t.Cleanup(app.media.close)
	handler, err := webHandler(app, "test-secret")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "voice.wav")
	if err := os.WriteFile(path, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal([]MediaPreviewRequest{{Scope: "filesystem", Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	issue := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://lathe.test/api/call/OpenMediaPreview", bytes.NewReader(body))
		r.Header.Set("Origin", "https://lathe.test")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := issue(""); w.Code != 401 {
		t.Fatalf("missing authentication: %d", w.Code)
	}
	w := issue("test-secret")
	var preview MediaPreview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &preview) != nil || !strings.HasPrefix(preview.StreamURL, mediaRoute) || strings.Contains(preview.StreamURL, "voice") || app.media.server != nil {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	get := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, preview.StreamURL, nil)
		r.Header.Set("Range", "bytes=-3")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := get(); w.Code != 206 || w.Body.String() != "789" || w.Header().Get("Content-Type") != "audio/wav" {
		t.Fatalf("suffix range: %d %s", w.Code, w.Body)
	}
	id := strings.TrimPrefix(preview.StreamURL, mediaRoute)
	file := app.media.tickets[id]
	file.expires = time.Now().Add(-time.Second)
	app.media.tickets[id] = file
	if w := get(); w.Code != 404 {
		t.Fatalf("expired ticket: %d", w.Code)
	}
}
