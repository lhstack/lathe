package tools

import (
	"context"
	"strings"
	"testing"
)

// TestTodoToolReplacesWholeList 验证待办工具整体替换语义与推送回调。
func TestTodoToolReplacesWholeList(t *testing.T) {
	list := NewTodoList()
	var pushed []TodoItem
	tool := TodoTool(list, func(items []TodoItem) {
		pushed = items
	})

	args := `{"todos":[` +
		`{"id":"1","content":"读代码","status":"completed"},` +
		`{"id":"2","content":"改代码","active_form":"正在改代码","status":"in_progress"}]}`
	out, err := tool.Run(context.Background(), args)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "共 2 项") || !strings.Contains(out, "已完成 1 项") {
		t.Fatalf("out = %q, want item counts", out)
	}

	snapshot := list.Snapshot()
	if len(snapshot) != 2 {
		t.Fatalf("snapshot = %+v, want 2 items", snapshot)
	}
	// active_form 缺省时回落到 content，避免界面出现空文案。
	if snapshot[0].ActiveForm != "读代码" {
		t.Fatalf("active_form = %q, want fallback to content", snapshot[0].ActiveForm)
	}
	if snapshot[1].ActiveForm != "正在改代码" {
		t.Fatalf("active_form = %q, want 正在改代码", snapshot[1].ActiveForm)
	}
	if len(pushed) != 2 {
		t.Fatalf("pushed = %+v, want 2 items", pushed)
	}

	// 再次调用只提交一项，旧项必须被删除。
	if _, err := tool.Run(context.Background(), `{"todos":[{"id":"3","content":"总结","status":"pending"}]}`); err != nil {
		t.Fatalf("run second: %v", err)
	}
	if got := list.Snapshot(); len(got) != 1 || got[0].ID != "3" {
		t.Fatalf("snapshot = %+v, want only item 3", got)
	}
}

// TestTodoToolRejectsInvalidInput 验证非法清单被显式拒绝。
func TestTodoToolRejectsInvalidInput(t *testing.T) {
	tool := TodoTool(NewTodoList(), nil)

	cases := []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{"todos":[{"content":"a","status":"pending"}]}`, "id 与 content 都是必填"},
		{"bad status", `{"todos":[{"id":"1","content":"a","status":"done"}]}`, "不是合法取值"},
		{
			"two in progress",
			`{"todos":[{"id":"1","content":"a","status":"in_progress"},{"id":"2","content":"b","status":"in_progress"}]}`,
			"只允许一项待办是 in_progress",
		},
		{
			"duplicate id",
			`{"todos":[{"id":"1","content":"a","status":"pending"},{"id":"1","content":"b","status":"pending"}]}`,
			"重复了",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := tool.Run(context.Background(), c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// TestBuiltinIncludesTodoOnlyWhenRequested 验证待办工具按需装配。
func TestBuiltinIncludesTodoOnlyWhenRequested(t *testing.T) {
	without := Builtin(BuiltinOptions{WorkDir: t.TempDir()})
	for _, tool := range without {
		if tool.Name == "todo_write" {
			t.Fatal("todo_write should not be registered without a TodoList")
		}
	}

	with := Builtin(BuiltinOptions{WorkDir: t.TempDir(), Todos: NewTodoList()})
	var found bool
	for _, tool := range with {
		if tool.Name == "todo_write" {
			found = true
		}
	}
	if !found {
		t.Fatal("todo_write should be registered when a TodoList is provided")
	}
}
