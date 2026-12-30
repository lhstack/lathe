//go:build web

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"sync"
	"time"

	"lathe/internal/chat"
	"lathe/internal/fileops"
	"lathe/internal/filesystem"
)

const (
	downloadIdle       = 30 * time.Minute
	maxDownloadTickets = 128
)

// POST 经 webHandler 的同源及 Bearer 校验，GET/HEAD 仅凭随机票据访问
// 已批准的版本。不能让浏览器把长期访问令牌、源路径带入下载历史。
type downloadRequest struct {
	Scope     string   `json:"scope"`
	SessionID string   `json:"sessionId"`
	Paths     []string `json:"paths"`
	Name      string   `json:"name"`
	IDs       []string `json:"ids"`
}

type downloadLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type downloadTicket struct {
	file    *fileops.WebFile
	etag    string
	active  int
	expires time.Time
	timer   *time.Timer
}

type webDownloads struct {
	mu        sync.Mutex
	tickets   map[string]*downloadTicket
	preparing int
	closed    bool
}

func newWebDownloads() *webDownloads {
	return &webDownloads{tickets: make(map[string]*downloadTicket)}
}

func (d *webDownloads) prepare(app *App) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in downloadRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "下载参数无效", http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		if d.closed || d.preparing+len(d.tickets) >= maxDownloadTickets {
			d.mu.Unlock()
			http.Error(w, "下载任务过多，请稍后重试", http.StatusTooManyRequests)
			return
		}
		d.preparing++
		d.mu.Unlock()
		defer func() { d.mu.Lock(); d.preparing--; d.mu.Unlock() }()
		plan, err := in.plan(app)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		file, err := plan.PrepareWeb(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id := d.issue(file)
		if id == "" {
			http.Error(w, "下载服务正在关闭", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(downloadLink{Name: file.Name, URL: "/api/download/" + id}); err != nil || r.Context().Err() != nil {
			d.mu.Lock()
			d.remove(id)
			d.mu.Unlock()
		}
	}
}

func (in downloadRequest) plan(app *App) (fileops.Download, error) {
	switch in.Scope {
	case "filesystem":
		return filesystem.PlanDownload(in.Paths)
	case "workspace", "preview":
		if in.SessionID == "" || len(in.Paths) == 0 || (in.Scope == "preview" && len(in.Paths) != 1) {
			break
		}
		browser, err := app.browserFor(in.SessionID)
		if err != nil {
			return fileops.Download{}, err
		}
		if in.Scope == "preview" {
			return browser.PlanPreviewDownload(in.Paths[0])
		}
		return browser.PlanDownload(in.Paths)
	case "attachment":
		if len(in.Paths) != 1 || in.Paths[0] == "" {
			break
		}
		service, err := app.chatService()
		if err != nil {
			return fileops.Download{}, err
		}
		return service.PlanAttachmentDownload(in.Name, in.Paths[0], "")
	case "markdown":
		return app.planSessionMarkdownDownload(in.SessionID)
	case "prompts":
		return app.planPromptDownload(in.IDs)
	case "model-template":
		return chat.PlanModelCapabilityTemplateDownload(), nil
	}
	return fileops.Download{}, errors.New("下载来源或参数无效")
}

func (d *webDownloads) serve(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("ticket")
	t := d.acquire(id)
	if t == nil {
		http.Error(w, "下载链接无效或已过期，请重新下载", http.StatusNotFound)
		return
	}
	defer d.release(id, t)
	file, info, err := t.file.Open()
	if err != nil {
		d.mu.Lock()
		d.remove(id)
		d.mu.Unlock()
		http.Error(w, err.Error(), http.StatusGone)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": t.file.Name}))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("ETag", t.etag)
	http.ServeContent(w, r, "", info.ModTime(), io.NewSectionReader(file, 0, info.Size()))
}

func (d *webDownloads) issue(file *fileops.WebFile) string {
	var key [32]byte
	rand.Read(key[:])
	id := hex.EncodeToString(key[:])
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		cleanupDownload(file)
		return ""
	}
	t := &downloadTicket{file: file, etag: `"` + rand.Text() + `"`, expires: time.Now().Add(downloadIdle)}
	d.tickets[id] = t
	t.timer = time.AfterFunc(downloadIdle, func() { d.expire(id) })
	return id
}

func (d *webDownloads) acquire(id string) *downloadTicket {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.tickets[id]
	if d.closed || t == nil {
		return nil
	}
	if t.active == 0 && !time.Now().Before(t.expires) {
		d.remove(id)
		return nil
	}
	t.active++
	t.timer.Stop()
	return t
}

// 一次传输可超过票据有效期；最后一个读取者关闭文件后才开始计算空闲期。
func (d *webDownloads) release(id string, t *downloadTicket) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t.active--
	if t.active != 0 {
		return
	}
	if d.closed || d.tickets[id] != t {
		delete(d.tickets, id)
		cleanupDownload(t.file)
		return
	}
	t.expires = time.Now().Add(downloadIdle)
	t.timer.Reset(downloadIdle)
}

func (d *webDownloads) expire(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t := d.tickets[id]; t != nil && t.active == 0 && !time.Now().Before(t.expires) {
		d.remove(id)
	}
}

func (d *webDownloads) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	for id := range d.tickets {
		d.remove(id)
	}
}

// 调用方持锁。已有读取者由 release 在最终关闭后清理（Windows 不能删除打开中的文件）。
func (d *webDownloads) remove(id string) {
	if t := d.tickets[id]; t != nil {
		delete(d.tickets, id)
		t.timer.Stop()
		if t.active == 0 {
			cleanupDownload(t.file)
		}
	}
}

func cleanupDownload(file *fileops.WebFile) {
	if err := file.Cleanup(); err != nil {
		log.Printf("清理下载快照失败：%v", err)
	}
}
