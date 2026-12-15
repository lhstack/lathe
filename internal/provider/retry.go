// Package provider 负责把供应商配置装配成 eino 的模型。
package provider

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// RetryPolicy 描述一次请求失败后的重试策略。
//
// Max 是**额外重试次数**：Max=3 表示首次失败后最多再试 3 次，总共 4 次请求。
// 0 表示不重试，首次失败即报错。
type RetryPolicy struct {
	Max   int
	Delay time.Duration
	// OnRetry 在等待前调用，用于上报「即将第 attempt 次重试」。
	OnRetry func(attempt, max int, err error, wait time.Duration)
	// OnRecovered 在「曾失败过、这次成功了」时调用，用于销毁重试抽屉。
	// 没有失败过就不调用：无重试的请求不应该产生任何事件。
	OnRecovered func()
}

// retryableModel 给任意 ToolCallingChatModel 加上请求级重试。
//
// 重试放在模型外层而不是 provider 内部：需要重试的单位是「一次模型请求」，
// 而上层（Agent）不应该知道自己拿到的是不是重试过的模型。
//
// 所有错误都重试，包括鉴权失败与参数错误：这类错误确实不会自愈，
// 但用户明确要求「所有错误都可以重试，不限制」，
// 因此这里不自作主张过滤，靠可配置的次数与间隔让用户自行收口。
// 唯一的例外是 ctx 取消：用户点了停止就该立刻退出，重试会违抗这个意图。
type retryableModel struct {
	inner  model.ToolCallingChatModel
	policy RetryPolicy
}

// WithRetry 包装一个模型，使其按 policy 重试，并将无输出的流视为失败。
// Max 为 0 时仍检查流是否有输出，但只发起一次请求。
func WithRetry(inner model.ToolCallingChatModel, policy RetryPolicy) model.ToolCallingChatModel {
	if inner == nil {
		return inner
	}
	return &retryableModel{inner: inner, policy: policy}
}

// Generate 实现 model.BaseModel，失败按策略重试。
func (m *retryableModel) Generate(
	ctx context.Context,
	input []*schema.Message,
	opts ...model.Option,
) (*schema.Message, error) {
	for attempt := 0; ; attempt++ {
		out, err := m.inner.Generate(ctx, input, opts...)
		if err == nil {
			m.recovered(attempt)
			return out, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if attempt >= m.policy.Max || errors.Is(err, context.Canceled) {
			return nil, err
		}
		if waitErr := m.wait(ctx, attempt+1, err); waitErr != nil {
			return nil, waitErr
		}
	}
}

// Stream 重试建立流及首段有效输出之前的错误；流交给上游后不再重放。
func (m *retryableModel) Stream(
	ctx context.Context,
	input []*schema.Message,
	opts ...model.Option,
) (*schema.StreamReader[*schema.Message], error) {
	for attempt := 0; ; attempt++ {
		reader, err := m.openStream(ctx, input, opts...)
		if err == nil {
			m.recovered(attempt)
			return reader, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if attempt >= m.policy.Max || errors.Is(err, context.Canceled) {
			return nil, err
		}
		if waitErr := m.wait(ctx, attempt+1, err); waitErr != nil {
			return nil, waitErr
		}
	}
}

var errEmptyModelStream = errors.New("provider: 模型返回的流没有正文、思考或工具调用")

func (m *retryableModel) openStream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	reader, err := m.inner.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	if reader == nil {
		return nil, errEmptyModelStream
	}

	// 探读用一个副本。成功后交付另一个副本，保留首段和前置元数据的原始顺序，
	// 不额外起转发协程，也不改变上游的流关闭契约。
	readers := reader.Copy(2)
	probe, output := readers[0], readers[1]
	defer probe.Close()
	for {
		chunk, err := probe.Recv()
		if err != nil {
			output.Close()
			if errors.Is(err, io.EOF) {
				return nil, errEmptyModelStream
			}
			return nil, err
		}
		if hasModelStreamOutput(chunk) {
			return output, nil
		}
	}
}

func hasModelStreamOutput(chunk *schema.Message) bool {
	return chunk != nil && (chunk.Content != "" || chunk.ReasoningContent != "" ||
		len(chunk.ToolCalls) > 0 || len(chunk.AssistantGenMultiContent) > 0 || len(chunk.MultiContent) > 0)
}

// WithTools 绑定工具后仍然保持重试能力。
//
// 必须重新包一层：底层 WithTools 返回的是新的模型实例，
// 直接返回它会丢掉重试装饰。
func (m *retryableModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &retryableModel{inner: inner, policy: m.policy}, nil
}

// recovered 在「重试过且这次成功」时通知上层。
//
// attempt 为 0 表示首次就成功，此时没有任何重试可收，不发事件。
func (m *retryableModel) recovered(attempt int) {
	if attempt == 0 || m.policy.OnRecovered == nil {
		return
	}
	m.policy.OnRecovered()
}

// wait 在重试前等待，并在等待期间尊重 ctx 取消。
//
// 等待前先上报一次重试事件：界面要在「等待」时就能看到第几次重试，
// 而不是等下一次请求失败才补上。
func (m *retryableModel) wait(ctx context.Context, attempt int, cause error) error {
	wait := m.policy.Delay
	if m.policy.OnRetry != nil {
		m.policy.OnRetry(attempt, m.policy.Max, cause, wait)
	}
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
