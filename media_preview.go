package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lathe/internal/tools"
)

const (
	maxMediaPreviewSize = 200 << 20
	mediaTicketTTL      = time.Hour
	mediaRoute          = "/api/media/"
)

type MediaPreviewRequest struct {
	Scope     string `json:"scope"`
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	MimeType  string `json:"mimeType"`
}

type MediaPreview struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	MimeType  string `json:"mimeType"`
	StreamURL string `json:"streamUrl"`
}

// 播放器无法附加 RPC 的鉴权头。仅由已鉴权的调用签发单个文件的临时地址，
// GET 不接受路径、会话或 MIME 参数，也不保留打开的文件句柄。
func (a *App) OpenMediaPreview(in MediaPreviewRequest) (MediaPreview, error) {
	path, kind, err := a.mediaPreviewPath(in)
	if err != nil {
		return MediaPreview{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return MediaPreview{}, fmt.Errorf("检查预览文件失败：%w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return MediaPreview{}, errors.New("只能预览非空的普通音视频文件")
	}
	if info.Size() > maxMediaPreviewSize {
		return MediaPreview{}, errors.New("音视频文件超过 200 MB 预览上限")
	}
	url, err := a.media.issue(mediaTicket{path: path, kind: kind, info: info}, a.webEvents != nil)
	if err != nil {
		return MediaPreview{}, err
	}
	return MediaPreview{Path: in.Path, Size: info.Size(), MimeType: kind, StreamURL: url}, nil
}

func (a *App) mediaPreviewPath(in MediaPreviewRequest) (string, string, error) {
	if in.Scope == "attachment" {
		// 历史附件以 .bin 存储；仅附件可以使用清单中的音视频类型。
		kind, _, err := mime.ParseMediaType(in.MimeType)
		if err != nil || !(strings.HasPrefix(kind, "audio/") || strings.HasPrefix(kind, "video/")) {
			return "", "", errors.New("附件不是音视频")
		}
		path, err := a.AttachmentPath(in.Path)
		return path, kind, err
	}
	kind := tools.PreviewMediaType(in.Path)
	if kind == "" {
		return "", "", errors.New("不支持的音视频格式")
	}
	switch in.Scope {
	case "workspace":
		browser, err := a.browserFor(in.SessionID)
		if err != nil {
			return "", "", err
		}
		path, _, err := browser.ResolveAccessiblePreviewPath(in.Path)
		return path, kind, err
	case "filesystem":
		if filepath.IsAbs(in.Path) {
			return in.Path, kind, nil
		}
	}
	return "", "", errors.New("音视频预览来源或路径无效")
}

type mediaTicket struct {
	path, kind string
	info       os.FileInfo
	expires    time.Time
}

type mediaPreviews struct {
	mu      sync.Mutex
	tickets map[string]mediaTicket
	server  *http.Server
	closed  bool
}

func (m *mediaPreviews) issue(file mediaTicket, web bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", errors.New("预览服务已关闭")
	}
	base := ""
	if !web {
		if m.server == nil {
			if err := m.listenLocal(); err != nil {
				return "", err
			}
		}
		base = "http://" + m.server.Addr
	}
	if m.tickets == nil {
		m.tickets = make(map[string]mediaTicket)
	}
	now := time.Now()
	var oldest string
	for id, entry := range m.tickets {
		if !entry.expires.After(now) {
			delete(m.tickets, id)
		} else if oldest == "" || entry.expires.Before(m.tickets[oldest].expires) {
			oldest = id
		}
	}
	if len(m.tickets) >= 512 {
		delete(m.tickets, oldest)
	}
	id := rand.Text()
	file.expires = now.Add(mediaTicketTTL)
	m.tickets[id] = file
	return base + mediaRoute + id, nil
}

// Windows 的 Wails 资源处理器会缓冲整个响应。桌面播放器直接访问本机随机端口。
func (m *mediaPreviews) listenLocal() error {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("启动本机音视频预览失败：%w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+mediaRoute+"{ticket}", m)
	srv := &http.Server{Addr: ln.Addr().String(), Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	m.server = srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("本机音视频预览服务异常：%v", err)
		}
	}()
	return nil
}

func (m *mediaPreviews) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("ticket")
	m.mu.Lock()
	file, ok := m.tickets[id]
	if !ok || !file.expires.After(time.Now()) || (m.server != nil && r.Host != m.server.Addr) {
		m.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	file.expires = time.Now().Add(mediaTicketTTL)
	m.tickets[id] = file
	m.mu.Unlock()

	f, err := os.Open(file.path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, file.info) || info.Size() != file.info.Size() || !info.ModTime().Equal(file.info.ModTime()) {
		http.Error(w, "文件已变化，请重新预览", http.StatusGone)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", file.kind)
	http.ServeContent(w, r, "", info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
}

func (m *mediaPreviews) close() {
	m.mu.Lock()
	m.closed = true
	m.tickets = nil
	srv := m.server
	m.mu.Unlock()
	if srv != nil {
		if err := srv.Close(); err != nil {
			log.Printf("关闭本机音视频预览服务失败：%v", err)
		}
	}
}
