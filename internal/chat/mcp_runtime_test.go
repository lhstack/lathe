package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/store"
)

func TestMCPConfigurationsReloadInConversationRequests(t *testing.T) {
	ctx := t.Context()
	service, st, _, _ := newTestService(t)
	bus := newEventBus()
	service.emitter = bus
	global := newLocalMCP(t, "inspect")
	updated := newLocalMCP(t, "updated")
	project := newLocalMCP(t, "project_info")
	requests := captureModelToolNames(t, st)

	dir := t.TempDir()
	first, err := service.CreateSession(ctx, "项目一", dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.CreateSession(ctx, "项目二", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check := func(session store.Session, want ...string) {
		t.Helper()
		if err := service.Send(ctx, session.ID, "test", "", nil); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, service, session.ID)
		select {
		case got := <-requests:
			if !slices.Equal(got, want) {
				t.Fatalf("%s (%s): MCP tools = %v, want %v", session.Title, session.WorkDir, got, want)
			}
		default:
			t.Fatalf("%s sent no model request: %v", session.Title, bus.names())
		}
		payload, _ := bus.last(events.NameAgentDone)
		if done, ok := payload.(events.Done); !ok || done.SessionID != session.ID || done.Error != "" || done.Content != "ok" {
			t.Fatalf("unexpected turn outcome: %+v", payload)
		}
	}

	// 两个会话先发一轮，确保后续不是「换新目录才生效」。
	check(first)
	check(second)
	save := func(server *localMCP) {
		t.Helper()
		if err := service.SaveMCPServer(ctx, "", mcps.ServerConfig{
			Name: "global", Transport: mcps.TransportHTTP, URL: server.URL,
		}, string(mcps.ScopeGlobal)); err != nil {
			t.Fatal(err)
		}
	}
	save(global)
	check(first, "mcp__global__inspect")
	check(second, "mcp__global__inspect")

	// 外部编辑项目文件，没有调用任何管理接口或缓存失效钩子。
	projectPath := filepath.Join(dir, ".lathe", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(projectPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(fmt.Sprintf(`{"mcpServers":{"project":{"url":%q}}}`, project.URL)), 0o600); err != nil {
		t.Fatal(err)
	}
	check(first, "mcp__global__inspect", "mcp__project__project_info")
	check(second, "mcp__global__inspect")
	if got := global.opens.Load(); got != 2 {
		t.Fatalf("unchanged global configuration opened %d sessions, want one per workdir", got)
	}

	save(updated)
	check(first, "mcp__global__updated", "mcp__project__project_info")
	check(second, "mcp__global__updated")
	if got := project.opens.Load(); got != 1 {
		t.Fatalf("unrelated global edit reopened the project MCP: %d sessions", got)
	}

	if err := os.WriteFile(projectPath, []byte(`{"mcpServers":`), 0o600); err != nil {
		t.Fatal(err)
	}
	check(first, "mcp__global__updated")
	payload, _ := bus.last(events.NameAgentError)
	if failure, ok := payload.(events.Error); !ok || !strings.Contains(failure.Message, projectPath) {
		t.Fatalf("broken project file was not reported: %+v", payload)
	}
	status, err := service.MCPStatus(ctx, dir, false)
	if err != nil || len(status.ConfigErrors) != 1 || len(status.Servers) != 1 || len(status.Tools) != 1 || status.Tools[0].ExposedName != "mcp__global__updated" {
		t.Fatalf("management status uses a different configuration: %+v, %v", status, err)
	}

	if err := service.DeleteMCPServer(ctx, "", "global", string(mcps.ScopeGlobal)); err != nil {
		t.Fatal(err)
	}
	check(first)
	check(second)

	document := fmt.Sprintf(`{"mcpServers":{"imported":{"url":%q}}}`, updated.URL)
	if _, err := service.ImportMCPServers(ctx, "", string(mcps.ScopeGlobal), document); err != nil {
		t.Fatal(err)
	}
	check(first, "mcp__imported__updated")
	check(second, "mcp__imported__updated")
	if err := os.Remove(filepath.Join(service.cfg.DataDir, "mcp.json")); err != nil {
		t.Fatal(err)
	}
	check(first)
	check(second)

}
func TestMCPProjectOverrideAndDisableDoNotRegister(t *testing.T) {
	ctx := t.Context()
	service, _, _, _ := newTestService(t)
	global := newLocalMCP(t, "same_tool")
	project := newLocalMCP(t, "same_tool")
	dir := t.TempDir()
	if err := service.SaveMCPServer(ctx, "", mcps.ServerConfig{Name: "shared", Transport: mcps.TransportHTTP, URL: global.URL}, string(mcps.ScopeGlobal)); err != nil {
		t.Fatal(err)
	}
	if err := service.SaveMCPServer(ctx, dir, mcps.ServerConfig{Name: "shared", Transport: mcps.TransportHTTP, URL: project.URL}, string(mcps.ScopeProject)); err != nil {
		t.Fatal(err)
	}
	configs, errs := mcps.LoadConfigured(service.cfg.DataDir, dir)
	if len(errs) != 0 || len(configs) != 2 || mcps.Active(configs)[0].Scope != mcps.ScopeProject {
		t.Fatalf("project MCP should win: %#v, %v", configs, errs)
	}
	if err := service.SetMCPServerEnabled(dir, string(mcps.ScopeProject), "shared", false); err != nil {
		t.Fatal(err)
	}
	if active, _ := mcps.Load(service.cfg.DataDir, dir); len(active) != 0 {
		t.Fatalf("disabled project override must mask global server: %#v", active)
	}
	connections, errs := service.acquireMCP(dir, extensionPolicy{})
	if len(errs) != 0 || len(connections) != 0 {
		t.Fatalf("disabled MCP was registered: connections=%d errors=%v", len(connections), errs)
	}
	service.releaseMCP(dir, connections)
	if global.opens.Load() != 0 || project.opens.Load() != 0 {
		t.Fatalf("disabled MCPs were probed: global=%d project=%d", global.opens.Load(), project.opens.Load())
	}
}
func TestMCPRemovedConnectionClosesAfterLastUser(t *testing.T) {
	ctx := t.Context()
	service, _, _, _ := newTestService(t)
	server := newLocalMCP(t, "inspect")
	dir := t.TempDir()
	if err := service.SaveMCPServer(ctx, "", mcps.ServerConfig{
		Name: "global", Transport: mcps.TransportHTTP, URL: server.URL,
	}, string(mcps.ScopeGlobal)); err != nil {
		t.Fatal(err)
	}
	first, firstErrs := service.acquireMCP(dir, extensionPolicy{})
	second, secondErrs := service.acquireMCP(dir, extensionPolicy{})
	if len(firstErrs)+len(secondErrs) != 0 || len(first) != 1 || len(second) != 1 || first[0] != second[0] {
		t.Fatalf("expected both users to share the same running connection, errors: %v, %v", firstErrs, secondErrs)
	}
	tools := second[0].registry.AgentTools(ctx)
	if len(tools) != 1 {
		t.Fatalf("listed %d tools: %v", len(tools), second[0].registry.Errors())
	}
	if err := service.DeleteMCPServer(ctx, "", "global", string(mcps.ScopeGlobal)); err != nil {
		t.Fatal(err)
	}
	latest, errs := service.acquireMCP(dir, extensionPolicy{})
	service.releaseMCP(dir, latest)
	if len(latest)+len(errs) != 0 {
		t.Fatalf("removed server is still available to new turns: %v, %v", latest, errs)
	}
	service.releaseMCP(dir, first)
	if result, err := tools[0].Run(ctx, `{}`); err != nil || result != "ok" || server.opens.Load() != 1 || server.closes.Load() != 0 {
		t.Fatalf("old turn lost its connection: result=%q err=%v opens=%d closes=%d", result, err, server.opens.Load(), server.closes.Load())
	}
	service.releaseMCP(dir, second)
	if got := server.closes.Load(); got != 1 {
		t.Fatalf("closed %d MCP sessions after the final release, want 1", got)
	}
}

type localMCP struct {
	URL    string
	opens  atomic.Int32
	calls  atomic.Int32
	closes atomic.Int32
}

func newLocalMCP(t *testing.T, toolNames ...string) *localMCP {
	t.Helper()
	local := &localMCP{}
	server := mcp.NewServer(&mcp.Implementation{Name: "test-mcp", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "initialize" {
				local.opens.Add(1)
			} else if method == "tools/call" {
				local.calls.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	for _, toolName := range toolNames {
		server.AddTool(&mcp.Tool{Name: toolName, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{JSONResponse: true})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			local.closes.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	local.URL = httpServer.URL
	t.Cleanup(func() {
		httpServer.CloseClientConnections()
		httpServer.Close()
	})
	return local
}

func captureModelToolNames(t *testing.T, st *store.Store) <-chan []string {
	t.Helper()
	requests := make(chan []string, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Tools []struct{ Name string } `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var names []string
		for _, tool := range req.Tools {
			if strings.HasPrefix(tool.Name, mcps.ToolPrefix) {
				names = append(names, tool.Name)
			}
		}
		slices.Sort(names)
		requests <- names
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, anthropicChatTestStream)
	}))
	t.Cleanup(server.Close)
	if err := st.UpdateProvider(t.Context(), store.Provider{
		ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolAnthropic,
	}); err != nil {
		t.Fatal(err)
	}
	return requests
}
