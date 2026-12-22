// 管理端工具：让模型自己读写 MCP 配置与技能包。
//
// 真实使用场景不是「逐字段填表」，而是用户把一份 JSON 丢过来、
// 或者说「去把那个技能装上」。因此这里既有逐条的 save/delete，
// 也有整块导入：mcp_import 吃一段 mcpServers 原文，skill_import 吃一个来源目录。
//
// 三条约定：
//   - 全部按 PolicyWrite 注册：它们改的是用户环境里的配置，不是只读查询；
//   - scope 只接受 project / global，非法值直接拒绝，不做「猜一个作用域」的兜底；
//   - 凭据值只写不读：mcp_list 只回 env / headers 的键名。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/mcps"
	"lathe/internal/skills"
)

// 管理工具名。
const (
	toolMCPList     = "mcp_list"
	toolMCPSave     = "mcp_save"
	toolMCPImport   = "mcp_import"
	toolMCPDelete   = "mcp_delete"
	toolSkillList   = "skill_list"
	toolSkillSave   = "skill_save"
	toolSkillImport = "skill_import"
	toolSkillDelete = "skill_delete"
)

// managementTools 返回管理 MCP 与技能的整组工具。
//
// 必须按会话装配：项目作用域等于该会话的工作目录，
// 拿不到会话就没有「项目」这一侧。
func (s *Service) managementTools(ctx context.Context, sessionID string) []agent.Tool {
	workDirOf := func() (string, error) { return s.effectiveWorkDir(ctx, sessionID) }

	return []agent.Tool{
		mcpListTool(func() (MCPConfigList, error) { return s.mcpConfigList(workDirOf) }),
		mcpSaveTool(workDirOf, s),
		mcpImportTool(workDirOf, s),
		mcpDeleteTool(workDirOf, s),
		skillListTool(func() ([]skills.Skill, error) { return s.visibleSkills(workDirOf) }),
		skillSaveTool(workDirOf, s),
		skillImportTool(workDirOf, s),
		skillDeleteTool(workDirOf, s),
	}
}

// MCPConfigList 是配置清单，不含运行期连接结果。
type MCPConfigList struct {
	// WorkDir 是本次读取的项目目录，空串表示只看全局。
	WorkDir string          `json:"workDir"`
	Servers []MCPServerView `json:"servers"`
	Errors  []string        `json:"errors"`
}

// mcpConfigList 只读配置文件，不连服务器。
//
// 管理页的 MCPStatus 会真的去连服务器列工具（整体 8s 预算），
// 模型每轮都可能调 mcp_list，绝不能让它等着建立连接。
func (s *Service) mcpConfigList(workDirOf func() (string, error)) (MCPConfigList, error) {
	workDir, err := workDirOf()
	if err != nil {
		return MCPConfigList{}, err
	}
	configs, errs := mcps.Load(s.cfg.DataDir, workDir)
	list := MCPConfigList{
		WorkDir: workDir,
		Servers: make([]MCPServerView, 0, len(configs)),
		Errors:  make([]string, 0, len(errs)),
	}
	for _, item := range configs {
		list.Servers = append(list.Servers, mcpServerView(item, true))
	}
	for _, configErr := range errs {
		list.Errors = append(list.Errors, configErr.Error())
	}
	return list, nil
}

// visibleSkills 返回当前工作目录可见的技能（项目优先、同名去重）。
func (s *Service) visibleSkills(workDirOf func() (string, error)) ([]skills.Skill, error) {
	workDir, err := workDirOf()
	if err != nil {
		return nil, err
	}
	items, _ := skills.Load(s.cfg.DataDir, workDir)
	return items, nil
}

// requireScope 校验作用域，并把项目作用域解析成实际目录。
//
// 非法值直接报错：把 "global " 猜成 project 会让配置落到用户没预期的位置。
func requireScope(scope string, workDirOf func() (string, error)) (string, string, error) {
	normalized := strings.TrimSpace(scope)
	switch normalized {
	case skills.ScopeGlobal:
		return normalized, "", nil
	case skills.ScopeProject:
		workDir, err := workDirOf()
		if err != nil {
			return "", "", err
		}
		if strings.TrimSpace(workDir) == "" {
			return "", "", errors.New("这个会话没有工作目录，无法读写项目级配置")
		}
		return normalized, workDir, nil
	default:
		return "", "", fmt.Errorf("scope 只能是 %q 或 %q，不接受「%s」",
			skills.ScopeGlobal, skills.ScopeProject, scope)
	}
}

// mcpListTool 返回配置清单（不连服务器、不含凭据值）。
func mcpListTool(list func() (MCPConfigList, error)) agent.Tool {
	return agent.Tool{
		Name: toolMCPList,
		Description: "列出当前生效的 MCP 服务器配置（全局 + 项目）。" +
			"只读配置文件、不建立连接，因此看到的是「配置了什么」而不是「连没连上」。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {}
		}`),
		Run: func(_ context.Context, _ string) (string, error) {
			status, err := list()
			if err != nil {
				return "", err
			}
			return formatMCPConfigList(status), nil
		},
	}
}

// formatMCPConfigList 把清单渲染成给模型看的文本。
func formatMCPConfigList(list MCPConfigList) string {
	var b strings.Builder
	if list.Servers == nil || len(list.Servers) == 0 {
		b.WriteString("（没有配置任何 MCP 服务器）\n")
	}
	for _, item := range list.Servers {
		fmt.Fprintf(&b, "- %s（%s，来自 %s 配置）\n", item.Name, item.Transport, item.Scope)
		if item.Command != "" {
			fmt.Fprintf(&b, "  command: %s %s\n", item.Command, strings.Join(item.Args, " "))
		}
		if item.URL != "" {
			fmt.Fprintf(&b, "  url: %s\n", item.URL)
		}
		// 只报键名：凭据值能写不能读，否则模型会把密钥抄进下一轮消息。
		if len(item.EnvKeys) > 0 {
			fmt.Fprintf(&b, "  env 键: %s\n", strings.Join(item.EnvKeys, ", "))
		}
		if len(item.HeaderKeys) > 0 {
			fmt.Fprintf(&b, "  headers 键: %s\n", strings.Join(item.HeaderKeys, ", "))
		}
	}
	if len(list.Errors) > 0 {
		b.WriteString("\n配置解析错误：\n")
		for _, item := range list.Errors {
			fmt.Fprintf(&b, "- %s\n", item)
		}
	}
	return b.String()
}

// mcpSaveTool 写入或更新一台服务器。
func mcpSaveTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name: toolMCPSave,
		Description: "写入或更新一台 MCP 服务器配置。" +
			"stdio 用 command + args；http 用 url。env / headers 传了就覆盖、省略则保留原值。" +
			"scope 为 project（本会话工作目录的 .mcp.json）或 global（数据目录的 mcp.json）。" +
			"只有 JSON 配置文件会被写入，TOML 配置只读。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "写入哪个作用域"},
				"name": {"type": "string", "description": "服务器名，工具名会以它为前缀"},
				"transport": {"type": "string", "enum": ["stdio", "http"], "description": "传输方式；有 url 时为 http，否则 stdio"},
				"command": {"type": "string", "description": "stdio 模式的可执行文件"},
				"args": {"type": "array", "items": {"type": "string"}, "description": "stdio 模式的参数"},
				"url": {"type": "string", "description": "http 模式的端点地址"},
				"env": {"type": "object", "additionalProperties": {"type": "string"}, "description": "stdio 子进程的环境变量"},
				"headers": {"type": "object", "additionalProperties": {"type": "string"}, "description": "http 模式的请求头"}
			},
			"required": ["scope", "name"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope     string            `json:"scope"`
				Name      string            `json:"name"`
				Transport string            `json:"transport"`
				Command   string            `json:"command"`
				Args      []string          `json:"args"`
				URL       string            `json:"url"`
				Env       map[string]string `json:"env"`
				Headers   map[string]string `json:"headers"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			transport := strings.TrimSpace(in.Transport)
			if transport == "" {
				// 省 transport 是常见写法，按有无 url 判断与 JSON 解析同一套规则。
				if strings.TrimSpace(in.URL) != "" {
					transport = mcps.TransportHTTP
				} else {
					transport = mcps.TransportStdio
				}
			}
			err = s.SaveMCPServer(ctx, workDir, mcps.ServerConfig{
				Name:      in.Name,
				Transport: transport,
				Command:   in.Command,
				Args:      in.Args,
				URL:       in.URL,
				Env:       in.Env,
				Headers:   in.Headers,
			}, scope)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("已保存 MCP 服务器「%s」到%s配置，下一轮对话生效。",
				strings.TrimSpace(in.Name), scopeLabel(scope)), nil
		},
	}
}

// mcpImportTool 整块导入一段 mcpServers JSON。
func mcpImportTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name: toolMCPImport,
		Description: "整块导入 MCP 配置：把一段 JSON（{\"mcpServers\": {...}} 或内层的服务器表）" +
			"一次性写进指定作用域，常用于用户直接贴过来的现成配置。" +
			"任一服务器不合法则整批不写入，并返回具体原因。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "写入哪个作用域"},
				"json": {"type": "string", "description": "mcpServers 配置原文"}
			},
			"required": ["scope", "json"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope string `json:"scope"`
				JSON  string `json:"json"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			results, err := s.ImportMCPServers(ctx, workDir, scope, in.JSON)
			if err != nil {
				return "", err
			}

			var b strings.Builder
			fmt.Fprintf(&b, "已导入 %d 台 MCP 服务器到%s配置：\n", len(results), scopeLabel(scope))
			for _, item := range results {
				fmt.Fprintf(&b, "- %s（%s）\n", item.Name, item.Status)
			}
			b.WriteString("下一轮对话生效。")
			return b.String(), nil
		},
	}
}

// mcpDeleteTool 删除一台服务器。
func mcpDeleteTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name: toolMCPDelete,
		Description: "从指定作用域的 JSON 配置里删除一台 MCP 服务器。" +
			"若该服务器来自 TOML 配置，会报错并提示直接编辑文件，而不是假装删掉了。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "从哪个作用域删除"},
				"name": {"type": "string", "description": "服务器名"}
			},
			"required": ["scope", "name"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope string `json:"scope"`
				Name  string `json:"name"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			if err := s.DeleteMCPServer(ctx, workDir, in.Name, scope); err != nil {
				return "", err
			}
			return fmt.Sprintf("已从%s配置里删除 MCP 服务器「%s」。", scopeLabel(scope), strings.TrimSpace(in.Name)), nil
		},
	}
}

// skillListTool 列出可见技能（不含正文）。
func skillListTool(list func() ([]skills.Skill, error)) agent.Tool {
	return agent.Tool{
		Name: toolSkillList,
		Description: "列出当前可见的技能包（项目优先、同名去重）。" +
			"只给名字与描述，正文用 read_skill 读取。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {}
		}`),
		Run: func(_ context.Context, _ string) (string, error) {
			items, err := list()
			if err != nil {
				return "", err
			}
			if len(items) == 0 {
				return "（没有任何技能包）", nil
			}
			var b strings.Builder
			for _, item := range items {
				desc := item.Description
				if desc == "" {
					desc = "（无描述）"
				}
				fmt.Fprintf(&b, "- %s（%s）：%s\n", item.Name, item.Scope, desc)
			}
			return b.String(), nil
		},
	}
}

// skillSaveTool 写入或更新一个技能包。
func skillSaveTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name: toolSkillSave,
		Description: "写入或更新一个技能包（SKILL.md）。名字只允许小写字母、数字、连字符与下划线。" +
			"scope 为 project（本会话工作目录 .lathe/skills）或 global（数据目录 skills）。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "写入哪个作用域"},
				"name": {"type": "string", "description": "技能名，同时是 read_skill 的参数"},
				"description": {"type": "string", "description": "一句话说明，供模型判断何时使用"},
				"body": {"type": "string", "description": "技能正文（去掉 frontmatter 后的完整步骤）"}
			},
			"required": ["scope", "name", "body"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope       string `json:"scope"`
				Name        string `json:"name"`
				Description string `json:"description"`
				Body        string `json:"body"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			if err := s.SaveSkill(ctx, workDir, scope, in.Name, in.Description, in.Body); err != nil {
				return "", err
			}
			return fmt.Sprintf("已保存技能「%s」到%s配置，下一轮对话生效。",
				strings.TrimSpace(in.Name), scopeLabel(scope)), nil
		},
	}
}

// skillImportTool 从一个来源目录导入技能。
func skillImportTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name: toolSkillImport,
		Description: "从本地目录导入技能：sourceDir 本身含 SKILL.md 时按单个技能安装，" +
			"否则把它下面的每个含 SKILL.md 的子目录都装上。重名一律跳过、不覆盖。" +
			"scope 为 project 或 global。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "安装到哪个作用域"},
				"sourceDir": {"type": "string", "description": "技能来源目录的绝对路径"}
			},
			"required": ["scope", "sourceDir"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope     string `json:"scope"`
				SourceDir string `json:"sourceDir"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			results, err := s.ImportSkills(ctx, workDir, scope, in.SourceDir)
			if err != nil {
				return "", err
			}
			return formatSkillImportResults(results, scope), nil
		},
	}
}

// formatSkillImportResults 逐条呈现导入结果。
//
// 三种状态分开写：全写成「完成」会让用户以为被跳过的技能也装上了。
func formatSkillImportResults(results []SkillImportResult, scope string) string {
	if len(results) == 0 {
		return "来源目录下没有找到任何技能（需要含 SKILL.md 的子目录）。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "导入到%s配置：\n", scopeLabel(scope))
	for _, item := range results {
		switch item.Status {
		case skills.ImportImported:
			fmt.Fprintf(&b, "- %s：已安装\n", item.Name)
		case skills.ImportSkipped:
			fmt.Fprintf(&b, "- %s：已跳过（%s）\n", item.Name, item.Reason)
		default:
			fmt.Fprintf(&b, "- %s：失败（%s）\n", item.Name, item.Reason)
		}
	}
	return b.String()
}

// skillDeleteTool 删除一个技能包。
func skillDeleteTool(workDirOf func() (string, error), s *Service) agent.Tool {
	return agent.Tool{
		Name:        toolSkillDelete,
		Description: "删除一个技能包目录。只删含 SKILL.md 的目录，不会误删同名但非技能的内容。",
		Policy:      agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"scope": {"type": "string", "enum": ["project", "global"], "description": "从哪个作用域删除"},
				"name": {"type": "string", "description": "技能名"}
			},
			"required": ["scope", "name"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Scope string `json:"scope"`
				Name  string `json:"name"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			scope, workDir, err := requireScope(in.Scope, workDirOf)
			if err != nil {
				return "", err
			}
			if err := s.DeleteSkill(ctx, workDir, scope, in.Name); err != nil {
				return "", err
			}
			return fmt.Sprintf("已从%s配置里删除技能「%s」。", scopeLabel(scope), strings.TrimSpace(in.Name)), nil
		},
	}
}

// scopeLabel 把作用域转成面向用户的说法。
func scopeLabel(scope string) string {
	if scope == skills.ScopeGlobal {
		return "全局"
	}
	return "项目"
}

// decodeToolArgs 解析工具参数 JSON。
//
// 失败文本会作为工具结果回传给模型（见 agent.ToolFailureMarker），
// 因此用可读中文说明修法。
func decodeToolArgs(arguments string, target any) error {
	if strings.TrimSpace(arguments) == "" {
		return errors.New("没有收到参数，请按参数说明提供 JSON 对象")
	}
	if err := json.Unmarshal([]byte(arguments), target); err != nil {
		return fmt.Errorf("参数不是合法的 JSON（%v）：请重新生成参数，确保键名与值都加双引号，字符串内部的双引号与换行要转义", err)
	}
	return nil
}

// mustSchema 解析内置 JSON Schema。
//
// 写死在代码里的 schema 不合法属于开发期错误，直接 panic 比静默降级更明显。
func mustSchema(raw string) *jsonschema.Schema {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(fmt.Sprintf("chat: invalid tool schema: %v", err))
	}
	return &s
}
