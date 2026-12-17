package store

import (
	"context"
	"testing"
)

// TestSessionSettingsDoNotReorderList 验证「设置变更与新消息」都不会改变会话顺序。
//
// 症状：点开一个会话、在会话里换模型/审批档位、或模型刚回复完，侧栏顺序就变了。
// 根因是那些写操作都刷新 updated_at，而列表曾按它排序。
// 现在的排序基准是 **created_at**：顺序只看会话什么时候建的，
// 与后续任何活动无关。
func TestSessionSettingsDoNotReorderList(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	// s1 更早，s2 更晚：列表初始顺序应是 s2、s1。
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "旧", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if _, err := st.CreateSession(ctx, Session{ID: "s2", Title: "新", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create s2: %v", err)
	}
	// 手工把 s1 的时间戳调早，模拟「先建的那个」。
	if _, err := st.db.ExecContext(ctx,
		`UPDATE sessions SET created_at = 1000, updated_at = 1000 WHERE id = ?`, "s1"); err != nil {
		t.Fatalf("rewind s1: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE sessions SET created_at = 2000, updated_at = 2000 WHERE id = ?`, "s2"); err != nil {
		t.Fatalf("rewind s2: %v", err)
	}

	order := func() []string {
		t.Helper()
		sessions, err := st.ListSessions(ctx)
		if err != nil {
			t.Fatalf("list sessions: %v", err)
		}
		out := make([]string, 0, len(sessions))
		for _, session := range sessions {
			out = append(out, session.ID)
		}
		return out
	}

	before := order()
	if len(before) != 2 || before[0] != "s2" {
		t.Fatalf("initial order = %v, want [s2 s1]", before)
	}

	// 对旧的那个做各类设置变更：顺序都不能动。
	if err := st.SetSessionModel(ctx, "s1", providerID, modelID, "high"); err != nil {
		t.Fatalf("set session model: %v", err)
	}
	if err := st.SetSessionApproval(ctx, "s1", "full-auto"); err != nil {
		t.Fatalf("set session approval: %v", err)
	}
	if err := st.SetSessionCompactionModel(ctx, "s1", providerID, modelID); err != nil {
		t.Fatalf("set compaction model: %v", err)
	}
	if err := st.SetSessionCompactionSync(ctx, "s1", true); err != nil {
		t.Fatalf("set compaction mode: %v", err)
	}
	sessions, err := st.ListSessions(ctx)
	if err != nil || len(sessions) != 2 || sessions[0].CompactionSync || !sessions[1].CompactionSync || sessions[1].CompactionModelID != modelID {
		t.Fatalf("compaction mode is not session-local: %+v, err=%v", sessions, err)
	}
	if err := st.SetSessionPinned(ctx, "s1", false); err != nil {
		t.Fatalf("set pinned: %v", err)
	}
	if err := st.SetSessionArchived(ctx, "s1", false); err != nil {
		t.Fatalf("set archived: %v", err)
	}

	after := order()
	if len(after) != 2 || after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("order after settings = %v, want unchanged %v", after, before)
	}

	// 真正的新消息也不能把它顶上去：排序基准是创建时间，不是消息活动。
	if _, err := st.AppendMessage(ctx, Message{
		ID: "m1", SessionID: "s1", Role: "user", Content: "新消息",
	}); err != nil {
		t.Fatalf("append message: %v", err)
	}
	if got := order(); got[0] != "s2" || got[1] != "s1" {
		t.Fatalf("order after new message = %v, want [s2 s1]: 顺序不得因新消息而变", got)
	}
}

// TestListSessionsOrdersByCreatedAt 直接钉住排序键：创建时间新的在前，
// 且置顶仍然优先于创建时间。
func TestListSessionsOrdersByCreatedAt(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	for _, id := range []string{"old", "mid", "new"} {
		if _, err := st.CreateSession(ctx, Session{ID: id, Title: id, ProviderID: providerID, ModelID: modelID}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	setTimes := func(id string, created int64) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx,
			`UPDATE sessions SET created_at = ? WHERE id = ?`, created, id); err != nil {
			t.Fatalf("set time of %s: %v", id, err)
		}
	}
	setTimes("old", 1000)
	setTimes("mid", 2000)
	setTimes("new", 3000)

	ids := func() []string {
		t.Helper()
		sessions, err := st.ListSessions(ctx)
		if err != nil {
			t.Fatalf("list sessions: %v", err)
		}
		out := make([]string, 0, len(sessions))
		for _, session := range sessions {
			out = append(out, session.ID)
		}
		return out
	}

	got := ids()
	want := []string{"new", "mid", "old"}
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}

	// 置顶优先于创建时间：最旧的那条置顶后必须排到最前。
	if err := st.SetSessionPinned(ctx, "old", true); err != nil {
		t.Fatalf("pin old: %v", err)
	}
	if got := ids(); got[0] != "old" {
		t.Fatalf("order after pin = %v, want old first", got)
	}
}
