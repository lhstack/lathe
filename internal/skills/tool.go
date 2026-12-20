// read_skill 工具：让模型按需读取技能正文。
package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// 拷贝一份：工具可能在另一 goroutine 里执行，避免调用方随后改切片。
	available := make([]Skill, len(items))
	copy(available, items)

	return agent.Tool{
		Name: ToolName,
		Description: "读取一个技能包的完整步骤。参数 name 取系统提示里列出的技能名。" +
			"只在确实需要该技能的具体做法时才调用。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"name": {"type": "string", "description": "技能名，例如 go-testing"}
			},
			"required": ["name"]
		}`),
		Run: func(_ context.Context, arguments string) (string, error) {
			var in struct {
				Name string `json:"name"`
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
				return "", fmt.Errorf("没有名为「%s」的技能，可用的技能见系统提示里的清单", name)
			}
			if body := []rune(skill.Body); len(body) > maxBodyRunes {
				return string(body[:maxBodyRunes]) + "\n\n[技能内容过长，已截断]", nil
			}
			return skill.Body, nil
		},
	}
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
