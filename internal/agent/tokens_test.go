package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/schema"
)

// TestEstimatorBaseLiftsAboveThreshold 守住「真实水位能推动压缩触发」。
//
// 回归的正是实测问题：默认计数器对中文按 chars/4 估算，真实 250398 只报 185801，
// 阈值 252000 永远不满足，自动压缩形同虚设。
func TestEstimatorBaseLiftsAboveThreshold(t *testing.T) {
	const threshold = 252000
	// 中文正文：按 chars/4 只会算出 25 万字符 / 4，远低于真实值。
	history := []*schema.Message{schema.UserMessage(strings.Repeat("测", 1000))}

	// 没有基准：只按字符估，值很小。
	plain := tokenEstimator{}
	got, err := plain.count(context.Background(), &summarization.TokenCounterInput{Messages: history})
	if err != nil {
		t.Fatalf("count without base: %v", err)
	}
	if got >= threshold {
		t.Fatalf("没有基准的估算不该超过阈值，got=%d threshold=%d", got, threshold)
	}

	// 有真实基准：估算必须以它为基础线性外推，并随新增内容抬升。
	// 250000 + 1000 汉字 = 251000，仍差 1000 到阈值：
	// 这说明它确实在真实值上做加法，而不是从 0 重新估。
	withBase := tokenEstimator{base: 250000}
	got, err = withBase.count(context.Background(), &summarization.TokenCounterInput{Messages: history})
	if err != nil {
		t.Fatalf("count with base: %v", err)
	}
	if got < threshold-2000 {
		t.Fatalf("真实水位 250000 应该让估算接近阈值 %d，got=%d", threshold, got)
	}

	// 再多一点内容就应当越过阈值（这正是修复前做不到的事）。
	bigger := []*schema.Message{schema.UserMessage(strings.Repeat("测", 3000))}
	got, err = withBase.count(context.Background(), &summarization.TokenCounterInput{Messages: bigger})
	if err != nil {
		t.Fatalf("count with base and bigger input: %v", err)
	}
	if got <= threshold {
		t.Fatalf("真实水位 250000 + 3000 字符应超过阈值 %d，got=%d", threshold, got)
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
	withTools, err := tokenEstimator{}.count(context.Background(), &summarization.TokenCounterInput{Tools: tools})
	if err != nil {
		t.Fatalf("count with tools: %v", err)
	}
	if withTools < 500 {
		t.Fatalf("工具描述 500 个汉字应至少估为 500 token，got=%d", withTools)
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
		OnEstimate: func(event EstimateEvent) {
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
	if captured.Threshold != 1000 {
		t.Fatalf("阈值应为 1000，got=%d", captured.Threshold)
	}
	if captured.Estimated < 2000 {
		t.Fatalf("2000 个汉字应估出 ≥2000 token，got=%d", captured.Estimated)
	}
	if !captured.Triggered {
		t.Fatalf("估算 %d 已超阈值 1000，Triggered 应为 true", captured.Estimated)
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

// TestEstimatorMatchesRealSessionProfile 用实测会话的字符构成验证修复后的口径。
//
// 真实数据（会话 aa8d4aff，压缩前）：
//   - 正文+思考+工具参数合计 743207 字符
//   - 供应商回报最后一次请求 prompt_tokens = 250398
//   - 压缩阈值 252000
//
// 关键点：中文在 Go 里 len() 是 3 字节，框架按字节/4 估会把 1 个字算成 0.75 token；
// 而真实分词器把 1 个汉字算作 1 token。这就是「真实已到 25 万、估算只有 18 万」的来源。
func TestEstimatorMatchesRealSessionProfile(t *testing.T) {
	// 构造与实测同量级的历史：约 74 万字符，中文为主。
	history := []*schema.Message{
		schema.UserMessage(repeatRune('中', 700000) + repeatRune('a', 43207)),
	}
	input := &summarization.TokenCounterInput{Messages: history}

	// 无基准（退化路径）：中文 1 字 1 token，估算应接近真实量级。
	plain := tokenEstimator{}
	got, err := plain.count(context.Background(), input)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if got < 700000 {
		t.Fatalf("70 万汉字应估出至少 70 万 token（1 字 1 token），got=%d", got)
	}

	// 有真实基准：直接以真实水位为起点，这才是修复的关键。
	withBase := tokenEstimator{base: 250398}
	got, err = withBase.count(context.Background(), input)
	if err != nil {
		t.Fatalf("count with base: %v", err)
	}
	if got <= 252000 {
		t.Fatalf("以真实水位 250398 为基准再加历史内容，必须超过阈值 252000，got=%d", got)
	}
}

// repeatRune 生成 n 个重复字符，避免测试里出现巨量字面量。
func repeatRune(r rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = r
	}
	return string(out)
}
