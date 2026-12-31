package chat

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/cli"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
)

// 每次重试立即写失败原因，不能等整轮结束：停止或后续成功都会清空重试记录。
// 值接收者保证错误只属于本次尝试，不污染下一条 request 或成功结果。
func (t requestTrace) withError(err error) reqlog.Entry {
	if err == nil {
		return t.Entry
	}
	t.Err = requestErrorCode(err)
	if t.redact == nil {
		// 尚未解析到模型，或已由摘要请求单独记录。不要把任意工具/文件错误当作模型响应。
		return t.Entry
	}
	d := modelErrorDetail(err)
	d.Type = t.redact(d.Type)
	d.Code = t.redact(d.Code)
	d.Param = t.redact(d.Param)
	d.RequestID = t.redact(d.RequestID)
	d.Context = t.redact(d.Context)
	d.Message = t.redact(d.Message)
	t.ErrorDetail = &d
	return t.Entry
}

func modelErrorDetail(err error) reqlog.ErrorDetail {
	var codex *cli.CodexError
	var api *responses.Error
	var event *provider.ResponsesEventError
	var anthropicErr *anthropic.Error
	switch {
	case errors.As(err, &codex):
		d := codex.RequestDetail()
		return reqlog.ErrorDetail{Status: d.Status, Type: d.Type, Code: d.Code, Param: d.Param,
			RequestID: d.RequestID, Context: "Codex " + d.Method, Message: d.Message}
	case errors.As(err, &api):
		// SDK v4 的 Error() 只含 HTTP 状态；实际诊断在结构化字段中。
		d := reqlog.ErrorDetail{Status: api.StatusCode, Type: api.Type, Code: api.Code, Param: api.Param, Message: api.Message}
		// 保留 ADK/传输层包装的上下文，但不对包含整个响应的 SDK 套用此逻辑。
		if err != api {
			d.Context = err.Error()
		}
		if api.Response != nil {
			d.RequestID = api.Response.Header.Get("X-Request-ID")
		}
		if d.RequestID == "" {
			d.RequestID = gjson.Get(api.RawJSON(), "request_id").Str
		}
		if d.Message == "" {
			d.Message = api.Error()
		}
		return d
	case errors.As(err, &event):
		d := reqlog.ErrorDetail{Status: event.Status, Event: event.Event, Type: event.Type, Code: event.Code,
			Param: event.Param, RequestID: event.RequestID, Message: event.Message}
		if d.Message == "" {
			d.Message = "Responses " + event.Event
		}
		return d
	case errors.As(err, &anthropicErr):
		// Anthropic 的 Error() 则包含 URL 和完整响应。只取 error 对象内的诊断字段。
		fields := gjson.Get(anthropicErr.RawJSON(), "error")
		d := reqlog.ErrorDetail{Status: anthropicErr.StatusCode, RequestID: anthropicErr.RequestID,
			Type: fields.Get("type").Str, Message: fields.Get("message").Str}
		if d.Message == "" {
			d.Message = http.StatusText(d.Status)
		}
		return d
	default:
		// 保留握手、连接、解码、EOF 等错误的完整上下文，而非只有 request_failed。
		return reqlog.ErrorDetail{Message: err.Error()}
	}
}

// 只匹配明确被拒绝的字段；upstream_error、外层 502 或请求回显里出现 clock 都不是依据。
var rejectedClock = regexp.MustCompile(`(?i)\b(?:unsupported (?:tool type|tool)\s*[:=]?\s*["'\x60]?clock\b|(?:tool(?: type)?\s+)?["'\x60]?clock["'\x60]?\s+(?:tool\s+)?(?:is )?(?:not supported|unsupported)\b)`)
var rejectedPersistent = regexp.MustCompile(`(?i)\b(?:unsupported (?:parameter|field|value)\s*[:=]?\s*["'\x60]?(?:reasoning\.experimental\.)?persistent\b|persistent(?:\.deadline| reasoning)?["'\x60]?\s+(?:is )?(?:not supported|unsupported)\b)`)
var rejectedNamespace = regexp.MustCompile(`(?i)\b(?:unsupported (?:tool type|tool)\s*[:=]?\s*["'\x60]?namespace\b|namespace["'\x60]? (?:tool )?(?:is )?(?:not supported|unsupported)\b)`)
var rejectedNamespaceValue = regexp.MustCompile(`(?i)\b(?:unsupported|invalid) value\s*[:=]?\s*["'\x60]?namespace\b`)
var rejectedDisabled = regexp.MustCompile(`(?i)\b(?:unsupported|invalid)(?: (?:parameter|value|effort))?\s*[:=]?\s*["'\x60]?disabled\b|\bdisabled["'\x60]? (?:is )?(?:not supported|unsupported|invalid)\b`)

func responsesRejection(err error) string {
	var api *responses.Error
	var event *provider.ResponsesEventError
	var msg, code, param string
	switch {
	case errors.As(err, &api):
		msg, code, param = api.Message, api.Code, api.Param
	case errors.As(err, &event):
		msg, code, param = event.Message, event.Code, event.Param
	default:
		return ""
	}
	if rejectedClock.MatchString(msg) || code == "unsupported_tool_type" && param == "clock" {
		return "unsupported_clock_tool"
	}
	if rejectedNamespace.MatchString(msg) || code == "unsupported_tool_type" && param == "namespace" {
		return "unsupported_tool_namespace"
	}
	if strings.HasPrefix(param, "tools[") && strings.HasSuffix(param, "].type") && rejectedNamespaceValue.MatchString(msg) {
		return "unsupported_tool_namespace"
	}
	if (param == "reasoning.effort" || strings.Contains(msg, "reasoning.effort")) && rejectedDisabled.MatchString(msg) {
		return "unsupported_disabled_effort"
	}
	if rejectedPersistent.MatchString(msg) || code == "unsupported_parameter" && (param == "reasoning.experimental.persistent" || param == "reasoning.experimental.persistent.deadline") {
		return "unsupported_persistent_reasoning"
	}
	return ""
}

var (
	logURL            = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>]+|\bdata:[^\s,]*,[^\s"'<>]+`)
	logCredential     = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[^\s,;"']+|\b(?:sk|rk|secret)-[a-z0-9._-]+|\blathe:[a-z_-]+:[a-z0-9_-]+`)
	logSensitiveField = regexp.MustCompile(`(?i)\b(?:authorization|cookie|x-api-key|api[_ -]?key|(?:access[_-]?|refresh[_-]?)?token|password|secret|prompt_cache_key|encrypted_content)\s*['"]?\s*[:=]\s*[^\r\n]*`)
	// 不将网关附在报错后的请求/响应转储、输入内容或 Base64 附件当作错误说明。
	logPayload = regexp.MustCompile(`(?is)(?:\{\s*["']|\[\s*\{|\b(?:request body|response body|messages|prompt|input(?:_value)?|content|instructions|arguments|base64)\s*[:=]\s*).*$`)
)

// 不截断正常错误（参数列表、换行和修复建议均保留）。任意服务端文本都可能
// 回显凭据，除通用模式外还要匹配用户实际配置的非标准 key 和网关地址。
func logRedactor(key, baseURL string) func(string) string {
	var host string
	if u, err := url.Parse(baseURL); err == nil {
		host = u.Hostname()
	}
	return func(text string) string {
		if text == "" {
			return ""
		}
		const mask = "[redacted]"
		text = logPayload.ReplaceAllString(text, mask)
		text = logURL.ReplaceAllString(text, mask)
		text = logSensitiveField.ReplaceAllString(text, mask)
		text = logCredential.ReplaceAllString(text, mask)
		for _, value := range []string{key, host} {
			if value != "" {
				text = strings.ReplaceAll(text, value, mask)
			}
		}
		return text
	}
}
