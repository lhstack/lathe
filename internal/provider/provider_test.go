package provider

import (
	"context"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

// storeProvider 构造一个用于 FromStore 的供应商。
func storeProvider(name, protocol string) store.Provider {
	return store.Provider{
		ID:       name,
		Name:     name,
		BaseURL:  config.DefaultBaseURL,
		APIKey:   "sk-test",
		Protocol: protocol,
	}
}

// storeModel 构造一个用于 FromStore 的模型。
func storeModel(reasoning string) store.Model {
	return store.Model{
		ID:         "m1",
		ProviderID: "p",
		Name:       config.DefaultModelName,
		Reasoning:  reasoning,
	}
}

// TestAnthropicThinkingConfigDisabled 验证空值与 none 都是 thinking=disabled。
//
// 空值代表「跟随默认」，默认必须是不思考，否则用户在菜单里选中的档位和
// 实际生效的档位对不上。
func TestAnthropicThinkingConfigDisabled(t *testing.T) {
	for _, level := range []string{"", config.ReasoningNone} {
		got := anthropicThinkingConfig(level)
		if got == nil || got.OfDisabled == nil {
			t.Fatalf("level %q: want OfDisabled, got %+v", level, got)
		}
		if got.OfAdaptive != nil {
			t.Fatalf("level %q: want no adaptive", level)
		}
	}
}

// TestAnthropicThinkingConfigAdaptive 验证其余档位都开 adaptive。
func TestAnthropicThinkingConfigAdaptive(t *testing.T) {
	for _, level := range []string{
		config.ReasoningLow, config.ReasoningMedium,
		config.ReasoningHigh, config.ReasoningXHigh, config.ReasoningMax,
	} {
		got := anthropicThinkingConfig(level)
		if got == nil || got.OfAdaptive == nil {
			t.Fatalf("level %q: want OfAdaptive, got %+v", level, got)
		}
		if got.OfDisabled != nil {
			t.Fatalf("level %q: want no disabled", level)
		}
	}
}

// TestAnthropicMaxTokensClampsToContextWindow 验证 max_tokens 的取值顺序：
// 模型登记的预算优先，未登记时回落保守默认值，两者都要用窗口封顶。
func TestAnthropicMaxTokensClampsToContextWindow(t *testing.T) {
	cases := []struct {
		window int
		maxOut int
		// nonStream 模拟压缩摘要那条非流式路径。
		nonStream bool
		want      int
	}{
		{window: 0, want: anthropicMaxOutputTokens},
		{window: -1, want: anthropicMaxOutputTokens},
		{window: 2000, want: 2000},
		{window: anthropicMaxOutputTokens, want: anthropicMaxOutputTokens},
		{window: 200000, want: anthropicMaxOutputTokens},
		// 登记了更大的预算就真的用上去：长思考的模型需要它。
		{window: 200000, maxOut: 32000, want: 32000},
		{window: 200000, maxOut: 65536, want: 65536},
		// 预算超过窗口时用窗口封顶，否则服务端 400。
		{window: 4000, maxOut: 32000, want: 4000},
		// 预算为 0 与负数同义：不指定。
		{window: 200000, maxOut: -5, want: anthropicMaxOutputTokens},
		// 非流式（压缩摘要）必须夹回保守上限：Anthropic SDK 会对非流式请求
		// 按 max_tokens 估算耗时，超了直接拒绝发送。
		{window: 200000, maxOut: 65536, nonStream: true, want: anthropicMaxOutputTokens},
		{window: 200000, maxOut: 2000, nonStream: true, want: 2000},
	}
	for _, item := range cases {
		if got := anthropicMaxTokensFor(item.window, item.maxOut, item.nonStream); got != item.want {
			t.Fatalf("anthropicMaxTokensFor(%d, %d, %t) = %d, want %d",
				item.window, item.maxOut, item.nonStream, got, item.want)
		}
	}
}

// TestNewChatModelRejectsMinimalForAnthropic 验证 minimal 在 Anthropic 下直接报错。
//
// 不做静默映射成 low：用户选了 minimal 却收到 low 的行为，无法从界面察觉。
func TestNewChatModelRejectsMinimalForAnthropic(t *testing.T) {
	_, err := NewChatModel(context.Background(), Credentials{
		ProviderName: "anthropic",
		BaseURL:      config.DefaultAnthropicBaseURL,
		APIKey:       "sk-ant-test",
		ModelName:    config.DefaultAnthropicModelName,
		Reasoning:    config.ReasoningMinimal,
		Protocol:     config.ProtocolAnthropic,
	})
	if err == nil {
		t.Fatal("minimal should be rejected for anthropic")
	}
	if !strings.Contains(err.Error(), config.ReasoningMinimal) {
		t.Fatalf("err = %v, want it to mention the rejected level", err)
	}
}

// TestNewChatModelRejectsUnknownProtocol 验证未知协议不会被当成 OpenAI 兼容处理。
func TestNewChatModelRejectsUnknownProtocol(t *testing.T) {
	_, err := NewChatModel(context.Background(), Credentials{
		ProviderName: "gw",
		BaseURL:      config.DefaultBaseURL,
		APIKey:       "sk-test",
		ModelName:    config.DefaultModelName,
		Protocol:     "openai-responses",
	})
	if err == nil {
		t.Fatal("unknown protocol should be rejected")
	}
	if !strings.Contains(err.Error(), "unknown protocol") {
		t.Fatalf("err = %v, want unknown protocol", err)
	}
}

// TestFromStoreCarriesProtocol 验证协议与推理级别都能从存储结构带出来。
func TestFromStoreCarriesProtocol(t *testing.T) {
	got := FromStore(
		storeProvider("anthropic", config.ProtocolAnthropic),
		storeModel(config.ReasoningXHigh),
		"",
	)
	if got.Protocol != config.ProtocolAnthropic {
		t.Fatalf("protocol = %q, want %q", got.Protocol, config.ProtocolAnthropic)
	}
	if got.Reasoning != config.ReasoningXHigh {
		t.Fatalf("reasoning = %q, want %q", got.Reasoning, config.ReasoningXHigh)
	}

	// 空协议必须归一成 OpenAI chat，而不是空串流到构造分支里。
	if got := FromStore(storeProvider("legacy", ""), storeModel(""), ""); got.Protocol != config.ProtocolOpenAIChat {
		t.Fatalf("protocol = %q, want %q", got.Protocol, config.ProtocolOpenAIChat)
	}

	// 显式传入的 reasoning 覆盖模型上的默认值。
	if got := FromStore(storeProvider("p", ""), storeModel(config.ReasoningHigh), config.ReasoningLow); got.Reasoning != config.ReasoningLow {
		t.Fatalf("reasoning = %q, want %q", got.Reasoning, config.ReasoningLow)
	}
}
