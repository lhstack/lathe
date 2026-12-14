package chat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/mcps"
)

// 这些用例统一按工作目录定位：项目级配置属于目录，
// 侧栏按目录进入时没有「当前会话」，用会话定位在那边根本走不通。

// TestMCPStatusReportsConfigAndCredentials 验证管理页能看到服务器但不含凭据明文。
func TestMCPStatusReportsConfigAndCredentials(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()

	err := service.SaveMCPServer(ctx, workDir, mcps.ServerConfig{
		Name:      "remote",
		Transport: mcps.TransportHTTP,
		URL:       "https://example.invalid/mcp",
		Headers:   map[string]string{"Authorization": "Bearer super-secret"},
	}, string(mcps.ScopeProject))
	if err != nil {
		t.Fatalf("SaveMCPServer: %v", err)
	}

	status, err := service.MCPStatus(ctx, workDir, false)
	if err != nil {
		t.Fatalf("MCPStatus: %v", err)
	}
	if len(status.Servers) != 1 {
		t.Fatalf("servers = %+v", status.Servers)
	}
	got := status.Servers[0]
	if got.Name != "remote" || got.Scope != string(mcps.ScopeProject) {
		t.Fatalf("server = %+v", got)
	}
	if len(got.HeaderKeys) != 1 || got.HeaderKeys[0] != "Authorization" {
		t.Fatalf("headerKeys = %+v", got.HeaderKeys)
	}
	// 凭据值绝不能进入视图：它是界面唯一的数据来源。
	rendered := strings.Join([]string{got.Name, got.URL, got.Command, strings.Join(got.HeaderKeys, ",")}, " ")
	if strings.Contains(rendered, "super-secret") {
		t.Fatal("视图里出现了凭据值")
	}
	// 配置里的地址是不存在的域名，连接必然失败；这不能变成整体报错。
	if status.WorkDir != workDir {
		t.Fatalf("workDir = %q, want %q", status.WorkDir, workDir)
	}
}

// TestSaveMCPServerInvalidatesRegistry 验证改完配置后注册表被作废。
//
// 不做这一步的话，界面改了配置要等应用重启才生效，用户会以为保存失败。
func TestSaveMCPServerInvalidatesRegistry(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()

	before, _ := service.mcpRegistryFor(workDir)
	err := service.SaveMCPServer(ctx, workDir, mcps.ServerConfig{
		Name:      "local",
		Transport: mcps.TransportStdio,
		Command:   filepath.Join(workDir, "missing-binary"),
	}, string(mcps.ScopeProject))
	if err != nil {
		t.Fatalf("SaveMCPServer: %v", err)
	}
	after, _ := service.mcpRegistryFor(workDir)
	if before == after {
		t.Fatal("注册表未被作废：保存配置后仍复用旧注册表")
	}
	if len(after.Configs()) != 1 {
		t.Fatalf("新注册表配置 = %+v", after.Configs())
	}
}

// TestDeleteMCPServerRemovesConfig 验证删除会真的把条目从文件里去掉。
func TestDeleteMCPServerRemovesConfig(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()

	cfg := mcps.ServerConfig{
		Name:      "local",
		Transport: mcps.TransportStdio,
		Command:   "node",
	}
	if err := service.SaveMCPServer(ctx, workDir, cfg, string(mcps.ScopeProject)); err != nil {
		t.Fatalf("SaveMCPServer: %v", err)
	}
	if err := service.DeleteMCPServer(ctx, workDir, "local", string(mcps.ScopeProject)); err != nil {
		t.Fatalf("DeleteMCPServer: %v", err)
	}

	status, err := service.MCPStatus(ctx, workDir, false)
	if err != nil {
		t.Fatalf("MCPStatus: %v", err)
	}
	if len(status.Servers) != 0 {
		t.Fatalf("servers = %+v", status.Servers)
	}
}

// TestSkillStatusAndSave 验证技能的存与读走的是同一份工作目录。
func TestSkillStatusAndSave(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()

	if err := service.SaveSkill(ctx, workDir, "project", "deploy", "发布流程", "第一步：跑测试"); err != nil {
		t.Fatalf("SaveSkill: %v", err)
	}

	status, err := service.SkillStatus(ctx, workDir)
	if err != nil {
		t.Fatalf("SkillStatus: %v", err)
	}
	if len(status.Skills) != 1 {
		t.Fatalf("skills = %+v", status.Skills)
	}
	got := status.Skills[0]
	if got.Name != "deploy" || got.Description != "发布流程" {
		t.Fatalf("skill = %+v", got)
	}
	if got.Scope != "project" {
		t.Fatalf("scope = %q", got.Scope)
	}
	// 文件必须落在项目技能目录下，否则模型下次装配时读不到。
	want := filepath.Join(workDir, ".lathe", "skills", "deploy", "SKILL.md")
	if got.Path != want {
		t.Fatalf("path = %q, want %q", got.Path, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("SKILL.md 未落盘: %v", err)
	}

	if err := service.DeleteSkill(ctx, workDir, "project", "deploy"); err != nil {
		t.Fatalf("DeleteSkill: %v", err)
	}
	status, err = service.SkillStatus(ctx, workDir)
	if err != nil {
		t.Fatalf("SkillStatus: %v", err)
	}
	if len(status.Skills) != 0 {
		t.Fatalf("skills = %+v", status.Skills)
	}
}

// TestImportSkillsCopiesBatch 验证批量导入会把整批技能复制到项目作用域。
func TestImportSkillsCopiesBatch(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()
	source := t.TempDir()

	writeSkillDir(t, source, "review", "审查代码", "第一步：读 diff")
	writeSkillDir(t, source, "release", "发布流程", "第一步：跑测试")

	// 来源目录里混着非技能目录：不该出现在结果里，更不该被复制。
	if err := os.MkdirAll(filepath.Join(source, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	results, err := service.ImportSkills(ctx, workDir, "project", source)
	if err != nil {
		t.Fatalf("ImportSkills: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v, want 2", results)
	}
	for _, item := range results {
		if item.Status != "imported" {
			t.Fatalf("%s 未导入: %+v", item.Name, item)
		}
	}
	for _, name := range []string{"review", "release"} {
		path := filepath.Join(workDir, ".lathe", "skills", name, "SKILL.md")
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s 未落盘: %v", name, err)
		}
	}
}

// TestImportSkillsSkipsExisting 验证重名技能被跳过而不是覆盖。
func TestImportSkillsSkipsExisting(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	workDir := t.TempDir()
	source := t.TempDir()

	// 先放一个同名但内容不同的技能。
	if err := service.SaveSkill(ctx, workDir, "project", "review", "原有描述", "原有正文"); err != nil {
		t.Fatalf("SaveSkill: %v", err)
	}
	writeSkillDir(t, source, "review", "新描述", "新正文")

	results, err := service.ImportSkills(ctx, workDir, "project", source)
	if err != nil {
		t.Fatalf("ImportSkills: %v", err)
	}
	if len(results) != 1 || results[0].Status != "skipped" {
		t.Fatalf("results = %+v", results)
	}

	status, err := service.SkillStatus(ctx, workDir)
	if err != nil {
		t.Fatalf("SkillStatus: %v", err)
	}
	if len(status.Skills) != 1 {
		t.Fatalf("skills = %+v", status.Skills)
	}
	if status.Skills[0].Description != "原有描述" {
		t.Fatalf("已有技能被覆盖: %+v", status.Skills[0])
	}
}

// writeSkillDir 在来源目录里造一个技能目录。
func writeSkillDir(t *testing.T, root, name, description, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

// TestGlobalScopeIgnoresProjectConfig 验证全局作用域不读任何项目的配置。
//
// 曾经管理接口无条件把空目录解析成「默认目录」，导致全局页也会去读
// 那个项目的 .mcp.json：某个项目的配置错误会显示到全局页上，
// 而且全局页会列出本不存在的服务器。
func TestGlobalScopeIgnoresProjectConfig(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	// 在某个项目目录里放一条项目级配置。
	projectDir := t.TempDir()
	if err := service.SaveMCPServer(ctx, projectDir, mcps.ServerConfig{
		Name:      "project-only",
		Transport: mcps.TransportStdio,
		Command:   filepath.Join(projectDir, "missing-binary"),
	}, string(mcps.ScopeProject)); err != nil {
		t.Fatalf("SaveMCPServer: %v", err)
	}

	// 全局作用域传空目录：应当只看数据目录下的全局配置。
	status, err := service.MCPStatus(ctx, "", false)
	if err != nil {
		t.Fatalf("MCPStatus: %v", err)
	}
	if len(status.Servers) != 0 {
		t.Fatalf("全局作用域读到了项目配置: %+v", status.Servers)
	}

	// 对照：传项目目录就能看到它。
	status, err = service.MCPStatus(ctx, projectDir, false)
	if err != nil {
		t.Fatalf("MCPStatus: %v", err)
	}
	if len(status.Servers) != 1 || status.Servers[0].Name != "project-only" {
		t.Fatalf("项目作用域未读到自己的配置: %+v", status.Servers)
	}
}

// TestGlobalSkillScopeIgnoresProjectDir 同上，验证技能列表。
func TestGlobalSkillScopeIgnoresProjectDir(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	projectDir := t.TempDir()
	if err := service.SaveSkill(ctx, projectDir, "project", "project-skill", "项目技能", "正文"); err != nil {
		t.Fatalf("SaveSkill: %v", err)
	}

	status, err := service.SkillStatus(ctx, "")
	if err != nil {
		t.Fatalf("SkillStatus: %v", err)
	}
	if len(status.Skills) != 0 {
		t.Fatalf("全局作用域读到了项目技能: %+v", status.Skills)
	}
	if status.ProjectDir != "" {
		t.Fatalf("没有项目目录时不该报告项目技能目录: %q", status.ProjectDir)
	}
}
