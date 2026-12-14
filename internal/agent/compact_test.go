package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// fakeSummarizer 只把最后一条消息替换成固定的摘要文本。
//
// 必须嵌入 BaseChatModelAgentMiddleware：中间件接口还要求 AfterAgent 等空实现。
type fakeSummarizer struct {
	*adk.BaseChatModelAgentMiddleware
	summary string
	err     error
}

func (f *fakeSummarizer) Summarize(_ context.Context, state *adk.ChatModelAgentState) ([]*schema.Message, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []*schema.Message{schema.SystemMessage(f.summary)}, nil
}

func withFakeSummarizer(t *testing.T, fake adk.ChatModelAgentMiddleware) {
	t.Helper()
	original := newSummarizer
	newSummarizer = func(context.Context, Options) (adk.ChatModelAgentMiddleware, error) {
		return fake, nil
	}
	t.Cleanup(func() { newSummarizer = original })
}

func newFake(summary string, err error) *fakeSummarizer {
	return &fakeSummarizer{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		summary:                      summary,
		err:                          err,
	}
}

func TestCompactReturnsSummaryText(t *testing.T) {
	withFakeSummarizer(t, newFake("此前讨论了目录选择", nil))

	opts := Options{SummaryModel: &fakeModel{}}
	messages := []*schema.Message{
		schema.UserMessage("先选目录"),
		schema.AssistantMessage("好", nil),
	}
	summary, err := Compact(context.Background(), opts, messages)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if summary != "此前讨论了目录选择" {
		t.Fatalf("summary = %q", summary)
	}
	if len(messages) != 2 {
		t.Fatalf("input messages mutated: %d", len(messages))
	}
}

func TestCompactRejectsEmptyHistory(t *testing.T) {
	if _, err := Compact(context.Background(), Options{}, nil); err == nil {
		t.Fatal("want error for empty history")
	}
}

func TestCompactPropagatesSummarizerError(t *testing.T) {
	withFakeSummarizer(t, newFake("", errors.New("upstream down")))

	_, err := Compact(context.Background(), Options{SummaryModel: &fakeModel{}}, []*schema.Message{schema.UserMessage("hi")})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "upstream down") {
		t.Fatalf("err = %v, want upstream error propagated", err)
	}
}

func TestCompactRequiresModelWithoutSummarizer(t *testing.T) {
	// 真实路径下没有模型就无法生成摘要，必须显式报错而不是返回空摘要。
	_, err := Compact(context.Background(), Options{}, []*schema.Message{schema.UserMessage("hi")})
	if err == nil {
		t.Fatal("want error when no model configured")
	}
}

// 保证接口断言在真实中间件上仍然成立：eino 升级后这里会先失败。
func TestSummarizationMiddlewareExposesSummarize(t *testing.T) {
	handler, err := summarization.New(context.Background(), &summarization.Config{
		Model:   &fakeModel{},
		Trigger: &summarization.TriggerCondition{ContextTokens: 1000},
	})
	if err != nil {
		t.Fatalf("build middleware: %v", err)
	}
	if _, ok := handler.(summarizer); !ok {
		t.Fatal("summarization middleware no longer exposes Summarize")
	}
}

// TestSummarizeHandlerDefaultsMissingTrigger 守护「阈值兜底在构造点」：
// 手动压缩路径不经过 Build，若兜底只写在 Build 里，这里会拿到
// “at least one of contextTokens or contextMessages must be non-negative”。
func TestSummarizeHandlerDefaultsMissingTrigger(t *testing.T) {
	for _, given := range []int{0, -1} {
		handler, err := newSummarizeHandler(context.Background(), Options{
			SummaryModel:  &fakeModel{},
			ContextTokens: given,
		}, false)
		if err != nil {
			t.Fatalf("ContextTokens=%d: build middleware: %v", given, err)
		}
		if _, ok := handler.(summarizer); !ok {
			t.Fatal("summarization middleware no longer exposes Summarize")
		}
	}
}

// TestCompactWithoutContextTokensReachesSummarizer 验证真实构造路径下
// 未设置阈值不再卡在构造阶段，而是继续走到摘要生成（此处由桩模型失败）。
func TestCompactWithoutContextTokensReachesSummarizer(t *testing.T) {
	opts := Options{SummaryModel: &fakeModel{}}
	_, err := Compact(context.Background(), opts, []*schema.Message{schema.UserMessage("hi")})
	if err == nil {
		t.Fatal("want summarize error from stub model")
	}
	if strings.Contains(err.Error(), "build summarization handler") {
		t.Fatalf("threshold fallback missing: %v", err)
	}
	if !strings.Contains(err.Error(), "summarize history") {
		t.Fatalf("err = %v, want failure after handler construction", err)
	}
}

// TestCompactSummarizerSkipsInternalEvents 守护 /compact 不在 Run 上下文这一事实：
// 打开 EmitInternalEvents 时，Summarize 首步就调 adk.TypedSendEvent，
// 不在 ChatModelAgent.Run()/Resume() 里会直接报
// “must be called within a ChatModelAgent Run() or Resume() execution context”。
func TestCompactSummarizerSkipsInternalEvents(t *testing.T) {
	handler, err := buildCompactSummarizer(context.Background(), Options{SummaryModel: &fakeModel{}})
	if err != nil {
		t.Fatalf("build compact summarizer: %v", err)
	}
	compactor, ok := handler.(summarizer)
	if !ok {
		t.Fatal("compact summarizer no longer exposes Summarize")
	}

	_, err = compactor.Summarize(context.Background(), &adk.ChatModelAgentState{
		Messages: []*schema.Message{schema.UserMessage("hi")},
	})
	if err == nil {
		t.Fatal("want error from stub model")
	}
	if strings.Contains(err.Error(), "must be called within a ChatModelAgent") {
		t.Fatalf("internal events must stay off for manual compact: %v", err)
	}
	if !strings.Contains(err.Error(), "not used") {
		t.Fatalf("err = %v, want failure at model call", err)
	}
}

// fakeModel 是满足 summarization.Config 要求的最小模型桩。
type fakeModel struct{}

func (f *fakeModel) Generate(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return nil, errors.New("not used")
}

func (f *fakeModel) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("not used")
}
