package mcps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveServerPreservesCredentialsOnNil 验证改动命令行参数不会顺手删掉凭据。
func TestSaveServerPreservesCredentialsOnNil(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	first := ServerConfig{
		Name:      "remote",
		Transport: TransportHTTP,
		URL:       "https://example.com/mcp",
		Env:       map[string]string{"TOKEN": "secret"},
		Headers:   map[string]string{"Authorization": "Bearer secret"},
	}
	if err := SaveServer(dataDir, workDir, ScopeGlobal, first); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// 界面第二次保存时不回传凭据：应当原样保留。
	second := ServerConfig{
		Name:      "remote",
		Transport: TransportHTTP,
		URL:       "https://example.com/v2/mcp",
	}
	if err := SaveServer(dataDir, workDir, ScopeGlobal, second); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	configs, errs := Load(dataDir, workDir)
	if len(errs) != 0 {
		t.Fatalf("Load errors: %v", errs)
	}
	if len(configs) != 1 {
		t.Fatalf("configs = %d", len(configs))
	}
	got := configs[0]
	if got.URL != "https://example.com/v2/mcp" {
		t.Fatalf("url = %q", got.URL)
	}
	if got.Env["TOKEN"] != "secret" {
		t.Fatalf("env 被清空: %+v", got.Env)
	}
	if got.Headers["Authorization"] != "Bearer secret" {
		t.Fatalf("headers 被清空: %+v", got.Headers)
	}
}

// TestSaveServerClearsWithEmptyMap 验证显式传空 map 才能清空凭据。
func TestSaveServerClearsWithEmptyMap(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	first := ServerConfig{
		Name:      "remote",
		Transport: TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   map[string]string{"Authorization": "Bearer secret"},
	}
	if err := SaveServer(dataDir, workDir, ScopeGlobal, first); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}
	second := ServerConfig{
		Name:      "remote",
		Transport: TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   map[string]string{},
	}
	if err := SaveServer(dataDir, workDir, ScopeGlobal, second); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	raw, err := readJSONServers(GlobalPaths(dataDir)[0])
	if err != nil {
		t.Fatalf("readJSONServers: %v", err)
	}
	if len(raw["remote"].Headers) != 0 {
		t.Fatalf("headers 未被清空: %+v", raw["remote"].Headers)
	}
}

// TestDeleteServerReportsTOMLSource 验证删除不存在的 JSON 条目时给出可操作的提示。
func TestDeleteServerReportsTOMLSource(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	err := DeleteServer(dataDir, workDir, ScopeGlobal, "ghost")
	if err == nil {
		t.Fatal("删除不存在的服务器应当报错")
	}
	if !strings.Contains(err.Error(), "TOML") {
		t.Fatalf("提示缺少 TOML 线索: %v", err)
	}
}

// TestSaveServerRejectsIncompleteConfig 验证半成品配置不会落盘。
func TestSaveServerRejectsIncompleteConfig(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	cases := []ServerConfig{
		{Name: "", Transport: TransportStdio, Command: "node"},
		{Name: "x", Transport: TransportStdio},
		{Name: "x", Transport: TransportHTTP},
		{Name: "x", Transport: "sse", URL: "https://e.com"},
	}
	for _, cfg := range cases {
		if err := SaveServer(dataDir, workDir, ScopeGlobal, cfg); err == nil {
			t.Fatalf("SaveServer(%+v) 应当失败", cfg)
		}
	}
}

// TestSaveServerProjectNeedsWorkDir 验证没有工作目录时不能写项目级配置。
func TestSaveServerProjectNeedsWorkDir(t *testing.T) {
	err := SaveServer(t.TempDir(), "", ScopeProject, ServerConfig{
		Name:      "x",
		Transport: TransportStdio,
		Command:   "node",
	})
	if err == nil {
		t.Fatal("没有工作目录时写入项目级配置应当失败")
	}
}

func TestProjectConfigUsesOnlyLatheDirectory(t *testing.T) {
	dataDir, workDir := t.TempDir(), t.TempDir()
	root := filepath.Join(workDir, ".mcp.json")
	const other = `{"mcpServers":{"other":{"command":"external"}}}`
	if err := os.WriteFile(root, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if items, errs := LoadConfigured(dataDir, workDir); len(items) != 0 || len(errs) != 0 {
		t.Fatalf("root config picked up: %d entries, %v", len(items), errs)
	}
	cfg := ServerConfig{Name: "local", Transport: TransportStdio, Command: "fixture"}
	if err := SaveServer(dataDir, workDir, ScopeProject, cfg); err != nil {
		t.Fatal(err)
	}
	if err := SetEnabled(dataDir, workDir, ScopeProject, cfg.Name, false); err != nil {
		t.Fatal(err)
	}
	items, errs := LoadConfigured(dataDir, workDir)
	if len(errs) != 0 || len(items) != 1 || items[0].IsEnabled() || items[0].Source != filepath.Join(workDir, ".lathe", "mcp.json") {
		t.Fatalf("unexpected project configuration: %d entries, %v", len(items), errs)
	}
	if err := DeleteServer(dataDir, workDir, ScopeProject, cfg.Name); err != nil {
		t.Fatal(err)
	}
	if items, errs := LoadConfigured(dataDir, workDir); len(items) != 0 || len(errs) != 0 {
		t.Fatalf("project server still visible: %d entries, %v", len(items), errs)
	}
	if raw, err := os.ReadFile(root); err != nil || string(raw) != other {
		t.Fatalf("root file was changed: %v", err)
	}
}
