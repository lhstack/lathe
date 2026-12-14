package mcps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveServerRejectsHeadersForStdio 锁定「stdio 不接受 HTTP 请求头」。
//
// stdio 模式下根本不存在 HTTP 请求，请求头写进去只会让人以为鉴权配好了，
// 实际从未被使用。这是用户在界面上看到的「stdio 也显示 headers」的后端一半。
func TestSaveServerRejectsHeadersForStdio(t *testing.T) {
	err := SaveServer(t.TempDir(), t.TempDir(), ScopeGlobal, ServerConfig{
		Name:      "local",
		Transport: TransportStdio,
		Command:   "node",
		Headers:   map[string]string{"Authorization": "Bearer x"},
	})
	if err == nil {
		t.Fatal("stdio 配置带了 headers，应当拒绝保存")
	}
	if !strings.Contains(err.Error(), "stdio") {
		t.Fatalf("错误信息应指明是 stdio 的问题，实际：%v", err)
	}
}

// TestLoadToleratesHeadersForStdio 锁定「读旧配置不能因为多余字段就整体失败」。
//
// 严格校验只用于保存与导入这两个能当场反馈给用户的入口；
// 如果读取也这么严，用户文件里一个多余字段就会让整份 MCP 配置读不出来。
func TestLoadToleratesHeadersForStdio(t *testing.T) {
	dataDir := t.TempDir()
	content := `{
  "mcpServers": {
    "legacy": {
      "command": "node",
      "headers": {"Authorization": "Bearer x"}
    }
  }
}`
	if err := os.WriteFile(filepath.Join(dataDir, "mcp.json"), []byte(content), 0o644); err != nil {
		t.Fatalf("写入配置文件失败: %v", err)
	}

	configs, errs := Load(dataDir, "")
	if len(errs) != 0 {
		t.Fatalf("读取旧配置不应报错，实际：%v", errs)
	}
	if len(configs) != 1 {
		t.Fatalf("应读出 1 台服务器，实际 %d", len(configs))
	}
	if configs[0].Name != "legacy" {
		t.Fatalf("服务器名不对：%s", configs[0].Name)
	}
}

// TestImportRejectsHeadersForStdio 验证整块导入同样受严格校验约束。
//
// 导入是一次性写多台服务器，更不能让 stdio 带 headers 的条目混进去。
func TestImportRejectsHeadersForStdio(t *testing.T) {
	document := `{
  "mcpServers": {
    "local": {
      "command": "node",
      "headers": {"Authorization": "Bearer x"}
    }
  }
}`
	if _, err := ImportJSON(t.TempDir(), t.TempDir(), ScopeGlobal, document); err == nil {
		t.Fatal("导入 stdio 带 headers 的条目应当被拒绝")
	}
}

// TestSaveServerKeepsOnlyOwnTransportFields 锁定「切换协议后只存对应协议内容」。
//
// 症状：先试 stdio，再切成 http 点保存，报「http 模式不能同时配置 command」。
// 根因在前端：切协议只隐藏输入框，state 里还留着 command / args / url，
// 一起提交就被后端拒绝。修复方式是**前端按协议清理字段**，
// 后端保持「混发即报错」——这一步不能改成静默丢弃，
// 那会把用户配错的字段 useState 悄悄吞掉（见 TestSaveServerPreservesCredentialsOnNil：
// http 配置里同时带 env 是合法的历史形状，不能一律清零）。
func TestSaveServerKeepsOnlyOwnTransportFields(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	// 先按 stdio 存一份。
	if err := SaveServer(dataDir, workDir, ScopeGlobal, ServerConfig{
		Name:      "jtools",
		Transport: TransportStdio,
		Command:   `C:\java\bin\java.exe`,
		Args:      []string{"-jar", `C:\a b\x.jar`},
		Env:       map[string]string{"TOKEN": "t0k"},
	}); err != nil {
		t.Fatalf("save stdio: %v", err)
	}

	// 前端切到 http 后只发 http 字段（这是修复后的行为）。
	if err := SaveServer(dataDir, workDir, ScopeGlobal, ServerConfig{
		Name:      "jtools",
		Transport: TransportHTTP,
		URL:       "http://127.0.0.1:58512/mcp",
		Headers:   map[string]string{"Authorization": "Bearer t0k"},
	}); err != nil {
		t.Fatalf("切到 http 应当成功，实际: %v", err)
	}

	configs, errs := Load(dataDir, workDir)
	for _, err := range errs {
		t.Fatalf("读回配置报错: %v", err)
	}
	if len(configs) != 1 {
		t.Fatalf("configs = %d, want 1", len(configs))
	}
	got := configs[0]
	if got.Transport != TransportHTTP || got.URL == "" {
		t.Fatalf("切到 http 后 transport=%q url=%q", got.Transport, got.URL)
	}
	if len(got.Headers) == 0 {
		t.Fatalf("http 配置必须保留 headers，实际 %v", got.Headers)
	}

	// 反向：切回 stdio 时前端只发 stdio 字段。
	if err := SaveServer(dataDir, workDir, ScopeGlobal, ServerConfig{
		Name:      "jtools",
		Transport: TransportStdio,
		Command:   `C:\java\bin\java.exe`,
		Args:      []string{"-jar"},
		Env:       map[string]string{"TOKEN": "t0k"},
		Headers:   map[string]string{},
	}); err != nil {
		t.Fatalf("切回 stdio 应当成功，实际: %v", err)
	}
	configs, _ = Load(dataDir, workDir)
	got = configs[0]
	if got.Transport != TransportStdio || got.Command == "" {
		t.Fatalf("切回 stdio 后 transport=%q command=%q", got.Transport, got.Command)
	}
	if got.URL != "" {
		t.Fatalf("stdio 配置不应保留 url，实际 %q", got.URL)
	}
	if len(got.Headers) != 0 {
		t.Fatalf("stdio 配置不应保留 headers，实际 %v", got.Headers)
	}
}

// TestSaveServerRejectsMixedTransportFields 锁定「混发字段仍然明确报错」。
//
// 这是后端不该改成静默丢弃的理由：两种协议的字段同时出现，
// 用户无从判断自己到底配了什么，报错比悄悄写入更可排查。
func TestSaveServerRejectsMixedTransportFields(t *testing.T) {
	err := SaveServer(t.TempDir(), t.TempDir(), ScopeGlobal, ServerConfig{
		Name:      "mixed",
		Transport: TransportHTTP,
		Command:   "node",
		URL:       "http://127.0.0.1:1/mcp",
	})
	if err == nil {
		t.Fatal("http 配置带 command 应当明确拒绝，而不是静默丢弃")
	}
	if !strings.Contains(err.Error(), "command") {
		t.Fatalf("错误信息应指明是 command 冲突，实际：%v", err)
	}
}
