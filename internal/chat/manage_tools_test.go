package chat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/agent"
	"lathe/internal/mcps"
	"lathe/internal/store"
)

// findTool 按名字取出装配好的管理工具。
func findTool(t *testing.T, tools []agent.Tool, name string) agent.Tool {
	t.Helper()
	for _, item := range tools {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("没有工具 %q（现有 %d 个）", name, len(tools))
	return agent.Tool{}
}

// managementFixture 建一个带工作目录的会话并返回管理工具集与所属服务。
func managementFixture(t *testing.T, workDir string) (*Service, []agent.Tool) {
	t.Helper()
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session, err := st.CreateSession(ctx, store.Session{
		ID: "s1", Title: "测试", ProviderID: "p1", ModelID: modelID, WorkDir: workDir,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	policy, err := service.extensionPolicy(ctx, workDir)
	if err != nil {
		t.Fatal(err)
	}
	items, errs := service.loadSkills(workDir, policy)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return service, service.managementTools(ctx, session.ID, policy, items)
}

// TestManagementToolsAreWritePolicy 验证管理工具全部按写策略注册。
//
// 它们改的是用户环境里的配置，若按只读注册就等于绕开了审批。
func TestManagementToolsAreWritePolicy(t *testing.T) {
	_, tools := managementFixture(t, t.TempDir())
	for _, name := range []string{
		toolMCPSave, toolMCPImport, toolMCPDelete,
		toolSkillSave, toolSkillImport, toolSkillDelete,
	} {
		if policy := findTool(t, tools, name).Policy; policy != agent.PolicyWrite {
			t.Fatalf("%s 的策略是 %q，应为 write", name, policy)
		}
	}
	for _, name := range []string{toolMCPList, toolSkillList} {
		if policy := findTool(t, tools, name).Policy; policy != agent.PolicyRead {
			t.Fatalf("%s 的策略是 %q，应为 read", name, policy)
		}
	}
}

// TestMCPImportToolWritesProjectConfig 验证整块 JSON 导入从工具一路落到项目配置。
func TestMCPImportToolWritesProjectConfig(t *testing.T) {
	workDir := t.TempDir()
	service, tools := managementFixture(t, workDir)
	importTool := findTool(t, tools, toolMCPImport)

	document := `{"mcpServers": {"local": {"command": "node", "args": ["server.js"]},` +
		` "remote": {"url": "https://example.com/mcp", "headers": {"Authorization": "Bearer t"}}}}`
	out, err := importTool.Run(context.Background(), `{"scope":"project","json":`+quoteJSON(document)+`}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "local") || !strings.Contains(out, "remote") {
		t.Fatalf("输出 = %q", out)
	}

	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "mcp.json")); err != nil {
		t.Fatalf("未写入项目配置目录: %v", err)
	}
	configs, errs := loadProjectConfig(t, service, workDir)
	if len(errs) != 0 {
		t.Fatalf("配置解析错误: %v", errs)
	}
	if len(configs) != 2 {
		t.Fatalf("configs = %+v", configs)
	}
}

// TestMCPListToolOmitsCredentialValues 验证清单只给键名，不泄露凭据值。
func TestMCPListToolOmitsCredentialValues(t *testing.T) {
	workDir := t.TempDir()
	_, tools := managementFixture(t, workDir)
	importTool := findTool(t, tools, toolMCPImport)
	listTool := findTool(t, tools, toolMCPList)

	document := `{"mcpServers": {"remote": {"url": "https://example.com/mcp",` +
		` "headers": {"Authorization": "Bearer super-secret"}}}}`
	if _, err := importTool.Run(context.Background(), `{"scope":"project","json":`+quoteJSON(document)+`}`); err != nil {
		t.Fatalf("Run import: %v", err)
	}

	out, err := listTool.Run(context.Background(), `{}`)
	if err != nil {
		t.Fatalf("Run list: %v", err)
	}
	if !strings.Contains(out, "Authorization") {
		t.Fatalf("清单里应出现键名: %q", out)
	}
	if strings.Contains(out, "super-secret") {
		t.Fatalf("清单泄露了凭据值: %q", out)
	}
}

// TestManagementToolsRejectUnknownScope 验证非法 scope 直接拒绝、不做兜底。
func TestManagementToolsRejectUnknownScope(t *testing.T) {
	workDir := t.TempDir()
	_, tools := managementFixture(t, workDir)

	for _, name := range []string{toolMCPSave, toolMCPDelete, toolSkillSave, toolSkillDelete} {
		item := findTool(t, tools, name)
		if _, err := item.Run(context.Background(), `{"scope":"workspace","name":"x","body":"y"}`); err == nil {
			t.Fatalf("%s 未拒绝非法 scope", name)
		} else if !strings.Contains(err.Error(), "scope") {
			t.Fatalf("%s 的错误没有说明 scope: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "mcp.json")); !os.IsNotExist(err) {
		t.Fatal("非法 scope 时不应写出配置文件")
	}
}

// TestSkillImportToolHandlesSingleSkillDir 验证「直接指着技能目录」也能装上。
func TestSkillImportToolHandlesSingleSkillDir(t *testing.T) {
	workDir := t.TempDir()
	_, tools := managementFixture(t, workDir)
	importTool := findTool(t, tools, toolSkillImport)

	parent := t.TempDir()
	single := filepath.Join(parent, "demo")
	if err := os.MkdirAll(single, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\nname: demo\ndescription: 演示\n---\n\n正文\n"
	if err := os.WriteFile(filepath.Join(single, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	out, err := importTool.Run(context.Background(),
		`{"scope":"project","sourceDir":`+quoteJSON(single)+`}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "已安装") {
		t.Fatalf("输出 = %q", out)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".lathe", "skills", "demo", "SKILL.md")); err != nil {
		t.Fatalf("未安装到项目技能目录: %v", err)
	}
}

// loadProjectConfig 读回项目目录下的 MCP 配置。
//
// 这里不用 Service.MCPStatus：那会真去连服务器（整体 8s 预算），
// 而这些用例只想验证「文件里写没写进去」。
func loadProjectConfig(t *testing.T, service *Service, workDir string) ([]mcps.ScopedConfig, []error) {
	t.Helper()
	return mcps.Load(service.cfg.DataDir, workDir)
}

// quoteJSON 把字符串转成 JSON 字面量，避免手写转义。
func quoteJSON(raw string) string {
	escaped := strings.ReplaceAll(raw, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, "\n", `\n`)
	return `"` + escaped + `"`
}
