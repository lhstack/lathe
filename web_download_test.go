//go:build web

package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"lathe/internal/fileops"
)

func downloadHandler(t *testing.T) http.Handler {
	t.Helper()
	app := NewApp(nil, nil)
	h, err := webHandler(app, "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.closeWebDownloads)
	return h
}

func postDownload(t *testing.T, h http.Handler, in downloadRequest, token string, want int) downloadLink {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "https://lathe.test/api/download", bytes.NewReader(body))
	r.Header.Set("Origin", "https://lathe.test")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("prepare: %d %s", w.Code, w.Body)
	}
	var link downloadLink
	if want == 200 && (json.Unmarshal(w.Body.Bytes(), &link) != nil || len(link.URL) != len("/api/download/")+64 || !strings.HasPrefix(link.URL, "/api/download/") || strings.Contains(link.URL, token) || link.Name == "") {
		t.Fatal("expected a scoped link without paths or credentials")
	}
	return link
}

// Force the first transfer to remain incomplete until the test has actually
// received its prefix. A buffered whole-file RPC could not pass this handshake.
type gatedDownload struct {
	http.ResponseWriter
	once   sync.Once
	resume <-chan struct{}
}

func (w *gatedDownload) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.once.Do(func() { w.ResponseWriter.(http.Flusher).Flush(); <-w.resume })
	return n, err
}

func TestWebDownloadStreamAndResume(t *testing.T) {
	h := downloadHandler(t)
	path := filepath.Join(t.TempDir(), "测试 文档.bin")
	original := bytes.Repeat([]byte("some bytes: 00112233445566778899"), 65536)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	in := downloadRequest{Scope: "filesystem", Paths: []string{path}}
	postDownload(t, h, in, "", 401)
	postDownload(t, h, downloadRequest{Scope: "unknown"}, "fixture-secret", 400)
	link := postDownload(t, h, in, "fixture-secret", 200)
	resume := make(chan struct{})
	finish := sync.OnceFunc(func() { close(resume) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
			w = &gatedDownload{ResponseWriter: w, resume: resume}
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	defer finish()
	client := srv.Client()
	client.Timeout = 8 * time.Second
	get := func(method, span, etag string, want int) *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, srv.URL+link.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if span != "" {
			r.Header.Set("Range", span)
		}
		if etag != "" {
			r.Header.Set("If-Range", etag)
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			resp.Body.Close()
			t.Fatalf("expected %d, got %d", want, resp.StatusCode)
		}
		return resp
	}
	head := get(http.MethodHead, "", "", 200)
	head.Body.Close()
	kind, params, err := mime.ParseMediaType(head.Header.Get("Content-Disposition"))
	etag := head.Header.Get("ETag")
	if err != nil || kind != "attachment" || params["filename"] != filepath.Base(path) || head.ContentLength != int64(len(original)) || etag == "" || head.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatal("wrong download headers", head.Header)
	}
	first := get(http.MethodGet, "", "", 200)
	prefix := make([]byte, 4096)
	_, err = io.ReadFull(first.Body, prefix)
	first.Body.Close()
	finish()
	if err != nil || !bytes.Equal(prefix, original[:len(prefix)]) {
		t.Fatal("missing first bytes before completion", err)
	}
	part := get(http.MethodGet, "bytes=4096-", etag, 206)
	tail, err := io.ReadAll(part.Body)
	part.Body.Close()
	if err != nil || !bytes.Equal(append(prefix, tail...), original) || part.Header.Get("Content-Range") != "bytes 4096-"+strconv.Itoa(len(original)-1)+"/"+strconv.Itoa(len(original)) {
		t.Fatal("resume differed from original", err)
	}
	other := get(http.MethodGet, "bytes=1-", `"different"`, 200)
	other.Body.Close()
	get(http.MethodGet, "bytes=999999999-", etag, 416).Body.Close()
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	get(http.MethodGet, "bytes=1-", etag, 410).Body.Close()
	get(http.MethodGet, "bytes=1-", etag, 404).Body.Close()
	link.URL = "/api/download/not-a-ticket"
	get(http.MethodGet, "", "", 404).Body.Close()
}

func TestWebDownloadZipSnapshotAndExpiry(t *testing.T) {
	h := downloadHandler(t)
	dir := t.TempDir()
	name := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	link := postDownload(t, h, downloadRequest{Scope: "filesystem", Paths: []string{dir}}, "fixture-secret", 200)
	if err := os.WriteFile(name, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	for _, span := range []string{"bytes=0-15", "bytes=16-"} {
		r := httptest.NewRequest(http.MethodGet, link.URL, nil)
		r.Header.Set("Range", span)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 206 {
			t.Fatalf("zip range: %d", w.Code)
		}
		archive.Write(w.Body.Bytes())
	}
	zr, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := zr.Open(filepath.Base(dir) + "/sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(entry)
	entry.Close()
	if err != nil || string(b) != "original" {
		t.Fatal("snapshot changed", err)
	}
	for _, shutdown := range []bool{false, true} {
		d := newWebDownloads()
		file, err := fileops.TextDownload("test.txt", "text/plain", "sample").PrepareWeb(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		id := d.issue(file)
		if shutdown {
			active := d.acquire(id)
			d.close()
			reader, _, err := file.Open()
			if err != nil {
				t.Fatal("removed while in use", err)
			}
			reader.Close()
			d.release(id, active)
		} else {
			d.mu.Lock()
			d.tickets[id].expires = time.Now().Add(-time.Second)
			d.mu.Unlock()
			d.expire(id)
		}
		if d.acquire(id) != nil {
			t.Fatal("invalid ticket still available")
		}
		if reader, _, err := file.Open(); err == nil {
			reader.Close()
			t.Fatal("temporary snapshot left behind")
		}
		d.close()
	}
}

func TestWebDownloadRejectsOtherOriginAndChangedFile(t *testing.T) {
	h := downloadHandler(t)
	r := httptest.NewRequest(http.MethodPost, "https://lathe.test/api/download", strings.NewReader(`{"scope":"model-template"}`))
	r.Header.Set("Origin", "https://other.test")
	r.Header.Set("Authorization", "Bearer fixture-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("unexpected cross-origin status %d", w.Code)
	}
	name := filepath.Join(t.TempDir(), "original.bin")
	if err := os.WriteFile(name, []byte("aaaa"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	link := postDownload(t, h, downloadRequest{Scope: "filesystem", Paths: []string{name}}, "fixture-secret", 200)
	if err := os.Rename(name, name+".first"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("bbbb"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodGet, link.URL, nil)
	r.Header.Set("Range", "bytes=2-")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusGone {
		t.Fatalf("replacement status %d", w.Code)
	}
	if b, err := os.ReadFile(name); err != nil || string(b) != "bbbb" {
		t.Fatal("replacement removed")
	}
}
