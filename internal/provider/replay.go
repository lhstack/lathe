package provider

import (
	"github.com/cloudwego/eino-ext/components/model/gemini"

	"lathe/internal/config"
	"lathe/internal/store"
)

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
	case config.ProtocolOpenAIResponses:
		if replay.ResponseItemID != "" || len(replay.Reasoning) > 0 {
			return map[string]any{responseReplayKey: *replay}
		}
	}
	return nil
}
