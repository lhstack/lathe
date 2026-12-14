package chat

import (
	"context"
	"testing"

	"lathe/internal/config"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// TestStreamedAssistantPersistsOneRowPerTurn 验证流式助手消息整条落库、不拆行。
//
// 流结束时立即落库是「审批挂起期间卡片不丢」的修复手段，但它有一个必须守住的边界：
// 一次模型回复只能落一行。若按片段逐块落库，tool_calls 会散在多行里，
// 回放时 ConcatMessages 的配对会失效，界面上同一轮会冒出多个气泡。
func TestStreamedAssistantPersistsOneRowPerTurn(t *testing.T) {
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

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-plan", ProviderID: p.ID, Name: mockmodel.PlanName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "列个计划", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	bus.wait(t)

	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	// 一轮 = 1 条 user + 1 条带 tool_calls 的 assistant + N 条 tool
	//          + 1 条收尾 assistant。
	var withCalls, withoutCalls int
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		if len(m.ToolCalls) > 0 {
			withCalls++
		} else {
			withoutCalls++
		}
	}
	if withCalls != 1 {
		for _, m := range msgs {
			t.Logf("  seq=%d role=%s toolCalls=%d content=%q", m.Seq, m.Role, len(m.ToolCalls), m.Content)
		}
		t.Fatalf("带 tool_calls 的助手消息 = %d 条，want 1 条（拆行会让配对失效）", withCalls)
	}
	// 两次工具调用必须落在同一行的 tool_calls 里，不能各占一行。
	for _, m := range msgs {
		if len(m.ToolCalls) > 1 {
			return
		}
	}
	t.Fatal("并行工具调用的两个 call 应当合并在同一条助手消息里")
}
