package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
)

// 独立于主回合。一次润色可有两个请求（原生、函数），每个请求单独计重试。
// 同步 Generate 依次执行观察回调；不持有输入、输出、附件或 SDK 错误。
type polishTrace struct {
	log     *reqlog.Logger
	entry   reqlog.DiagnosticEntry
	started time.Time
}

func newPolishTrace(log *reqlog.Logger) *polishTrace {
	return &polishTrace{log: log, started: time.Now(), entry: reqlog.DiagnosticEntry{
		Kind: "polish", Stage: "input", OperationID: uuid.NewString(),
	}}
}

func (t *polishTrace) setProtocol(protocol string) {
	if !config.IsValidProtocol(protocol) {
		protocol = "unknown"
	}
	t.entry.Protocol = protocol
}

func (t *polishTrace) beginRequest(function bool) {
	t.entry.Stage, t.entry.OutputMode = "preflight", "json_schema"
	if function {
		t.entry.OutputMode = polishFunction
	}
	t.entry.RequestID = uuid.NewString()
	t.entry.Attempt, t.entry.HTTPStatus = 0, 0
}

// 专用回调不调用 requestTrace.withError：网关报错可能回显整段草稿。
func (t *polishTrace) observe(policy *provider.RetryPolicy) {
	t.entry.Stage = "generate"
	policy.RequestID = t.entry.RequestID
	policy.Observe = func(attempt int, _ []*schema.Message, _ []*schema.ToolInfo) func(provider.AttemptUsage, error) {
		t.entry.Attempt, t.entry.HTTPStatus = attempt, 0
		t.entry.ResponseBytes, t.entry.FinishReason = nil, ""
		t.record("request", "started", nil, 0)
		start := time.Now()
		return func(usage provider.AttemptUsage, err error) {
			t.entry.HTTPStatus = usage.HTTPStatus
			t.entry.ResponseBytes, t.entry.FinishReason = usage.ResponseBytes, usage.FinishReason
			if errors.Is(err, provider.ErrResponsesOutputLimit) {
				t.entry.FinishReason = "max_output_tokens"
			}
			t.record("result", "", err, time.Since(start))
		}
	}
	policy.OnRetry = func(_, _ int, err error, _ time.Duration) {
		t.record("retry", "scheduled", err, 0)
	}
}

func (t *polishTrace) validate(out *schema.Message, function bool) ([]string, error) {
	t.entry.Stage = "validation"
	start := time.Now()
	result, err := polishResult(out, function)
	var invalid invalidPolish
	if errors.As(err, &invalid) {
		t.entry.JSONErrorOffset = invalid.offset
	}
	t.record("validate", "", err, time.Since(start))
	return result, err
}

func (t *polishTrace) finish(err error) {
	t.record("finish", "", err, time.Since(t.started))
}

func (t *polishTrace) record(phase, outcome string, err error, elapsed time.Duration) {
	e := t.entry
	e.Phase, e.DurationMs = phase, elapsed.Milliseconds()
	if outcome == "" {
		switch {
		case err == nil:
			outcome = "success"
		case errors.Is(err, context.Canceled):
			outcome = "cancelled"
		default:
			outcome = "failed"
		}
	}
	e.Outcome = outcome
	e.ErrorCode = polishErrorCode(e, err)
	t.log.WriteDiagnostic(e)
}

// 分类只取代码中的常量或实际状态码，不写入上游错误文本。
func polishErrorCode(e reqlog.DiagnosticEntry, err error) string {
	var invalid invalidPolish
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errPolishWindow):
		return "context_window_exceeded"
	case errors.As(err, &invalid):
		return invalid.code
	case errors.Is(err, provider.ErrOutputLimit):
		return "output_limit"
	case errors.Is(err, errPolishRefused):
		return "output_refused"
	case e.Stage != "generate":
		return e.Stage + "_failed"
	case provider.OutputSchemaUnsupported(err):
		return "unsupported_output_schema"
	case e.HTTPStatus >= 400:
		return fmt.Sprintf("http_%d", e.HTTPStatus)
	default:
		return diagnosticErrorCode(err)
	}
}
