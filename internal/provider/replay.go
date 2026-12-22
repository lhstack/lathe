package provider

import (
	"github.com/cloudwego/eino-ext/components/model/gemini"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
	"lathe/internal/store"
)

const responseTailKey = "lathe_responses_tail"

// ResponseTail 只取本地管理的持久化推理项，不保留 SDK 的完整响应。
func ResponseTail(msg *schema.Message) []store.ResponseReasoningItem {
	tail, _ := msg.Extra[responseTailKey].([]store.ResponseReasoningItem)
	return tail
}

// RestoreAssistantReplay 不把旧协议的时钟、密文或签名交给其他协议。
func RestoreAssistantReplay(protocol string, msg *schema.Message, row store.Message) {
	if config.IsResponsesProtocol(protocol) && len(row.ResponseTail) > 0 {
		if tail := filterResponseTail(row.ResponseTail, protocol == config.ProtocolDeepSeekResponses); len(tail) > 0 {
			if msg.Extra == nil {
				msg.Extra = make(map[string]any)
			}
			msg.Extra[responseTailKey] = tail
		}
	}
	for i, call := range row.ToolCalls {
		msg.ToolCalls[i].Extra = ReplayExtra(protocol, call.Replay)
	}
}

// ToolReplay 只提取已知协议字段，不复制可能包含大对象的 SDK Extra。
func ToolReplay(extra map[string]any) *store.ToolReplay {
	if sig, ok := gemini.GetThoughtSignatureFromExtra(extra); ok && len(sig) != 0 {
		return &store.ToolReplay{GeminiSignature: sig}
	}
	if replay, ok := extra[responseReplayKey].(store.ToolReplay); ok {
		return &replay
	}
	return nil
}

// ReplayExtra 不把旧协议的签名交给新协议。
func ReplayExtra(protocol string, replay *store.ToolReplay) map[string]any {
	if replay == nil {
		return nil
	}
	switch protocol {
	case config.ProtocolGemini:
		if len(replay.GeminiSignature) > 0 {
			return map[string]any{"gemini_thought_signature": replay.GeminiSignature}
		}
	case config.ProtocolDeepSeekResponses:
		if replay.Protocol == protocol {
			return map[string]any{responseReplayKey: *replay}
		}
	case config.ProtocolOpenAIResponses:
		if replay.Protocol == "" && (replay.ResponseItemID != "" || len(replay.Reasoning) > 0) {
			return map[string]any{responseReplayKey: *replay}
		}
	}
	return nil
}
