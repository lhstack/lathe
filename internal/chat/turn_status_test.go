package chat

import (
	"context"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/store"
)

// TestFailedTurnSurvivesReload 守住「失败的回合能跨重挂载存活」。
//
// 用户实际报障：点停止/失败后卡片显示「已取消/失败」，切走再切回变成「完成」。
// 根因是失败文案只活在内存气泡里——messages 表没有 error 列。
// 这条用例走真实的「落库 → 回填 → 重新读回」链路。
func TestFailedTurnSurvivesReload(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	// 模拟一轮：助手已流式落库（失败文案尚未回填）。
	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("已经生成一半", nil))
	usage := &turnUsage{}
	stored, err := service.flushAssistant(ctx, "s1", turn, usage, false)
	if err != nil {
		t.Fatalf("flush 助手消息: %v", err)
	}
	if stored.ID == "" {
		t.Fatal("应落库一条助手消息")
	}

	// 收尾阶段才知道失败：回填到该轮最后一条助手消息。
	const failure = "上游接口返回 500：内部错误"
	service.markLastAssistantFailed(ctx, "s1", stored, failure)

	// 切会话再切回：前端只会调 ListMessages 重建界面。
	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("应有 1 条消息，got=%d", len(messages))
	}
	if messages[0].Error != failure {
		t.Fatalf("失败文案必须落库，读到 %q，期望 %q", messages[0].Error, failure)
	}
}

// TestStoppedAndFailedAreIndependent 守住两个标记互不覆盖。
//
// 停止是用户意图、失败是上游故障，两者都能出现在同一条消息上，
// 但回放时 turnStatus 让 error 优先。库里必须都存下来，
// 否则一旦某天要区分「被停但未报错」就无从判断。
func TestStoppedAndFailedAreIndependent(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("半截回答", nil))
	stored, err := service.flushAssistant(ctx, "s1", turn, &turnUsage{}, true)
	if err != nil {
		t.Fatalf("flush: %v", err)
	}
	if !stored.Stopped {
		t.Fatal("stopped 应随消息落库")
	}

	service.markLastAssistantFailed(ctx, "s1", stored, "停止后收尾也报错了")

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !messages[0].Stopped {
		t.Fatal("回填失败不能把 stopped 冲掉")
	}
	if messages[0].Error == "" {
		t.Fatal("回填失败后 error 不应为空")
	}
}

// TestMarkLastAssistantFailedFallsBackToStore 守住「拿不到本轮行时就回库里找」。
//
// 空回合（模型一个字都没吐就报错）没有助手行可回填，
// 但只要有历史行，失败仍要标到该轮最后一条上。
func TestMarkLastAssistantFailedFallsBackToStore(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("先是正常的一段", nil))
	if _, err := service.flushAssistant(ctx, "s1", turn, &turnUsage{}, false); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// 传入空的 last，强制走「回库里找最后一条助手消息」的分支。
	got := service.markLastAssistantFailed(ctx, "s1", store.Message{}, "第二轮失败")
	if got.ID == "" {
		t.Fatal("应回填到最后一条助手消息")
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if messages[len(messages)-1].Error != "第二轮失败" {
		t.Fatalf("失败文案未落库: %+v", messages[len(messages)-1])
	}
}

// TestMarkLastAssistantFailedWithoutAssistantRow 守住「没有助手行时不报错」。
func TestMarkLastAssistantFailedWithoutAssistantRow(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 会话里只有用户消息（模型一个字都没吐就失败）。
	if _, err := st.AppendMessage(context.Background(), store.Message{
		ID: "u1", SessionID: "s1", Role: "user", Content: "你好",
	}); err != nil {
		t.Fatalf("append user: %v", err)
	}

	got := service.markLastAssistantFailed(context.Background(), "s1", store.Message{}, "直接失败")
	if got.ID != "" {
		t.Fatalf("没有助手行时不应返回消息，got=%+v", got)
	}
}

// TestMarkLastAssistantFailedStopsAtTurnBoundary 守住「回填不得越到上一轮」。
//
// 空回合（模型一个字都没吐就报错）在这一轮没有助手行，
// 从末尾往前找第一条助手消息会翻到上一轮那条已完成的回答，
// 把它标成「失败」——用户看到的是「刚发的一句话失败，上一条回答也跟着变红」。
func TestMarkLastAssistantFailedStopsAtTurnBoundary(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	// 第一轮：正常的提问 + 回答。
	appendMessage(t, st, "s1", "u1", "user", "第一问")
	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("第一轮的回答", nil))
	first, err := service.flushAssistant(ctx, "s1", turn, &turnUsage{}, false)
	if err != nil {
		t.Fatalf("flush: %v", err)
	}

	// 第二轮：只有提问，模型一个字都没吐就失败。
	appendMessage(t, st, "s1", "u2", "user", "第二问")

	got := service.markLastAssistantFailed(ctx, "s1", store.Message{}, "上游 500")
	if got.ID != "" {
		t.Fatalf("空回合不应回填到上一轮，got=%+v", got)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, msg := range messages {
		if msg.ID == first.ID && msg.Error != "" {
			t.Fatalf("上一轮的回答被误标成失败: %+v", msg)
		}
	}
}

// TestMarkLastAssistantStoppedStopsAtTurnBoundary 守住停止标记同样不越轮。
func TestMarkLastAssistantStoppedStopsAtTurnBoundary(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	appendMessage(t, st, "s1", "u1", "user", "第一问")
	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("第一轮的回答", nil))
	first, err := service.flushAssistant(ctx, "s1", turn, &turnUsage{}, false)
	if err != nil {
		t.Fatalf("flush: %v", err)
	}
	appendMessage(t, st, "s1", "u2", "user", "第二问")

	got := service.markLastAssistantStopped(ctx, "s1")
	if got.ID != "" {
		t.Fatalf("空回合不应回填到上一轮，got=%+v", got)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, msg := range messages {
		if msg.ID == first.ID && msg.Stopped {
			t.Fatalf("上一轮的回答被误标成已停止: %+v", msg)
		}
	}
}

// 即使首个 delta 前就结束，也不能改到上一轮或伪造空助手消息。
func TestEmptyTurnOutcomeSurvivesReload(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)
	appendMessage(t, st, session.ID, "u1", "user", "第一问")
	appendMessage(t, st, session.ID, "a1", "assistant", "第一答")
	user := appendMessage(t, st, session.ID, "u2", "user", "第二问")
	// 在读取历史之前被取消，停止必须是正常结局而非 context canceled。
	runCtx, err := service.claimRun(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	service.Stop(session.ID)
	service.run(runCtx, session, "", "", nil, user, TurnOptions{}, nil)
	service.releaseRun(session.ID)
	page, err := st.ListMessagesPage(ctx, session.ID, 0, 80)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 3 || page.Messages[1].Stopped || !page.Messages[2].Stopped || page.Messages[2].Error != "" {
		t.Fatalf("unexpected stopped turn: %+v", page.Messages)
	}
	if err := st.SetEmptyTurnOutcome(ctx, session.ID, user.Seq, false, false, "请求失败"); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[2].Stopped || rows[2].Error != "请求失败" || rows[1].Error != "" {
		t.Fatalf("unexpected failed turn: %+v", rows)
	}
}
