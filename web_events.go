//go:build web

package main

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"
)

// 每个标签页有独立队列。慢客户端断开后必须重新载入快照，不能丢掉中间的审批或 delta 后继续显示。
type webEvents struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func (h *webEvents) Emit(name string, payload any) {
	frame, err := json.Marshal(struct {
		Name    string `json:"name"`
		Payload any    `json:"payload"`
	}{name, payload})
	if err != nil {
		log.Printf("encode event %s: %v", name, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for client := range h.clients {
		if err == nil {
			select {
			case client <- frame:
				continue
			default:
			}
		}
		delete(h.clients, client)
		close(client)
	}
}

func (h *webEvents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch := make(chan []byte, 512)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.clients, ch); h.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	ctrl := http.NewResponseController(w)
	defer ctrl.SetWriteDeadline(time.Time{})
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	frame := []byte(": ready\n\n")
	for {
		if ctrl.SetWriteDeadline(time.Now().Add(15*time.Second)) != nil {
			return
		}
		if _, err := w.Write(frame); err != nil {
			return
		}
		if ctrl.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			frame = []byte(": ping\n\n")
		case event, ok := <-ch:
			if !ok {
				return
			}
			frame = append(append([]byte("data: "), event...), '\n', '\n')
		}
	}
}
