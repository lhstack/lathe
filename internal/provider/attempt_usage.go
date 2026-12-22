package provider

import (
	"context"
	"sync/atomic"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
)

// ObserveAttempt 在重试改写、工具绑定之后观察本次输入。返回的回调只接收
// 本次尝试的数值和结果，不持有流或消息；它不参与计费、重试或输出校验。
type ObserveAttempt func(int, []*schema.Message, []*schema.ToolInfo) func(AttemptUsage, error)

type AttemptUsage struct {
	Reported                      bool
	Prompt, Completion, Total     int
	Reasoning, Cached, CacheWrite int
	CachedReported, WriteReported bool
	NativeOutput                  *NativeOutput
}

// 只观察输出结构，不记录正文、调用 ID 或网页。不是计费用量。
type NativeOutput struct {
	Messages, WebItems, ReadItems int
	TextBytes, SupplementBytes    int
	EndsWithMessage               bool
}

type attemptObserver struct {
	usage  AttemptUsage
	done   func(AttemptUsage, error)
	failed atomic.Pointer[AttemptUsage]
}

func (m *retryableModel) observe(attempt int, input []*schema.Message, opts []model.Option) *attemptObserver {
	if m.policy.Observe == nil {
		return nil
	}
	tools := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...).Tools
	return &attemptObserver{done: m.policy.Observe(attempt, input, tools)}
}

type failedAttemptKey struct{}

func (o *attemptObserver) withContext(ctx context.Context) context.Context {
	if o == nil {
		return ctx
	}
	return context.WithValue(ctx, failedAttemptKey{}, &o.failed)
}

// Responses 失败终态可能仍带用量，却不会生成助手消息。只把数字交给本次诊断，
// 不改错误、输出或计费。流生产端和取消收尾可能并发，不能共享可变的 usage。
func observeFailedResponse(ctx context.Context, result *responses.Response) {
	sink, _ := ctx.Value(failedAttemptKey{}).(*atomic.Pointer[AttemptUsage])
	if sink == nil || result == nil || !result.JSON.Usage.Valid() {
		return
	}
	u := result.Usage
	read, write := responseCache(u)
	cache := promptDetails(read, write)
	sink.Store(&AttemptUsage{
		Reported: true, Prompt: int(u.InputTokens), Completion: int(u.OutputTokens), Total: int(u.TotalTokens),
		Reasoning: int(u.OutputTokensDetails.ReasoningTokens), Cached: cache.CachedTokens, CacheWrite: cache.CacheWriteTokens,
		CachedReported: read != nil, WriteReported: write != nil,
	})
}

// 用量可能分片、重复或直到工具参数流的末尾才到达，按字段取最大值，不能相加。
func (o *attemptObserver) add(msg *schema.Message) {
	if o == nil || msg == nil {
		return
	}
	u := &o.usage
	if meta := msg.ResponseMeta; meta != nil && meta.Usage != nil {
		v := meta.Usage
		u.Prompt = max(u.Prompt, v.PromptTokens)
		u.Completion = max(u.Completion, v.CompletionTokens)
		u.Total = max(u.Total, v.TotalTokens)
		u.Reasoning = max(u.Reasoning, v.CompletionTokensDetails.ReasoningTokens)
		u.Cached = max(u.Cached, v.PromptTokenDetails.CachedTokens)
		u.CacheWrite = max(u.CacheWrite, v.PromptTokenDetails.CacheWriteTokens)
	}
	if extra, ok := msg.Extra[responseUsageKey].(responseUsage); ok {
		u.CachedReported = u.CachedReported || extra.cachedReported
		if extra.counters.CacheWriteTokens != nil {
			u.WriteReported = true
			u.CacheWrite = max(u.CacheWrite, int(*extra.counters.CacheWriteTokens))
		}
		u.NativeOutput = extra.nativeOutput
	}
	u.CachedReported = u.CachedReported || u.Cached > 0
	u.WriteReported = u.WriteReported || u.CacheWrite > 0
	// 一些适配器会在未返回 usage 时也构造全零的 TokenUsage。
	u.Reported = u.Prompt > 0 || u.Completion > 0 || u.Total > 0 || u.Cached > 0 || u.CacheWrite > 0 || u.Reasoning > 0
}

func (o *attemptObserver) finish(err error) {
	if o != nil && o.done != nil {
		if failed := o.failed.Load(); failed != nil {
			o.usage = *failed
		}
		o.done(o.usage, err)
	}
}
