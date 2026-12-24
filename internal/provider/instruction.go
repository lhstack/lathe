package provider

import (
	"context"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// UserInstructionPrefix 只标记对话自己的指令。摘要使用专用压缩指令，
// 即使其供应商选择兼容模式，也不添加会话标记。
func (c Credentials) UserInstructionPrefix() string {
	if c.Compaction || !c.usesUserInstructions() {
		return ""
	}
	return InstructionPrefix
}

// 所有协议、模型和供应商只看显式配置，旧配置的空值等同于原生。
func (c Credentials) usesUserInstructions() bool {
	return c.Responses.InstructionMode == config.InstructionCompat
}

const InstructionPrefix = "【会话指令】\n"

type instructionModel struct {
	model.ToolCallingChatModel
	prefix string
}

func (m *instructionModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.ToolCallingChatModel.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &instructionModel{ToolCallingChatModel: bound, prefix: m.prefix}, nil
}

func (m *instructionModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.ToolCallingChatModel.Generate(ctx, m.userInput(input), opts...)
}

func (m *instructionModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return m.ToolCallingChatModel.Stream(ctx, m.userInput(input), opts...)
}

// 只转换发往协议适配器的副本。只有开头的系统指令可加会话标记，
// 历史中的其他系统文本原位降为普通输入，不能提升为本轮指令。
func (m *instructionModel) userInput(input []*schema.Message) []*schema.Message {
	var out []*schema.Message
	for i, msg := range input {
		if msg == nil || msg.Role != schema.System {
			if out != nil {
				out = append(out, msg)
			}
			continue
		}
		if out == nil {
			out = make([]*schema.Message, 0, len(input))
			out = append(out, input[:i]...)
		}
		if strings.TrimSpace(msg.Content) == "" {
			continue
		}
		text := msg.Content
		if len(out) == 0 {
			text = m.prefix + text
		}
		out = append(out, schema.UserMessage(text))
	}
	if out == nil {
		return input
	}
	return out
}
