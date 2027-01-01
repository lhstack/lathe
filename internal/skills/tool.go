// read_skill 工具：让模型按需读取技能正文。
package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
)

// ToolName 是暴露给模型的技能读取工具名。
const ToolName = "read_skill"

// Tool 生成 read_skill 工具。
//
// 工具按 PolicyRead 注册：读技能只是读取本应用的只读文本，
// 不触碰工作区，也不应该触发审批。
func Tool(items []Skill) agent.Tool {
	return readTool(items, true)
}

// BodyTool restricts unattended tasks to the selected SKILL.md bodies.
func BodyTool(items []Skill) agent.Tool {
	return readTool(items, false)
}

func readTool(items []Skill, resources bool) agent.Tool {
	// 拷贝一份：工具可能在另一 goroutine 里执行，避免调用方随后改切片。
	available := make([]Skill, len(items))
	copy(available, items)

	t := agent.Tool{
		Name: ToolName,
		Description: "按技能名读取完整步骤或包内文本资源。名称来自可用技能清单或 skill_list。" +
			"只在确实需要该技能的具体做法时才调用。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"name": {"type": "string", "description": "技能名，例如 go-testing"},
				"path": {"type": "string", "description": "技能目录内的相对路径，例如 references/guide.md；留空读取 SKILL.md 正文"}
			},
			"required": ["name"]
		}`),
		Run: func(_ context.Context, arguments string) (string, error) {
			var in struct {
				Name string `json:"name"`
				Path string `json:"path"`
			}
			if strings.TrimSpace(arguments) != "" {
				if err := json.Unmarshal([]byte(arguments), &in); err != nil {
					return "", fmt.Errorf("read_skill 参数不是合法 JSON：%w", err)
				}
			}
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return "", errors.New("read_skill 需要 name 参数")
			}
			skill, ok := Find(available, name)
			if !ok {
				return "", fmt.Errorf("没有可用的技能「%s」", name)
			}
			if path := strings.TrimSpace(in.Path); path != "" && path != FileName {
				if !resources {
					return "", errors.New("定时任务只能读取所选技能的正文")
				}
				entry, err := filepath.Abs(skill.Path)
				if err != nil {
					return "", fmt.Errorf("定位技能目录失败：%w", err)
				}
				if skill.Path == "" || filepath.Base(entry) != FileName {
					return "", errors.New("无法定位技能目录")
				}
				dir := filepath.Dir(entry)
				pkg := PackageFiles{Scope: skill.Scope, Directory: filepath.Base(dir)}
				parent := filepath.Dir(filepath.Dir(dir))
				if skill.Scope == ScopeProject {
					pkg.WorkDir = filepath.Dir(parent)
				} else {
					pkg.DataDir = parent
				}
				resource, err := pkg.Read(path)
				return resource.Content, err
			}
			if body := []rune(skill.Body); len(body) > maxBodyRunes {
				return string(body[:maxBodyRunes]) + "\n\n[技能内容过长，已截断]", nil
			}
			return skill.Body, nil
		},
	}
	if !resources {
		t.Description = "按名称读取本任务已选择的技能正文。"
		t.Params = mustSchema(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`)
	}
	return t
}

// mustSchema 解析内置工具的参数 schema。
//
// 写死在代码里的 schema 不合法属于开发期错误，直接 panic 比运行时静默降级更明显。
func mustSchema(raw string) *jsonschema.Schema {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(fmt.Sprintf("skills: invalid schema: %v", err))
	}
	return &s
}
