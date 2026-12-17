package agent

import (
	"unicode"

	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/schema"
)

// ContextTokens 使用最近一次完整请求的用量（已包含系统提示、工具定义和回复）。
// 适配器已把缓存读写计入输入，不再额外叠加。只有输入时补估本条回复。
func ContextTokens(msg *schema.Message) int {
	if msg == nil || msg.Role != schema.Assistant || msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		return 0
	}
	u := msg.ResponseMeta.Usage
	// 流式分片可能分别回报输入和输出，合并后的 total 只是其中较大的一个。
	// 部分网关把唯一上报的一项同时填入 total，不能把纯输出当成整个窗口，
	// 也不能因 total == prompt 而漏算刚刚生成的回复。
	if u.TotalTokens > u.PromptTokens+u.CompletionTokens {
		return u.TotalTokens
	}
	if u.PromptTokens <= 0 {
		return 0
	}
	if u.CompletionTokens > 0 {
		return u.PromptTokens + u.CompletionTokens
	}
	return u.PromptTokens + EstimateMessageTokens(msg)
}

// estimateContext 每次都从当前消息序列寻找用量锚点。压缩替换历史后，
// 旧锚点随之消失；同一轮内多次调用模型也会自动切到最新的用量。
func estimateContext(input *summarization.TokenCounterInput, pending func(string) []schema.MessageInputPart) (estimated, base int) {
	if input == nil {
		return 0, 0
	}
	for i := len(input.Messages) - 1; i >= 0; i-- {
		if base := ContextTokens(input.Messages[i]); base > 0 {
			return base + estimateMessagesTokens(input.Messages[i+1:], pending), base
		}
	}

	// 没有可靠用量时才全量估算，包括工具定义。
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

	return estimateMessagesTokens(input.Messages, pending) + toolTokens, 0
}

// estimateMessagesTokens 汇总一组消息的估算 token。
func estimateMessagesTokens(messages []*schema.Message, pending func(string) []schema.MessageInputPart) int {
	total := 0
	for _, message := range messages {
		total += EstimateMessageTokens(message)
		// read_img 先把图片存入本轮 loader，真正的注入排在压缩之后。
		// 已注入的块和已包含在 usage 中的图片都不能再加一遍。
		if pending != nil && message != nil && message.Role == schema.Tool && message.ToolCallID != "" && len(message.UserInputMultiContent) == 0 {
			total += estimateInputParts(pending(message.ToolCallID))
		}
	}
	return total
}

// EstimateMessageTokens 估算单条消息的 token。
//
// 覆盖历史回放里真实会出现的内容：正文、思考内容、工具调用参数、工具结果、
// 以及多模态部分（图片等按固定占位计）。
func EstimateMessageTokens(message *schema.Message) int {
	if message == nil {
		return 0
	}

	total := estimateTextTokens(message.Content)
	total += estimateTextTokens(message.ReasoningContent)

	for _, call := range message.ToolCalls {
		total += estimateTextTokens(call.Function.Name)
		total += estimateTextTokens(call.Function.Arguments)
	}

	total += estimateInputParts(message.UserInputMultiContent)
	for _, part := range message.MultiContent {
		total += estimatePart(part.Type, part.Text)
	}

	for _, part := range message.AssistantGenMultiContent {
		if part.Reasoning != nil {
			total += estimateTextTokens(part.Reasoning.Text)
			continue
		}
		total += estimatePart(part.Type, part.Text)
	}

	return total
}

func estimateInputParts(parts []schema.MessageInputPart) int {
	total := 0
	for _, part := range parts {
		total += estimatePart(part.Type, part.Text)
	}
	return total
}

func estimatePart(kind schema.ChatMessagePartType, text string) int {
	switch kind {
	case schema.ChatMessagePartTypeImageURL:
		// Pi 的图片块按 4800 字符 / 4 估算，与文件大小、Base64 长度无关。
		return 1200
	case schema.ChatMessagePartTypeText:
		return estimateTextTokens(text)
	default:
		if text != "" {
			return estimateTextTokens(text)
		}
		return 800 // 其他媒体沿用原占位值。
	}
}

// estimateTextTokens 按字符构成估算 token。
//
// CJK 与其它表意文字按 1 token/字，ASCII 与拉丁字母按 4 字符/token。
// 这样同一个估算器同时适配中文项目与英文代码：纯代码文本仍走 /4，
// 中文正文不会被低估 4 倍。
func estimateTextTokens(text string) int {
	var counter TextCounter
	counter.Add(text)
	return counter.Tokens()
}

// TextCounter 跨流式分片累积，避免每个英文碎片都向上取整。
type TextCounter struct{ units int }

func (c *TextCounter) Add(text string) {
	for _, r := range text {
		if isCJK(r) {
			c.units += 4
		} else {
			c.units++
		}
	}
}

func (c TextCounter) Tokens() int {
	return (c.units + 3) / 4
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

// estimatorHint 返回本次估算采用的基准说明，用于日志排查。
func estimatorHint(base int) string {
	if base > 0 {
		return "real-base+cjk"
	}
	return "cjk-only"
}
