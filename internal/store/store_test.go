package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lathe/internal/config"
)

// TestOpenCreatesPrivateDataDirectory 验证新建的数据目录仅允许当前用户访问。
func TestOpenCreatesPrivateDataDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 权限由 ACL 管理")
	}
	parent := t.TempDir()
	dataDir := filepath.Join(parent, ".lathe")
	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("data directory mode = %04o, want 0700", got)
	}
}

func TestSessionWebSearchSurvivesReopen(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	st := open()
	original, err := st.CreateSession(ctx, Session{ID: "first", Title: "已有对话"})
	if err != nil {
		t.Fatal(err)
	}
	// 仅在临时库模拟尚未含搜索开关的旧版会话表。
	if _, err := st.db.ExecContext(ctx, `ALTER TABLE sessions DROP COLUMN web_search`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	old, err := st.GetSession(ctx, original.ID)
	if err != nil || old.WebSearch || old.Title != original.Title {
		t.Fatalf("old session = %+v, err=%v", old, err)
	}
	if _, err := st.CreateSession(ctx, Session{ID: "second"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionWebSearch(ctx, original.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	got, err := st.GetSession(ctx, original.ID)
	if err != nil || !got.WebSearch || got.UpdatedAt != original.UpdatedAt {
		t.Fatalf("reopened = %+v, err=%v", got, err)
	}
	list, err := st.ListSessions(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, err=%v", list, err)
	}
	for _, s := range list {
		if s.WebSearch != (s.ID == original.ID) {
			t.Fatalf("unexpected preference for %s: %v", s.ID, s.WebSearch)
		}
	}
	if err := st.SetSessionWebSearch(ctx, original.ID, false); err != nil {
		t.Fatal(err)
	}
	if s, err := st.GetSession(ctx, original.ID); err != nil || s.WebSearch {
		t.Fatalf("disabled = %+v, err=%v", s, err)
	}
	if err := st.SetSessionWebSearch(ctx, "missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestNativeToolUpgradeDoesNotGrantReadURL(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.CreateSession(ctx, Session{ID: "old", WebSearch: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `ALTER TABLE sessions DROP COLUMN enabled_native_tools`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	check := func(want config.NativeTools) {
		t.Helper()
		sess, err := upgraded.GetSession(ctx, "old")
		if err != nil || sess.EnabledNativeTools != want || sess.WebSearch != (want&config.NativeSearch != 0) {
			t.Fatalf("session = %+v, %v", sess, err)
		}
		list, err := upgraded.ListSessions(ctx)
		if err != nil || len(list) != 1 || list[0].EnabledNativeTools != want {
			t.Fatalf("list = %+v, %v", list, err)
		}
	}
	check(config.NativeSearch)
	if err := upgraded.SetSessionNativeTools(ctx, "old", config.NativeReadURL); err != nil {
		t.Fatal(err)
	}
	check(config.NativeReadURL)
	if err := upgraded.SetSessionNativeTools(ctx, "old", 0); err != nil {
		t.Fatal(err)
	}
	// 显式 [] 优先于旧字段，即使旧客户端把旧列写回 1。
	if _, err := upgraded.db.ExecContext(ctx, `UPDATE sessions SET web_search=1 WHERE id='old'`); err != nil {
		t.Fatal(err)
	}
	check(0)
}

// newTestStore 在临时目录创建独立数据库。
func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return st
}

func TestCreateSessionRollsBackOnPreferenceFailure(t *testing.T) {
	ctx := t.Context()
	st := newTestStore(t)
	if _, err := st.db.ExecContext(ctx, `CREATE TRIGGER fail_prefs BEFORE INSERT ON session_extras WHEN NEW.kind='preferences' BEGIN SELECT RAISE(ABORT, 'reject preferences'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := st.CreateSessionWithPreferences(ctx, Session{ID: "incomplete", Title: "test"}, SessionPreferences{SkillsOnDemand: true})
	if err == nil || !strings.Contains(err.Error(), "reject preferences") {
		t.Fatalf("unexpected preference error: %v", err)
	}
	if _, err := st.GetSession(ctx, "incomplete"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("incomplete session left behind: %v", err)
	}
}

// seedProvider 插入一个供应商与模型，返回两者 id。
func seedProvider(t *testing.T, st *Store) (string, string) {
	t.Helper()
	ctx := context.Background()
	p, err := st.CreateProvider(ctx, Provider{ID: "p1", Name: "本地", BaseURL: "http://localhost:1234/v1", APIKey: "sk-1234567890"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	m, err := st.CreateModel(ctx, Model{ID: "m1", ProviderID: p.ID, Name: "gpt-4o-mini", ContextWindow: 64000})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	return p.ID, m.ID
}

func TestAppendMessageAssignsMonotonicSeq(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	for i := 1; i <= 3; i++ {
		msg, err := st.AppendMessage(ctx, Message{
			ID:        "m" + string(rune('a'+i)),
			SessionID: "s1",
			Role:      "user",
			Content:   "hello",
		})
		if err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
		if msg.Seq != int64(i) {
			t.Fatalf("append message %d: seq = %d, want %d", i, msg.Seq, i)
		}
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 3 {
		t.Fatalf("list messages: got %d, want 3", len(messages))
	}
}

func TestListMessagesPageKeepsTurnsTogether(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	for _, id := range []string{"paged", "empty", "other"} {
		if _, err := st.CreateSession(ctx, Session{ID: id, Title: id, ProviderID: providerID, ModelID: modelID}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.ListMessagesPage(ctx, "empty", 0, 3)
	if err != nil || len(page.Messages) != 0 || page.Messages == nil || page.HasMore || page.EarlierTurns != 0 {
		t.Fatalf("empty page = %+v, err = %v", page, err)
	}
	rows := []Message{
		{ID: "u1", Role: "user", Content: "first"},
		{ID: "a1", Role: "assistant", Content: "answer"},
		{ID: "u2", Role: "user", Content: "second"},
		{ID: "a2-call", Role: "assistant", ToolCalls: []ToolCall{{ID: "call", Name: "read", Arguments: `{}`}}},
		{ID: "tool", Role: "tool", ToolCallID: "call", ToolName: "read", Content: "result"},
		{ID: "a2", Role: "assistant", Content: "tool answer"},
		{ID: "u3", Role: "user", Content: "third"},
		{ID: "a3", Role: "assistant", Content: "latest"},
	}
	for _, row := range rows {
		row.SessionID = "paged"
		if _, err := st.AppendMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "other-user", SessionID: "other", Role: "user"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		before       int64
		limit        int
		first, last  int64
		earlierTurns int
		hasMore      bool
	}{
		{name: "newest turn", limit: 1, first: 7, last: 8, earlierTurns: 2, hasMore: true},
		{name: "two turns with tool", limit: 2, first: 3, last: 8, earlierTurns: 1, hasMore: true},
		{name: "older tool turn", before: 7, limit: 1, first: 3, last: 6, earlierTurns: 1, hasMore: true},
		{name: "legacy cursor inside tool turn", before: 5, limit: 1, first: 1, last: 2},
		{name: "exact fit", limit: 3, first: 1, last: 8},
		{name: "oldest page", before: 3, limit: 3, first: 1, last: 2},
		{name: "default limit", first: 1, last: 8},
		{name: "before first", before: 1, limit: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page, err := st.ListMessagesPage(ctx, "paged", tc.before, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			wantLen := int(tc.last - tc.first + 1)
			if tc.first == 0 {
				wantLen = 0
			}
			if len(page.Messages) != wantLen || page.HasMore != tc.hasMore || page.EarlierTurns != tc.earlierTurns {
				t.Fatalf("page has %d rows, hasMore=%v, earlierTurns=%d, want %d, %v, %d", len(page.Messages), page.HasMore, page.EarlierTurns, wantLen, tc.hasMore, tc.earlierTurns)
			}
			if len(page.Messages) > 0 && page.Messages[0].Role != "user" {
				t.Fatalf("page starts within a turn: %+v", page.Messages[0])
			}
			if len(page.Messages) > 0 && page.NextBeforeSeq != page.Messages[0].Seq {
				t.Fatalf("next cursor = %d, first seq = %d", page.NextBeforeSeq, page.Messages[0].Seq)
			}
			for i, row := range page.Messages {
				if row.SessionID != "paged" || row.Seq != tc.first+int64(i) {
					t.Fatalf("unexpected row %d: %+v", i, row)
				}
				if row.ID == "a2-call" && (len(row.ToolCalls) != 1 || row.ToolCalls[0].ID != "call") {
					t.Fatalf("tool calls lost: %+v", row)
				}
			}
		})
	}
	// A deletion leaves sequence gaps. An append after the cursor must stay in the newest page.
	if _, err := st.DeleteMessage(ctx, "paged", "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "u4", SessionID: "paged", Role: "user"}); err != nil {
		t.Fatal(err)
	}
	page, err = st.ListMessagesPage(ctx, "paged", 7, 2)
	if err != nil || len(page.Messages) != 4 || page.Messages[0].Seq != 3 || page.HasMore || page.EarlierTurns != 0 {
		t.Fatalf("page after deletion and append = %+v, err = %v", page, err)
	}

	// Walk every page through the sequence gap and the pending last turn. Cursors
	// must strictly decrease, and the reconstructed history must contain each
	// surviving row exactly once.
	var collected []Message
	seen := make(map[int64]bool)
	cursor := int64(0)
	for pages := 0; pages < 10; pages++ {
		page, err := st.ListMessagesPage(ctx, "paged", cursor, 2)
		if err != nil {
			t.Fatalf("page cursor %d: %v", cursor, err)
		}
		users := 0
		for _, row := range page.Messages {
			if row.Role == "user" {
				users++
			}
		}
		if users < 1 || users > 2 || page.Messages[0].Role != "user" {
			t.Fatalf("page cursor %d has %d turns", cursor, users)
		}
		for _, row := range page.Messages {
			if seen[row.Seq] {
				t.Fatalf("duplicate sequence %d", row.Seq)
			}
			seen[row.Seq] = true
		}
		collected = append(append([]Message(nil), page.Messages...), collected...)
		if !page.HasMore {
			break
		}
		if page.NextBeforeSeq <= 0 || (cursor > 0 && page.NextBeforeSeq >= cursor) {
			t.Fatalf("cursor did not move backwards: old=%d next=%d", cursor, page.NextBeforeSeq)
		}
		cursor = page.NextBeforeSeq
		if pages == 9 {
			t.Fatal("pagination did not terminate")
		}
	}
	wantIDs := []string{"u2", "a2-call", "tool", "a2", "u3", "a3", "u4"}
	if len(collected) != len(wantIDs) {
		t.Fatalf("collected %d rows, want %d: %+v", len(collected), len(wantIDs), collected)
	}
	for index, wantID := range wantIDs {
		if collected[index].ID != wantID {
			t.Fatalf("row %d = %q, want %q", index, collected[index].ID, wantID)
		}
	}
	if _, err := st.DeleteMessage(ctx, "paged", "u3"); err != nil {
		t.Fatal(err)
	}
	page, err = st.ListMessagesPage(ctx, "paged", 7, 1)
	if err != nil || len(page.Messages) != 4 || page.Messages[0].ID != "u2" || page.HasMore {
		t.Fatalf("deleted cursor skipped previous turn: %+v, err = %v", page, err)
	}
}

func TestListMessagesPageLongRunningTurn(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "long", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatal(err)
	}
	appendRow := func(row Message) {
		t.Helper()
		row.SessionID = "long"
		if _, err := st.AppendMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	appendRow(Message{ID: "previous", Role: "user"})
	appendRow(Message{ID: "question", Role: "user"})
	calls := []ToolCall{{ID: "a", Name: "bash"}, {ID: "b", Name: "grep"}}
	appendRow(Message{ID: "first", Role: "assistant", Content: "第一段", ToolCalls: calls})
	for _, call := range calls {
		appendRow(Message{ID: call.ID, Role: "tool", ToolCallID: call.ID, ToolName: call.Name})
	}
	for i := 0; i < 39; i++ {
		id := fmt.Sprintf("call-%d", i)
		appendRow(Message{ID: id, Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read"}}})
		appendRow(Message{ID: id + "-result", Role: "tool", ToolCallID: id})
	}
	// 旧的 80 行窗口此时从两条工具结果开始。整轮应从提问开始，并保留两次调用。
	page, err := st.ListMessagesPage(ctx, "long", 0, 1)
	if err != nil || len(page.Messages) != 82 || page.NextBeforeSeq != 2 || page.EarlierTurns != 1 || !page.HasMore {
		t.Fatalf("running page: %d rows, cursor=%d, earlier=%d, err=%v", len(page.Messages), page.NextBeforeSeq, page.EarlierTurns, err)
	}
	if page.Messages[0].ID != "question" || len(page.Messages[1].ToolCalls) != 2 || page.Messages[2].ToolCallID != "a" || page.Messages[3].ToolCallID != "b" {
		t.Fatal("missing question, tool calls or results")
	}
	appendRow(Message{ID: "answer", Role: "assistant", Content: "最后一段"})
	appendRow(Message{ID: "next", Role: "user"})
	older, err := st.ListMessagesPage(ctx, "long", page.NextBeforeSeq, 1)
	if err != nil || len(older.Messages) != 1 || older.Messages[0].ID != "previous" || older.HasMore {
		t.Fatalf("older page changed after append: %+v, err = %v", older, err)
	}
	latest, err := st.ListMessagesPage(ctx, "long", 0, 2)
	if err != nil || len(latest.Messages) != 84 || latest.Messages[82].ID != "answer" || latest.Messages[83].ID != "next" || latest.NextBeforeSeq != 2 {
		t.Fatalf("expected complete tool turn and new question, got %d rows, err=%v", len(latest.Messages), err)
	}
}

func TestListMessagesPageSupportsHistoryWithoutUser(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s", Title: "legacy", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := st.AppendMessage(ctx, Message{ID: fmt.Sprintf("a%d", i), SessionID: "s", Role: "assistant"}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.ListMessagesPage(ctx, "s", 0, 1)
	if err != nil || len(page.Messages) != 3 || page.Messages[0].Seq != 1 || page.HasMore || page.EarlierTurns != 0 {
		t.Fatalf("legacy page = %+v, err = %v", page, err)
	}
}

func TestMarkSummarizedAdvancesBoundary(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := st.AppendMessage(ctx, Message{
			ID:        "m" + string(rune('0'+i)),
			SessionID: "s1",
			Role:      "assistant",
			Content:   "content",
		}); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}

	boundary, err := st.MarkSummarized(ctx, "s1", "已摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 2 {
		t.Fatalf("boundary = %d, want 2", boundary)
	}

	summary, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.Summary != "已摘要" || summary.SummarizedUntil != 2 {
		t.Fatalf("summary = %+v, want summary=已摘要 until=2", summary)
	}
}

func TestMarkSummarizedOnEmptySession(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "空会话", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	boundary, err := st.MarkSummarized(ctx, "s1", "摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 0 {
		t.Fatalf("boundary = %d, want 0", boundary)
	}
}

// TestMarkSummarizedStopsBeforeUnfinishedTurn 守住「边界不得停在轮次中间」。
//
// 回放只取 seq > boundary，因此边界落在 tool 行上会让后续历史以 tool
// 或 assistant 开头，上游协议会直接拒绝整个请求（Anthropic 报
// first non-system message should be user message）。未收尾的轮次必须整轮留在回放里。
func TestMarkSummarizedStopsBeforeUnfinishedTurn(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	appendRole := func(id, role, content string) {
		if _, err := st.AppendMessage(ctx, Message{ID: id, SessionID: "s1", Role: role, Content: content}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	appendRole("u1", "user", "第一轮提问")
	appendRole("a1", "assistant", "第一轮回答")
	appendRole("u2", "user", "第二轮提问")
	if _, err := st.AppendMessage(ctx, Message{
		ID: "a2", SessionID: "s1", Role: "assistant", Content: "",
		ToolCalls: []ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
	}); err != nil {
		t.Fatalf("append assistant with tool call: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "文件内容", ToolCallID: "call_1",
	}); err != nil {
		t.Fatalf("append tool result: %v", err)
	}

	boundary, err := st.MarkSummarized(ctx, "s1", "摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 2 {
		t.Fatalf("boundary = %d, want 2（退到第二轮提问之前）", boundary)
	}

	// 边界之后的第一条消息必须是用户提问，否则回放会被上游拒绝。
	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var firstAfter string
	for _, msg := range messages {
		if msg.Seq > boundary {
			firstAfter = msg.Role
			break
		}
	}
	if firstAfter != "user" {
		t.Fatalf("first message after boundary = %q, want user", firstAfter)
	}
}

// 工具批次结束并转入下一轮后，旧轮结局不能让新问题或新一批运行中的工具被提前覆盖。
func TestSummaryBoundaryAfterEndedToolBatch(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "接续", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatal(err)
	}
	appendRow := func(m Message) int64 {
		t.Helper()
		m.SessionID = "s1"
		saved, err := st.AppendMessage(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return saved.Seq
	}
	appendRow(Message{ID: "u1", Role: "user", Content: "查看两个文件"})
	appendRow(Message{ID: "a1", Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: "{}"}, {ID: "c2", Name: "read", Arguments: "{}"}}})
	appendRow(Message{ID: "t1", Role: "tool", ToolCallID: "c1", Content: "文件一"})
	tail := appendRow(Message{ID: "t2", Role: "tool", ToolCallID: "c2", Content: "文件二"})
	if err := st.MarkMessageContinued(ctx, "a1"); err != nil {
		t.Fatal(err)
	}
	check := func(stage string) {
		t.Helper()
		until, err := st.MarkSummarized(ctx, "s1", "第一轮工具摘要")
		if err != nil || until != tail {
			t.Fatalf("%s: boundary=%d want=%d err=%v", stage, until, tail, err)
		}
	}
	check("接续前")
	appendRow(Message{ID: "u2", Role: "user", Content: "新问题"})
	check("新问题已落库")
	appendRow(Message{ID: "a2", Role: "assistant", ToolCalls: []ToolCall{{ID: "c3", Name: "read", Arguments: "{}"}}})
	appendRow(Message{ID: "t3", Role: "tool", ToolCallID: "c3", Content: "下一轮的工具结果"})
	check("下一轮仍在执行")
}

// TestOpenRepairsStaleSummaryBoundary 守住旧库里已写坏的边界会被修正。
//
// 旧版本直接取 MAX(seq) 当边界，压缩恰好落在模型连调工具的途中时会停在 tool 行，
// 回放就从 assistant / tool 开始，上游以 first non-system message should be user 拒绝。
// 写入侧修了还不够：已入库的边界不会自愈，那条会话连一条新消息都发不出去。
func TestOpenRepairsStaleSummaryBoundary(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	appendRole := func(id, role, content string) {
		if _, err := st.AppendMessage(ctx, Message{ID: id, SessionID: "s1", Role: role, Content: content}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	appendRole("u1", "user", "第一轮提问")
	appendRole("a1", "assistant", "第一轮回答")
	appendRole("u2", "user", "第二轮提问")
	if _, err := st.AppendMessage(ctx, Message{
		ID: "a2", SessionID: "s1", Role: "assistant", Content: "",
		ToolCalls: []ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
	}); err != nil {
		t.Fatalf("append assistant with tool call: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "文件内容", ToolCallID: "call_1",
	}); err != nil {
		t.Fatalf("append tool result: %v", err)
	}

	// 模拟旧版本写下的错误边界：停在带 tool_calls 的 assistant 行上，
	// 回放因此从 tool 结果开始（seq 5）——这正是上游拒绕的形状。
	if _, err := st.db.ExecContext(ctx,
		`UPDATE sessions SET summary = ?, summarized_until = 4 WHERE id = ?`, "旧摘要", "s1"); err != nil {
		t.Fatalf("seed stale boundary: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })

	summary, err := reopened.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.SummarizedUntil != 2 {
		t.Fatalf("boundary = %d, want 2（修正到未收尾轮次之前）", summary.SummarizedUntil)
	}
	if summary.Summary != "旧摘要" {
		t.Fatalf("summary = %q, want 旧摘要保持不变", summary.Summary)
	}
}

// TestOpenLeavesValidSummaryBoundary 验证合法边界（含已盖到末尾）不被校正改动。
//
// 盖到末尾时边界之后没有任何消息，回放只有摘要；下一条消息必然是用户提问，
// 因此既不会撞协议校验也不会丢原文——未收尾的最后一轮不需要因此被“救”回来。
func TestOpenLeavesValidSummaryBoundary(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	for i, role := range []string{"user", "assistant"} {
		if _, err := st.AppendMessage(ctx, Message{
			ID: fmt.Sprintf("m%d", i), SessionID: "s1", Role: role, Content: "内容",
		}); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}
	boundary, err := st.MarkSummarized(ctx, "s1", "摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 2 {
		t.Fatalf("boundary = %d, want 2", boundary)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })

	summary, err := reopened.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.SummarizedUntil != 2 || summary.Summary != "摘要" {
		t.Fatalf("summary = %+v, want unchanged (2, 摘要)", summary)
	}
}

// TestMarkSummarizedWithoutCompleteTurnWritesNothing 守住“无可覆盖轮次时不写库”。
//
// 整个会话只有一条刚发出的提问时，安全边界只能是 0。写一个 0 边界等于
// “摘要生效但一条原文也没盖住”，回放会同时带着摘要与原文，而内存历史里只有摘要。
// 不写就是真实状态；手动压缩据返回的 0 报“还没有完整的一轮”，不谎报成功。
func TestMarkSummarizedWithoutCompleteTurnWritesNothing(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "u1", SessionID: "s1", Role: "user", Content: "刚发出的提问"}); err != nil {
		t.Fatalf("append message: %v", err)
	}

	boundary, err := st.MarkSummarized(ctx, "s1", "不该落库的摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 0 {
		t.Fatalf("boundary = %d, want 0", boundary)
	}

	summary, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.Summary != "" || summary.SummarizedUntil != 0 {
		t.Fatalf("summary = %+v, want 未写入", summary)
	}
}

// TestMarkSummarizedKeepsCompletedTurn 验证最后一条是最终回答时边界就落在它上面。
//
// 这里不能用「最后一个 user 之前」：那一轮已经完整落库，退回去会让它被重复回放。
func TestMarkSummarizedKeepsCompletedTurn(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	for i, role := range []string{"user", "assistant", "user", "assistant"} {
		if _, err := st.AppendMessage(ctx, Message{
			ID: fmt.Sprintf("m%d", i), SessionID: "s1", Role: role, Content: "内容",
		}); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}

	boundary, err := st.MarkSummarized(ctx, "s1", "摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if boundary != 4 {
		t.Fatalf("boundary = %d, want 4（整段历史都完整）", boundary)
	}
}

func TestUpdateProviderKeepsKeyWhenEmpty(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, _ := seedProvider(t, st)

	if err := st.UpdateProvider(ctx, Provider{ID: providerID, Name: "改名", BaseURL: "http://localhost:1234/v1"}); err != nil {
		t.Fatalf("update provider: %v", err)
	}
	p, err := st.GetProvider(ctx, providerID)
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}
	if p.Name != "改名" {
		t.Fatalf("name = %q, want 改名", p.Name)
	}
	if p.APIKey != "sk-1234567890" {
		t.Fatalf("api key = %q, want preserved", p.APIKey)
	}
}

// TestProviderProtocolRoundTrip 验证 protocol 能完整写入与读回。
func TestProviderProtocolRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	created, err := st.CreateProvider(ctx, Provider{
		ID: "p-ant", Name: "anthropic", BaseURL: "https://api.anthropic.com",
		APIKey: "sk-ant", Protocol: "anthropic",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if created.Protocol != "anthropic" {
		t.Fatalf("created protocol = %q, want anthropic", created.Protocol)
	}

	got, err := st.GetProvider(ctx, "p-ant")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}
	if got.Protocol != "anthropic" {
		t.Fatalf("stored protocol = %q, want anthropic", got.Protocol)
	}

	// 空密钥路径同样要带上 protocol，不能因为不改密钥就把它写成空串。
	if err := st.UpdateProvider(ctx, Provider{
		ID: "p-ant", Name: "anthropic", BaseURL: "https://api.anthropic.com",
		Protocol: "openai-chat",
	}); err != nil {
		t.Fatalf("update provider: %v", err)
	}
	got, err = st.GetProvider(ctx, "p-ant")
	if err != nil {
		t.Fatalf("get provider after update: %v", err)
	}
	if got.Protocol != "openai-chat" {
		t.Fatalf("protocol after update = %q, want openai-chat", got.Protocol)
	}
	if got.APIKey != "sk-ant" {
		t.Fatalf("api key after update = %q, want preserved", got.APIKey)
	}

	list, err := st.ListProviders(ctx)
	if err != nil {
		t.Fatalf("list providers: %v", err)
	}
	if len(list) != 1 || list[0].Protocol != "openai-chat" {
		t.Fatalf("listed providers = %+v", list)
	}
}

// TestOpenAddsProtocolColumnToLegacyDB 验证旧库（无 protocol 列）能直接打开并补列。
func TestOpenAddsProtocolColumnToLegacyDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 先用旧结构建库：只建 providers 的最少列，并写入一行。
	legacy, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "agent.db")))
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE providers (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, base_url TEXT NOT NULL,
		api_key TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := legacy.Exec(
		`INSERT INTO providers (id, name, base_url, api_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"legacy", "legacy", "https://api.openai.com/v1", "sk-old", 1, 1); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open store on legacy db: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.GetProvider(ctx, "legacy")
	if err != nil {
		t.Fatalf("get legacy provider: %v", err)
	}
	// 补列默认空串，语义上就是 OpenAI chat completions。
	if p.Protocol != "" {
		t.Fatalf("protocol = %q, want empty for legacy row", p.Protocol)
	}
	if p.Responses != (config.ResponsesOptions{Transport: config.TransportSSE}) {
		t.Fatalf("legacy responses options = %+v", p.Responses)
	}
	if p.APIKey != "sk-old" {
		t.Fatalf("api key = %q, want preserved", p.APIKey)
	}
}

func TestResponsesLegacyMessagesKeepHistoryAndUnknownUsage(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.CreateSession(ctx, Session{ID: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "before", SessionID: "s", Role: "assistant", Content: "旧消息", PromptTokens: 14}); err != nil {
		t.Fatal(err)
	}
	// 只在测试临时库中构造旧表，模拟已有历史后升级。
	for _, column := range []string{"cache_write_tokens", "cache_write_30m", "cache_write_12h", "web_search_requests", "web_fetch_requests", "image_search_requests", "cache_diagnostic", "usage_inherited", "response_tail"} {
		if _, err := st.db.ExecContext(ctx, "ALTER TABLE messages DROP COLUMN "+column); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	rows, err := upgraded.ListMessages(ctx, "s")
	if err != nil || len(rows) != 1 || rows[0].Content != "旧消息" || rows[0].ResponseTail != nil || rows[0].CacheDiagnostic != nil {
		t.Fatalf("legacy history: %+v, %v", rows, err)
	}
	u, err := upgraded.UsageTotalsAll(ctx)
	if err != nil || u.PromptTokens != 14 || u.WebSearchRequests != nil || u.WebFetchRequests != nil || u.ImageSearchRequests != nil || u.CacheWriteTokens != nil || u.CacheWrite30m != nil || u.CacheWrite12h != nil {
		t.Fatalf("legacy usage: %+v, %v", u, err)
	}
	search, fetch, image := int64(2), int64(5), int64(0)
	counts := ResponseCounters{WebSearchRequests: &search, WebFetchRequests: &fetch, ImageSearchRequests: &image}
	if _, err := upgraded.AppendMessage(ctx, Message{ID: "after", SessionID: "s", Role: "assistant", Content: "网页", ResponseCounters: counts}); err != nil {
		t.Fatal(err)
	}
	check := func(c ResponseCounters) {
		t.Helper()
		if c.WebSearchRequests == nil || *c.WebSearchRequests != search || c.WebFetchRequests == nil || *c.WebFetchRequests != fetch || c.ImageSearchRequests == nil || *c.ImageSearchRequests != image {
			t.Fatalf("unexpected counters: %+v", c)
		}
	}
	if rows, err := upgraded.ListMessages(ctx, "s"); err != nil || len(rows) != 2 {
		t.Fatalf("messages: %v, %v", rows, err)
	} else {
		check(rows[1].ResponseCounters)
	}
	if session, err := upgraded.UsageTotals(ctx, "s"); err != nil {
		t.Fatal(err)
	} else {
		check(session.ResponseCounters)
	}
	if all, err := upgraded.UsageTotalsAll(ctx); err != nil {
		t.Fatal(err)
	} else {
		check(all.ResponseCounters)
	}
	if bySession, err := upgraded.UsageBySession(ctx, 0); err != nil || len(bySession) != 1 {
		t.Fatalf("by session: %v, %v", bySession, err)
	} else {
		check(bySession[0].ResponseCounters)
	}
}

func TestDeleteProviderDetachesSessionsAndModels(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := st.DeleteProvider(ctx, providerID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}

	models, err := st.ListModels(ctx, providerID)
	if err != nil {
		t.Fatalf("list models: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("models remaining = %d, want 0", len(models))
	}

	session, err := st.GetSession(ctx, "s1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.ProviderID != "" || session.ModelID != "" {
		t.Fatalf("session still bound: %+v", session)
	}
}

func TestDeleteModelsIsAtomicAndScopedToProvider(t *testing.T) {
	ctx := t.Context()
	st := newTestStore(t)
	providerID, first := seedProvider(t, st)
	if _, err := st.CreateProvider(ctx, Provider{ID: "p2", Name: "其他"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Model{
		{ID: "second", ProviderID: providerID, Name: "second"},
		{ID: "keep", ProviderID: providerID, Name: "keep"},
		{ID: "other", ProviderID: "p2", Name: "second"},
	} {
		if _, err := st.CreateModel(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{first, "second", "keep", "other"} {
		m, err := st.GetModel(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateSession(ctx, Session{ID: id, ProviderID: m.ProviderID, ModelID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "msg", SessionID: first, Role: "user", Content: "保留"}); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"other", "missing"} {
		if err := st.DeleteModels(ctx, providerID, []string{first, invalid}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("batch containing %s: %v", invalid, err)
		}
		if session, err := st.GetSession(ctx, first); err != nil || session.ModelID != first {
			t.Fatalf("session changed after rollback: %+v, %v", session, err)
		}
	}
	if err := st.DeleteModels(ctx, providerID, []string{first, "second"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{first: "", "second": "", "keep": "keep", "other": "other"} {
		session, err := st.GetSession(ctx, id)
		if err != nil || session.ModelID != want || session.ProviderID == "" {
			t.Fatalf("session %s: %+v, %v", id, session, err)
		}
		if _, err := st.GetModel(ctx, id); (want == "" && !errors.Is(err, ErrNotFound)) || (want != "" && err != nil) {
			t.Fatalf("model %s: %v", id, err)
		}
	}
	if msgs, err := st.ListMessages(ctx, first); err != nil || len(msgs) != 1 || msgs[0].Content != "保留" {
		t.Fatalf("history after deletion: %+v, %v", msgs, err)
	}
}

func TestSetSessionModel(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := st.SetSessionModel(ctx, "s1", providerID, modelID, "high"); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	session, err := st.GetSession(ctx, "s1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.ProviderID != providerID || session.ModelID != modelID || session.Reasoning != "high" {
		t.Fatalf("session = %+v, want provider/model/high", session)
	}
}

func TestGetProviderNotFound(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.GetProvider(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSessionExists(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	exists, err := st.SessionExists(ctx, "missing")
	if err != nil {
		t.Fatalf("check missing session: %v", err)
	}
	if exists {
		t.Fatal("missing session reported as existing")
	}

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	exists, err = st.SessionExists(ctx, "s1")
	if err != nil {
		t.Fatalf("check existing session: %v", err)
	}
	if !exists {
		t.Fatal("existing session reported as missing")
	}
}

func TestDeleteSessionRemovesMessages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "m1", SessionID: "s1", Role: "user", Content: "hi"}); err != nil {
		t.Fatalf("append message: %v", err)
	}
	if err := st.DeleteSession(ctx, "s1"); err != nil {
		t.Fatalf("delete session: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("messages remaining = %d, want 0", len(messages))
	}
}

func TestToolCallsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "工具"}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	// 助手消息发起两个工具调用，必须完整持久化。
	assistant, err := st.AppendMessage(ctx, Message{
		ID:        "a1",
		SessionID: "s1",
		Role:      "assistant",
		ToolCalls: []ToolCall{
			{ID: "call_1", Name: "read", Arguments: `{"path":"a.txt"}`},
			{ID: "call_2", Name: "read", Arguments: `{"path":"."}`},
		},
	})
	if err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if assistant.Seq != 1 {
		t.Fatalf("assistant seq = %d, want 1", assistant.Seq)
	}

	// 两条工具结果按协议顺序跟随其后。
	if _, err := st.AppendMessage(ctx, Message{
		ID: "t1", SessionID: "s1", Role: "tool",
		Content: "文件内容", ToolName: "read", ToolCallID: "call_1",
	}); err != nil {
		t.Fatalf("append tool 1: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{
		ID: "t2", SessionID: "s1", Role: "tool",
		Content: "目录列表", ToolName: "read", ToolCallID: "call_2",
	}); err != nil {
		t.Fatalf("append tool 2: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(messages))
	}

	calls := messages[0].ToolCalls
	if len(calls) != 2 {
		t.Fatalf("tool calls = %d, want 2", len(calls))
	}
	if calls[0].ID != "call_1" || calls[0].Name != "read" ||
		calls[0].Arguments != `{"path":"a.txt"}` {
		t.Fatalf("tool call 0 = %+v", calls[0])
	}
	if calls[1].ID != "call_2" || calls[1].Name != "read" ||
		calls[1].Arguments != `{"path":"."}` {
		t.Fatalf("tool call 1 = %+v", calls[1])
	}

	// 每条 tool 消息的 tool_call_id 必须能在助手消息里找到对应项。
	known := map[string]struct{}{}
	for _, call := range calls {
		known[call.ID] = struct{}{}
	}
	for _, msg := range messages[1:] {
		if msg.Role != "tool" {
			t.Fatalf("unexpected role %q", msg.Role)
		}
		if _, ok := known[msg.ToolCallID]; !ok {
			t.Fatalf("tool message %q references unknown tool call %q", msg.ID, msg.ToolCallID)
		}
	}
}

func TestAppendMessageWithoutToolCalls(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "普通"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "m1", SessionID: "s1", Role: "user", Content: "hi"}); err != nil {
		t.Fatalf("append message: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}
	if messages[0].ToolCalls != nil {
		t.Fatalf("tool calls = %v, want nil", messages[0].ToolCalls)
	}
}

func TestSessionPinnedAndArchived(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	for _, id := range []string{"s1", "s2", "s3"} {
		if _, err := st.CreateSession(ctx, Session{ID: id, Title: id}); err != nil {
			t.Fatalf("create session %s: %v", id, err)
		}
	}
	// s3 最先创建，让它成为最旧的一条；随后置顶 s1。
	if err := st.SetSessionPinned(ctx, "s1", true); err != nil {
		t.Fatalf("pin session: %v", err)
	}
	if err := st.SetSessionArchived(ctx, "s2", true); err != nil {
		t.Fatalf("archive session: %v", err)
	}

	sessions, err := st.ListSessions(ctx)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("sessions = %d, want 3", len(sessions))
	}
	if sessions[0].ID != "s1" || !sessions[0].Pinned {
		t.Fatalf("first session = %+v, want pinned s1", sessions[0])
	}

	got, err := st.GetSession(ctx, "s2")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if !got.Archived || got.Pinned {
		t.Fatalf("session s2 = %+v, want archived only", got)
	}

	if err := st.SetSessionPinned(ctx, "s1", false); err != nil {
		t.Fatalf("unpin session: %v", err)
	}
	sessions, err = st.ListSessions(ctx)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if sessions[0].Pinned {
		t.Fatal("s1 should no longer be pinned")
	}
}

func TestAppendAndListApprovals(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "审批"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	records := []ApprovalRecord{
		{ID: "a1", SessionID: "s1", RequestID: "r1", ToolName: "write", Policy: "write", Approved: true, AlwaysAllow: true},
		{ID: "a2", SessionID: "s1", RequestID: "r2", ToolName: "bash", Policy: "exec", Approved: false, Reason: "拒绝"},
		{ID: "a3", SessionID: "s2", RequestID: "r3", ToolName: "read", Policy: "read", Approved: true},
	}
	for _, rec := range records {
		if err := st.AppendApproval(ctx, rec); err != nil {
			t.Fatalf("append approval %s: %v", rec.ID, err)
		}
	}

	scoped, err := st.ListApprovals(ctx, "s1", 0)
	if err != nil {
		t.Fatalf("list approvals: %v", err)
	}
	if len(scoped) != 2 {
		t.Fatalf("approvals = %d, want 2", len(scoped))
	}
	if scoped[0].ToolName != "bash" || scoped[0].Approved {
		t.Fatalf("latest approval = %+v, want rejected run_command", scoped[0])
	}
	if scoped[0].CreatedAt == 0 {
		t.Fatal("created_at should be filled")
	}

	all, err := st.ListApprovals(ctx, "", 2)
	if err != nil {
		t.Fatalf("list all approvals: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("all approvals = %d, want limit 2", len(all))
	}

	// 删除会话必须连带清理审计记录，避免孤儿行。
	if err := st.DeleteSession(ctx, "s1"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	all, err = st.ListApprovals(ctx, "", 0)
	if err != nil {
		t.Fatalf("list all approvals after delete: %v", err)
	}
	if len(all) != 1 || all[0].SessionID != "s2" {
		t.Fatalf("approvals after delete = %+v", all)
	}
}

func TestUsageAggregatesAcrossSessions(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	for _, id := range []string{"s1", "s2"} {
		if _, err := st.CreateSession(ctx, Session{ID: id, Title: id}); err != nil {
			t.Fatalf("create session %s: %v", id, err)
		}
	}
	messages := []Message{
		{ID: "m1", SessionID: "s1", Role: "assistant", PromptTokens: 100, CompletionTokens: 20, CachedTokens: 25},
		{ID: "m2", SessionID: "s1", Role: "assistant", PromptTokens: 200, CompletionTokens: 30, CachedTokens: 80},
		{ID: "m3", SessionID: "s2", Role: "assistant", PromptTokens: 50, CompletionTokens: 5, CachedTokens: 10},
		{ID: "m4", SessionID: "s2", Role: "assistant", PromptTokens: 40, cacheUnknown: true},
	}
	for _, msg := range messages {
		if _, err := st.AppendMessage(ctx, msg); err != nil {
			t.Fatalf("append message %s: %v", msg.ID, err)
		}
	}

	total, err := st.UsageTotalsAll(ctx)
	if err != nil {
		t.Fatalf("usage totals all: %v", err)
	}
	if total.PromptTokens != 390 || total.CompletionTokens != 55 || total.CachedTokens != 115 || total.CacheInputTokens != 350 {
		t.Fatalf("totals = %+v, want 390/55/115 with 350 cache-known input", total)
	}

	rows, err := st.UsageBySession(ctx, 0)
	if err != nil {
		t.Fatalf("usage by session: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].SessionID != "s1" || rows[0].PromptTokens != 300 || rows[0].CachedTokens != 105 || rows[0].CacheInputTokens != 300 || rows[0].Messages != 2 {
		t.Fatalf("top row = %+v, want s1 300 prompt / 105 cached over 2 messages", rows[0])
	}
	if rows[1].SessionID != "s2" || rows[1].PromptTokens != 90 || rows[1].CachedTokens != 10 || rows[1].CacheInputTokens != 50 {
		t.Fatalf("second row = %+v, want s2 90 prompt / 10 cached / 50 cache-known input", rows[1])
	}
}

// TestSettingsRoundTrip 验证全局偏好能写入并读回，缺失时回落到默认值。
func TestSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	// 空库时默认审批档位应为 suggest，而不是空串。
	empty, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("load empty settings: %v", err)
	}
	if empty.DefaultApproval != "suggest" {
		t.Fatalf("default approval = %q, want suggest", empty.DefaultApproval)
	}
	if empty.ContextTokens != 0 || empty.WorkDir != "" {
		t.Fatalf("empty settings = %+v, want zero context/workdir", empty)
	}

	if empty.MaxIterations != config.DefaultMaxIterations {
		t.Fatalf("default max iterations = %d, want %d", empty.MaxIterations, config.DefaultMaxIterations)
	}

	want := Settings{DefaultApproval: "auto-edit", ContextTokens: 120000, WorkDir: "D:\\work", MaxIterations: 250}
	if err := st.SaveSettings(ctx, want); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	got, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if got != want {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}

	// 覆盖写入必须生效，不得因主键冲突失败。
	want.ContextTokens = 64000
	if err := st.SaveSettings(ctx, want); err != nil {
		t.Fatalf("resave settings: %v", err)
	}
	got, err = st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("reload settings again: %v", err)
	}
	if got.ContextTokens != 64000 {
		t.Fatalf("context tokens = %d, want 64000", got.ContextTokens)
	}
}

func TestMaxIterationsMissingAndInvalid(t *testing.T) {
	st := newTestStore(t)
	ctx := t.Context()
	// 模拟升级前已有设置，但缺少 max_iterations 的数据库。
	if _, err := st.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, SettingRetryMax, "5"); err != nil {
		t.Fatal(err)
	}
	settings, err := st.LoadSettings(ctx)
	if err != nil || settings.MaxIterations != config.DefaultMaxIterations || settings.RetryMax != 5 {
		t.Fatalf("旧库设置 = %+v, err=%v", settings, err)
	}
	for _, value := range []string{"bad", "1.5", "0", "1001"} {
		if _, err := st.db.ExecContext(ctx, `INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, SettingMaxIterations, value); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LoadSettings(ctx); err == nil {
			t.Fatalf("无效迭代次数 %q 被接受", value)
		}
	}
}

// TestLoadSettingsRejectsCorruptValue 验证存量脏数据不会被静默当成 0。
func TestLoadSettingsRejectsCorruptValue(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?)`, SettingContextTokens, "abc"); err != nil {
		t.Fatalf("seed corrupt setting: %v", err)
	}
	if _, err := st.LoadSettings(ctx); err == nil {
		t.Fatal("load settings succeeded, want parse error")
	}
}

// TestSearchMessagesFindsContentAndEscapesWildcards 验证正文检索与通配符转义。
func TestSearchMessagesFindsContentAndEscapesWildcards(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	session, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "重构计划", ProviderID: providerID, ModelID: modelID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	contents := []string{
		"把 internal/store 的重试逻辑抽出来",
		"这个回答里没有那个词",
		"进度 100% 完成",
	}
	for i, content := range contents {
		if _, err := st.AppendMessage(ctx, Message{
			ID: fmt.Sprintf("m%d", i), SessionID: session.ID, Role: "user", Content: content,
		}); err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
	}

	hits, err := st.SearchMessages(ctx, "重试", 10)
	if err != nil {
		t.Fatalf("search messages: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if hits[0].SessionTitle != "重构计划" || hits[0].Role != "user" {
		t.Fatalf("hit = %+v, want session title and role filled", hits[0])
	}
	if !strings.Contains(hits[0].Snippet, "重试") {
		t.Fatalf("snippet = %q, want keyword included", hits[0].Snippet)
	}

	// 百分号必须当普通字符处理，否则会匹配到全部消息。
	percentHits, err := st.SearchMessages(ctx, "100%", 10)
	if err != nil {
		t.Fatalf("search percent: %v", err)
	}
	if len(percentHits) != 1 {
		t.Fatalf("percent hits = %d, want 1", len(percentHits))
	}

	// 空关键词不返回任何命中，避免把全表当成结果。
	emptyHits, err := st.SearchMessages(ctx, "   ", 10)
	if err != nil {
		t.Fatalf("search empty: %v", err)
	}
	if len(emptyHits) != 0 {
		t.Fatalf("empty hits = %d, want 0", len(emptyHits))
	}
}

// TestDeleteMessagesAfterTrimsTail 验证重新生成时按序号截断输出。
func TestDeleteMessagesAfterTrimsTail(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	session, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "t", ProviderID: providerID, ModelID: modelID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	user, err := st.AppendMessage(ctx, Message{ID: "u1", SessionID: session.ID, Role: "user", Content: "问题"})
	if err != nil {
		t.Fatalf("append user: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "a1", SessionID: session.ID, Role: "assistant", Content: "回答"}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	if err := st.DeleteMessagesAfter(ctx, session.ID, user.Seq); err != nil {
		t.Fatalf("delete after: %v", err)
	}
	remaining, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != "u1" {
		t.Fatalf("remaining = %+v, want only the user message", remaining)
	}
}

// TestDeleteMessageRemovesExactlyOneTurn 验证用户报告的完整操作序列：
// 发两条、两条都有回复，先删最新回复，再删那条提问，每次都只影响一轮。
//
// 第一轮：u1 → a1(tool_calls) → t1 → a2；第二轮：u2 → a3(tool_calls) → t2 → a4。
// 删除 a4（第二轮最终回复）应删掉 u2/a3/t2/a4，保留 u1/a1/t1/a2；
// 再删 u2 时应报错（已不存在），而不是往前误删第一轮。
func TestDeleteMessageRemovesExactlyOneTurn(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "t", ProviderID: providerID, ModelID: modelID,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	appendMsg := func(id, role, content string, calls ...ToolCall) Message {
		t.Helper()
		msg, err := st.AppendMessage(ctx, Message{
			ID: id, SessionID: "s1", Role: role, Content: content, ToolCalls: calls,
		})
		if err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
		return msg
	}

	appendMsg("u1", "user", "第一轮提问")
	appendMsg("a1", "assistant", "", ToolCall{ID: "c1", Name: "read", Arguments: "{}"})
	appendMsg("t1", "tool", "文件内容")
	appendMsg("a2", "assistant", "第一轮回答")
	u2 := appendMsg("u2", "user", "第二轮提问")
	appendMsg("a3", "assistant", "", ToolCall{ID: "c2", Name: "read", Arguments: "{}"})
	appendMsg("t2", "tool", "文件内容")
	appendMsg("a4", "assistant", "第二轮回答")

	if _, err := st.DeleteMessage(ctx, "s1", "a4"); err != nil {
		t.Fatalf("delete a4: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 4 || left[3].ID != "a2" {
		t.Fatalf("left = %v, want 只剩第一轮的 u1/a1/t1/a2", ids(left))
	}

	// 第二轮已被整轮删掉，再删它的提问必须报错，且不能带走第一轮。
	if _, err := st.DeleteMessage(ctx, "s1", u2.ID); err == nil {
		t.Fatalf("delete u2 = nil, want not found")
	}
	left, err = st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 4 {
		t.Fatalf("left = %v, want 第一轮不受影响", ids(left))
	}
}

// ids 把消息列表收缩成 id 序列，方便失败时报错。
func ids(msgs []Message) []string {
	out := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		out = append(out, msg.ID)
	}
	return out
}

// TestSetMessageFeedbackPersistsAndClears 验证评价只能取白名单值且能清除。
func TestSetMessageFeedbackPersistsAndClears(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	session, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "t", ProviderID: providerID, ModelID: modelID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	msg, err := st.AppendMessage(ctx, Message{ID: "a1", SessionID: session.ID, Role: "assistant", Content: "回答"})
	if err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	if err := st.SetMessageFeedback(ctx, msg.ID, FeedbackBad); err != nil {
		t.Fatalf("set bad feedback: %v", err)
	}
	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Feedback != FeedbackBad {
		t.Fatalf("feedback = %q, want %q", messages[0].Feedback, FeedbackBad)
	}

	// 空串表示清除评价，不能保留旧值。
	if err := st.SetMessageFeedback(ctx, msg.ID, ""); err != nil {
		t.Fatalf("clear feedback: %v", err)
	}
	messages, err = st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages after clear: %v", err)
	}
	if messages[0].Feedback != "" {
		t.Fatalf("feedback = %q, want cleared", messages[0].Feedback)
	}
}

// TestSetMessageFeedbackRejectsUnknownValue 验证非法评价不会被静默写入。
func TestSetMessageFeedbackRejectsUnknownValue(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	session, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "t", ProviderID: providerID, ModelID: modelID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	msg, err := st.AppendMessage(ctx, Message{ID: "a1", SessionID: session.ID, Role: "assistant"})
	if err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	if err := st.SetMessageFeedback(ctx, msg.ID, "perfect"); err == nil {
		t.Fatal("set feedback succeeded, want error for unknown value")
	}
	if err := st.SetMessageFeedback(ctx, "missing", FeedbackGood); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

// TestBranchSessionCopiesPrefixWithNewIDs 验证分支复制历史但重新编号与换 ID。
func TestBranchSessionCopiesPrefixWithNewIDs(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	source, err := st.CreateSession(ctx, Session{
		ID: "s1", Title: "原会话", ProviderID: providerID, ModelID: modelID,
		Reasoning: "medium", Approval: "auto-edit", WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "u1", SessionID: source.ID, Role: "user", Content: "第一问"}); err != nil {
		t.Fatalf("append user: %v", err)
	}
	second, err := st.AppendMessage(ctx, Message{
		ID: "a1", SessionID: source.ID, Role: "assistant", Content: "第一答",
		Feedback:  FeedbackGood,
		ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: `{"path":"a.txt"}`}},
	})
	if err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{ID: "u2", SessionID: source.ID, Role: "user", Content: "第二问"}); err != nil {
		t.Fatalf("append user 2: %v", err)
	}

	branch, err := st.BranchSession(ctx, source.ID, "s2", "原会话 · 分支", second.Seq)
	if err != nil {
		t.Fatalf("branch session: %v", err)
	}
	if branch.ID != "s2" || branch.Title != "原会话 · 分支" {
		t.Fatalf("branch = %+v, want id/title applied", branch)
	}
	// 会话级设置必须从源会话继承，否则分支后模型会莫名回落到默认值。
	if branch.ProviderID != providerID || branch.ModelID != modelID ||
		branch.Reasoning != "medium" || branch.Approval != "auto-edit" {
		t.Fatalf("branch settings = %+v, want inherited", branch)
	}
	// 工作目录属于会话级设置：不复制会让复制过来的相对路径指向另一个目录。
	if branch.WorkDir != source.WorkDir {
		t.Fatalf("branch workDir = %q, want %q", branch.WorkDir, source.WorkDir)
	}

	copied, err := st.ListMessages(ctx, branch.ID)
	if err != nil {
		t.Fatalf("list branch messages: %v", err)
	}
	if len(copied) != 2 {
		t.Fatalf("branch messages = %d, want 2", len(copied))
	}
	for i, msg := range copied {
		if msg.Seq != int64(i+1) {
			t.Fatalf("seq[%d] = %d, want %d", i, msg.Seq, i+1)
		}
		if msg.SessionID != branch.ID {
			t.Fatalf("sessionID[%d] = %q, want %q", i, msg.SessionID, branch.ID)
		}
		if msg.ID == "u1" || msg.ID == "a1" {
			t.Fatalf("message id reused: %q", msg.ID)
		}
	}
	if copied[1].Feedback != FeedbackGood {
		t.Fatalf("feedback = %q, want preserved", copied[1].Feedback)
	}
	if len(copied[1].ToolCalls) != 1 || copied[1].ToolCalls[0].ID != "c1" {
		t.Fatalf("tool calls = %+v, want preserved", copied[1].ToolCalls)
	}

	// 源会话不受影响：分支是复制而不是移动。
	origin, err := st.ListMessages(ctx, source.ID)
	if err != nil {
		t.Fatalf("list source messages: %v", err)
	}
	if len(origin) != 3 {
		t.Fatalf("source messages = %d, want 3", len(origin))
	}
}

// TestMessageStoppedRoundTrip 验证「已停止」随消息落库并能读回。
//
// 它是界面状态跨挂载/跨重启存活的唯一依据：
// 只存在内存的 runningSession 里，切会话后就变成「完成」。
func TestMessageStoppedRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)
	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "t", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	if _, err := st.AppendMessage(ctx, Message{
		ID: "m-stopped", SessionID: "s1", Role: "assistant", Content: "半截回答", Stopped: true,
	}); err != nil {
		t.Fatalf("append stopped message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, Message{
		ID: "m-normal", SessionID: "s1", Role: "assistant", Content: "完整回答",
	}); err != nil {
		t.Fatalf("append normal message: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(messages))
	}
	if !messages[0].Stopped {
		t.Fatalf("m-stopped.Stopped = false, want true")
	}
	if messages[1].Stopped {
		t.Fatalf("m-normal.Stopped = true, want false")
	}
}

// TestClearMessagesResetsSummaryAndBoundary 守护「清空聊天记录」的完整性。
//
// 消息、摘要、摘要边界必须一起清：只删消息会把 summary 与 summarized_until
// 留在半空，回放时摘要仍然生效但原文早已不在，用户看到的内容与模型看到的历史
// 会彻底不一致。context_used 也要归零，否则右栏占用条会一直顶在旧水位。
func TestClearMessagesResetsSummaryAndBoundary(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	providerID, modelID := seedProvider(t, st)

	if _, err := st.CreateSession(ctx, Session{ID: "s1", Title: "测试", ProviderID: providerID, ModelID: modelID}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	for i := 0; i < 3; i++ {
		// 消息 id 由调用方给出（appendMessageTx 不自动生成），这里显式指定。
		if _, err := st.AppendMessage(ctx, Message{
			ID: fmt.Sprintf("m%d", i), SessionID: "s1", Role: "user", Content: "内容",
		}); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}
	if _, err := st.MarkSummarized(ctx, "s1", "已摘要"); err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if err := st.SetSessionContextUsed(ctx, "s1", 48210); err != nil {
		t.Fatalf("set context used: %v", err)
	}

	deleted, err := st.ClearMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("clear messages: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("deleted = %d, want 3", deleted)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("清空后仍有 %d 条消息", len(messages))
	}

	summary, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.Summary != "" || summary.SummarizedUntil != 0 {
		t.Fatalf("摘要未归零：%+v", summary)
	}

	session, err := st.GetSession(ctx, "s1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.ContextUsed != 0 {
		t.Fatalf("ContextUsed = %d, want 0", session.ContextUsed)
	}
	// 会话本身必须留着：清空历史不是删会话。
	if session.Title != "测试" {
		t.Fatalf("Title = %q, want 保留原标题", session.Title)
	}
}
