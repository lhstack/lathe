// Package provider 负责把供应商配置装配成 eino 的模型。
package provider

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"lathe/internal/cli"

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
	// RequestID 仅关联本地请求与诊断日志；同一请求的重试由 Attempt 区分，不发往上游。
	RequestID string
	// OnAttempt 在实际调用模型前触发，含首次请求，序号从 1 开始。
	OnAttempt func(attempt int)
	Observe   ObserveAttempt
	// OnRetry 在等待前调用，用于上报「即将第 attempt 次重试」。
	OnRetry func(attempt, max int, err error, wait time.Duration)
	// OnCodexRetry 仅记录客户端内部的重连，不触发宿主重发。
	OnCodexRetry func(error)
	// RetryInput 可在等待结束后为下一次尝试调整输入。默认原样重发，不能修改原消息。
	RetryInput func(input []*schema.Message, cause error) []*schema.Message
	// OnRecovered 在「曾失败过、这次成功了」时调用，用于销毁重试抽屉。
	// 没有失败过就不调用：无重试的请求不应该产生任何事件。
	OnRecovered func()
	// OnPreview 在重试窗口内同步预览文字。nil 表示撤回本次尝试。
	// 真实流仍由调用方消费，不能把预览写入模型历史或执行其中的工具。
	OnPreview func(context.Context, *schema.Message)
	// CheckOutput 可在重试窗口内拒绝不合格的生成结果。同步传完整消息，流式逐块传入。
	CheckOutput func(*schema.Message) error
	// 摘要终态也必须在成功通知和重试窗口关闭之前检查。
	CheckComplete func() error
	// 摘要需要区分「未产生正文就耗尽预算」和空流断开，前者由摘要层校验完成标记。
	PreserveOutputLimit bool
}

// retryableModel 给任意 ToolCallingChatModel 加上请求级重试。
//
// 重试放在模型外层而不是 provider 内部：需要重试的单位是「一次模型请求」，
// 而上层（Agent）不应该知道自己拿到的是不是重试过的模型。
//
// 所有错误都重试，包括鉴权失败与参数错误：这类错误确实不会自愈，
// 但用户明确要求「所有错误都可以重试，不限制」，
// 因此这里不自作主张过滤，靠可配置的次数与间隔让用户自行收口。
// 取消时立即退出；有状态的 CLI 会话不能重放请求。
type retryableModel struct {
	inner  model.ToolCallingChatModel
	policy RetryPolicy
	tools  []*schema.ToolInfo
}

// WithRetry 包装一个模型，使其按 policy 重试，并将无输出的流视为失败。
// Max 为 0 时仍检查流是否有输出，但只发起一次请求。
func WithRetry(inner model.ToolCallingChatModel, policy RetryPolicy) model.ToolCallingChatModel {
	if inner == nil {
		return inner
	}
	// 指令转换应在重试外层只执行一次，确保每次诊断与协议收到同一份输入。
	if m, ok := inner.(*instructionModel); ok {
		return m.withModel(WithRetry(m.ToolCallingChatModel, policy))
	}
	if m, ok := inner.(*cli.Model); ok {
		// CLI 只在协议层知道请求是否被接受；绝不重放 ADK 调用或工具结果。
		inner = m.WithCodexRetry(cli.CodexRetryPolicy{
			Max: policy.Max, Delay: policy.Delay, OnRetry: policy.OnRetry,
			OnAttempt: policy.OnAttempt, OnRecovered: policy.OnRecovered, OnReconnect: policy.OnCodexRetry,
		})
		policy.Max = 0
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
		if m.policy.OnAttempt != nil {
			m.policy.OnAttempt(attempt + 1)
		}
		observer := m.observe(attempt+1, input, opts)
		out, err := m.inner.Generate(observer.withContext(ctx), input, opts...)
		observer.addResponse(out)
		if err == nil && out != nil && m.policy.CheckOutput != nil && replayableText(out) {
			err = m.policy.CheckOutput(out)
		}
		if err == nil && m.policy.CheckComplete != nil {
			err = m.policy.CheckComplete()
		} else if err == nil {
			err = checkFinish(out)
		}
		observer.finish(err)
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
		if m.policy.RetryInput != nil {
			input = m.policy.RetryInput(input, err)
		}
	}
}

// Stream 建连、首包和中途断流共享同一个请求预算。ADK 会复制、拼接流，
// 因此只把最终尝试交给它；中间尝试的文字通过独立回调实时展示。
func (m *retryableModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	for attempt := 0; ; attempt++ {
		if m.policy.OnAttempt != nil {
			m.policy.OnAttempt(attempt + 1)
		}
		reader, err := m.openStream(ctx, m.observe(attempt+1, input, opts), input, opts...)
		if err == nil {
			m.recovered(attempt)
			return reader, nil
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || attempt >= m.policy.Max {
			// 有部分输出时原流仍包含末尾的错误，保留最后一次片段供停止/失败收尾。
			if reader != nil {
				return reader, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		if reader != nil {
			reader.Close()
			if m.policy.OnPreview != nil {
				m.policy.OnPreview(ctx, nil)
			}
		}
		if err := m.wait(ctx, attempt+1, err); err != nil {
			return nil, err
		}
		if m.policy.RetryInput != nil {
			input = m.policy.RetryInput(input, err)
		}
	}
}

var errEmptyModelStream = errors.New("provider: 模型返回的流没有正文、思考或工具调用")

// 重试窗口只保留合并后的文本批次。工具调用开始即移交剩余流，禁止重放。
func (m *retryableModel) openStream(ctx context.Context, observer *attemptObserver, input []*schema.Message, opts ...model.Option) (_ *schema.StreamReader[*schema.Message], resultErr error) {
	defer func() { observer.finish(resultErr) }()
	reader, err := m.inner.Stream(observer.withContext(ctx), input, opts...)
	if err != nil {
		return nil, err
	}
	if reader == nil {
		return nil, errEmptyModelStream
	}
	var prefix []*schema.Message
	// 避免 Copy 的慢读端在整个尝试期间持有每个 token 及其链表节点。
	batch := make([]*schema.Message, 0, 64)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if merged, err := schema.ConcatMessages(batch); err == nil {
			prefix = append(prefix, merged)
		} else {
			prefix = append(prefix, batch...)
		}
		clear(batch)
		batch = batch[:0]
	}
	seen := false
	for {
		chunk, err := reader.Recv()
		if err != nil {
			reader.Close()
			if !seen {
				if errors.Is(err, io.EOF) {
					return nil, errEmptyModelStream
				}
				return nil, err
			}
			flush()
			if errors.Is(err, io.EOF) {
				if m.policy.CheckComplete != nil {
					if err := m.policy.CheckComplete(); err != nil {
						return nil, err
					}
				}
				return schema.StreamReaderFromArray(prefix), nil
			}
			// 最后一次尝试仍需把部分正文和原始错误一起交给调用方。
			output, writer := schema.Pipe[*schema.Message](len(prefix) + 1)
			for _, msg := range prefix {
				writer.Send(msg, nil)
			}
			writer.Send(nil, err)
			writer.Close()
			return output, err
		}
		if chunk == nil {
			continue
		}
		observer.add(chunk)
		if m.policy.CheckComplete == nil {
			if err := checkFinish(chunk); err != nil {
				reader.Close()
				return nil, err
			}
		} else if !replayableText(chunk) {
			reader.Close()
			return nil, errors.New("摘要包含非文本工具或媒体输出")
		}
		if m.policy.CheckOutput != nil && replayableText(chunk) {
			if err := m.policy.CheckOutput(chunk); err != nil {
				reader.Close()
				return nil, err
			}
		}
		if !seen && m.policy.PreserveOutputLimit && chunk.ResponseMeta != nil && chunk.ResponseMeta.FinishReason == "max_tokens" {
			seen = true
		}
		if hasModelStreamOutput(chunk) {
			if (m.policy.Max <= 0 && m.policy.CheckComplete == nil) || !replayableText(chunk) {
				flush()
				// 交给实时消费路径后，由它在真正的流尾结算这一次尝试。
				tail := observer
				observer = nil
				return prependStream(append(prefix, chunk), reader, tail), nil
			}
			seen = true
			if m.policy.OnPreview != nil {
				m.policy.OnPreview(ctx, chunk)
			}
		}
		// 元数据和扩展字段沿用 Eino 的合并规则，无法合并时保留原批次。
		if len(chunk.AssistantGenMultiContent)+len(chunk.MultiContent) > 0 {
			flush()
			prefix = append(prefix, chunk)
			continue
		}
		batch = append(batch, chunk)
		if len(batch) == cap(batch) {
			flush()
		}
	}
}

// 工具参数等后续片段仍按到达顺序实时消费，读端退出时关闭上游。
func prependStream(prefix []*schema.Message, reader *schema.StreamReader[*schema.Message], observer *attemptObserver) *schema.StreamReader[*schema.Message] {
	output, writer := schema.Pipe[*schema.Message](0)
	go func() {
		defer writer.Close()
		defer reader.Close()
		var outcome error = context.Canceled // 下游提前关闭
		defer func() { observer.finish(outcome) }()
		for _, msg := range prefix {
			if writer.Send(msg, nil) {
				return
			}
		}
		for {
			msg, err := reader.Recv()
			observer.add(msg)
			if err == nil {
				err = checkFinish(msg)
			}
			if errors.Is(err, io.EOF) {
				outcome = nil
				return
			}
			if writer.Send(msg, err) || err != nil {
				if err != nil {
					outcome = err
				}
				return
			}
		}
	}()
	return output
}

var ErrOutputLimit = errors.New("模型达到输出上限（length/max_tokens），回复不完整，请调高最大输出或缩短任务")

func checkFinish(msg *schema.Message) error {
	if msg != nil && msg.ResponseMeta != nil {
		switch strings.ToLower(msg.ResponseMeta.FinishReason) {
		case "length", "max_tokens":
			return ErrOutputLimit
		}
	}
	return nil
}

func replayableText(chunk *schema.Message) bool {
	if len(chunk.ToolCalls) > 0 {
		return false
	}
	for _, part := range chunk.AssistantGenMultiContent {
		if part.Type != schema.ChatMessagePartTypeText {
			return false
		}
	}
	for _, part := range chunk.MultiContent {
		if part.Type != schema.ChatMessagePartTypeText {
			return false
		}
	}
	return true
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
	return &retryableModel{inner: inner, policy: m.policy, tools: tools}, nil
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
