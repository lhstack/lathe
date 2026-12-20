package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

func TestImageTokensBeforeAndAfterInjection(t *testing.T) {
	img := schema.MessageInputPart{Type: schema.ChatMessagePartTypeImageURL}
	pending := func(id string) []schema.MessageInputPart {
		if id == "pic" {
			return []schema.MessageInputPart{img, img}
		}
		return nil
	}
	last := schema.AssistantMessage("", nil)
	last.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 10000}}
	tool := schema.ToolMessage("已读取", "pic")
	in := &summarization.TokenCounterInput{Messages: []*schema.Message{last, tool}}
	if got, _ := estimateContext(in, pending); got != 12403 {
		t.Fatalf("pending: %d", got)
	}
	tool.Content = ""
	tool.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: "已读取"}, img, img}
	if got, _ := estimateContext(in, pending); got != 12403 {
		t.Fatalf("injected: %d", got)
	}
	in.Messages = append(in.Messages, last, schema.UserMessage("file.png"))
	if got, _ := estimateContext(in, pending); got != 10002 {
		t.Fatalf("usage already includes pictures: %d", got)
	}
	if got := EstimateMessageTokens(&schema.Message{Role: schema.User, UserInputMultiContent: []schema.MessageInputPart{img}}); got != 1200 {
		t.Fatalf("user picture: %d", got)
	}
}

type summaryTestModel struct {
	fakeModel
	stream func(context.Context, []*schema.Message) (*schema.StreamReader[*schema.Message], error)
}

func (s summaryTestModel) Stream(ctx context.Context, msgs []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return s.stream(ctx, msgs)
}

func TestImageTriggersSummaryWithoutSendingImage(t *testing.T) {
	img := schema.MessageInputPart{Type: schema.ChatMessagePartTypeImageURL}
	pending := func(id string) []schema.MessageInputPart {
		if id == "new" {
			return []schema.MessageInputPart{img}
		}
		return nil
	}
	previous := schema.ToolMessage("", "old")
	previous.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: "读图结果"}, img}
	call := schema.AssistantMessage("", []schema.ToolCall{{ID: "new"}, {ID: "other"}})
	call.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 10000}}
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.UserMessage("查看"), previous, call, schema.ToolMessage("已读", "new"), schema.ToolMessage("完成", "other")}}
	var sawStatus bool
	cm := &SummaryModel{Resolve: func(context.Context) (model.BaseChatModel, bool, error) {
		return &summaryTestModel{stream: func(_ context.Context, msgs []*schema.Message) (*schema.StreamReader[*schema.Message], error) {
			for _, msg := range msgs {
				if len(msg.UserInputMultiContent) != 0 {
					t.Fatal("image leaked to summary model")
				}
				if msg.ToolCallID == "old" && msg.Content == "读图结果" {
					sawStatus = true
				}
			}
			result := schema.AssistantMessage("摘要", nil)
			result.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop"}
			return schema.StreamReaderFromArray([]*schema.Message{result}), nil
		}}, false, nil
	}}
	base, err := newSummarizeHandler(t.Context(), Options{SummaryModel: cm, ContextTokens: 11000, PendingMedia: pending}, false)
	if err != nil {
		t.Fatal(err)
	}
	h, err := automaticSummary(base, Options{ContextTokens: 11000, PendingMedia: pending})
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := h.BeforeModelRewriteState(t.Context(), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !sawStatus || len(previous.UserInputMultiContent) != 2 || previous.Content != "" {
		t.Fatal("missing text or mutated original")
	}
	if len(after.Messages) != 4 || !strings.HasSuffix(after.Messages[0].Content, resumeInstruction) || after.Messages[1].ResponseMeta != nil || after.Messages[2].ToolCallID != "new" || after.Messages[3].ToolCallID != "other" {
		t.Fatalf("missing tool batch after summary: %+v", after.Messages)
	}
	clean := withoutResumeInstruction(after)
	if !strings.Contains(clean.Messages[0].Content, "摘要") || strings.Contains(clean.Messages[0].Content, resumeInstruction) || !strings.HasSuffix(after.Messages[0].Content, resumeInstruction) {
		t.Fatal("resume must be removed without changing the preceding request")
	}
}

func TestSummaryDeadlineIncludesSetupAndPartialStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		cm := &SummaryModel{Resolve: func(ctx context.Context) (model.BaseChatModel, bool, error) {
			time.Sleep(time.Minute)
			return &summaryTestModel{stream: func(ctx context.Context, _ []*schema.Message) (*schema.StreamReader[*schema.Message], error) {
				r, w := schema.Pipe[*schema.Message](1)
				go func() { defer w.Close(); w.Send(schema.AssistantMessage("半截", nil), nil); <-ctx.Done() }()
				return r, nil
			}}, false, nil
		}}
		msg, err := cm.Generate(t.Context(), nil)
		if msg != nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 20*time.Minute || t.Context().Err() != nil ||
			!strings.Contains(err.Error(), "压缩摘要超时（20 分钟），已保留原始历史") {
			t.Fatalf("msg=%v err=%v elapsed=%v", msg, err, time.Since(start))
		}
	})
}

type handoffTestModel struct{ fakeModel }

func (*handoffTestModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("已完成第一步", nil), nil
}

func TestMidTurnSummaryStopsBeforeResume(t *testing.T) {
	for _, mode := range []string{"save-error", "stop-after-save"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			call := schema.AssistantMessage("", []schema.ToolCall{{ID: "step-1"}})
			call.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 9600}}
			result := schema.ToolMessage("完成", "step-1")
			state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.UserMessage("分两步执行"), call, result}}
			saveErr := errors.New("save failed")
			var saves int
			opts := Options{ContextTokens: 10000, SummaryModel: &handoffTestModel{}}
			opts.OnSummarized = func(_ context.Context, doc string) error {
				saves++
				if !strings.HasSuffix(doc, "已完成第一步"+handoffEnd) || strings.Contains(doc, resumeInstruction) {
					t.Error("persistence must receive only the handoff")
				}
				if mode == "save-error" {
					return saveErr
				}
				return nil
			}
			opts.OnSummaryFinished = func(_ int, err error) {
				if mode == "stop-after-save" && err == nil {
					stop()
				}
			}
			// 与 Build 一致：Eino 只生成候选摘要，由 automaticSummary 预检后提交一次。
			candidate := opts
			candidate.OnSummarized = nil
			base, err := newSummarizeHandler(ctx, candidate, false)
			if err != nil {
				t.Fatal(err)
			}
			h, err := automaticSummary(base, opts)
			if err != nil {
				t.Fatal(err)
			}
			_, next, err := h.BeforeModelRewriteState(ctx, state, nil)
			if saves != 1 || next != nil || len(state.Messages) != 3 || state.Messages[2] != result {
				t.Fatalf("must stop without replacing tool history: saves=%d, err=%v", saves, err)
			}
			if mode == "save-error" && (!errors.Is(err, ErrAutoSummary) || !errors.Is(err, saveErr)) {
				t.Fatalf("missing persistence error: %v", err)
			}
			if mode == "stop-after-save" && !errors.Is(err, context.Canceled) {
				t.Fatalf("missing turn cancellation: %v", err)
			}
		})
	}
}

func TestAutoSummaryGuardsAndPreservesPrompt(t *testing.T) {
	ctx := t.Context()
	previous := ReplayedSummary("旧摘要")
	anchor := schema.AssistantMessage("上次回复", nil)
	anchor.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 9498}}
	question := schema.UserMessage("继续")
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.SystemMessage("内部规则"), previous, schema.UserMessage("上次问题"), anchor, question}}
	opts := Options{ContextTokens: 10000}
	base := newFake("新摘要", nil)
	h, err := automaticSummary(base, opts)
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := h.BeforeModelRewriteState(ctx, state, nil)
	if err != nil || len(after.Messages) != 2 || after.Messages[0].Content != "新摘要" || after.Messages[1] != question {
		t.Fatalf("pending question lost or overridden: %+v, %v", after, err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, next, err := h.BeforeModelRewriteState(cancelled, state, nil); !errors.Is(err, context.Canceled) || next != nil {
		t.Fatal("stopped turn must not resume")
	}
	input := summaryHistory(state.Messages)
	if input[0].Role != schema.System || input[1].Role != schema.User || input[1].Content != "旧摘要" || previous.Role != schema.System {
		t.Fatal("previous summary not included correctly")
	}
	base.err = errors.New("unavailable")
	_, after, err = h.BeforeModelRewriteState(ctx, state, nil)
	if !errors.Is(err, base.err) || after != nil || state.Messages[4] != question {
		t.Fatal("must stop at soft limit without altering the pending question")
	}
	anchor.ResponseMeta.Usage.TotalTokens = 9998
	if _, _, err = h.BeforeModelRewriteState(ctx, state, nil); err == nil {
		t.Fatal("must block at hard limit")
	}
	base.err, base.summary = nil, strings.Repeat("字", 9998)
	if _, _, err = h.BeforeModelRewriteState(ctx, state, nil); err == nil {
		t.Fatal("must recheck after compression")
	}
	state.Messages = []*schema.Message{schema.UserMessage(strings.Repeat("字", 10000))}
	if _, _, err = h.BeforeModelRewriteState(ctx, state, nil); err == nil {
		t.Fatal("must not summarize away a single oversized user input")
	}
}
