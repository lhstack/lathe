package chat

import (
	"context"
	"sync"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

// payloadEmitter 记录事件名与载荷，用于验证字段确实透传。
type payloadEmitter struct {
	mu       sync.Mutex
	names    []string
	payloads []any
}

func (p *payloadEmitter) Emit(name string, payload any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.names = append(p.names, name)
	p.payloads = append(p.payloads, payload)
}

// userPayloads 返回全部 agent:user 载荷，便于断言字段。
func (p *payloadEmitter) userPayloads() []events.User {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []events.User
	for index, name := range p.names {
		if name != events.NameAgentUser {
			continue
		}
		if payload, ok := p.payloads[index].(events.User); ok {
			out = append(out, payload)
		}
	}
	return out
}

// TestPersistAndStartCarriesLocalID 验证前端占位 id 会原样随 agent:user 回传。
//
// 引导插队会把消息排到队头，落库顺序与发送顺序不一致；
// 如果只靠到达顺序配对，前端会把真实 id/seq 贴到错的用户气泡上
// （表现为「这条消息还没落库，暂时不能删除」或删错一轮）。
//
// 这里只走「落库 + 发回执」这一段，不装配 Agent：真正跑一轮需要供应商的
// 普通实例，与本用例要验证的字段透传无关。
func TestPersistAndStartCarriesLocalID(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if _, err := st.CreateProvider(ctx, store.Provider{
		ID: "p1", Name: "test", BaseURL: config.DefaultBaseURL, APIKey: "test-key",
	}); err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m1", ProviderID: "p1", Name: config.DefaultModelName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	session, err := st.CreateSession(ctx, store.Session{
		ID: "s1", Title: "测试", ProviderID: "p1", ModelID: model.ID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	emitter := &payloadEmitter{}
	service := NewService(st, emitter, &config.Config{DataDir: t.TempDir()})

	if err := service.SendTracked(ctx, "s1", "带占位 id 的消息", "", "user-123", nil, true); err != nil {
		t.Fatalf("SendTracked error = %v", err)
	}

	// 引导会先打断当前回合；此处没有在跑的回合，于是直接落库并返回。
	payloads := emitter.userPayloads()
	if len(payloads) == 0 {
		t.Fatalf("emitted %v, want %s", emitter.names, events.NameAgentUser)
	}
	got := payloads[0]
	if got.LocalID != "user-123" {
		t.Fatalf("LocalID = %q, want user-123", got.LocalID)
	}
	if got.MessageID == "" || got.Seq <= 0 {
		t.Fatalf("MessageID = %q, Seq = %d, want 落库后的真实 id 与序号", got.MessageID, got.Seq)
	}

	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].ID != got.MessageID {
		t.Fatalf("persisted = %+v, want 与回执一致的那一条", messages)
	}

	// persistAndStart 会启动后台回合：它要真去请求模型，测试里没有可用 Key，
	// 因此这里在验完回执后主动取消该回合，不等待它自然结束。
	service.Stop(session.ID)
	deadline := time.Now().Add(20 * time.Second)
	for service.IsRunning(session.ID) {
		if time.Now().After(deadline) {
			t.Fatal("后台回合未在超时内结束")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
