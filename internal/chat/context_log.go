package chat

import (
	"context"
	"errors"
	"time"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
	"lathe/internal/store"
)

func (s *Service) logContextRange(id, phase, purpose string, state store.SessionSummary) {
	s.recorder.WriteContext(reqlog.ContextEntry{
		SessionID: id, Phase: phase, Purpose: purpose,
		Range: &reqlog.ContextRange{SummarizedUntil: state.SummarizedUntil, CoveredUntil: state.CoveredUntil(), SummaryBytes: len(state.Summary)},
	})
}

func (s *Service) observeContext(trace *requestTrace, stream bool) provider.ObserveAttempt {
	if !s.recorder.Enabled() {
		return nil
	}
	id, protocol, purpose := trace.SessionID, trace.Protocol, trace.Detail
	if !config.IsValidProtocol(protocol) {
		protocol = "unknown"
	}
	return func(attempt int, messages []*schema.Message, tools []*schema.ToolInfo) func(provider.AttemptUsage, error) {
		// 交给工具流后，回调可能迟于下一次尝试。只保留这次请求的元数据。
		request := trace.Entry
		started := time.Now()
		entry := reqlog.ContextEntry{SessionID: id, Phase: "request", Purpose: purpose, Protocol: config.Protocol(protocol),
			RequestID: request.RequestID, Attempt: attempt, Stream: &stream}
		estimated, base, toolBytes := agent.EstimateRequest(messages, tools, purpose != "chat")
		entry.Estimate = &reqlog.ContextEstimate{BaseTokens: base, Estimated: estimated, Messages: len(messages)}
		entry.Input = contextInput(messages, tools)
		entry.Input.ToolDefinitionBytes = toolBytes
		s.recorder.WriteContext(entry)
		entry.Input, entry.Estimate = nil, nil
		return func(u provider.AttemptUsage, err error) {
			s.logRequestDiagnostic(request, "model", "result", "", err, time.Since(started))
			entry.Phase, entry.Outcome = "result", "ok"
			if errors.Is(err, context.Canceled) {
				entry.Outcome = "canceled"
			} else if err != nil {
				entry.Outcome = "failed"
			}
			entry.Usage = &reqlog.ContextUsage{Reported: u.Reported, PromptTokens: u.Prompt, CompletionTokens: u.Completion,
				CachedReported: u.CachedReported, CacheWriteReported: u.WriteReported,
				TotalTokens: u.Total, CachedTokens: u.Cached, CacheWriteTokens: u.CacheWrite, ReasoningTokens: u.Reasoning}
			if n := u.NativeOutput; n != nil {
				entry.NativeOutput = &reqlog.NativeOutput{Messages: n.Messages, WebItems: n.WebItems, ReadItems: n.ReadItems,
					TextBytes: n.TextBytes, SupplementBytes: n.SupplementBytes, EndsWithMessage: n.EndsWithMessage}
			}
			s.recorder.WriteContext(entry)
		}
	}
}

// 只经过内存取长度，特别是持久化推理、签名、工具参数和媒体，绝不序列化整条消息。
func contextInput(messages []*schema.Message, tools []*schema.ToolInfo) *reqlog.ContextInput {
	stats := reqlog.ContextInput{ToolDefinitions: len(tools)}
	for _, tool := range tools {
		if tool != nil {
			stats.FunctionTools = append(stats.FunctionTools, tool.Name)
		}
	}
	addReplay := func(records []store.ResponseReasoningItem) {
		stats.ReplayItems += len(records)
		for _, record := range records {
			stats.ReplayPayloadBytes += len(record.Encrypted) + len(record.DeepSeekPayload)
		}
	}
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		size := len(msg.Content)
		stats.ReasoningBytes += len(msg.ReasoningContent)
		for _, part := range msg.UserInputMultiContent {
			if part.Type != schema.ChatMessagePartTypeText {
				stats.MediaParts++
			}
			size += len(part.Text)
		}
		for _, part := range msg.MultiContent {
			if part.Type != schema.ChatMessagePartTypeText {
				stats.MediaParts++
			}
			size += len(part.Text)
		}
		for _, part := range msg.AssistantGenMultiContent {
			if part.Reasoning != nil {
				stats.ReasoningBytes += len(part.Reasoning.Text)
			} else if part.Type != schema.ChatMessagePartTypeText {
				stats.MediaParts++
			}
			size += len(part.Text)
		}
		switch msg.Role {
		case schema.System, provider.RoleDeveloper:
			stats.System++
			stats.SystemBytes += size
		case schema.User:
			stats.User++
			stats.UserBytes += size
		case schema.Assistant:
			stats.Assistant++
			stats.AssistantBytes += size
			addReplay(provider.ResponseTail(msg))
			for _, call := range msg.ToolCalls {
				stats.ToolCalls++
				stats.ToolArgumentsBytes += len(call.Function.Arguments)
				if replay := provider.ToolReplay(call.Extra); replay != nil {
					stats.ReplayPayloadBytes += len(replay.GeminiSignature)
					addReplay(replay.Reasoning)
				}
			}
		case schema.Tool:
			stats.Tool++
			stats.ToolResultBytes += size
		}
	}
	return &stats
}
