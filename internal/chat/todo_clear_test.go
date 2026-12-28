package chat

import (
	"context"
	"testing"

	"lathe/internal/events"
	"lathe/internal/tools"
)

// TestClearMessagesDropsTodos 守护「清空聊天记录后待办还挂着」这一报障。
//
// 待办有内存和会话快照两份状态。清空历史却不删它，
// 界面下次 loadTodos 会把上一份清单原样拉回来，而对话原文早就不在了。
//
// 因此这里是两件事一起验：
//  1. ClearMessages 之后 TodoList 必须为空；
//  2. 必须推一条空清单的 agent:todos，否则前端可能还挂着旧卡。
func TestClearMessagesDropsTodos(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	recorder := &cancelEventRecorder{}
	service.emitter = recorder

	// 造一份清单：一项已完成、一项进行中。
	list, err := service.sessionTodoList(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	list.Replace([]tools.TodoItem{
		{ID: "1", Content: "读文件", ActiveForm: "正在读文件", Status: tools.TodoCompleted},
		{ID: "2", Content: "改代码", ActiveForm: "正在改代码", Status: tools.TodoInProgress},
	})
	if got := service.TodoList(session.ID); len(got) != 2 {
		t.Fatalf("TodoList = %d 项, want 2", len(got))
	}

	if err := service.ClearMessages(ctx, session.ID); err != nil {
		t.Fatalf("ClearMessages: %v", err)
	}

	if got := service.TodoList(session.ID); len(got) != 0 {
		t.Fatalf("清空历史后 TodoList 仍有 %d 项：%+v", len(got), got)
	}

	payload, ok := recorder.find(events.NameAgentTodos)
	if !ok {
		t.Fatal("清空历史后没有推 agent:todos 事件")
	}
	todos, ok := payload.(events.Todos)
	if !ok {
		t.Fatalf("payload = %T, want events.Todos", payload)
	}
	if todos.SessionID != session.ID {
		t.Fatalf("SessionID = %q, want %q", todos.SessionID, session.ID)
	}
	if len(todos.Items) != 0 {
		t.Fatalf("推送的清单不是空的：%+v", todos.Items)
	}
}

// TestClearMessagesWithoutTodosSkipsEvent 验证「本来就没有清单」时不发空事件。
//
// 空清单推送会让面板闪一下；从未有过清单的会话不该有这条噪音。
func TestClearMessagesWithoutTodosSkipsEvent(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	recorder := &cancelEventRecorder{}
	service.emitter = recorder

	if err := service.ClearMessages(ctx, session.ID); err != nil {
		t.Fatalf("ClearMessages: %v", err)
	}
	if _, ok := recorder.find(events.NameAgentTodos); ok {
		t.Fatal("没有待办时不该推 agent:todos")
	}
}

// TestDeleteSessionDropsTodos 守住删除会话那条路径（本次重构抽成了 clearTodos）。
func TestDeleteSessionDropsTodos(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	list, err := service.sessionTodoList(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	list.Replace([]tools.TodoItem{
		{ID: "1", Content: "干活", Status: tools.TodoPending},
	})

	if err := service.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if got := service.TodoList(session.ID); len(got) != 0 {
		t.Fatalf("删除会话后 TodoList 仍有 %d 项", len(got))
	}
}
