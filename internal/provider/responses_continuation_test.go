package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

// 每个脚本步骤都检查物理连接、续接 ID 和输入数量，避免仅凭请求次数判断复用。
type socketStep struct {
	conn   int32
	parent string
	count  int
	events []string
}

func scriptedSocket(t *testing.T, steps ...socketStep) Credentials {
	t.Helper()
	return checkedSocket(t, nil, steps...)
}

func checkedSocket(t *testing.T, check func(int, gjson.Result), steps ...socketStep) Credentials {
	t.Helper()
	var opens, calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		n := opens.Add(1)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		for {
			_, body, err := conn.Read(ctx)
			if err != nil {
				return
			}
			i := int(calls.Add(1)) - 1
			if i >= len(steps) {
				t.Errorf("unexpected create %d", i+1)
				return
			}
			step := steps[i]
			req := gjson.ParseBytes(body)
			prev := req.Get("previous_response_id")
			if n != step.conn || prev.Str != step.parent || prev.Exists() != (step.parent != "") || len(req.Get("input").Array()) != step.count || req.Get("store").Raw != "false" || req.Get("type").Str != "response.create" {
				t.Errorf("create %d: socket %d, parent %q, input %s", i+1, n, prev.Str, req.Get("input").Raw)
			}
			if check != nil {
				check(i, req)
			}
			frames := step.events
			if frames == nil {
				frames = []string{fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","id":"resp_%d","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`, i+1)}
			}
			for _, frame := range frames {
				if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}))
	pool := &ResponseSockets{}
	t.Cleanup(func() {
		pool.Close()
		server.Close()
		if got := int(calls.Load()); got != len(steps) {
			t.Errorf("expected %d creates, got %d", len(steps), got)
		}
	})
	return Credentials{Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL, APIKey: "test", ModelName: "model", Responses: config.ResponsesOptions{Transport: config.TransportWS}, PromptPurpose: "chat", PromptSessionID: "session", Sockets: pool}
}

func socketTurn(t *testing.T, c Credentials, history []*schema.Message) []*schema.Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out, err := newResponsesModel(c).Generate(ctx, history)
	if err != nil || out.Content != "ok" {
		t.Fatalf("reply %+v, error %v", out, err)
	}
	return append(history, out, schema.UserMessage("more"))
}

func TestResponsesSocketInstructionLifecycle(t *testing.T) {
	const first = "  内置\n\n规则 A\n保持换行  "
	const changed = "  内置\n\n规则 B"
	const expired = `{"type":"error","error":{"code":"previous_response_not_found"}}`
	want := []string{first, "", first, "", changed, "", "", ""}
	creds := checkedSocket(t, func(i int, req gjson.Result) {
		input := req.Get("input")
		if req.Get("instructions").Exists() {
			t.Errorf("create %d: unexpected top-level instructions", i+1)
		}
		if want[i] != "" {
			if input.Get("0.role").Str != "developer" || input.Get("0.content").Str != want[i] || input.Get("1.content").Str != "hello" {
				t.Errorf("create %d: incomplete or stale developer prefix", i+1)
			}
		} else if input.Get(`#(role=="developer")`).Exists() || input.Get("0.role").Str != "user" {
			t.Errorf("create %d: unexpected developer message", i+1)
		}
		if req.Get("previous_response_id").Exists() && input.Get("0.content").Str != "more" {
			t.Errorf("create %d: wrong delta", i+1)
		}
	}, socketStep{1, "", 2, nil}, socketStep{1, "resp_1", 1, []string{expired}},
		socketStep{2, "", 4, nil}, socketStep{2, "resp_3", 1, nil},
		socketStep{3, "", 8, nil}, socketStep{3, "resp_5", 1, nil},
		socketStep{4, "", 11, nil}, socketStep{4, "resp_7", 1, nil})
	creds.Responses.InstructionMode = config.InstructionDeveloper
	history := []*schema.Message{schema.SystemMessage("  内置"), schema.SystemMessage("规则 A\n保持换行  "), schema.UserMessage("hello")}
	for range 3 {
		history = socketTurn(t, creds, history)
	}
	history[1] = schema.SystemMessage("规则 B")
	for range 2 {
		history = socketTurn(t, creds, history)
	}
	history = history[2:]
	for range 2 {
		history = socketTurn(t, creds, history)
	}
}

// 在相同会话和历史上切换模式，每次切换都要重建；原生续接仍须重复发顶层指令。
func TestResponsesSocketInstructionModeSwitch(t *testing.T) {
	creds := checkedSocket(t, func(i int, req gjson.Result) {
		input := req.Get("input")
		if i == 2 || i == 3 {
			if req.Get("instructions").Exists() || (i == 2 && (input.Get("0.role").Str != "developer" || input.Get("0.content").Str != "rules")) {
				t.Errorf("create %d: unexpected developer request", i+1)
			}
		} else if req.Get("instructions").Str != "rules" || input.Get(`#(role=="developer")`).Exists() {
			t.Errorf("create %d: missing or duplicated native instructions", i+1)
		}
		if req.Get("previous_response_id").Exists() && input.Get("0.content").Str != "more" {
			t.Errorf("create %d: wrong delta", i+1)
		}
	}, socketStep{1, "", 1, nil}, socketStep{1, "resp_1", 1, nil},
		socketStep{2, "", 6, nil}, socketStep{2, "resp_3", 1, nil},
		socketStep{3, "", 9, nil}, socketStep{3, "resp_5", 1, nil})
	history := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("hello")}
	for _, mode := range []string{"", config.InstructionDeveloper, config.InstructionNative} {
		creds.Responses.InstructionMode = mode
		for range 2 {
			history = socketTurn(t, creds, history)
		}
	}
}

func TestResponsesSocketRecoverContinuation(t *testing.T) {
	for name, event := range map[string]string{
		"evicted":     `{"type":"error","status":400,"error":{"code":"previous_response_not_found","param":"previous_response_id"}}`,
		"expired":     `{"type":"error","error":{"code":"websocket_connection_limit_reached"}}`,
		"failed":      `{"type":"response.failed","response":{"error":{"code":"previous_response_not_found"}}}`,
		"unsupported": `{"type":"error","error":{"code":"unsupported_parameter","param":"previous_response_id"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			creds := scriptedSocket(t, socketStep{1, "", 1, nil}, socketStep{1, "resp_1", 1, []string{event}}, socketStep{2, "", 3, nil}, socketStep{2, "resp_3", 1, nil})
			history := retryStreamInput()
			for range 3 {
				history = socketTurn(t, creds, history)
			}
		})
	}
}

func TestResponsesSocketDoesNotReplayAfterOutputOrOtherErrors(t *testing.T) {
	for name, frames := range map[string][]string{
		"partial":         {`{"type":"response.output_text.delta","delta":"visible"}`, `{"type":"error","error":{"code":"previous_response_not_found"}}`},
		"rate_limit":      {`{"type":"error","status":429,"error":{"code":"rate_limit_exceeded"}}`},
		"other_parameter": {`{"type":"error","status":400,"error":{"code":"unsupported_parameter","param":"reasoning"}}`},
		"incomplete":      {`{"type":"response.incomplete","response":{"id":"bad","incomplete_details":{"reason":"max_output_tokens"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			creds := scriptedSocket(t, socketStep{1, "", 1, nil}, socketStep{1, "resp_1", 1, frames}, socketStep{2, "", 3, nil})
			history := socketTurn(t, creds, retryStreamInput())
			if _, err := newResponsesModel(creds).Generate(t.Context(), history); err == nil {
				t.Fatal("unexpected recovery")
			}
			socketTurn(t, creds, history)
		})
	}
}

func TestResponsesSocketHistoryAndScope(t *testing.T) {
	c := scriptedSocket(t, socketStep{1, "", 1, nil}, socketStep{2, "", 3, nil}, socketStep{1, "resp_1", 1, nil}, socketStep{3, "", 5, nil}, socketStep{4, "", 7, nil}, socketStep{5, "", 9, nil}, socketStep{6, "", 11, nil})
	history := socketTurn(t, c, retryStreamInput())
	other := c
	other.PromptSessionID = "another"
	socketTurn(t, other, history)
	history = socketTurn(t, c, history)
	history[1] = schema.AssistantMessage("modified", nil)
	history = socketTurn(t, c, history)
	c.APIKey = "rotated"
	history = socketTurn(t, c, history)
	c.ModelName = "new-model"
	history = socketTurn(t, c, history)
	history = append([]*schema.Message{schema.SystemMessage("changed instructions")}, history...)
	socketTurn(t, c, history)
}

func TestResponsesSocketNoIDAndCompat(t *testing.T) {
	c := scriptedSocket(t, socketStep{1, "", 2, []string{`{"type":"response.output_text.delta","delta":"ok"}`, `{"type":"response.completed","response":{"status":"completed"}}`}}, socketStep{2, "", 4, nil}, socketStep{2, "resp_2", 1, nil})
	c.Responses.InstructionMode = config.InstructionCompat
	c.Responses.CacheTTL = "12h"
	history := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("hi")}
	for range 3 {
		m, err := NewChatModel(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		out, err := m.Generate(t.Context(), history)
		if err != nil || out.Content != "ok" {
			t.Fatalf("reply %+v, error %v", out, err)
		}
		history = append(history, out, schema.UserMessage("again"))
	}
}

func TestResponsesSocketParallelToolRounds(t *testing.T) {
	const calls = `{"type":"response.completed","response":{"status":"completed","id":"resp_1","output":[{"type":"function_call","id":"f1","call_id":"x","name":"glob","arguments":"{}"},{"type":"function_call","id":"f2","call_id":"y","name":"glob","arguments":"{}"}]}}`
	const item = `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"f3","call_id":"z","name":"glob","arguments":"{}"}}`
	const done = `{"type":"response.completed","response":{"id":"resp_2","status":"completed"}}`
	c := scriptedSocket(t, socketStep{1, "", 1, []string{calls}}, socketStep{1, "resp_1", 2, []string{item, done}}, socketStep{1, "resp_2", 1, nil}, socketStep{1, "resp_3", 1, nil})
	c.Responses.CacheTTL = "30m"
	m := newResponsesModel(c)
	history := retryStreamInput()
	for i, ids := range [][]string{{"y", "x"}, {"z"}} {
		msg, err := m.Generate(t.Context(), history)
		if err != nil || len(msg.ToolCalls) != len(ids) {
			t.Fatalf("round %d: %+v %v", i, msg, err)
		}
		history = append(history, msg)
		for _, id := range ids {
			history = append(history, schema.ToolMessage("result-"+id, id))
		}
	}
	history = socketTurn(t, c, history)
	// 下一轮从库里按 x、y 回放，上一轮实时发出的是 y、x。
	// 不能因为早先一批工具的结果顺序不同就丢掉 resp_3。
	history[2], history[3] = history[3], history[2]
	socketTurn(t, c, history)
}

func TestResponsesSocketToolReplayKeepsWireOrder(t *testing.T) {
	c := Credentials{ModelName: "test", Responses: config.ResponsesOptions{Transport: config.TransportWS, CacheTTL: "30m"}}
	m := newResponsesModel(c)
	assistant := schema.AssistantMessage("", []schema.ToolCall{
		{ID: "x", Type: "function", Function: schema.FunctionCall{Name: "glob", Arguments: `{}`}},
		{ID: "y", Type: "function", Function: schema.FunctionCall{Name: "glob", Arguments: `{}`}},
	})
	messages := []*schema.Message{assistant, schema.ToolMessage("first", "y"), schema.ToolMessage("last", "x")}
	req, err := m.request(messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	input := gjson.GetBytes(data, "input")
	if input.Get("2.call_id").Str != "y" || input.Get("3.call_id").Str != "x" || !input.Get("3.output.0.prompt_cache_breakpoint").Exists() || input.Get("2.output.0.prompt_cache_breakpoint").Exists() {
		t.Fatalf("fingerprinting changed the outbound order or breakpoint: %s", input.Raw)
	}
}

func TestResponsesSocketToolReplayBoundaries(t *testing.T) {
	toolBatch := func(ids ...string) *schema.Message {
		var calls []schema.ToolCall
		for _, id := range ids {
			calls = append(calls, schema.ToolCall{ID: id, Type: "function", Function: schema.FunctionCall{Name: "glob", Arguments: `{}`}})
		}
		return schema.AssistantMessage("", calls)
	}
	x, y := schema.ToolMessage("one", "x"), schema.ToolMessage("two", "y")
	z := schema.ToolMessage("three", "z")
	pair := toolBatch("x", "y")
	separator := schema.UserMessage("notice")
	cases := []struct {
		name         string
		sent, replay []*schema.Message
		reuse        bool
	}{
		{"same batch", []*schema.Message{pair, x, y}, []*schema.Message{pair, y, x}, true},
		{"both results swapped between ids", []*schema.Message{pair, x, y}, []*schema.Message{pair, schema.ToolMessage("one", "y"), schema.ToolMessage("two", "x")}, false},
		{"empty id", []*schema.Message{toolBatch("", "y"), schema.ToolMessage("one", ""), y}, []*schema.Message{toolBatch("", "y"), y, schema.ToolMessage("one", "")}, false},
		{"changed output", []*schema.Message{pair, x, y}, []*schema.Message{pair, y, schema.ToolMessage("edited", "x")}, false},
		{"changed call id", []*schema.Message{pair, x, y}, []*schema.Message{pair, y, schema.ToolMessage("one", "z")}, false},
		{"changed calls", []*schema.Message{pair, x, y}, []*schema.Message{toolBatch("y", "x"), y, x}, false},
		{"missing result", []*schema.Message{pair, x, y}, []*schema.Message{pair, x}, false},
		{"extra result", []*schema.Message{pair, x, y}, []*schema.Message{pair, x, y, z}, false},
		{"duplicate id", []*schema.Message{pair, x, schema.ToolMessage("other", "x")}, []*schema.Message{pair, schema.ToolMessage("other", "x"), x}, false},
		{"partial batch", []*schema.Message{toolBatch("x", "y", "z"), x, y}, []*schema.Message{toolBatch("x", "y", "z"), y, x}, false},
		{"different batches", []*schema.Message{pair, x, y, toolBatch("z"), z}, []*schema.Message{pair, x, z, toolBatch("z"), y}, false},
		{"interleaved message", []*schema.Message{pair, x, separator, y}, []*schema.Message{pair, y, separator, x}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 每条工具结果对应一个输入项；第一批两次调用各占一个输入项。
			count := func(msgs []*schema.Message) int {
				total := 0
				for _, msg := range msgs {
					total += max(1, len(msg.ToolCalls))
				}
				return total
			}
			next := socketStep{2, "", count(tc.replay) + 2, nil}
			if tc.reuse {
				next = socketStep{1, "resp_1", 1, nil}
			}
			c := scriptedSocket(t, socketStep{1, "", count(tc.sent), nil}, next)
			history := socketTurn(t, c, tc.sent)
			replay := append(tc.replay, history[len(tc.sent):]...)
			socketTurn(t, c, replay)
		})
	}
}

func TestResponsesSocketLeaseAndExpiry(t *testing.T) {
	c := scriptedSocket(t, socketStep{1, "", 1, nil}, socketStep{2, "", 3, nil}, socketStep{3, "", 5, nil})
	history := socketTurn(t, c, retryStreamInput())
	scope := newSocketScope(c)
	ctx, lease, conn := scope.take(t.Context())
	if conn == nil || lease == nil {
		t.Fatal("idle connection missing")
	}
	if _, other, overlap := scope.take(t.Context()); other != nil || overlap != nil {
		t.Fatal("overlapping readers got shared connection")
	}
	conn.opened = time.Now().Add(-socketMaxAge)
	scope.release(lease, conn)
	history = socketTurn(t, c, history)
	ctx, lease, conn = scope.take(t.Context())
	c.Sockets.Drop(c.PromptSessionID)
	if ctx.Err() != context.Canceled {
		t.Fatal("Drop did not cancel active lease")
	}
	scope.release(lease, conn)
	socketTurn(t, c, history)
	c.Sockets.Close()
	if _, err := newResponsesModel(c).Generate(t.Context(), history); err == nil {
		t.Fatal("closed pool opened a socket")
	}
}
