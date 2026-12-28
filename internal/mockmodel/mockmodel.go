// Package mockmodel 提供一个内置的离线模型，用于在没有真实凭据时验证完整链路。
//
// 它实现 eino 的 ToolCallingChatModel，行为与真实模型一致：
// 首轮返回一个工具调用，拿到工具结果后再返回最终回答。
// 这样审批、工具执行、持久化、事件推送都能被端到端验证。
package mockmodel

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// Name 是内置 Mock 模型在界面上的标识。
const Name = "mock-echo"

// ApprovalName 是会让模型调用需审批工具的 Mock 模型名。
//
// 用不同的模型名区分行为，可以在不动默认演示路径的前提下
// 单独验证审批弹窗、拒绝回传、full-auto 放行与待办清单。
const ApprovalName = "mock-approval"

// PlanName 是会展开多步计划的 Mock 模型名。
//
// 它会同时调用 todo_write 与 read（目录分支），用于验证并行工具调用
// 与待办推送链路。
const PlanName = "mock-plan"

// FailureName 是首次工具调用故意写坏参数的 Mock 模型名。
//
// 它返回的 edit 参数不是合法 JSON，用来验证「工具失败不中断整轮」：
// 失败文本作为工具结果回传，模型拿到后在下一轮给出收尾回答。
const FailureName = "mock-failure"

// Model 是离线模型实现。
type Model struct {
	// ToolCalls 控制在首轮是否发起工具调用。nil 表示不起调，直接回答。
	ToolCalls []schema.ToolCall
	// Answer 是拿到工具结果后的最终回答。
	Answer string
}

// New 构造一个默认的 Mock 模型：先读工作区，再总结。
func New() *Model {
	return &Model{
		ToolCalls: []schema.ToolCall{{
			ID:   "mock-call-1",
			Type: "function",
			Function: schema.FunctionCall{
				Name:      "read",
				Arguments: `{"path":"."}`,
			},
		}},
		Answer: "（离线 Mock 模型）我已查看工作目录，链路完整。",
	}
}

// ForModel 按模型名返回对应的离线行为。
//
// 未识别的名字回落到默认行为，不报错：模型名由用户填写，
// 默认行为依然能验证完整链路。
func ForModel(modelName string) *Model {
	switch modelName {
	case ApprovalName:
		return &Model{
			ToolCalls: []schema.ToolCall{{
				ID:   "mock-call-exec",
				Type: "function",
				Function: schema.FunctionCall{
					Name:      "bash",
					Arguments: `{"command":"echo mock-approved"}`,
				},
			}},
			Answer: "（离线 Mock 模型）命令已按审批结果处理。",
		}
	case PlanName:
		return &Model{
			ToolCalls: []schema.ToolCall{
				{
					ID:   "mock-call-todo",
					Type: "function",
					Function: schema.FunctionCall{
						Name: "todo_write",
						Arguments: `{"todos":[` +
							`{"id":"1","content":"列出工作目录","active_form":"正在列出工作目录","status":"completed"},` +
							`{"id":"2","content":"汇总结果","active_form":"正在汇总结果","status":"in_progress"}]}`,
					},
				},
				{
					ID:   "mock-call-list",
					Type: "function",
					Function: schema.FunctionCall{
						Name:      "read",
						Arguments: `{"path":"."}`,
					},
				},
			},
			Answer: "（离线 Mock 模型）计划已建立，目录也已查看。",
		}
	case FailureName:
		return &Model{
			ToolCalls: []schema.ToolCall{{
				ID:   "mock-call-broken",
				Type: "function",
				Function: schema.FunctionCall{
					// 故意缺少引号：JSON 解析失败，工具应当把失败文本回传而不是让整轮失败。
					Name:      "read",
					Arguments: `{"path":oops}`,
				},
			}},
			Answer: "（离线 Mock 模型）参数写错了，已看到失败原因。",
		}
	default:
		return New()
	}
}

// mockUsage 是 Mock 模型汇报的假用量。
//
// 汇报用量是为了让 token 统计链路（落库 + agent:usage 事件）也能被端到端验证。
const mockUsagePrompt = 128

// mockUsageCompletion 是每段回答汇报的输出 token 数。
const mockUsageCompletion = 16

// 生成阶段取值，用于区分首轮工具调用与收尾回答。
const (
	stageTool = "tool"
	stageDone = "done"
)

// Generate 非流式生成。
func (m *Model) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 主控没有项目工具，不能沿用普通会话的 read/bash 测试脚本。
	tools := model.GetCommonOptions(&model.Options{}, opts...).Tools
	if len(tools) > 0 && tools[0] != nil && tools[0].Name == "control" {
		msg := schema.AssistantMessage("（离线 Mock 模型）已收到主控消息，未执行任何操作。", nil)
		msg.ResponseMeta = usageMeta(stageDone)
		return msg, nil
	}
	// 本轮（最后一条用户消息之后）已经有工具结果时，进入收尾阶段。
	if hasToolResultSinceUser(input) {
		msg := schema.AssistantMessage(m.Answer, nil)
		msg.ResponseMeta = usageMeta(stageDone)
		return msg, nil
	}
	if len(m.ToolCalls) > 0 {
		msg := schema.AssistantMessage("我先看一下工作目录。", m.ToolCalls)
		msg.ReasoningContent = "先确认工作区里有什么，再决定怎么回答。"
		msg.ResponseMeta = usageMeta(stageTool)
		return msg, nil
	}
	msg := schema.AssistantMessage(m.Answer, nil)
	msg.ResponseMeta = usageMeta(stageDone)
	return msg, nil
}

// usageMeta 构造携带 token 用量的响应元信息。
func usageMeta(stage string) *schema.ResponseMeta {
	completion := mockUsageCompletion
	if stage == stageTool {
		// 首轮还要算上工具调用的输出。
		completion += 8
	}
	return &schema.ResponseMeta{
		FinishReason: "stop",
		Usage: &schema.TokenUsage{
			PromptTokens:     mockUsagePrompt,
			CompletionTokens: completion,
			TotalTokens:      mockUsagePrompt + completion,
		},
	}
}

// Stream 流式生成，按字符分块，模拟真实供应商的增量输出。
func (m *Model) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	chunks := splitMessage(msg)
	return schema.StreamReaderFromArray(chunks), nil
}

// WithTools 返回带工具绑定的模型。Mock 不需要工具定义也能工作。
func (m *Model) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// splitMessage 把一条消息拆成流式片段。
//
// 工具调用放在最后一块，与真实供应商的分块方式一致，
// 从而能验证 ConcatMessages 的合并逻辑。用量与思考内容放在首块。
func splitMessage(msg *schema.Message) []*schema.Message {
	if msg == nil {
		return nil
	}
	var chunks []*schema.Message
	runes := []rune(msg.Content)
	const step = 6
	for start := 0; start < len(runes); start += step {
		end := start + step
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, schema.AssistantMessage(string(runes[start:end]), nil))
	}
	if len(chunks) == 0 {
		chunks = append(chunks, schema.AssistantMessage("", nil))
	}
	// 首块携带思考内容与用量，末块携带工具调用，贴合真实供应商的分块习惯。
	chunks[0].ReasoningContent = msg.ReasoningContent
	chunks[0].ResponseMeta = msg.ResponseMeta
	if len(msg.ToolCalls) > 0 {
		chunks[len(chunks)-1].ToolCalls = msg.ToolCalls
	}
	return chunks
}

// hasToolResultSinceUser 判断最后一条用户消息之后是否已有工具结果。
//
// 只看本轮，避免多轮对话里旧的工具结果让模型跳过工具调用。
func hasToolResultSinceUser(input []*schema.Message) bool {
	for i := len(input) - 1; i >= 0; i-- {
		msg := input[i]
		if msg == nil {
			continue
		}
		if msg.Role == schema.User {
			return false
		}
		if msg.Role == schema.Tool {
			return true
		}
	}
	return false
}

// --- 诊断辅助 ---

// Describe 返回模型的简要描述，便于界面展示。
func Describe() string {
	return fmt.Sprintf("%s / %s / %s / %s（离线自测模型，无需 API Key）",
		Name, ApprovalName, PlanName, FailureName)
}

// Names 返回内置模型名清单，供离线供应商的模型探测使用。
func Names() []string {
	return []string{Name, ApprovalName, PlanName, FailureName}
}

// Ensure 编译期确认实现了 ToolCallingChatModel。
var _ model.ToolCallingChatModel = (*Model)(nil)
