// 允许独立 Web 发行版启动，桌面包仍保持 Wails 启动入口。
//go:build web

package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := runWeb(); err != nil {
		log.Fatal(err)
	}
}

func runWeb() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	addr, port, err := webListenAddress()
	if err != nil {
		return err
	}
	listener, err := listenWeb(addr, port)
	if err != nil {
		return err
	}
	defer listener.Close()
	app, err := openApp()
	if err != nil {
		return err
	}
	defer app.shutdown(ctx)
	token, err := webAccessToken()
	if err != nil {
		return err
	}
	handler, err := webHandler(app, token)
	if err != nil {
		return err
	}
	// The daily CLI check can emit immediately. Attach the Web event sink first.
	app.startup(ctx)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	log.Printf("Lathe Web listening on %s; access token: %s", listener.Addr(), token)
	log.Printf("Open Lathe in a browser and enter the access token above. For Docker, publish the configured port and place the service behind an HTTPS reverse proxy.")
	select {
	case err := <-result:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
		stop()
		return server.Shutdown(context.Background())
	}
}

func webListenAddress() (string, string, error) {
	addr := strings.TrimSpace(os.Getenv("LATHE_WEB_ADDR"))
	if addr == "" {
		addr = "127.0.0.1"
	}
	port := os.Getenv("LATHE_WEB_PORT")
	if port == "" {
		port = "3210"
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return "", "", fmt.Errorf("LATHE_WEB_PORT must be an integer from 1 to 65535: %q", port)
	}
	if strings.ContainsAny(addr, " \t\r\n/\\") {
		return "", "", fmt.Errorf("LATHE_WEB_ADDR must be an IP address or hostname: %q", addr)
	}
	return addr, strconv.Itoa(value), nil
}

func listenWeb(addr, port string) (net.Listener, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort(addr, port))
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", net.JoinHostPort(addr, port), err)
	}
	return listener, nil
}

func webAccessToken() (string, error) {
	if token, exists := os.LookupEnv("LATHE_WEB_TOKEN"); exists {
		if len(token) < 16 || strings.TrimSpace(token) != token || strings.ContainsAny(token, "\r\n") {
			return "", fmt.Errorf("LATHE_WEB_TOKEN must be at least 16 characters, contain no surrounding whitespace, and contain no line breaks")
		}
		return token, nil
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", fmt.Errorf("generate Web access token: %w", err)
	}
	return hex.EncodeToString(key[:]), nil
}

func webHandler(app *App, token string) (http.Handler, error) {
	dist, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		return nil, err
	}
	events := &webEvents{clients: make(map[chan []byte]struct{})}
	app.webEvents = events
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(dist))
	mux.Handle("GET /api/media/{ticket}", &app.media)
	downloads := newWebDownloads()
	app.closeWebDownloads = downloads.close
	mux.HandleFunc("POST /api/download", downloads.prepare(app))
	mux.HandleFunc("GET /api/download/{ticket}", downloads.serve)
	mux.HandleFunc("POST /api/auth", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("POST /api/events", events)
	mux.Handle("POST /api/call/{method}", webRPC(app))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; media-src 'self' data: blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		// 只为独立的语音 Worker 授权，主页面不获得任意外连或执行 WASM 的权限。
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ".js") {
			switch {
			case strings.HasPrefix(r.URL.Path, "/assets/voiceNetwork.worker-"):
				w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src https: http://localhost:* http://127.0.0.1:* http://[::1]:*")
			case strings.HasPrefix(r.URL.Path, "/assets/whisper.worker-"):
				w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; connect-src 'self'")
			}
		}
		if r.Method == http.MethodPost {
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || !strings.EqualFold(origin.Host, r.Host) {
				http.Error(w, "请求来源与主机不匹配", http.StatusForbidden)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
				http.Error(w, "访问令牌错误或未提供", http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}), nil
}
