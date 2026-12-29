package cli

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"
)

// One listener per turn. tools/call has to match BOTH the private MCP connection
// and an assistant tool_use event, including its ID, wire name and JSON arguments.
type mcpBridge struct {
	turn                  *turn
	file, address, bearer string
	server                *http.Server
	ready                 chan struct{}
	mu                    sync.Mutex
	calls                 map[string]*mcpCall
}
type mcpCall struct {
	ready         chan struct{}
	wire          string
	args          map[string]any
	claimed, sent bool
}

func (t *turn) openMCP(dir string) (*mcpBridge, error) {
	b := &mcpBridge{turn: t, file: filepath.Join(dir, "bridge.json"), ready: make(chan struct{}), calls: make(map[string]*mcpCall)}
	servers := fields{}
	if len(t.catalog.specs) != 0 {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, errors.New("无法启动本机 MCP 桥接")
		}
		var secret [32]byte
		rand.Read(secret[:])
		b.bearer = "Bearer " + base64.RawURLEncoding.EncodeToString(secret[:])
		b.address = listener.Addr().String()
		servers["lathe"] = fields{"type": "http", "url": "http://" + b.address + "/mcp", "headers": fields{"Authorization": b.bearer}}
		b.server = &http.Server{Handler: b, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
		go func() {
			if err := b.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.emit(event{err: errors.New("本机 MCP 连接异常终止")})
			}
		}()
	}
	data, err := json.Marshal(fields{"mcpServers": servers})
	if err != nil || os.WriteFile(b.file, data, 0600) != nil {
		b.close()
		return nil, errors.New("无法创建临时 MCP 配置")
	}
	return b, nil
}

func (b *mcpBridge) close() {
	if b.server != nil {
		_ = b.server.Close()
	}
}

func (b *mcpBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != b.address || r.URL.Path != "/mcp" || r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(b.bearer)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var msg struct {
		ID      json.RawMessage `json:"id"`
		Version string          `json:"jsonrpc"`
		Method  string          `json:"method"`
		Params  struct {
			Protocol string          `json:"protocolVersion"`
			Name     string          `json:"name"`
			Args     json.RawMessage `json:"arguments"`
			Meta     struct {
				ID string `json:"claudecode/toolUseId"`
			} `json:"_meta"`
		} `json:"params"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
	if decoder.Decode(&msg) != nil || decoder.Decode(&struct{}{}) != io.EOF || msg.Version != "2.0" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := fields{"id": msg.ID, "jsonrpc": "2.0"}
	switch msg.Method {
	case "initialize":
		resp["result"] = fields{"protocolVersion": msg.Params.Protocol, "capabilities": fields{"tools": fields{}}, "serverInfo": fields{"name": "lathe", "version": "0.1.0"}}
	case "ping":
		resp["result"] = fields{}
	case "tools/list":
		resp["result"] = fields{"tools": b.turn.catalog.specs}
	case "tools/call":
		result, err := b.dispatch(r.Context(), msg.Params.Meta.ID, msg.Params.Name, msg.Params.Args)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			b.turn.emit(event{err: errPair})
			return
		}
		resp["result"] = result
	default:
		resp["error"] = fields{"code": -32601, "message": "unsupported method"}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(resp); err != nil && msg.Method == "tools/call" {
		b.turn.emit(event{err: errProcess})
	}
}

func (b *mcpBridge) lookup(id string) *mcpCall {
	if b.calls[id] == nil {
		b.calls[id] = &mcpCall{ready: make(chan struct{})}
	}
	return b.calls[id]
}
func (b *mcpBridge) expect(id, wire, raw string) bool {
	args, err := decodeObject([]byte(raw))
	if err != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.lookup(id)
	if call.wire != "" {
		return false
	}
	call.wire, call.args = wire, args
	close(call.ready)
	return true
}
func (b *mcpBridge) answered(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[id] != nil && b.calls[id].sent
}
func (b *mcpBridge) claim(ctx context.Context, id, wire string, raw json.RawMessage) error {
	if id == "" || len(id) > 512 || b.turn.catalog.names[wire] == "" {
		return errPair
	}
	args, err := decodeObject(raw)
	if err != nil {
		return err
	}
	b.mu.Lock()
	call := b.lookup(id)
	b.mu.Unlock()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for _, ready := range []chan struct{}{b.ready, call.ready} {
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		case <-b.turn.ctx.Done():
			return b.turn.ctx.Err()
		case <-deadline.C:
			return errPair
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if call.claimed || call.wire != wire || !reflect.DeepEqual(call.args, args) {
		return errPair
	}
	call.claimed = true
	call.args = nil
	return nil
}
func (b *mcpBridge) dispatch(ctx context.Context, id, wire string, raw json.RawMessage) (fields, error) {
	if err := b.claim(ctx, id, wire, raw); err != nil {
		return nil, err
	}
	c := &invocation{id: id, name: b.turn.catalog.names[wire], args: raw, answer: make(chan result, 1)}
	if !b.turn.emit(event{call: c}) {
		return nil, errProcess
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.turn.ctx.Done():
		return nil, b.turn.ctx.Err()
	case r := <-c.answer:
		content := []fields{{"type": "text", "text": r.text}}
		for _, img := range r.images {
			content = append(content, fields{"type": "image", "mimeType": img.mime, "data": img.data})
		}
		b.mu.Lock()
		b.calls[id].sent = true
		b.mu.Unlock()
		return fields{"content": content, "isError": r.failed}, nil
	}
}
