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
	"os"
	"os/signal"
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
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer listener.Close()
	app, err := openApp()
	if err != nil {
		return err
	}
	defer app.shutdown(ctx)
	app.startup(ctx)
	host := listener.Addr().String()
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return fmt.Errorf("generate Web access token: %w", err)
	}
	token := hex.EncodeToString(key[:])
	handler, err := webHandler(app, host, token)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	fmt.Printf("Lathe Web（仅本机，请勿分享链接；Ctrl+C 退出）\nhttp://%s/#token=%s\n", host, token)
	select {
	case err := <-result:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
		stop()
		return server.Shutdown(context.Background())
	}
}

func webHandler(app *App, host, token string) (http.Handler, error) {
	dist, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		return nil, err
	}
	events := &webEvents{clients: make(map[chan []byte]struct{})}
	app.webEvents = events
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(dist))
	mux.Handle("POST /api/events", events)
	mux.Handle("POST /api/call/{method}", webRPC(app))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; media-src 'self' data: blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		if r.Host != host {
			http.Error(w, "仅限本机访问", 403)
			return
		}
		if r.Method == http.MethodPost && (r.Header.Get("Origin") != "http://"+host || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1) {
			http.Error(w, "请用终端显示的完整链接重新打开 Lathe", 403)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}
