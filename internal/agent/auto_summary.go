package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

// ReplayedSummary 标识从库里回放的历史摘要，不能把它和系统指令一起排除在下一次压缩之外。
func ReplayedSummary(text string) *schema.Message {
	msg := schema.SystemMessage(text)
	msg.Extra = map[string]any{"lathe_summary": true}
	return msg
}

// summaryHistory 只转换宿主标记过的旧摘要；实际系统指令仍由 Eino 隔离。
func summaryHistory(messages []*schema.Message) []*schema.Message {
	for i, msg := range messages {
		if msg.Role != schema.System {
			break
		}
		if msg.Extra["lathe_summary"] == true {
			out := append([]*schema.Message(nil), messages...)
			out[i] = schema.UserMessage(msg.Content)
			return out
		}
	}
	return messages
}

// ErrAutoSummary 区分中止主回合的前置压缩失败与已完成回复后的压缩失败。
var ErrAutoSummary = errors.New("自动压缩失败，本轮已中止，原始历史已保留")

// autoSummary 将触发检查与摘要输入分开：新问题参与预算，但必须原样交给主模型。
// 仍调用 Eino 的 Summarize，复用同一套指令、事件和先落库再替换的回调。
type autoSummary struct {
	adk.ChatModelAgentMiddleware
	compactor summarizer
	count     summarization.TokenCounterFunc
	limit     int
	pending   func(string) []schema.MessageInputPart
	started   func(int)
	finished  func(int, error)
}

func automaticSummary(base adk.ChatModelAgentMiddleware, opts Options) (*autoSummary, error) {
	compactor, ok := base.(summarizer)
	if !ok {
		return nil, errors.New("agent: summarization middleware does not expose Summarize")
	}
	limit := opts.ContextTokens
	if limit <= 0 {
		limit = config.DefaultContextTokens
	}
	return &autoSummary{ChatModelAgentMiddleware: base, compactor: compactor, count: newCountingFunc(opts),
		limit: limit, pending: opts.PendingMedia, started: opts.OnSummaryStarted, finished: opts.OnSummaryFinished}, nil
}

func (m *autoSummary) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	used, err := m.count(ctx, &summarization.TokenCounterInput{Messages: state.Messages, Tools: state.ToolInfos})
	if err != nil || used < CompactionThreshold(m.limit) {
		return ctx, state, err
	}

	prefix := *state
	msgs := state.Messages
	var question *schema.Message
	if n := len(msgs); n > 0 && msgs[n-1].Role == schema.User {
		question = msgs[n-1]
		prefix.Messages = msgs[: n-1 : n-1]
		// 没有任何更早的对话可压缩，不能用摘要替用户改写第一条问题。
		if len(prefix.Messages) == 0 || prefix.Messages[len(prefix.Messages)-1].Role == schema.System {
			return ctx, state, m.checkLimit(used)
		}
	}
	prefix.Messages = summaryHistory(prefix.Messages)
	if m.started != nil {
		m.started(len(prefix.Messages))
	}
	messages, err := m.compactor.Summarize(ctx, &prefix)
	if m.finished != nil {
		m.finished(len(messages), err)
	}
	if err != nil {
		// 已触发的压缩必须成功才允许调用主模型，否则每次工具返回都会
		// 携带越来越长的原历史重新尝试压缩。用户停止仍走取消收尾。
		if ctx.Err() != nil {
			return ctx, nil, ctx.Err()
		}
		return ctx, nil, fmt.Errorf("%w：%w", ErrAutoSummary, err)
	}
	if question != nil {
		messages = append(messages, question)
	} else {
		messages = m.retainMediaBatch(messages, msgs)
	}
	// 旧 usage 已过期。连同系统指令、工具 schema、待发问题与媒体重新检查，不能直接归零。
	after := *state
	after.Messages = messages
	tokens, _ := estimateContext(&summarization.TokenCounterInput{Messages: messages, Tools: state.ToolInfos}, m.pending)
	_ = adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: EstimateEvent{
		Estimated: tokens, Messages: len(messages), Threshold: CompactionThreshold(m.limit),
	}}})
	return ctx, &after, m.checkLimit(tokens)
}

func (m *autoSummary) checkLimit(tokens int) error {
	if tokens >= m.limit {
		return fmt.Errorf("上下文仍达到上限（约 %d / %d tokens），请缩短本次输入、减少附件或调大上下文上限", tokens, m.limit)
	}
	return nil
}

// read_img 后触发压缩时，保留主模型还没看过的整批工具及其配对的助手调用。
func (m *autoSummary) retainMediaBatch(messages, original []*schema.Message) []*schema.Message {
	if m.pending == nil {
		return messages
	}
	i := len(original) - 1
	hasMedia := false
	for ; i >= 0 && original[i].Role == schema.Tool; i-- {
		if len(m.pending(original[i].ToolCallID)) > 0 {
			hasMedia = true
		}
	}
	if !hasMedia || i < 0 || original[i].Role != schema.Assistant || len(original[i].ToolCalls) == 0 {
		return messages
	}
	call := *original[i]
	call.ResponseMeta = nil
	messages = append(messages, &call)
	return append(messages, original[i+1:]...)
}
