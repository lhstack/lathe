package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

// summarizer 是历史压缩中间件里真正生成摘要的方法。
//
// summarization.New 返回的是 adk.ChatModelAgentMiddleware 接口，
// 生成摘要在其具体的 Summarize 方法上，只能在这里按行为断言取出来。
type summarizer interface {
	Summarize(ctx context.Context, state *adk.ChatModelAgentState) ([]*schema.Message, error)
}

// Compact 手动压缩一次历史，返回摘要文本。
//
// 与自动压缩的区别：它不修改调用方的消息列表，只把生成的摘要文本交回宿主。
// 落库与内存替换由宿主决定顺序（必须先落库），这里不碰存储。
func Compact(ctx context.Context, opts Options, messages []*schema.Message) (string, error) {
	if len(messages) == 0 {
		return "", errors.New("agent: 没有可压缩的历史消息")
	}
	if opts.SummaryModel == nil {
		opts.SummaryModel = opts.Model
	}
	if opts.SummaryModel == nil {
		return "", errors.New("agent: model is required")
	}

	handler, err := newSummarizer(ctx, opts)
	if err != nil {
		return "", err
	}
	compactor, ok := handler.(summarizer)
	if !ok {
		return "", errors.New("agent: summarization middleware does not expose Summarize")
	}

	messages = summaryHistory(messages)
	after, err := compactor.Summarize(ctx, &adk.ChatModelAgentState{Messages: messages})
	if err != nil {
		return "", fmt.Errorf("agent: summarize history: %w", err)
	}

	summary, ok := newMessageContent(messages, after)
	if !ok || summary == "" {
		return "", errors.New("agent: 摘要模型没有返回内容")
	}
	return summary, nil
}

// withSummarizer 让测试可以替换中间件实现。
//
// 生产路径永远用 newSummarizeHandler 构造；这个变量只供 Compact 的单元测试注入假摘要，
// 避免测试依赖真实模型。
var newSummarizer = buildCompactSummarizer

// buildCompactSummarizer 构造手动压缩用的中间件。
//
// 手动压缩不在 ChatModelAgent 的 Run() 上下文里，因此不开启内部事件。
func buildCompactSummarizer(ctx context.Context, opts Options) (adk.ChatModelAgentMiddleware, error) {
	return newSummarizeHandler(ctx, opts, false)
}
