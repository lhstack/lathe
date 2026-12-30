package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// newTestApp 构造一个不触碰 Wails 运行时的绑定层。
//
// 供应商与会话相关的绑定方法不推送事件，因此可以在纯 Go 测试里直接验证。
func newTestApp(t *testing.T) (*App, *store.Store) {
	t.Helper()
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	cfg := &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir(), DeviceIDPath: filepath.Join(t.TempDir(), ".lathe-device-id")}
	app := NewApp(cfg, st)
	app.ctx = ctx
	app.AttachService(chat.NewService(st, app, cfg))
	return app, st
}

// TestCreateMockProviderRegistersBuiltinModels 验证界面上的「添加离线 Mock 供应商」链路。
func TestCreateMockProviderRegistersBuiltinModels(t *testing.T) {
	app, st := newTestApp(t)

	// 前端的 mock 入口就是用空 apiKey 调用 CreateProvider。
	view, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatalf("create mock provider: %v", err)
	}
	if view.Responses.InstructionMode != config.InstructionNative {
		t.Fatal("offline mock must keep native instructions")
	}
	if view.HasAPIKey {
		t.Fatal("mock provider should not report an API key")
	}
	if len(view.Models) != len(mockmodel.Names()) {
		t.Fatalf("models = %+v, want %v", view.Models, mockmodel.Names())
	}

	ids, err := app.TestProvider(view.ID)
	if err != nil {
		t.Fatalf("test mock provider: %v", err)
	}
	if strings.Join(ids, ",") != strings.Join(mockmodel.Names(), ",") {
		t.Fatalf("probe ids = %v, want %v", ids, mockmodel.Names())
	}

	// 建会话时应自动绑定 mock 供应商与第一个模型。
	session, err := app.CreateSession("", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if session.ProviderID != view.ID {
		t.Fatalf("session provider = %q, want %q", session.ProviderID, view.ID)
	}
	stored, err := st.GetModel(context.Background(), session.ModelID)
	if err != nil {
		t.Fatalf("get model: %v", err)
	}
	if stored.Name != mockmodel.Name {
		t.Fatalf("session model = %q, want %q", stored.Name, mockmodel.Name)
	}
}

func TestDeleteModelsValidatesSelection(t *testing.T) {
	app, _ := newTestApp(t)
	view, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatal(err)
	}
	id := view.Models[0].ID
	for _, ids := range [][]string{nil, {id, " "}, {id, id}, {id, "missing"}} {
		if err := app.DeleteModels(view.ID, ids); err == nil {
			t.Fatalf("accepted invalid selection %v", ids)
		}
	}
	if err := app.DeleteModels("", []string{id}); err == nil {
		t.Fatal("accepted empty provider ID")
	}
	if err := app.DeleteModels(view.ID, []string{id, view.Models[1].ID}); err != nil {
		t.Fatal(err)
	}
	providers, err := app.ListProviders()
	if err != nil || len(providers) != 1 || len(providers[0].Models) != len(view.Models)-2 {
		t.Fatalf("after batch deletion: %+v, %v", providers, err)
	}
}

// TestCreateProviderStillRequiresAPIKey 验证普通供应商不会被放宽校验。
func TestCreateProviderStillRequiresAPIKey(t *testing.T) {
	app, _ := newTestApp(t)

	if _, err := app.CreateProvider("openai", "", "", "", config.ProtocolOpenAIChat); err == nil {
		t.Fatal("provider without api key should be rejected")
	} else if !strings.Contains(err.Error(), "api key is required") {
		t.Fatalf("err = %v, want api key is required", err)
	}
}

// TestCreateProviderRejectsUnknownProtocol 验证协议是白名单，不静默回落。
func TestCreateProviderRejectsUnknownProtocol(t *testing.T) {
	app, _ := newTestApp(t)

	if _, err := app.CreateProvider("openai", "", "sk-test", "", "unsupported"); err == nil {
		t.Fatal("unknown protocol should be rejected")
	} else if !strings.Contains(err.Error(), "不支持的协议") {
		t.Fatalf("err = %v, want unknown protocol error", err)
	}
}

// TestCreateAnthropicProviderUsesAnthropicDefaults 验证 Anthropic 供应商落到 Anthropic 默认值，
// 而不是沿用 OpenAI 的端点（那个端点对 Anthropic 协议不可用）。
func TestCreateAnthropicProviderUsesAnthropicDefaults(t *testing.T) {
	app, _ := newTestApp(t)

	view, err := app.CreateProvider("anthropic", "", "sk-ant-test", "", config.ProtocolAnthropic)
	if err != nil {
		t.Fatalf("create anthropic provider: %v", err)
	}
	if view.Protocol != config.ProtocolAnthropic {
		t.Fatalf("protocol = %q, want %q", view.Protocol, config.ProtocolAnthropic)
	}
	if view.BaseURL != config.DefaultAnthropicBaseURL {
		t.Fatalf("base url = %q, want %q", view.BaseURL, config.DefaultAnthropicBaseURL)
	}
	// 不再自动落默认模型：建完就是一个空供应商，模型由用户显式添加。
	if len(view.Models) != 0 {
		t.Fatalf("models = %+v, want 空（不自动添加默认模型）", view.Models)
	}
}

func TestNewProtocolDefaults(t *testing.T) {
	app, _ := newTestApp(t)
	for protocol, base := range map[string]string{
		config.ProtocolGemini:          config.DefaultGeminiBaseURL,
		config.ProtocolOpenAIResponses: config.DefaultBaseURL,
	} {
		view, err := app.CreateProvider(protocol, "", "sk-test", "custom", protocol)
		if err != nil {
			t.Fatal(err)
		}
		if view.BaseURL != base || view.Protocol != protocol || len(view.Models) != 1 || view.Models[0].Reasoning != "" {
			t.Fatalf("unexpected %s defaults: %+v", protocol, view)
		}
	}
}

// TestCreateProviderWithoutModelLeavesEmpty 验证新建供应商不会自动落 gpt-4o-mini。
//
// 默认名只是当年的约定，用户既看不到也不一定用得上，落到库里还得手动删。
// 零模型供应商是合法状态：新建会话时会提示去添加模型，而不是拿到一个意外条目。
func TestCreateProviderWithoutModelLeavesEmpty(t *testing.T) {
	app, _ := newTestApp(t)

	view, err := app.CreateProvider("openai", "", "sk-test", "", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if len(view.Models) != 0 {
		t.Fatalf("models = %+v, want 空", view.Models)
	}

	// 显式传入的模型名仍然要登记，保留“建供应商同时建首个模型”的能力。
	explicit, err := app.CreateProvider("openai-2", "", "sk-test", "gpt-4.1", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatalf("create provider with explicit model: %v", err)
	}
	if len(explicit.Models) != 1 || explicit.Models[0].Name != "gpt-4.1" {
		t.Fatalf("models = %+v, want [gpt-4.1]", explicit.Models)
	}
}

// TestLegacyProviderTreatedAsOpenAI 验证旧库的空协议仍按 OpenAI 兼容处理。
func TestLegacyProviderTreatedAsOpenAI(t *testing.T) {
	app, st := newTestApp(t)

	created, err := st.CreateProvider(context.Background(), store.Provider{
		ID: "legacy", Name: "legacy", BaseURL: config.DefaultBaseURL, APIKey: "sk-legacy",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	views, err := app.ListProviders()
	if err != nil {
		t.Fatalf("list providers: %v", err)
	}
	for _, item := range views {
		if item.ID != created.ID {
			continue
		}
		if item.Protocol != config.ProtocolOpenAIChat {
			t.Fatalf("protocol = %q, want %q", item.Protocol, config.ProtocolOpenAIChat)
		}
		return
	}
	t.Fatalf("provider %q not listed", created.ID)
}

// TestAnthropicRejectsMinimalReasoning 验证 minimal 在 Anthropic 下直接报错，不做静默映射。
func TestAnthropicRejectsMinimalReasoning(t *testing.T) {
	app, _ := newTestApp(t)

	// 供应商建完是空模型列表，模型靠显式添加；这里只关心协议对推理档位的校验。
	view, err := app.CreateProvider("anthropic", "", "sk-ant-test", config.DefaultAnthropicModelName, config.ProtocolAnthropic)
	if err != nil {
		t.Fatalf("create anthropic provider: %v", err)
	}
	model := view.Models[0]

	if err := app.UpdateModel(model.ID, "", 0, 0, config.ReasoningMinimal, []string{"text"}); err == nil {
		t.Fatal("minimal should be rejected for anthropic")
	}
	// xhigh 是 Anthropic 独有档位，必须能落库。
	if err := app.UpdateModel(model.ID, "", 0, 0, config.ReasoningXHigh, []string{"text"}); err != nil {
		t.Fatalf("update model with xhigh: %v", err)
	}
}

// TestAnthropicRejectsMinimalSessionReasoning 验证会话切档同样按协议拦下。
func TestAnthropicRejectsMinimalSessionReasoning(t *testing.T) {
	app, _ := newTestApp(t)

	view, err := app.CreateProvider("anthropic", "", "sk-ant-test", config.DefaultAnthropicModelName, config.ProtocolAnthropic)
	if err != nil {
		t.Fatalf("create anthropic provider: %v", err)
	}
	session, err := app.CreateSession("", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := app.SetSessionModel(session.ID, view.ID, view.Models[0].ID, config.ReasoningMinimal); err == nil {
		t.Fatal("minimal should be rejected for anthropic session")
	}
	if err := app.SetSessionModel(session.ID, view.ID, view.Models[0].ID, config.ReasoningMax); err != nil {
		t.Fatalf("set session model with max: %v", err)
	}
}
