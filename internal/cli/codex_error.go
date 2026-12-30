package cli

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// CodexError never retains a protocol frame, URL, credential or arbitrary server
// text. Both Error() (UI) and the request log consume only the safe projection.
type CodexError struct {
	Status                              int
	Event, Type, Code, Param, RequestID string
}

func (e *CodexError) Error() string {
	label := "Codex"
	if e.Event != "error" && e.Event != "turn/completed" {
		label += " " + e.Event
	}
	if e.Status != 0 {
		label += fmt.Sprintf(" HTTP %d", e.Status)
	}
	if e.Param != "" {
		label += " (" + e.Param + ")"
	}
	return label + "：" + e.hint()
}

func (e *CodexError) hint() string {
	switch {
	case e.Status == 401 || e.Type == "unauthorized" || e.Type == "authentication_error" || e.Code == "invalid_api_key":
		return "鉴权失败，请检查当前授权来源和 API Key 或登录状态"
	case e.Status == 403 || e.Type == "permission_denied_error":
		return "访问被拒绝，请检查凭据对当前模型和 Responses 接口的权限"
	case e.Code == "model_not_found":
		return "模型不存在或不可访问，请核对供应商的模型 ID 和访问权限"
	case e.Status == 404 || e.Status == 405:
		return "未找到可用的 Responses 接口或模型，请核对 Base URL 和模型 ID"
	case e.Code == "insufficient_quota" || e.Type == "usageLimitExceeded":
		return "可用额度不足或已达到使用上限，请检查供应商额度"
	case e.Status == 429 || e.Code == "rate_limit_exceeded" || e.Type == "rate_limit_error":
		return "请求受限，请检查供应商限流和可用额度，稍后再试"
	case e.Status >= 500 || e.Type == "internalServerError" || e.Type == "server_error" || e.Type == "serverOverloaded":
		return "上游服务异常，请稍后再试或联系供应商"
	case e.Type == "contextWindowExceeded" || e.Code == "context_length_exceeded":
		return "超过模型上下文限制，请压缩会话或缩短输入"
	case e.Code == "unsupported_parameter" || e.Code == "unsupported_value":
		return "上游不支持该请求参数或取值，请核对模型和 Responses 接口兼容性"
	case e.Status == 400 || e.Status == 422 || e.Type == "badRequest" || e.Type == "invalid_request_error":
		return "请求参数被拒绝，请检查模型、推理档位和 Responses 接口兼容性"
	case e.Status == 408 || e.Code == "timeout":
		return "请求超时，请检查网络或供应商的响应时间"
	case e.Code == "connection_failed" || (e.Status == 0 && e.Type == "httpConnectionFailed"):
		return "连接失败，请核对 Base URL、网络和证书"
	case e.Type == "responseStreamDisconnected" || e.Type == "responseStreamConnectionFailed" || e.Code == "stream_disconnected":
		return "响应流在完成前断开，请检查网络和供应商的 Responses 流式支持"
	case e.Type == "rpcError":
		return "客户端拒绝了调用，请检查模型、客户端版本和工具隔离支持"
	default:
		return "请求失败，客户端未提供可安全展示的具体原因，请检查供应商请求记录"
	}
}

var (
	codexStatus        = regexp.MustCompile(`(?i)^(?:unexpected status |exceeded retry limit, last status: |HTTP )([45][0-9]{2})\b`)
	codexRequestID     = regexp.MustCompile(`(?i)(?:^|, )request id: ([a-z0-9_-]{1,96})(?:[., ]|$)`)
	codexIDFormat      = regexp.MustCompile(`^(?:req[-_][A-Za-z0-9_-]{1,90}|[0-9a-fA-F]{8,64}|[0-9a-fA-F]{8}-[0-9a-fA-F-]{27})$`)
	codexParam         = regexp.MustCompile(`^(?:reasoning(?:\.(?:effort|summary|context|experimental\.persistent(?:\.deadline)?))?|tools(?:\[[0-9]{1,4}\]\.(?:type|name|parameters))?|tool_choice|parallel_tool_calls|model|input|instructions|store|stream|include|text\.format|temperature|max_output_tokens|prompt_cache_key|service_tier|web_search)$`)
	codexRejectedField = regexp.MustCompile(`(?i)^(?:unsupported|unknown|unrecognized) (?:parameter|field|argument)(?: supplied)?\s*[:=]?\s*["'\x60]?([a-z0-9_.\[\]]+)`)
)

// Notifications carry TurnError; RPC rejections carry a numeric code and may
// nest TurnError in data. Some clients put a JSON error envelope in message.
func codexFailure(event string, raw gjson.Result) *CodexError {
	e := &CodexError{Event: event, Type: "other"}
	if code := raw.Get("code"); code.Type == gjson.Number && code.Int() < 0 && code.Int() >= -32768 {
		e.Type, e.Code = "rpcError", fmt.Sprintf("rpc_%d", code.Int())
	}
	info := raw.Get("codexErrorInfo")
	if !info.Exists() {
		info = raw.Get("data.codexErrorInfo")
	}
	kind := info.Str
	if info.IsObject() {
		info.ForEach(func(key, detail gjson.Result) bool {
			kind = key.Str
			e.setStatus(detail.Get("httpStatusCode"))
			return false
		})
	}
	switch kind {
	case "badRequest", "unauthorized", "httpConnectionFailed", "responseTooManyFailedAttempts", "responseStreamDisconnected", "responseStreamConnectionFailed", "contextWindowExceeded", "usageLimitExceeded", "internalServerError", "serverOverloaded":
		e.Type = strings.Clone(kind)
	}
	e.readFields(raw)
	if data := raw.Get("data"); data.IsObject() {
		e.readFields(data)
	}
	for _, field := range []string{"message", "additionalDetails"} {
		v := raw.Get(field)
		if v.IsObject() {
			e.readFields(v)
		} else if v.Type == gjson.String {
			e.readMessage(strings.TrimSpace(v.Str))
		}
	}
	return e
}

func (e *CodexError) setStatus(value gjson.Result) {
	if e.Status == 0 && value.Type == gjson.Number && value.Num == float64(value.Int()) && value.Int() >= 400 && value.Int() <= 599 {
		e.Status = int(value.Int())
	}
}

func (e *CodexError) readFields(v gjson.Result) {
	e.setStatus(v.Get("status"))
	e.setStatus(v.Get("httpStatusCode"))
	e.setRequestID(v.Get("requestId").Str)
	e.setRequestID(v.Get("request_id").Str)
	if inner := v.Get("error"); inner.IsObject() {
		v = inner
		e.setRequestID(v.Get("request_id").Str)
		e.setRequestID(v.Get("requestId").Str)
		e.setStatus(v.Get("status"))
		e.setStatus(v.Get("httpStatusCode"))
	}
	switch kind := v.Get("type").Str; kind {
	case "authentication_error", "permission_denied_error", "invalid_request_error", "rate_limit_error", "server_error", "api_error":
		e.Type = strings.Clone(kind)
	}
	switch code := v.Get("code").Str; code {
	case "invalid_api_key", "model_not_found", "unsupported_parameter", "unsupported_value", "invalid_value", "invalid_request_error", "rate_limit_exceeded", "insufficient_quota", "context_length_exceeded", "server_error", "upstream_error":
		e.Code = strings.Clone(code)
	}
	if param := v.Get("param").Str; codexParam.MatchString(param) {
		e.Param = strings.Clone(param)
	}
	e.classifyReason(strings.TrimSpace(v.Get("message").Str))
}

func (e *CodexError) setRequestID(id string) {
	if e.RequestID == "" && codexIDFormat.MatchString(id) && !strings.Contains(strings.ToLower(id), "sk-") {
		e.RequestID = strings.Clone(id)
	}
}

func (e *CodexError) readMessage(msg string) {
	if strings.HasPrefix(msg, "{") && gjson.Valid(msg) {
		e.readFields(gjson.Parse(msg))
		return
	}
	if match := codexStatus.FindStringSubmatch(msg); match != nil && e.Status == 0 {
		e.Status, _ = strconv.Atoi(match[1])
	}
	if match := codexRequestID.FindStringSubmatch(msg); match != nil {
		e.setRequestID(match[1])
	}
	e.classifyReason(msg)
}

// A gateway may supply only a message. Recognize explicit reasons at the
// beginning, not incidental mentions in a URL, input echo or request dump.
func (e *CodexError) classifyReason(msg string) {
	if msg == "" || (e.Code != "" && e.Code != "invalid_request_error") {
		return
	}
	if match := codexRejectedField.FindStringSubmatch(msg); match != nil {
		field := strings.TrimSuffix(match[1], ".")
		if codexParam.MatchString(field) && (e.Param == "" || e.Param == field) {
			e.Param, e.Code = strings.Clone(field), "unsupported_parameter"
		}
		return
	}
	switch {
	case strings.HasPrefix(msg, "Connection failed:"), strings.HasPrefix(msg, "error sending request"), strings.HasPrefix(msg, "Reconnecting... waiting for network"):
		e.Code = "connection_failed"
	case strings.HasPrefix(msg, "stream disconnected before completion:"):
		e.Code = "stream_disconnected"
	case strings.HasPrefix(msg, "Model not found:"), strings.HasPrefix(msg, "模型不存在"):
		e.Code = "model_not_found"
	case strings.HasPrefix(msg, "Incorrect API key provided"), strings.HasPrefix(msg, "Invalid API key"):
		e.Code = "invalid_api_key"
	case strings.HasPrefix(msg, "Request timed out"), strings.HasPrefix(msg, "Connection timed out"):
		e.Code = "timeout"
	}
}
