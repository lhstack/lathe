package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"lathe/internal/agent"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
)

// 从实际构造模型的配置提取诊断字段。地址、密钥、消息与响应原文都不得进入请求日志。
// 在模型真正执行时记录请求，避免在前置压缩失败时把主模型初始化误记成请求。
func (s *Service) trackRequests(policy *provider.RetryPolicy, entry *reqlog.Entry, creds provider.Credentials) {
	stream := !creds.NonStreaming
	entry.Phase = "request"
	entry.Protocol, entry.Model, entry.Stream = creds.Protocol, creds.ModelName, &stream
	entry.ConfiguredMaxTokens, entry.MaxTokens = creds.MaxOutputTokens, creds.OutputBudget()
	policy.OnAttempt = func(attempt int) {
		entry.Attempt = attempt
		s.recorder.Write(*entry)
	}
	onRetry := policy.OnRetry
	policy.OnRetry = func(attempt, max int, err error, delay time.Duration) {
		retry := *entry
		retry.Phase, retry.Err = "retry", requestErrorCode(err)
		s.recorder.Write(retry)
		onRetry(attempt, max, err, delay)
	}
}

func (s *Service) logSummaryResult(entry reqlog.Entry, err error) {
	entry.Phase = "after"
	if err != nil {
		entry.Phase = "failed"
		if errors.Is(err, context.Canceled) {
			entry.Phase = "canceled"
		}
		entry.Err = requestErrorCode(err)
	}
	s.recorder.Write(entry)
}

// 摘要被截断和网关拒绝预算需要不同的处理，后者不能建议盲目调高上限。
func modelErrorHint(err error) string {
	if errors.Is(err, agent.ErrSummaryTooLong) {
		return agent.ErrSummaryTooLong.Error()
	}
	if errors.Is(err, agent.ErrSummaryOutputLimit) {
		return agent.ErrSummaryOutputLimit.Error()
	}
	if errors.Is(err, provider.ErrResponsesOutputLimit) {
		return "模型达到输出上限（max_output_tokens），推理和正文共用额度。请降低推理级别或调高模型的最大输出"
	}
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || (apiErr.StatusCode != 400 && apiErr.StatusCode != 422) {
		return ""
	}
	switch requestErrorCategory(apiErr) {
	case "max_tokens":
		return fmt.Sprintf("Anthropic 接口拒绝了 max_tokens（HTTP %d），请核对模型的最大输出和可用上下文长度", apiErr.StatusCode)
	case "budget_tokens", "thinking", "output_config":
		return fmt.Sprintf("Anthropic 接口拒绝了推理参数（HTTP %d），请检查模型支持的推理档位，或将推理级别设为关闭", apiErr.StatusCode)
	}
	return ""
}

// SDK 错误可能回显整个响应体或带凭据的 URL。仅保留已知的错误类别和状态码。
func requestErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, agent.ErrSummaryTooLong):
		return "summary_too_long"
	case errors.Is(err, agent.ErrSummaryOutputLimit):
		return "stop_reason=max_tokens"
	case errors.Is(err, provider.ErrResponsesOutputLimit):
		return "max_output_tokens"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("http_%d %s", apiErr.StatusCode, requestErrorCategory(apiErr))
	}
	return requestErrorCategory(err)
}

func requestErrorCategory(err error) string {
	text := strings.ToLower(err.Error())
	for _, code := range []string{
		"max_tokens", "budget_tokens", "output_config", "thinking", "tool_use_id", "tool_result", "web_search",
		"invalid_request_error", "upstream_http2_stream_error", "rate_limit_error", "authentication_error",
		"overloaded_error", "timeout", "connection refused",
	} {
		if strings.Contains(text, code) {
			return code
		}
	}
	return "request_failed"
}
