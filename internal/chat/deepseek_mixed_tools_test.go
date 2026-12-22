package chat

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/store"
)

// 用本地 Responses 和 MCP 服务器跑完整回合，不连接真实供应商或读取用户文件。
func TestDeepSeekSearchWithBuiltinAndMCP(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	mcp := newLocalMCP(t, "inspect")
	const (
		mcpTool    = "mcp__fixture__inspect"
		fileText   = "workspace fixture"
		searchItem = `{"type":"web_search_call","id":"ws_1","kind":"search","status":"completed","action":{"type":"search","query":"fixture query"}}`
		readCall   = `{"type":"function_call","id":"fc_1","call_id":"call_read","name":"read","arguments":"{\"path\":\"fixture.txt\"}","status":"completed"}`
		mcpCall    = `{"type":"function_call","id":"fc_2","call_id":"call_mcp","name":"mcp__fixture__inspect","arguments":"{}","status":"completed"}`
		answer     = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"combined answer"}]}`
	)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := gjson.ParseBytes(raw)
		n := calls.Add(1)
		if r.URL.Path != "/responses" || !body.Get("stream").Bool() || !body.Get(`tools.#(type=="deepseek_web_search")`).Exists() || body.Get(`tools.#(type=="deepseek_read_url")`).Exists() {
			t.Errorf("request %d: wrong endpoint or native tool selection", n)
		}
		for _, name := range []string{"read", "bash", mcpTool} {
			if body.Get(fmt.Sprintf(`tools.#(name==%q).type`, name)).String() != "function" {
				t.Errorf("request %d: missing function %s", n, name)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[`+searchItem+`,`+readCall+`,`+mcpCall+`],"usage":{"server_tool_use":{"tool_search":1}}}}`+"\n\n")
		case 2:
			input := body.Get("input")
			if got := input.Get(`#(id=="ws_1")`); got.Get("action.query").String() != "fixture query" || got.Get("type").String() != "web_search_call" {
				t.Errorf("search item was not preserved: %s", got.Raw)
			}
			want := map[string]struct{ id, output string }{
				"call_read": {"fc_1", fileText}, "call_mcp": {"fc_2", "ok"},
			}
			seen := make(map[string]bool, len(want))
			for _, item := range input.Array() {
				key := item.Get("call_id").String()
				expected, ok := want[key]
				if !ok {
					continue
				}
				switch item.Get("type").String() {
				case "function_call":
					seen[key] = item.Get("id").String() == expected.id
				case "function_call_output":
					if !seen[key] || !strings.Contains(item.Get("output").String(), expected.output) {
						t.Errorf("wrong function result: %s", item.Raw)
					}
					delete(want, key)
				}
			}
			if len(want) != 0 {
				t.Errorf("missing function results: %v", want)
			}
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[`+answer+`]}}`+"\n\n")
		default:
			t.Errorf("unexpected request %d", n)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(s.Close)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", Protocol: config.ProtocolDeepSeekResponses, BaseURL: upstream.URL}); err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: "flash", ProviderID: "p1", Name: config.DeepSeekFlash, ContextWindow: 64000, Capabilities: "text,web_search"})
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	const id = "mixed-tools"
	if _, err := db.CreateSession(ctx, store.Session{ID: id, Title: "工具测试", ProviderID: "p1", ModelID: model.ID, WorkDir: workDir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "fixture.txt"), []byte(fileText), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMCPServer(ctx, "", mcps.ServerConfig{Name: "fixture", Transport: mcps.TransportHTTP, URL: mcp.URL}, string(mcps.ScopeGlobal)); err != nil {
		t.Fatal(err)
	}
	if err := s.SendWithOptions(ctx, id, "search and consult both tools", "", "", nil, TurnOptions{NativeTools: config.NativeSearch}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	payload, _ := bus.last(events.NameAgentDone)
	if done, ok := payload.(events.Done); !ok || done.Error != "" || done.Content != "combined answer" || len(done.Searches) != 1 || done.Searches[0].Status != "ok" {
		t.Fatalf("unexpected turn outcome: %+v", payload)
	}
	if calls.Load() != 2 || mcp.opens.Load() != 1 {
		t.Fatalf("model requests = %d, MCP connections = %d", calls.Load(), mcp.opens.Load())
	}
}
