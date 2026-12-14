package chat

import (
	"context"
	"testing"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// TestToolCallsPersistedBeforeApproval 验证「审批挂起期间历史里已经有工具调用」。
//
// 这是「审批出现 → 切会话 → 切回来工具记录不见」的根因测试。
//
// 前端重挂载时按库里的消息重建气泡：助手消息的 tool_calls 是工具卡片的
// **唯一**来源。若它在审批挂起期间还没落库，重挂载就只能画出一轮
// 「正在生成…」的空气泡，卡片要等审批结束、tool 消息落库后才冒出来。
// 用户看到的现象正是「切回来那一轮的工具记录不见了」。
func TestToolCallsPersistedBeforeApproval(t *testing.T) {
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
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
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

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	// 等到审批事件：此刻回合挂在审批上，工具还没执行。
	payload := bus.waitFor(t, events.NameAgentApproval)
	if _, ok := payload.(events.Approval); !ok {
		t.Fatalf("approval payload = %T", payload)
	}

	// 关键断言：审批挂起期间，库里必须已经能重建出这次工具调用。
	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var found *store.Message
	for index := range msgs {
		if len(msgs[index].ToolCalls) > 0 {
			found = &msgs[index]
			break
		}
	}
	if found == nil {
		for _, m := range msgs {
			t.Logf("  seq=%d role=%s content=%q toolCalls=%d", m.Seq, m.Role, m.Content, len(m.ToolCalls))
		}
		t.Fatal("审批挂起期间库里没有带 tool_calls 的助手消息：切会话回来工具卡片必然消失")
	}
	if found.Role != "assistant" {
		t.Fatalf("tool_calls 所在消息的 role = %q, want assistant", found.Role)
	}
	if found.ToolCalls[0].ID == "" || found.ToolCalls[0].Name == "" {
		t.Fatalf("tool_call = %+v，id 与 name 都必须落库", found.ToolCalls[0])
	}
}
