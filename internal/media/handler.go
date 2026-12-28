// 中间件：把本轮工具读到的模态内容注入到对应 tool 消息里。
//
// 为什么放在中间件而不是工具返回值里：
//   - 工具返回值会被落库、会被回放，base64 一旦进库就等于永久占用存储；
//   - 用户要求模态内容「只在本轮上下文里携带」，请求前注入是唯一满足该约束的位置；
//   - adk 的 BeforeModelRewriteState 是官方推荐的「改消息」入口。
package media

import (
	"context"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

// InjectionHandler 在每个模型请求前把暂存的模态内容挂到对应 tool 消息上。
type InjectionHandler struct {
	*adk.BaseChatModelAgentMiddleware
	loader *Loader
}

// NewInjectionHandler 构造注入中间件。loader 为空时中间件不做任何事。
func NewInjectionHandler(loader *Loader) *InjectionHandler {
	return &InjectionHandler{loader: loader}
}

// BeforeModelRewriteState 按 ToolCallID 把模态内容注入到 tool 消息。
//
// 注入时必须把原有的状态文本搬进多模态部分的第一个 text 里：
// OpenAI 协议不允许同一条消息既有 content 又有 content 数组，
// 上游 SDK 会直接以 ErrContentFieldsMisused 拒发整个请求。
//
// 已经注入过的消息直接跳过（以 UserInputMultiContent 非空为标志）：
// 否则第二轮注入时 Content 已被清空，只会在每次模型调用前把状态文本丢掉。
func (h *InjectionHandler) BeforeModelRewriteState(
	ctx context.Context,
	state *adk.ChatModelAgentState,
	_ *adk.ModelContext,
) (context.Context, *adk.ChatModelAgentState, error) {
	if h == nil || h.loader == nil || state == nil {
		return ctx, state, nil
	}

	h.loader.Inject(state.Messages)
	return ctx, state, nil
}

// Inject 按真实调用 ID 填充本次请求的工具消息；调用者决定消息的回放范围。
func (l *Loader) Inject(messages []*schema.Message) {
	for _, msg := range messages {
		if msg == nil || msg.Role != schema.Tool {
			continue
		}
		if msg.ToolCallID == "" || len(msg.UserInputMultiContent) > 0 {
			continue
		}
		parts := l.Peek(msg.ToolCallID)
		if len(parts) == 0 {
			continue
		}

		merged := make([]schema.MessageInputPart, 0, len(parts)+1)
		if text := strings.TrimSpace(msg.Content); text != "" {
			merged = append(merged, schema.MessageInputPart{
				Type: schema.ChatMessagePartTypeText,
				Text: text,
			})
		}
		merged = append(merged, parts...)
		msg.UserInputMultiContent = merged
		msg.Content = ""
	}
}
