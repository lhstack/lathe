package provider

import (
	"context"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// MirrorInstruction 只处理对话请求。兼容网关有时接受但忽略系统字段；自动模式
// 仅覆盖已验证的 Flash 网关模型 ID，其他模型由用户按供应商显式开启。
func (c Credentials) MirrorInstruction() bool {
	if c.Compaction || c.ProviderName == MockProviderName {
		return false
	}
	switch c.Responses.InstructionMode {
	case config.InstructionCompat:
		return true
	case config.InstructionNative:
		return false
	}
	return c.ModelName == config.DeepSeekFlash && config.Protocol(c.Protocol) != config.ProtocolGemini
}

// WithInstructionMirror 保留原生系统字段。在模型边界添加独立的输入副本，
// 不复写用户消息、ADK 状态、摘要历史或工具链，也不在重试时累积副本。
func WithInstructionMirror(cm model.ToolCallingChatModel) model.ToolCallingChatModel {
	return &instructionMirror{cm}
}

const InstructionPrefix = "【会话指令】\n"

type instructionMirror struct{ model.ToolCallingChatModel }

func (m *instructionMirror) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.ToolCallingChatModel.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return WithInstructionMirror(bound), nil
}

func (m *instructionMirror) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.ToolCallingChatModel.Generate(ctx, mirrorInstruction(input), opts...)
}

func (m *instructionMirror) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return m.ToolCallingChatModel.Stream(ctx, mirrorInstruction(input), opts...)
}

func mirrorInstruction(input []*schema.Message) []*schema.Message {
	if len(input) < 2 || input[0].Role != schema.System || strings.TrimSpace(input[0].Content) == "" {
		return input
	}
	// 只有首条是 Agent 自己的指令，不能把其余历史当成高优先级提示词。
	first := 1
	for first < len(input) && input[first].Role == schema.System {
		first++
	}
	out := make([]*schema.Message, 0, len(input)+1)
	out = append(out, input[:first]...)
	out = append(out, schema.UserMessage(InstructionPrefix+input[0].Content))
	return append(out, input[first:]...)
}
