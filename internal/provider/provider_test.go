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

// 两种调用模式都优先用模型登记的预算；只有 Anthropic 还受上下文窗口保护。
func TestOutputBudgetByProtocol(t *testing.T) {
	cases := []struct {
		protocol string
		window   int
		maxOut   int
		want     int
	}{
		{config.ProtocolAnthropic, 0, 0, 32768},
		{config.ProtocolAnthropic, -1, 0, 32768},
		{config.ProtocolAnthropic, 2000, 0, 2000},
		{config.ProtocolAnthropic, 32768, 0, 32768},
		{config.ProtocolAnthropic, 200000, -5, 32768},
		{config.ProtocolAnthropic, 200000, 65536, 65536},
		{config.ProtocolAnthropic, 4000, 32000, 4000},
		{config.ProtocolAnthropic, 200000, 2000, 2000},
		{config.ProtocolGemini, 16000, 0, 32768},
		{config.ProtocolGemini, 200000, 65536, 65536},
		{config.ProtocolOpenAIChat, 200000, 0, 0},
		{config.ProtocolOpenAIResponses, 200000, 0, 0},
	}
	for _, item := range cases {
		for _, sync := range []bool{false, true} {
			c := Credentials{Protocol: item.protocol, ContextWindow: item.window, MaxOutputTokens: item.maxOut, NonStreaming: sync}
			if got := c.OutputBudget(); got != item.want {
				t.Errorf("%s window=%d configured=%d sync=%t: got %d, want %d", item.protocol, item.window, item.maxOut, sync, got, item.want)
			}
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
		Protocol:     "unsupported",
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
