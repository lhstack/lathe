package mcps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestImportJSONWritesWholeDocument 验证整块 mcpServers 一次写入生效。
func TestImportJSONWritesWholeDocument(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	document := `{
	  "mcpServers": {
	    "local": {"command": "npx", "args": ["-y", "some-server"]},
	    "remote": {"url": "https://example.com/mcp", "headers": {"Authorization": "Bearer t"}}
	  }
	}`
	results, err := ImportJSON(dataDir, workDir, ScopeProject, document)
	if err != nil {
		t.Fatalf("ImportJSON: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	for _, item := range results {
		if item.Status != ImportAdded {
			t.Fatalf("首次导入应为 added: %+v", results)
		}
	}

	configs, errs := Load(dataDir, workDir)
	if len(errs) != 0 {
		t.Fatalf("Load errors: %v", errs)
	}
	if len(configs) != 2 {
		t.Fatalf("configs = %+v", configs)
	}
	for _, item := range configs {
		if item.Source != filepath.Join(workDir, ".lathe", "mcp.json") || item.Scope != ScopeProject {
			t.Fatalf("unexpected import source: %q (%s)", item.Source, item.Scope)
		}
		switch item.Name {
		case "local":
			if item.Command != "npx" || len(item.Args) != 2 {
				t.Fatalf("local = %+v", item)
			}
		case "remote":
			if item.URL != "https://example.com/mcp" || item.Headers["Authorization"] != "Bearer t" {
				t.Fatalf("remote = %+v", item)
			}
		default:
			t.Fatalf("多余的服务器 %q", item.Name)
		}
	}
}

// TestImportJSONAcceptsBareTable 验证不带 mcpServers 外层的内层内容也能导入。
func TestImportJSONAcceptsBareTable(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if _, err := ImportJSON(dataDir, workDir, ScopeGlobal,
		`{"local": {"command": "node", "args": ["server.js"]}}`); err != nil {
		t.Fatalf("ImportJSON: %v", err)
	}

	configs, errs := Load(dataDir, workDir)
	if len(errs) != 0 || len(configs) != 1 || configs[0].Command != "node" {
		t.Fatalf("configs = %+v, errs = %v", configs, errs)
	}
}

// TestImportJSONRejectsInvalidEntryWithoutWriting 验证任一条不合法就整批不写。
//
// 半套写进配置比不写更糟：用户会以为导入成功，却不知道有一条丢了。
func TestImportJSONRejectsInvalidEntryWithoutWriting(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	document := `{"mcpServers": {
	  "good": {"command": "node"},
	  "bad": {"url": "https://example.com/mcp", "command": "node"}
	}}`
	if _, err := ImportJSON(dataDir, workDir, ScopeProject, document); err == nil {
		t.Fatal("字段自相矛盾的条目应当被拒绝")
	}

	path := filepath.Join(workDir, ".lathe", "mcp.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("校验失败时不应写盘：%v", err)
	}
}

// TestImportJSONRejectsWrongShape 验证形状不对时给出可读原因。
func TestImportJSONRejectsWrongShape(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	for _, raw := range []string{
		"",
		"not json",
		`{"mcpServers": "oops"}`,
		`{"foo": "bar"}`,
		`{"mcpServers": {}}`,
	} {
		if _, err := ImportJSON(dataDir, workDir, ScopeGlobal, raw); err == nil {
			t.Fatalf("%q 应当被拒绝", raw)
		}
	}
}

// TestImportJSONUpdatesAndPreservesCredentials 验证覆盖时保留未出现在导入内容里的凭据。
func TestImportJSONUpdatesAndPreservesCredentials(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	first := ServerConfig{
		Name:      "remote",
		Transport: TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   map[string]string{"Authorization": "Bearer secret"},
	}
	if err := SaveServer(dataDir, workDir, ScopeProject, first); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	results, err := ImportJSON(dataDir, workDir, ScopeProject,
		`{"mcpServers": {"remote": {"url": "https://example.com/v2/mcp"}}}`)
	if err != nil {
		t.Fatalf("ImportJSON: %v", err)
	}
	if len(results) != 1 || results[0].Status != ImportUpdated {
		t.Fatalf("results = %+v", results)
	}

	configs, _ := Load(dataDir, workDir)
	if len(configs) != 1 {
		t.Fatalf("configs = %+v", configs)
	}
	if configs[0].URL != "https://example.com/v2/mcp" {
		t.Fatalf("url = %q", configs[0].URL)
	}
	if configs[0].Headers["Authorization"] != "Bearer secret" {
		t.Fatalf("凭据被顺手清空: %+v", configs[0].Headers)
	}
}

// TestImportJSONKeepsOtherServers 验证导入不会丢掉该作用域里原有的其它服务器。
func TestImportJSONKeepsOtherServers(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	if err := SaveServer(dataDir, workDir, ScopeGlobal, ServerConfig{
		Name:      "keep",
		Transport: TransportStdio,
		Command:   "node",
	}); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}
	if _, err := ImportJSON(dataDir, workDir, ScopeGlobal,
		`{"mcpServers": {"added": {"command": "npx"}}}`); err != nil {
		t.Fatalf("ImportJSON: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dataDir, "mcp.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, `"keep"`) || !strings.Contains(text, `"added"`) {
		t.Fatalf("配置内容 = %s", text)
	}
}

// TestImportJSONProjectNeedsWorkDir 验证没有工作目录时不能写项目级导入。
func TestImportJSONProjectNeedsWorkDir(t *testing.T) {
	dataDir := t.TempDir()
	if _, err := ImportJSON(dataDir, "", ScopeProject, `{"a": {"command": "node"}}`); err == nil {
		t.Fatal("没有工作目录时导入项目级配置应当失败")
	}
}
