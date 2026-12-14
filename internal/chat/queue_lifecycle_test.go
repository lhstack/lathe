package chat

import (
	"context"
	"testing"
	"time"

	"lathe/internal/store"
)

// TestFinishRunDrainsQueueAfterCompact 验证压缩收尾会把排队消息真正发出去。
//
// 这是「压缩期间发消息、压缩完消息不见了」的直接回归：
// 之前 Compact 收尾调 releaseRun（只删登记、不取队头），
// 排队消息于是永久滞留，既不发也不报错。
func TestFinishRunDrainsQueueAfterCompact(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 模拟「压缩正在进行」：占住回合锁。
	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		// 压缩期间用户发来一条：它必须进入队列而不是被丢弃。
		if err := service.SendTracked(ctx, "s1", "压缩期间发的", "", "user-q1", nil, false); err != nil {
			t.Fatalf("send while compacting: %v", err)
		}
		if got := service.PendingMessages("s1"); got != 1 {
			t.Fatalf("pending = %d, want 1", got)
		}
		release()
	}

	// 压缩收尾走的就是 finishRun：队列必须被取空（这里紧接着会启动真实回合，
	// 因此只要断言「已不在队列里」即可，不等待它跑完）。
	service.finishRun("s1", ctx)
	if got := service.PendingMessages("s1"); got != 0 {
		t.Fatalf("pending after finishRun = %d, want 0", got)
	}

	// 被取出的那条应当已经落库成用户消息。
	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "压缩期间发的" {
		t.Fatalf("messages = %+v, want the queued message persisted", messages)
	}

	// 真实回合会去请求模型，测试环境没有 Key：主动收掉。
	service.Stop("s1")
	waitIdleSession(t, service, "s1")
}

// TestSessionsRunInParallel 验证不同会话的消息不会互相排队。
//
// 排队只应发生在「同一会话的第二条消息」上；把并发限制做成全局的
// 会让用户在 B 会话发消息时莫名等待 A 会话跑完。
func TestSessionsRunInParallel(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	if _, err := st.CreateSession(ctx, store.Session{
		ID: "s2", Title: "另一个会话", ProviderID: "p1", ModelID: modelID,
	}); err != nil {
		t.Fatalf("create second session: %v", err)
	}

	// 会话 s1 占着回合。
	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	// s2 必须能立即开始，而不是排进 s1 的队列。
	if err := service.Send(ctx, "s2", "另一个会话的消息", "", nil); err != nil {
		t.Fatalf("send to s2: %v", err)
	}
	if got := service.PendingMessages("s1"); got != 0 {
		t.Fatalf("s1 pending = %d, want 0（消息不该排到别的会话）", got)
	}
	if !service.IsRunning("s2") {
		t.Fatal("s2 应当立即开始执行")
	}

	service.Stop("s2")
	waitIdleSession(t, service, "s2")
}

// TestSteerQueuedReordersQueue 验证「引导」把指定的排队项提到队头。
func TestSteerQueuedReordersQueue(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	if err := service.SendTracked(ctx, "s1", "第一条", "", "user-1", nil, false); err != nil {
		t.Fatalf("queue first: %v", err)
	}
	if err := service.SendTracked(ctx, "s1", "第二条", "", "user-2", nil, false); err != nil {
		t.Fatalf("queue second: %v", err)
	}

	if err := service.SteerQueued(ctx, "s1", "user-2"); err != nil {
		t.Fatalf("steer queued: %v", err)
	}

	items := service.QueuedMessages("s1")
	if len(items) != 2 {
		t.Fatalf("queued = %d, want 2", len(items))
	}
	if items[0].LocalID != "user-2" {
		t.Fatalf("queue head = %q, want user-2", items[0].LocalID)
	}

	// 已不在队列里的 id 必须报错，不能静默成功。
	if err := service.SteerQueued(ctx, "s1", "missing"); err == nil {
		t.Fatal("steer missing id should fail")
	}
}

// TestCancelQueuedRemovesOnlyThatItem 验证取消只影响指定的那一条。
//
// 队列是纯内存态，删错一条就等于把用户的话弄丢了，因此这里把
// 剩下的顺序、条数、以及队头是否被动过都断言上。
func TestCancelQueuedRemovesOnlyThatItem(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	for _, item := range []struct{ id, text string }{
		{"user-1", "第一条"},
		{"user-2", "第二条"},
		{"user-3", "第三条"},
	} {
		if err := service.SendTracked(ctx, "s1", item.text, "", item.id, nil, false); err != nil {
			t.Fatalf("queue %s: %v", item.id, err)
		}
	}

	if err := service.CancelQueued(ctx, "s1", "user-2"); err != nil {
		t.Fatalf("cancel queued: %v", err)
	}

	items := service.QueuedMessages("s1")
	if len(items) != 2 {
		t.Fatalf("取消后应剩 2 条，实际 %d", len(items))
	}
	if items[0].LocalID != "user-1" || items[1].LocalID != "user-3" {
		t.Fatalf("剩下应是 user-1, user-3，实际 %q, %q", items[0].LocalID, items[1].LocalID)
	}
}

// TestCancelQueuedAllowsHead 验证队头也能取消。
//
// **这一条纠正了上一轮的错判**：当时把 index==0 当成「正在执行」而拒绝退单，
// 实际上正在执行的那条不住在队列里（finishRun 已把它取走并 persistAndStart），
// 队列里包括队头在内全部是等待态。
// events.QueuedItem.Running 也从未被置过 true，是个死字段。
func TestCancelQueuedAllowsHead(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	if err := service.SendTracked(ctx, "s1", "第一条", "", "user-1", nil, false); err != nil {
		t.Fatalf("queue: %v", err)
	}
	if err := service.SendTracked(ctx, "s1", "第二条", "", "user-2", nil, false); err != nil {
		t.Fatalf("queue: %v", err)
	}

	if err := service.CancelQueued(ctx, "s1", "user-1"); err != nil {
		t.Fatalf("队头应当可取消，实际报错：%v", err)
	}
	items := service.QueuedMessages("s1")
	if len(items) != 1 || items[0].LocalID != "user-2" {
		t.Fatalf("取消队头后应只剩 user-2，实际 %+v", items)
	}
}

// TestCancelQueuedRejectsUnknownID 验证不存在的 id 必须报错，不能静默成功。
func TestCancelQueuedRejectsUnknownID(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if err := service.CancelQueued(ctx, "s1", "missing"); err == nil {
		t.Fatal("取消不存在的 id 应当失败")
	}
	if err := service.CancelQueued(ctx, "s1", "  "); err == nil {
		t.Fatal("空 id 应当失败")
	}
}

// TestEditQueuedKeepsPosition 验证编辑是原地替换，不会把消息扔到队尾。
//
// 这是「编辑」与「删掉重发」的根本区别：用户想改文字，不想改排队次序。
func TestEditQueuedKeepsPosition(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	for _, item := range []struct{ id, text string }{
		{"user-1", "第一条"},
		{"user-2", "第二条"},
		{"user-3", "第三条"},
	} {
		if err := service.SendTracked(ctx, "s1", item.text, "", item.id, nil, false); err != nil {
			t.Fatalf("queue %s: %v", item.id, err)
		}
	}

	if err := service.EditQueued(ctx, "s1", "user-2", "第二条（改过）", nil); err != nil {
		t.Fatalf("edit queued: %v", err)
	}

	items := service.QueuedMessages("s1")
	if len(items) != 3 {
		t.Fatalf("编辑不应改变条数，实际 %d", len(items))
	}
	// 位置必须不变：user-2 仍在中间。
	if items[0].LocalID != "user-1" || items[1].LocalID != "user-2" || items[2].LocalID != "user-3" {
		t.Fatalf("编辑后顺序变了：%q, %q, %q", items[0].LocalID, items[1].LocalID, items[2].LocalID)
	}
	if items[1].Content != "第二条（改过）" {
		t.Fatalf("正文未更新：%q", items[1].Content)
	}
}

// TestEditQueuedReplacesAttachments 验证附件是整组替换而不是增量合并。
//
// 用户在编辑器里删掉的那张图不能因为「后端没收到删除信号」而复活。
func TestEditQueuedReplacesAttachments(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	// 1x1 PNG，够通过 MIME 白名单即可。
	const png = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg=="
	original := []Attachment{{Name: "a.png", MimeType: "image/png", Base64Data: png}}
	if err := service.SendTracked(ctx, "s1", "带图", "", "user-1", original, false); err != nil {
		t.Fatalf("queue: %v", err)
	}

	// 替换成另一张（不同文件名、无正文）。
	replacement := []Attachment{{Name: "b.png", MimeType: "image/png", Base64Data: png}}
	if err := service.EditQueued(ctx, "s1", "user-1", "", replacement); err != nil {
		t.Fatalf("edit queued: %v", err)
	}

	detail, err := service.QueuedDetail("s1", "user-1")
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	// 只有附件时正文可以为空，但不能因此拒绝保存。
	if detail.Content != "" {
		t.Fatalf("正文应为空，实际 %q", detail.Content)
	}
	if len(detail.Attachments) != 1 {
		t.Fatalf("附件应为 1 个（整组替换），实际 %d", len(detail.Attachments))
	}
	if detail.Attachments[0].Name != "b.png" {
		t.Fatalf("附件未替换：%q", detail.Attachments[0].Name)
	}
	if detail.Attachments[0].DataURL == "" {
		t.Fatal("详情必须带 data URL，否则编辑器无法回显")
	}
}

// TestEditQueuedRejectsEmpty 验证正文与附件全空时必须拒绝。
//
// 与首次发送同一条规则：否则会出现「编辑时能存进去、执行时才报错」。
func TestEditQueuedRejectsEmpty(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}
	if err := service.SendTracked(ctx, "s1", "有内容", "", "user-1", nil, false); err != nil {
		t.Fatalf("queue: %v", err)
	}

	if err := service.EditQueued(ctx, "s1", "user-1", "   ", nil); err == nil {
		t.Fatal("正文和附件都为空时应拒绝")
	}
}

// TestQueuedSnapshotCarriesAttachmentMetaWithoutData 验证快照带附件元数据但不带 base64。
//
// 队列每次变化都推全量快照；一张 8MB 图 base64 后近 11MB，
// 带上图片数据会把桥撑垮，所以只在编辑时走 QueuedDetail 取。
func TestQueuedSnapshotCarriesAttachmentMetaWithoutData(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, release, err := service.beginRun(ctx, "s1"); err != nil {
		t.Fatalf("begin run: %v", err)
	} else {
		defer release()
	}

	const png = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg=="
	files := []Attachment{{Name: "shot.png", MimeType: "image/png", Base64Data: png}}
	if err := service.SendTracked(ctx, "s1", "看图", "", "user-1", files, false); err != nil {
		t.Fatalf("queue: %v", err)
	}

	items := service.QueuedMessages("s1")
	if len(items) != 1 {
		t.Fatalf("queued = %d, want 1", len(items))
	}
	if len(items[0].Attachments) != 1 {
		t.Fatalf("快照应带 1 个附件元数据，实际 %d", len(items[0].Attachments))
	}
	meta := items[0].Attachments[0]
	if meta.Name != "shot.png" || meta.MimeType != "image/png" {
		t.Fatalf("附件元数据不对：%+v", meta)
	}
	if meta.Bytes <= 0 {
		t.Fatalf("附件大小应大于 0，实际 %d", meta.Bytes)
	}
	if meta.DataURL != "" {
		t.Fatal("快照不应带 base64：每次队列变化都推全量，带上会把桥撑垮")
	}
}

// TestQueuedDetailUnknownID 验证详情接口对不存在的 id 必须报错。
//
// 返回空值会让编辑器打开一个空表单，用户一保存就把别人的消息覆盖掉。
func TestQueuedDetailUnknownID(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := service.QueuedDetail("s1", "missing"); err == nil {
		t.Fatal("不存在的 id 应当报错")
	}
	if _, err := service.QueuedDetail("s1", "  "); err == nil {
		t.Fatal("空 id 应当报错")
	}
}

// TestPendingInteractionsExposeBoth 验证挂起中的审批与提问都能被查回来。
// // 界面切换会话时面板整体重建；没有这个查询入口，
// 切回来就会「回合仍在阻塞，但卡片消失了」。
func TestPendingInteractionsExposeBoth(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	askDone := make(chan struct{})
	go func() {
		defer close(askDone)
		_, _ = service.asker.ask(ctx, "s1", "选哪个方向？", []string{"A", "B"})
	}()
	waitForPending(t, service, "s1")

	pending := service.PendingInteractions("s1")
	if len(pending.Asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(pending.Asks))
	}
	if pending.Asks[0].Question != "选哪个方向？" {
		t.Fatalf("question = %q", pending.Asks[0].Question)
	}

	// 回答后应当从挂起列表消失。
	if err := service.ResolveAsk(ctx, pending.Asks[0].RequestID, "A"); err != nil {
		t.Fatalf("resolve ask: %v", err)
	}
	<-askDone
	if got := service.PendingInteractions("s1"); len(got.Asks) != 0 {
		t.Fatalf("asks after resolve = %d, want 0", len(got.Asks))
	}
}

// waitForPending 等到会话出现挂起提问，避免与 goroutine 竞争。
func waitForPending(t *testing.T, service *Service, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(service.PendingInteractions(sessionID).Asks) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for pending ask on %s", sessionID)
}

// waitIdleSession 等到会话不再执行（真实回合会请求模型，测试里必须主动收掉）。
func waitIdleSession(t *testing.T, service *Service, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for service.IsRunning(sessionID) {
		if time.Now().After(deadline) {
			t.Fatalf("会话 %s 的回合未在超时内结束", sessionID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
