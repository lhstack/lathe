//go:build web

package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"lathe/internal/chat"
)

func TestWebDebugMCPTool(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("未安装 node，跳过 MCP 进程联动用例")
	}
	script, err := filepath.Abs("internal/mcps/testdata/mini-server.cjs")
	if err != nil {
		t.Fatal(err)
	}
	call := responsesWebCaller(t)
	dir := t.TempDir()
	call("SaveMCPServer", "", "global", "mini", "stdio", node, []string{script}, "", map[string]string{"TEST_TOKEN": "fixture-never-return-key"}, nil)
	var status chat.MCPStatus
	if err := json.Unmarshal(call("MCPStatus", dir, false), &status); err != nil || len(status.Tools) != 3 {
		t.Fatalf("status: %+v %v", status, err)
	}
	for _, tool := range status.Tools {
		if tool.InputSchema["type"] != "object" || tool.ConfigID == "" {
			t.Fatalf("missing debug metadata: %+v", tool)
		}
		args := `{}`
		var want chat.MCPDebugResult
		switch tool.Name {
		case "echo":
			args, want.Content = `{"text":"hello"}`, "echo: hello"
		case "搜索文档":
			args, want.Content = `{"query":"文档"}`, "search: 文档"
		case "boom":
			want.IsError, want.Content = true, "故意失败"
		default:
			t.Fatalf("unexpected tool: %q", tool.Name)
		}
		var got chat.MCPDebugResult
		data := call("DebugMCPTool", dir, map[string]string{
			"configId": tool.ConfigID, "server": "mini", "name": tool.Name, "arguments": args,
		})
		if err := json.Unmarshal(data, &got); err != nil || got != want {
			t.Fatalf("%s: got %+v, want %+v, err=%v", tool.Name, got, want, err)
		}
	}
}
