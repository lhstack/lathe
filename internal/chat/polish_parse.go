package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/provider"
)

var errPolishOutput = errors.New("润色模型未按要求返回五个不同的非空版本，请重新生成或更换模型")
var errPolishRefused = errors.New("润色模型拒绝了本次请求，请检查草稿和附件内容")

// 仅保存固定分类和原始正文（函数模式为参数）中的字节位置，不携带解析器报错或输出片段。
type invalidPolish struct {
	code   string
	offset int64
}

func (e invalidPolish) Error() string {
	switch e.code {
	case "empty_result":
		return "润色模型返回了空响应，请重新生成或更换模型"
	case "invalid_json":
		return "润色结果不是完整、合法的 JSON，请重新生成或更换模型"
	case "not_object":
		return "润色结果必须是包含五个版本的 JSON 对象，请重新生成"
	case "missing_field":
		return "润色结果缺少必填字段，未返回全部五个版本，请重新生成"
	case "duplicate_field":
		return "润色结果包含重复字段，请重新生成"
	case "unexpected_field":
		return "润色结果包含未约定的字段，请重新生成"
	case "invalid_field_type":
		return "润色结果的字段类型不正确，每个版本都必须是字符串，请重新生成"
	case "empty_version":
		return "润色结果中有版本内容为空，请重新生成"
	case "duplicate_version":
		return "润色结果中有重复版本，请重新生成或补充改写要求"
	case "unexpected_tool":
		return "润色模型返回了工具调用，未按要求提交 JSON，请重新生成"
	case "invalid_tool_output":
		return "润色模型未按要求仅提交一次函数调用，请重新生成或更换模型"
	case "wrong_function":
		return "润色模型调用了错误的提交函数，请重新生成或更换模型"
	default:
		return errPolishOutput.Error()
	}
}

func (invalidPolish) Unwrap() error { return errPolishOutput }

func polishResult(out *schema.Message, function bool) ([]string, error) {
	if out == nil {
		return nil, invalidPolish{code: "empty_result"}
	}
	// 部分兼容网关直接在成功消息上报告截断或拒绝，不要当作格式错误引导重试。
	if out.ResponseMeta != nil {
		switch strings.ToLower(out.ResponseMeta.FinishReason) {
		case "length", "max_tokens", "max_output_tokens":
			return nil, polishTruncated{cause: provider.ErrOutputLimit}
		case "content_filter", "safety", "refusal":
			return nil, errPolishRefused
		}
	}
	if !function {
		if len(out.ToolCalls) != 0 {
			return nil, invalidPolish{code: "unexpected_tool"}
		}
		return parseSuggestions(out.Content)
	}
	hasContent := strings.TrimSpace(out.Content) != "" || len(out.AssistantGenMultiContent) != 0 || len(out.MultiContent) != 0
	if !hasContent && len(out.ToolCalls) == 0 {
		return nil, invalidPolish{code: "empty_result"}
	}
	if len(out.ToolCalls) != 1 || hasContent {
		return nil, invalidPolish{code: "invalid_tool_output"}
	}
	call := out.ToolCalls[0]
	if call.Function.Name != polishFunction || (call.Type != "" && call.Type != "function") {
		return nil, invalidPolish{code: "wrong_function"}
	}
	// 函数参数本身必须是合法 JSON，不允许围栏或说明文字。
	return decodeSuggestions(call.Function.Arguments, 0)
}

func parseSuggestions(text string) ([]string, error) {
	// 只尝试最外侧的一整个区间，由 JSON 解析器处理字符串、转义和嵌套。
	// 不逐个搜索能通过校验的子对象；多个对象、损坏的外层和数组都不能拆开取值。
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if start >= 0 && end > start && polishWrapper(text[:start], text[end+1:]) {
		return decodeSuggestions(text[start:end+1], start)
	}
	return decodeSuggestions(text, 0)
}

func polishWrapper(before, after string) bool {
	before, after = strings.TrimSpace(before), strings.TrimSpace(after)
	for _, fence := range []string{"```", "~~~"} {
		intro, language, fenced := strings.Cut(before, fence)
		if !fenced {
			continue
		}
		language = strings.TrimSpace(language)
		if language != "" && !strings.EqualFold(language, "json") {
			return false
		}
		rest, closed := strings.CutPrefix(after, fence)
		if !closed {
			return false
		}
		before, after = strings.TrimSpace(intro), strings.TrimSpace(rest)
		break
	}
	return polishNote(before) && polishNote(after)
}

// 仅允许简短的自然语言说明，不能剥掉外层 JSON、其他值或残缺的围栏。
func polishNote(s string) bool {
	if s == "" {
		return true
	}
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 256 || !strings.ContainsFunc(s, unicode.IsLetter) {
		return false
	}
	if strings.ContainsAny(s, "[]{}\"`\\~()=") || json.Valid([]byte(s)) {
		return false
	}
	for _, word := range strings.Fields(s) {
		switch strings.Trim(word, ",") {
		case "null", "true", "false":
			return false
		}
	}
	return true
}

func decodeSuggestions(text string, start int) ([]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, invalidPolish{code: "empty_result"}
	}
	if !utf8.ValidString(text) {
		return nil, invalidPolish{code: "invalid_json"}
	}
	// 先验证完整文档，再逐键读取，避免 Unmarshal 到 map 静默覆盖重复键。
	var doc json.RawMessage
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		invalid := invalidPolish{code: "invalid_json"}
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			invalid.offset = int64(start) + syntax.Offset
		}
		return nil, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, invalidPolish{code: "not_object"}
	}
	result := make([]string, len(polishFields))
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, invalidPolish{code: "invalid_json"}
		}
		i := slices.Index(polishFields[:], name)
		if i < 0 {
			return nil, invalidPolish{code: "unexpected_field"}
		}
		if result[i] != "" {
			return nil, invalidPolish{code: "duplicate_field"}
		}
		token, err := dec.Token()
		value, ok := token.(string)
		if err != nil || !ok {
			return nil, invalidPolish{code: "invalid_field_type"}
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, invalidPolish{code: "empty_version"}
		}
		if slices.Contains(result, value) {
			return nil, invalidPolish{code: "duplicate_version"}
		}
		result[i] = value
	}
	if slices.Contains(result, "") {
		return nil, invalidPolish{code: "missing_field"}
	}
	return result, nil
}
