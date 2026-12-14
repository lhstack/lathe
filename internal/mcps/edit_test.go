package mcps

import (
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
