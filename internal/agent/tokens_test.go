package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/schema"
)

func TestEstimatorUsesOnlyTrailingMessages(t *testing.T) {
	last := schema.AssistantMessage("已计入回复", nil)
	last.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 142824, CompletionTokens: 100}}
	input := &summarization.TokenCounterInput{
		Messages: []*schema.Message{schema.SystemMessage("系统"), schema.UserMessage(strings.Repeat("字", 133991)), last, schema.UserMessage("你打包一下")},
		Tools:    []*schema.ToolInfo{{Name: "bash", Desc: "已计入工具"}},
	}
	var event EstimateEvent
	count := newCountingFunc(Options{ContextTokens: 252000, OnEstimate: func(_ context.Context, e EstimateEvent) { event = e }})
	got, err := count(t.Context(), input)
	if err != nil || got != 142929 || event.BaseTokens != 142924 || event.Triggered {
		t.Fatalf("history counted twice: %d, %+v, %v", got, event, err)
	}
	// 同一轮的新用量取代旧锚点；缺少用量的尾部消息仍要估算。
	next := schema.AssistantMessage("工具调用", nil)
	next.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 250398}}
	input.Messages = append(input.Messages, next, schema.ToolMessage(strings.Repeat("字", 1602), "id"), schema.AssistantMessage("字", nil))
	got, err = count(t.Context(), input)
	if err != nil || got != 252001 || event.BaseTokens != 250398 || !event.Triggered {
		t.Fatalf("missing increment: %d, %+v, %v", got, event, err)
	}
	input.Messages = []*schema.Message{schema.UserMessage("摘要")}
	got, err = count(t.Context(), input)
	if err != nil || got != 8 || event.BaseTokens != 0 || event.Triggered {
		t.Fatalf("stale base after compaction: %d, %+v, %v", got, event, err)
	}
}

func TestInstructionOverheadOnlyOnUnanchoredRequests(t *testing.T) {
	count := newCountingFunc(Options{ExtraPromptTokens: 42})
	question := schema.UserMessage("问题")
	in := &summarization.TokenCounterInput{Messages: []*schema.Message{schema.SystemMessage("规则"), question}}
	if got, err := count(t.Context(), in); err != nil || got != 46 {
		t.Fatalf("first request: %d, %v", got, err)
	}
	answer := schema.AssistantMessage("回复", nil)
	answer.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 100}}
	in.Messages = append(in.Messages, answer, question)
	if got, err := count(t.Context(), in); err != nil || got != 102 {
		t.Fatalf("anchored request: %d, %v", got, err)
	}
}

// TestEstimatorCountsCJKPerChar 守住「中文不被 /4 低估」。
func TestEstimatorCountsCJKPerChar(t *testing.T) {
	// 1000 个汉字≈1000 token；按 chars/4 只会得到 250（UTF-8 下更是 750/4=187）。
	text := strings.Repeat("中", 1000)
	got := estimateTextTokens(text)
	if got != 1000 {
		t.Fatalf("1000 个汉字应估为 1000 token，got=%d", got)
	}

	// 纯 ASCII 仍走 4 字符/token 的经验值。
	ascii := strings.Repeat("a", 400)
	if got := estimateTextTokens(ascii); got != 100 {
		t.Fatalf("400 个 ASCII 字符应估为 100 token，got=%d", got)
	}
}

// TestEstimatorCountsToolInfos 守住「工具描述计入估算」。
//
// 工具多的会话里，工具声明本身占可观的 token；漏掉会系统性低估。
func TestEstimatorCountsToolInfos(t *testing.T) {
	tools := []*schema.ToolInfo{{
		Name: "bash",
		Desc: strings.Repeat("命", 500),
	}}
	withTools, _ := estimateContext(&summarization.TokenCounterInput{Tools: tools}, nil)
	if withTools < 500 {
		t.Fatalf("工具描述 500 个汉字应至少估为 500 token，got=%d", withTools)
	}
	tools[0].ParamsOneOf = schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
		"path": {Type: schema.String, Desc: strings.Repeat("参", 300)},
	})
	withParams, _ := estimateContext(&summarization.TokenCounterInput{Tools: tools}, nil)
	if withParams < withTools+300 {
		t.Fatalf("parameter schema not counted: got=%d", withParams)
	}
	last := schema.AssistantMessage("ok", nil)
	last.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: 100}}
	if got, base, size := EstimateRequest([]*schema.Message{last}, tools, false); got != 100 || base != 100 || size < 2400 {
		t.Fatalf("tool definitions counted over real usage or omitted from diagnostics: %d %d %d", got, base, size)
	}
}

// TestSummarizeHandlerReportsEstimate 守住「估算结果会回调给宿主」与「阈值传递正确」。
//
// 日志就是靠这个回调记录的：没有它，界面卡住时无从判断估算值是多少。
// 中间件不对外暴露 TokenCounter，因此这里直接用同一套装配逻辑建出计数函数，
// 验证回调参数与阈值，而不是反射进去偷看。
func TestSummarizeHandlerReportsEstimate(t *testing.T) {
	var captured *EstimateEvent
	opts := Options{
		ContextTokens: 1000,
		OnEstimate: func(_ context.Context, event EstimateEvent) {
			eventCopy := event
			captured = &eventCopy
		},
	}
	esimator := newCountingFunc(opts)
	if esimator == nil {
		t.Fatal("估算函数不应为 nil")
	}

	input := &summarization.TokenCounterInput{
		Messages: []*schema.Message{schema.UserMessage(strings.Repeat("字", 2000))},
	}
	if _, err := esimator(context.Background(), input); err != nil {
		t.Fatalf("count: %v", err)
	}
	if captured == nil {
		t.Fatal("OnEstimate 未被调用，日志将拿不到估算值")
	}
	if captured.Threshold != 950 {
		t.Fatalf("阈值应为 950，got=%d", captured.Threshold)
	}
	if captured.Estimated < 2000 {
		t.Fatalf("2000 个汉字应估出 ≥2000 token，got=%d", captured.Estimated)
	}
	if !captured.Triggered {
		t.Fatalf("估算 %d 已超阈值 950，Triggered 应为 true", captured.Estimated)
	}
	if captured.Estimator == "" {
		t.Fatal("Estimator 口径说明不应为空")
	}
}

// TestSummarizeHandlerBuilds 确认装配本身成功（传递阈值与回调不报错）。
func TestSummarizeHandlerBuilds(t *testing.T) {
	// Build 要求提供摘要模型；这里只验证计数函数能装起来。
	mock := newCountingFunc(Options{ContextTokens: 1000})
	if mock == nil {
		t.Fatal("计数函数不应为 nil")
	}
}

func TestContextTokensIncompleteUsage(t *testing.T) {
	msg := schema.AssistantMessage("回答", nil)
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 100}}
	if got, estimated := ContextTokenUsage(msg); got != 102 || !estimated {
		t.Fatalf("input-only usage must mark the estimated reply: %d %t", got, estimated)
	}
	if got := ContextTokens(msg); got != 102 {
		t.Fatalf("input only: %d", got)
	}
	msg.ResponseMeta.Usage.TotalTokens = 100
	if got := ContextTokens(msg); got != 102 {
		t.Fatalf("input-only total: %d", got)
	}
	msg.ResponseMeta.Usage = &schema.TokenUsage{CompletionTokens: 10, TotalTokens: 10}
	if got := ContextTokens(msg); got != 0 {
		t.Fatalf("output only cannot anchor context: %d", got)
	}
}

func TestCompactionAt95Percent(t *testing.T) {
	if CompactionThreshold(101) != 96 {
		t.Fatal("fractional threshold must round up")
	}
	for _, total := range []int{239399, 239400, 252000} {
		var event EstimateEvent
		count := newCountingFunc(Options{ContextTokens: 252000, OnEstimate: func(_ context.Context, e EstimateEvent) { event = e }})
		msg := schema.AssistantMessage("锚点", nil)
		msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: total}}
		_, err := count(t.Context(), &summarization.TokenCounterInput{Messages: []*schema.Message{msg}})
		if err != nil || event.Threshold != 239400 || event.Triggered != (total >= 239400) {
			t.Fatalf("event=%+v err=%v", event, err)
		}
	}
}
