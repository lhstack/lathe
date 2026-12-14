package agent

import (
	"context"
	"unicode"

	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/schema"
)

// tokenEstimator 是压缩中间件使用的 token 估算器。
//
// 为什么必须自建：eino 的默认计数器 `defaultTypedTokenCounter` 有两个问题，
// 合起来会让自动压缩在本项目里**永远不触发**：
//
//  1. 它的起点是「从末尾往前找第一条带 ResponseMeta.Usage.TotalTokens 的助手消息」。
//     本项目历史由 SQLite 回放（chat.toSchemaMessage 只还原正文与工具调用），
//     这条路径上没有任何消息带 ResponseMeta，于是 baseTokens 恒为 0，
//     整个估算退化成「把全部消息的字符数加起来 / 4」。
//
//  2. `/ 4` 是英文经验值。中文（以及任何 CJK）在多数分词器里约 1 字 1 token，
//     按 /4 算会低估约 4 倍。实测某轮真实 prompt 已到 250398（窗口 252000），
//     而默认计数器只报 185801，只有阈值的 73.7%——阈值形同虚设。
//
// 这里改成两层：
//   - 起点优先用宿主传入的真实水位（上一次请求供应商回报的 prompt_tokens）；
//   - 增量按 CJK 感知的规则估算，CJK 字符按 1 token/字，其余按 4 字符/token。
//
// 估算仍然是估算（本机没有分词器），但它与真实值的偏差从「4 倍」收敛到可接受范围，
// 而且一旦拿到真实水位，后续判断就是以真实值为基础的线性外推。
type tokenEstimator struct {
	// base 是起点：上一次真实请求的输入侧 token 数。0 表示拿不到，退化为全量估算。
	base int
}

// min 实现 summarizes.TokenCounter 的签名。
//
// 每次都从「消息列表 + 工具描述」重新算，而不是缓存中间结果：
// 中间件会在一次请求前调一次，历史长度随时可能因压缩而变化。
func (e tokenEstimator) count(_ context.Context, input *summarization.TokenCounterInput) (int, error) {
	if input == nil {
		return e.base, nil
	}

	// 工具描述本身也进提示词，必须计入，否则工具多的会话会被系统性低估。
	toolTokens := 0
	for _, tool := range input.Tools {
		if tool == nil {
			continue
		}
		toolTokens += estimateTextTokens(tool.Name)
		toolTokens += estimateTextTokens(tool.Desc)
		// 参数 schema 的结构化描述同样占 token，按其文本长度估。
		if params := tool.ParamsOneOf; params != nil {
			toolTokens += estimateJSONTokens(params)
		}
	}

	return e.base + estimateMessagesTokens(input.Messages) + toolTokens, nil
}

// estimateMessagesTokens 汇总一组消息的估算 token。
func estimateMessagesTokens(messages []*schema.Message) int {
	total := 0
	for _, message := range messages {
		total += estimateMessageTokens(message)
	}
	return total
}

// estimateMessageTokens 估算单条消息的 token。
//
// 覆盖历史回放里真实会出现的内容：正文、思考内容、工具调用参数、工具结果、
// 以及多模态部分（图片等按固定占位计）。
func estimateMessageTokens(message *schema.Message) int {
	if message == nil {
		return 0
	}

	total := estimateTextTokens(message.Content)
	total += estimateTextTokens(message.ReasoningContent)

	for _, call := range message.ToolCalls {
		total += estimateTextTokens(call.Function.Name)
		total += estimateTextTokens(call.Function.Arguments)
	}

	// 多模态内容：文本部分按实际字符，图片/音频/视频按固定占位。
	// 用户消息的附件清单也在 UserInputMultiContent 之外，正文已计入。
	for _, part := range message.UserInputMultiContent {
		if part.Text != "" {
			total += estimateTextTokens(part.Text)
			continue
		}
		total += multimodalTokenPlaceholder
	}

	for _, part := range message.AssistantGenMultiContent {
		if part.Text != "" {
			total += estimateTextTokens(part.Text)
			continue
		}
		if part.Reasoning != nil {
			total += estimateTextTokens(part.Reasoning.Text)
			continue
		}
		total += multimodalTokenPlaceholder
	}

	return total
}

// multimodalTokenPlaceholder 是单个媒体部分的估算 token。
//
// 具体值取决于供应商的图像分块策略（常见 85~1600/张），
// 这里取一个中间值：它只用于触发压缩的阈值判断，不影响实际发送内容。
const multimodalTokenPlaceholder = 800

// estimateTextTokens 按字符构成估算 token。
//
// CJK 与其它表意文字按 1 token/字，ASCII 与拉丁字母按 4 字符/token。
// 这样同一个估算器同时适配中文项目与英文代码：纯代码文本仍走 /4，
// 中文正文不会被低估 4 倍。
func estimateTextTokens(text string) int {
	if text == "" {
		return 0
	}

	cjk, other := 0, 0
	for _, r := range text {
		if isCJK(r) {
			cjk++
			continue
		}
		other++
	}
	return cjk + (other+3)/4
}

// isCJK 判断一个字符是否属于「约 1 字 1 token」的表意文字范围。
//
// 覆盖中日韩统一表意文字及扩展区、假名、谚文，以及全角标点：
// 这些字符在主流分词器里通常各占 1 个 token，用 /4 会严重低估。
func isCJK(r rune) bool {
	switch {
	case unicode.Is(unicode.Han, r): // 汉字（含扩展区）
		return true
	case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
		return true
	case unicode.Is(unicode.Hangul, r): // 谚文
		return true
	}
	// 全角标点（，。；：「」等）同样各占约 1 token。
	return (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF)
}

// estimateJSONTokens 估算一个结构化参数描述的 token。
//
// 没有直接可用的文本时返回 0：宁可低估工具描述，
// 也不要为了一个估算值去引入序列化依赖并在热路径上做反射。
func estimateJSONTokens(params any) int {
	// ParamsOneOf 是 *schema.ParamsOneOf，其 String() 给出可读描述。
	type stringer interface{ String() string }
	if s, ok := params.(stringer); ok {
		return estimateTextTokens(s.String())
	}
	return 0
}

// trimEstimatorBase 把真实水位收敛到合理区间。
//
// 负数按 0 处理（未回报）；超过阈值说明上次请求已经贴到窗口边缘，
// 保留原值让下一次判断立刻触发压缩——这正是需要的信号，不能夹取。
func trimEstimatorBase(base int) int {
	if base <= 0 {
		return 0
	}
	return base
}

// estimatorHint 返回本次估算采用的基准说明，用于日志排查。
func estimatorHint(base int) string {
	if base > 0 {
		return "real-base+cjk"
	}
	return "cjk-only"
}
