package mcps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// requireNode 跳过需要 node 的用例；没有 node 时不能假装验证过进程联动。
func requireNode(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("node")
	if err != nil {
		t.Skip("未安装 node，跳过 MCP 进程联动用例")
	}
	return path
}

// miniServerConfig 返回指向仓库内最小 MCP 服务器的配置。
func miniServerConfig(t *testing.T, nodePath string) ScopedConfig {
	t.Helper()
	return ScopedConfig{
		ServerConfig: ServerConfig{
			Name:      "mini",
			Transport: TransportStdio,
			Command:   nodePath,
			Args:      []string{"testdata/mini-server.cjs"},
		},
		Scope: ScopeProject,
	}
}

// TestRegistryListsAndCallsTool 走真实子进程验证「拉起 → 握手 → 列工具 → 调用 → 关闭」。
//
// 这是此前最大的空白：懒启动、空闲回收、调用转发只有代码，没有任何进程级证据。
func TestRegistryListsAndCallsTool(t *testing.T) {
	node := requireNode(t)

	registry := NewRegistry([]ScopedConfig{miniServerConfig(t, node)}, ".")
	t.Cleanup(registry.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	infos := registry.Tools(ctx)
	if len(infos) != 3 {
		t.Fatalf("tools = %+v, want 3", infos)
	}
	var exposed []string
	for _, info := range infos {
		exposed = append(exposed, info.Exposed)
		if info.Server != "mini" {
			t.Fatalf("server = %q", info.Server)
		}
	}
	if !strings.Contains(strings.Join(exposed, ","), "mcp__mini__echo") {
		t.Fatalf("工具名未加前缀: %v", exposed)
	}

	result, err := registry.Call(ctx, "mini", "echo", `{"text":"hello"}`)
	if err != nil {
		t.Fatalf("Call echo: %v", err)
	}
	if !strings.Contains(result, "echo: hello") {
		t.Fatalf("result = %q", result)
	}

	// 工具级错误必须变成 Go 错误，而不是谎报成功的空结果。
	if _, err := registry.Call(ctx, "mini", "boom", `{}`); err == nil {
		t.Fatal("工具返回 isError 时应当报错")
	}
}

func TestRegistryCallWithResultPreservesIDsAndStructuredContent(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "structured", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: map[string]string{"received": string(req.Params.Arguments)}}, nil
		})
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(httpServer.Close)
	cfg := ScopedConfig{ServerConfig: ServerConfig{Name: "structured", Transport: TransportHTTP, URL: httpServer.URL}, Scope: ScopeGlobal}
	registry := NewRegistry([]ScopedConfig{cfg}, t.TempDir())
	t.Cleanup(registry.Close)
	result, err := registry.CallWithResult(t.Context(), cfg.Name, "lookup", `{"id":9007199254740993}`)
	if err != nil || result.IsError || result.Content != `{"received":"{\"id\":9007199254740993}"}` {
		t.Fatalf("got %+v, err=%v", result, err)
	}
}

func TestRegistryAgentToolsRoutesEncodedUnicodeNameToOriginalMCPName(t *testing.T) {
	node := requireNode(t)
	registry := NewRegistry([]ScopedConfig{miniServerConfig(t, node)}, ".")
	t.Cleanup(registry.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	modelName := exposedName("mini", "搜索文档")
	for _, item := range registry.AgentTools(ctx) {
		if item.Name != modelName {
			continue
		}
		out, err := item.Run(ctx, `{"query":"中文资料"}`)
		if err != nil || out != "search: 中文资料" {
			t.Fatalf("encoded call result = %q, err = %v", out, err)
		}
		return
	}
	t.Fatalf("encoded model tool %q was not registered", modelName)
}

// TestRegistryIsolatesBrokenServer 验证一台坏服务器不影响同目录的其它服务器。
func TestRegistryIsolatesBrokenServer(t *testing.T) {
	node := requireNode(t)

	broken := ScopedConfig{
		ServerConfig: ServerConfig{
			Name:      "broken",
			Transport: TransportStdio,
			Command:   node,
			Args:      []string{"testdata/does-not-exist.cjs"},
		},
		Scope: ScopeGlobal,
	}
	registry := NewRegistry([]ScopedConfig{broken, miniServerConfig(t, node)}, ".")
	t.Cleanup(registry.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	infos := registry.Tools(ctx)
	if len(infos) == 0 {
		t.Fatal("坏服务器把好服务器的工具一起弄没了")
	}
	for _, info := range infos {
		if info.Server == "broken" {
			t.Fatalf("坏服务器不该列出工具: %+v", info)
		}
	}
	if _, ok := registry.Errors()["broken"]; !ok {
		t.Fatalf("坏服务器未记录失败: %+v", registry.Errors())
	}
}

// TestRegistryAgentToolsRoundTrip 验证包装成 Agent 工具后仍能正确转发参数。
func TestRegistryAgentToolsRoundTrip(t *testing.T) {
	node := requireNode(t)

	registry := NewRegistry([]ScopedConfig{miniServerConfig(t, node)}, ".")
	t.Cleanup(registry.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	agentTools := registry.AgentTools(ctx)
	if len(agentTools) == 0 {
		t.Fatal("没有注册任何 MCP 工具")
	}

	var echo *struct{}
	_ = echo
	for _, item := range agentTools {
		if item.Name != "mcp__mini__echo" {
			continue
		}
		out, err := item.Run(ctx, `{"text":"through-agent"}`)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !strings.Contains(out, "through-agent") {
			t.Fatalf("out = %q", out)
		}
		return
	}
	t.Fatal("未找到 mcp__mini__echo")
}

// TestRegistryCallUnknownServer 验证未知服务器给出明确错误而不是静默回退。
func TestRegistryCallUnknownServer(t *testing.T) {
	registry := NewRegistry(nil, ".")
	_, err := registry.Call(context.Background(), "nope", "echo", `{}`)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
}
