package provider

import (
	"strings"

	"github.com/tidwall/gjson"
)

// ResponsesEventError 保留流内错误的诊断字段。Error 仍使用原有界面文案，尤其
// WebSocket 不把信封和可能回显的输入传给前端。记录日志前还需对字段脱敏。
type ResponsesEventError struct {
	cause     error
	Event     string
	Status    int
	Type      string
	Code      string
	Param     string
	Message   string
	RequestID string
}

func (e *ResponsesEventError) Error() string { return e.cause.Error() }
func (e *ResponsesEventError) Unwrap() error { return e.cause }

// SSE 可能是平铺的 error、嵌套 error 或 response.failed 的 response.error；
// WebSocket 的 status 和 request_id 则通常在信封外层。不要保留完整信封。
func responseEventError(cause error, event, raw string) error {
	root := gjson.Parse(raw)
	fields := root.Get("response.error")
	if !fields.Exists() {
		fields = root.Get("error")
	}
	if !fields.Exists() {
		fields = root
	}
	e := &ResponsesEventError{cause: cause, Event: event}
	if status := root.Get("status").Int(); status >= 400 && status < 600 {
		e.Status = int(status)
	}
	e.RequestID = strings.Clone(root.Get("request_id").Str)
	if fields.Type == gjson.String {
		e.Message = strings.Clone(fields.Str)
	} else if fields.IsObject() {
		e.Type = strings.Clone(fields.Get("type").Str)
		e.Code = strings.Clone(fields.Get("code").Str)
		e.Param = strings.Clone(fields.Get("param").Str)
		e.Message = strings.Clone(fields.Get("message").Str)
	}
	return e
}
