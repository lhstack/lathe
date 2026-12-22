package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
)

// 凭据只用于脱敏，不进入可序列化的日志结构。
type requestTrace struct {
	reqlog.Entry
	redact func(string) string
}

var responsesSDKVersion = func() string {
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range build.Deps {
			if dep.Path == "github.com/openai/openai-go/v4" {
				return dep.Version
			}
		}
	}
	return "v4"
}()

func (t *requestTrace) configure(providerID string, creds provider.Credentials) {
	stream := !creds.NonStreaming
	t.ProviderID, t.Reasoning = providerID, creds.Reasoning
	t.Protocol, t.Model, t.Stream = creds.Protocol, creds.ModelName, &stream
	t.ConfiguredMaxTokens, t.MaxTokens = creds.MaxOutputTokens, creds.OutputBudget()
	t.redact = logRedactor(creds.APIKey, creds.BaseURL)
	if config.IsResponsesProtocol(creds.Protocol) {
		transport := creds.Responses.Transport
		if transport == "" {
			transport = config.TransportSSE
		}
		t.Responses = &reqlog.ResponsesConfig{
			SDKVersion: responsesSDKVersion, Transport: transport,
			CacheTTL: creds.Responses.CacheTTL, Diagnostics: creds.Responses.Diagnostics,
		}
	}
}

// 在模型真正执行时记录请求，避免在前置压缩失败时把主模型初始化误记成请求。
func (s *Service) trackRequests(policy *provider.RetryPolicy, entry *requestTrace, providerID string, creds provider.Credentials) {
	entry.configure(providerID, creds)
	entry.Phase = "request"
	policy.Observe = s.observeContext(entry.SessionID, creds.Protocol, entry.Detail, !creds.NonStreaming)
	policy.OnAttempt = func(attempt int) {
		entry.Attempt = attempt
		s.recorder.Write(entry.Entry)
	}
	onRetry := policy.OnRetry
	policy.OnRetry = func(attempt, max int, err error, delay time.Duration) {
		retry := *entry
		retry.Phase = "retry"
		s.recorder.Write(retry.withError(err))
		if onRetry != nil {
			onRetry(attempt, max, err, delay)
		}
	}
}

func (s *Service) logSummaryResult(entry requestTrace, err error) {
	entry.Phase = "after"
	if err != nil {
		entry.Phase = "failed"
		if errors.Is(err, context.Canceled) {
			entry.Phase = "canceled"
		}
	}
	s.recorder.Write(entry.withError(err))
}

// 摘要被截断和网关拒绝预算需要不同的处理，后者不能建议盲目调高上限。
func modelErrorHint(err error) string {
	if errors.Is(err, agent.ErrSummaryOutputLimit) {
		return agent.ErrSummaryOutputLimit.Error()
	}
	if errors.Is(err, provider.ErrResponsesOutputLimit) {
		return "模型达到输出上限（max_output_tokens），推理和正文共用额度。请降低推理级别或调高模型的最大输出"
	}
	if errors.Is(err, provider.ErrResponsesReasoningDeadline) {
		return "本轮持久化推理已达到 24 小时期限（含等待工具的时间）。请发送新消息开始下一轮。"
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

// 保持固定错误分类，便于兼容旧版日志。服务端诊断单独写入 errorDetail。
func requestErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, agent.ErrSummaryOutputLimit):
		return "stop_reason=max_tokens"
	case errors.Is(err, provider.ErrResponsesOutputLimit):
		return "max_output_tokens"
	case errors.Is(err, provider.ErrResponsesReasoningDeadline):
		return "reasoning_deadline_exceeded"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	}
	var responseErr *responses.Error
	if errors.As(err, &responseErr) {
		return fmt.Sprintf("http_%d", responseErr.StatusCode)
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
