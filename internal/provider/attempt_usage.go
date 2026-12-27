package provider

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
)

// ObserveAttempt 在重试改写、工具绑定之后观察本次输入。返回的回调只接收
// 本次尝试的数值和结果，不持有流或消息；它不参与计费、重试或输出校验。
type ObserveAttempt func(int, []*schema.Message, []*schema.ToolInfo) func(AttemptUsage, error)

type AttemptUsage struct {
	HTTPStatus                    int // 实际 HTTP 响应码；未收到响应或非 HTTP 请求时为 0。
	Reported                      bool
	Prompt, Completion, Total     int
	Reasoning, Cached, CacheWrite int
	CachedReported, WriteReported bool
	NativeOutput                  *NativeOutput
	// 同步生成在检查截断前采集；只传正文及函数参数的总字节数和固定结束原因。
	ResponseBytes *int
	FinishReason  string
}

// 只观察输出结构，不记录正文、调用 ID 或网页。不是计费用量。
type NativeOutput struct {
	Messages, WebItems, ReadItems int
	TextBytes, SupplementBytes    int
	EndsWithMessage               bool
}

type attemptObserver struct {
	usage AttemptUsage
	done  func(AttemptUsage, error)
	meta  attemptMetadata
}

// 传输层只接触本次尝试的关联信息和数值，不持有观察回调或模型消息。
type attemptMetadata struct {
	requestID string
	attempt   int
	status    atomic.Int32
	failed    atomic.Pointer[AttemptUsage]
}

func (m *retryableModel) observe(attempt int, input []*schema.Message, opts []model.Option) *attemptObserver {
	if m.policy.Observe == nil {
		return nil
	}
	tools := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...).Tools
	return &attemptObserver{done: m.policy.Observe(attempt, input, tools), meta: attemptMetadata{requestID: m.policy.RequestID, attempt: attempt}}
}

type attemptKey struct{}

func metadataForAttempt(ctx context.Context) *attemptMetadata {
	meta, _ := ctx.Value(attemptKey{}).(*attemptMetadata)
	return meta
}

func (o *attemptObserver) withContext(ctx context.Context) context.Context {
	if o == nil {
		return ctx
	}
	return context.WithValue(ctx, attemptKey{}, &o.meta)
}

// Responses 失败终态可能仍带用量，却不会生成助手消息。只把数字交给本次诊断，
// 不改错误、输出或计费。流生产端和取消收尾可能并发，不能共享可变的 usage。
func observeFailedResponse(ctx context.Context, result *responses.Response) {
	sink := metadataForAttempt(ctx)
	if sink == nil || result == nil || !result.JSON.Usage.Valid() {
		return
	}
	u := result.Usage
	read, write := responseCache(u)
	cache := promptDetails(read, write)
	sink.failed.Store(&AttemptUsage{
		Reported: true, Prompt: int(u.InputTokens), Completion: int(u.OutputTokens), Total: int(u.TotalTokens),
		Reasoning: int(u.OutputTokensDetails.ReasoningTokens), Cached: cache.CachedTokens, CacheWrite: cache.CacheWriteTokens,
		CachedReported: read != nil, WriteReported: write != nil,
	})
}

func (o *attemptObserver) addResponse(msg *schema.Message) {
	if o == nil || msg == nil {
		return
	}
	o.add(msg)
	size := len(msg.Content)
	for _, call := range msg.ToolCalls {
		size += len(call.Function.Arguments)
	}
	o.usage.ResponseBytes = &size
	if meta := msg.ResponseMeta; meta != nil {
		// 上游字段不可信，不能将任意字符串交给诊断回调。
		switch reason := strings.ToLower(meta.FinishReason); reason {
		case "", "stop", "end_turn", "stop_sequence", "completed", "tool_calls", "tool_use", "function_call",
			"length", "max_tokens", "max_output_tokens", "content_filter", "safety", "refusal":
			o.usage.FinishReason = reason
		default:
			o.usage.FinishReason = "other"
		}
	}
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
		if failed := o.meta.failed.Load(); failed != nil {
			o.usage = *failed
		}
		o.usage.HTTPStatus = int(o.meta.status.Load())
		o.done(o.usage, err)
	}
}
