package chat

import (
	"strings"
	"testing"

	"lathe/internal/mcps"
)

func TestDebugMCPToolRequiresListedToolAndObject(t *testing.T) {
	ctx := t.Context()
	s, _, emitter, _ := newTestService(t)
	server := newLocalMCP(t, "inspect")
	t.Cleanup(s.Close)
	if err := s.SaveMCPServer(ctx, "", mcps.ServerConfig{Name: "tools", Transport: mcps.TransportHTTP, URL: server.URL}, "global"); err != nil {
		t.Fatal(err)
	}
	req := listedDebugTool(t, s, "")
	for _, args := range []string{"", `{"a":`, `null`, `42`, `[]`, `{} {}`} {
		bad := req
		bad.Arguments = args
		if _, err := s.DebugMCPTool(ctx, "", bad); err == nil {
			t.Fatalf("accepted arguments %q", args)
		}
	}
	for _, name := range []string{"unknown", "mcp__tools__inspect"} {
		bad := req
		bad.Name = name
		if _, err := s.DebugMCPTool(ctx, "", bad); err == nil || !strings.Contains(err.Error(), "未提供此工具") {
			t.Fatalf("unexpected result for %q: %v", name, err)
		}
	}
	if server.calls.Load() != 0 {
		t.Fatal("listing or invalid requests executed a tool")
	}
	if got, err := s.DebugMCPTool(ctx, "", req); err != nil || got.IsError || got.Content != "ok" {
		t.Fatalf("debug: %+v %v", got, err)
	}
	if server.opens.Load() != 1 || server.calls.Load() != 1 || len(emitter.names) != 0 {
		t.Fatalf("opens=%d calls=%d events=%v", server.opens.Load(), server.calls.Load(), emitter.names)
	}
}

func TestDebugMCPToolRechecksProjectPolicyAndConfiguration(t *testing.T) {
	ctx := t.Context()
	s, _, _, _ := newTestService(t)
	dir := t.TempDir()
	global, local := newLocalMCP(t, "lookup"), newLocalMCP(t, "lookup")
	t.Cleanup(s.Close)
	save := func(dir, scope, url string) {
		t.Helper()
		if err := s.SaveMCPServer(ctx, dir, mcps.ServerConfig{Name: "shared", Transport: mcps.TransportHTTP, URL: url}, scope); err != nil {
			t.Fatal(err)
		}
	}
	check := func(req MCPDebugRequest, allowed bool) {
		t.Helper()
		result, err := s.DebugMCPTool(ctx, dir, req)
		if allowed != (err == nil) || allowed && (result.IsError || result.Content != "ok") {
			t.Fatalf("allowed=%t: result=%+v err=%v", allowed, result, err)
		}
	}
	save("", "global", global.URL)
	check(listedDebugTool(t, s, ""), false) // 全局窗口的配置快照不能跨项目使用。
	inherited := listedDebugTool(t, s, dir)
	change := ExtensionChange{Scope: "global", Source: "global", Kind: "tool", Server: "shared", Names: []string{"lookup"}, Mode: "off"}
	if err := s.SetExtensionPreference(ctx, "", change); err != nil {
		t.Fatal(err)
	}
	check(inherited, false)
	change.Scope, change.Mode = "project", "on"
	if err := s.SetExtensionPreference(ctx, dir, change); err != nil {
		t.Fatal(err)
	}
	check(inherited, true)
	change.Kind, change.Names, change.Server, change.Mode = "server", []string{"shared"}, "", "off"
	if err := s.SetExtensionPreference(ctx, dir, change); err != nil {
		t.Fatal(err)
	}
	check(inherited, false)
	if err := s.ResetProjectOverrides(ctx, dir, "mcp"); err != nil {
		t.Fatal(err)
	}
	inherited = listedDebugTool(t, s, dir)
	save(dir, "project", local.URL)
	check(inherited, false) // 不能把入参发给刚刚遮蔽全局的同名项目工具。
	if local.opens.Load() != 0 {
		t.Fatal("stale request probed the replacement")
	}
	project := listedDebugTool(t, s, dir)
	check(project, true)
	save(dir, "project", global.URL)
	check(project, false) // 同作用域、同名工具，服务器地址变了也要重新打开。
	project = listedDebugTool(t, s, dir)
	if err := s.SetMCPServerEnabled(dir, "project", "shared", false); err != nil {
		t.Fatal(err)
	}
	check(project, false)
	if global.calls.Load() != 1 || local.calls.Load() != 1 {
		t.Fatalf("unexpected calls: global=%d local=%d", global.calls.Load(), local.calls.Load())
	}
}

func listedDebugTool(t *testing.T, s *Service, dir string) MCPDebugRequest {
	t.Helper()
	status, err := s.MCPStatus(t.Context(), dir, false)
	if err != nil || len(status.Tools) != 1 || status.Tools[0].ConfigID == "" {
		t.Fatalf("status: %+v, err=%v", status, err)
	}
	tool := status.Tools[0]
	return MCPDebugRequest{ConfigID: tool.ConfigID, Server: tool.Server, Name: tool.Name, Arguments: `{}`}
}
