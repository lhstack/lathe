package provider

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// flakyModel 前 failTimes 次调用失败，之后返回固定内容。
type flakyModel struct {
	failTimes int
	calls     int
	err       error
	content   string
	tools     []*schema.ToolInfo
}

func (m *flakyModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	m.calls++
	if m.calls <= m.failTimes {
		return nil, m.err
	}
	return schema.AssistantMessage(m.content, nil), nil
}

func (m *flakyModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	sr, sw := schema.Pipe[*schema.Message](1)
	sw.Send(msg, nil)
	sw.Close()
	return sr, nil
}

func (m *flakyModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	clone := *m
	clone.tools = tools
	return &clone, nil
}

// newFlaky 构造一个固定失败次数的模型。
func newFlaky(failTimes int) *flakyModel {
	return &flakyModel{failTimes: failTimes, err: errors.New("boom"), content: "ok"}
}

// TestWithRetryRecoversWithinBudget 验证失败会在预算内重试并最终成功。
func TestWithRetryRecoversWithinBudget(t *testing.T) {
	inner := newFlaky(2)
	var attempts []int
	recovered := 0
	wrapped := WithRetry(inner, RetryPolicy{
		Max:   3,
		Delay: time.Millisecond,
		OnRetry: func(attempt, max int, err error, wait time.Duration) {
			attempts = append(attempts, attempt)
		},
		OnRecovered: func() { recovered++ },
	})

	out, err := wrapped.Generate(context.Background(), nil)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if out.Content != "ok" {
		t.Fatalf("content = %q, want ok", out.Content)
	}
	// 两次失败 → 两次重试通知，第三轮成功。
	if len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		t.Fatalf("attempts = %v, want [1 2]", attempts)
	}
	if recovered != 1 {
		t.Fatalf("recovered = %d, want 1", recovered)
	}
	if inner.calls != 3 {
		t.Fatalf("calls = %d, want 3", inner.calls)
	}
}

// TestWithRetryExhaustsAndReturnsLastError 验证用尽重试后回传最后一次错误。
func TestWithRetryExhaustsAndReturnsLastError(t *testing.T) {
	inner := newFlaky(10)
	recovered := 0
	wrapped := WithRetry(inner, RetryPolicy{
		Max:         2,
		Delay:       time.Millisecond,
		OnRecovered: func() { recovered++ },
	})

	if _, err := wrapped.Generate(context.Background(), nil); err == nil {
		t.Fatal("generate should fail")
	}
	// Max=2 表示首次 + 2 次重试。
	if inner.calls != 3 {
		t.Fatalf("calls = %d, want 3", inner.calls)
	}
	if recovered != 0 {
		t.Fatalf("recovered = %d, want 0", recovered)
	}
}

// TestWithRetryDisabledMakesOneRequest 验证 Max=0 不重试。
func TestWithRetryDisabledMakesOneRequest(t *testing.T) {
	inner := newFlaky(1)
	wrapped := WithRetry(inner, RetryPolicy{Max: 0, Delay: time.Millisecond})
	if _, err := wrapped.Generate(context.Background(), nil); err == nil {
		t.Fatal("generate should fail")
	}
	if inner.calls != 1 {
		t.Fatalf("calls = %d, want 1: 关闭重试后只请求一次", inner.calls)
	}
}

// TestWithRetrySkipsCanceled 验证用户停止不重试。
func TestWithRetrySkipsCanceled(t *testing.T) {
	inner := &flakyModel{failTimes: 10, err: context.Canceled}
	wrapped := WithRetry(inner, RetryPolicy{Max: 5, Delay: time.Millisecond})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := wrapped.Generate(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if inner.calls != 1 {
		t.Fatalf("calls = %d, want 1: 取消后不得重试", inner.calls)
	}
}

func TestWithRetryStopsDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inner := newFlaky(1)
	wrapped := WithRetry(inner, RetryPolicy{
		Max:     21,
		Delay:   time.Second,
		OnRetry: func(int, int, error, time.Duration) { cancel() },
	})
	if _, err := wrapped.Generate(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if inner.calls != 1 {
		t.Fatalf("calls = %d, want 1: 等待时取消不得发起下一次请求", inner.calls)
	}
}

// TestWithRetryKeepsDecoratorAfterWithTools 验证绑定工具后重试能力不丢。
//
// WithTools 返回的是新实例；包装层如果不重新包一层，
// 这里就会退化成无重试的裸模型——Agent 每轮都会走 WithTools，影响面很大。
func TestWithRetryKeepsDecoratorAfterWithTools(t *testing.T) {
	// 计数留在外部变量里：底层的 WithTools 会返回副本，
	// 直接断言副本的字段会把「副本计数」当成「真实调用次数」。
	calls := 0
	failFirst := true
	inner := &countingModel{onGenerate: func() error {
		calls++
		if failFirst {
			failFirst = false
			return errors.New("boom")
		}
		return nil
	}}

	wrapped := WithRetry(inner, RetryPolicy{Max: 2, Delay: time.Millisecond})
	bound, err := wrapped.WithTools([]*schema.ToolInfo{{Name: "read"}})
	if err != nil {
		t.Fatalf("with tools: %v", err)
	}
	if _, ok := bound.(*retryableModel); !ok {
		t.Fatalf("bound = %T, want *retryableModel", bound)
	}
	if _, err := bound.Generate(context.Background(), nil); err != nil {
		t.Fatalf("generate after with tools: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2: 绑定工具后仍要重试", calls)
	}
}

// countingModel 用回调统计调用次数，避免副本字段带来的计数歧义。
type countingModel struct {
	onGenerate func() error
}

func (m *countingModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	if err := m.onGenerate(); err != nil {
		return nil, err
	}
	return schema.AssistantMessage("ok", nil), nil
}

func (m *countingModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	sr, sw := schema.Pipe[*schema.Message](1)
	sw.Send(msg, nil)
	sw.Close()
	return sr, nil
}

func (m *countingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}
