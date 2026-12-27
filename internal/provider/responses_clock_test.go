package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/coder/websocket"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

type testPersistentClock struct {
	completed bool
}

func (c *testPersistentClock) Begin() (TurnTime, error) {
	now := time.Date(2027, 2, 2, 4, 5, 6, 0, time.UTC)
	return TurnTime{Current: now, Deadline: now.Add(24 * time.Hour)}, nil
}
func (c *testPersistentClock) Complete(bool) { c.completed = true }

func TestPersistentReasoningSocketBudget(t *testing.T) {
	m := socketTestModel(t, func(ctx context.Context, conn *websocket.Conn, body []byte) {
		input := gjson.GetBytes(body, "input").Array()
		if len(input) != 4 || input[1].Get("type").String() != "function_call_output" || input[2].Get("role").String() != "user" || input[3].Get("role").String() != "developer" || !strings.Contains(input[3].Get("content").String(), "2027-02-03 04:05:06 UTC") || gjson.GetBytes(body, "reasoning.effort").String() != "disabled" || gjson.GetBytes(body, "reasoning.experimental").Exists() || gjson.GetBytes(body, `tools.#(type=="clock")`).Exists() {
			t.Errorf("unexpected input: %s", body)
		}
		for _, event := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning_deadline","id":"rd","reason":"updated","deadline":"2022-01-01T00:00:00Z"}}`,
			`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"ok"}]}]}}`,
		} {
			if err := conn.Write(ctx, websocket.MessageText, []byte(event)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.Read(ctx)
	})
	clock := &testPersistentClock{}
	m.effort, m.clock = config.ReasoningPersistent, clock
	call := schema.ToolCall{ID: "c", Type: "function", Function: schema.FunctionCall{Name: "read", Arguments: `{}`}}
	msg, err := m.Generate(t.Context(), []*schema.Message{schema.AssistantMessage("", []schema.ToolCall{call}), schema.ToolMessage("ok", "c"), schema.UserMessage("继续")})
	if err != nil || !clock.completed {
		t.Fatalf("result %+v clock %+v err %v", msg, clock, err)
	}
	replay, err := json.Marshal(responseAssistantInput(msg, true))
	if err != nil || gjson.GetBytes(replay, "#").Int() != 1 || gjson.GetBytes(replay, "0.phase").String() != "final_answer" {
		t.Fatalf("final answer replay: %s %v", replay, err)
	}
}

func TestPersistentClockCompatKeepsUserCacheBoundary(t *testing.T) {
	m := &responsesModel{
		name: "test", effort: config.ReasoningPersistent, clock: &testPersistentClock{},
		options: config.ResponsesOptions{InstructionMode: config.InstructionCompat, CacheTTL: "12h"},
	}
	req, err := m.request([]*schema.Message{schema.UserMessage("question")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	input := gjson.GetBytes(data, "input")
	if input.Get("0.content.0.text").Str != "question" || input.Get("0.content.0.prompt_cache_breakpoint.ttl").Str != "12h" {
		t.Fatalf("real user message lost its cache boundary: %s", input)
	}
	reminder := input.Get("1")
	if input.Get("#").Int() != 2 || reminder.Get("role").Str != "user" || !strings.HasPrefix(reminder.Get("content").Str, InstructionPrefix+"The task deadline is ") || strings.Contains(reminder.Raw, "prompt_cache_breakpoint") {
		t.Fatalf("unexpected compat reminder: %s", input)
	}
}

func TestClockTimeOutputStaysJSONStringWithCache(t *testing.T) {
	const result = `{"current_time":"2031-01-02 11:30:00 UTC"}`
	messages := []*schema.Message{
		schema.UserMessage("question"),
		schema.AssistantMessage("", []schema.ToolCall{
			{ID: "time", Function: schema.FunctionCall{Name: ClockTimeTool, Arguments: `{}`}},
			{ID: "other", Function: schema.FunctionCall{Name: "curr_time", Arguments: `{}`}},
			{ID: "sleep", Function: schema.FunctionCall{Name: ClockSleepTool, Arguments: `{"duration_ms":1}`}},
		}),
		schema.ToolMessage(result, "other"),
		schema.ToolMessage("Sleep completed.", "sleep"),
		schema.ToolMessage(result, "time"),
	}
	for _, ttl := range []string{"30m", "12h"} {
		m := &responsesModel{
			name: "test", effort: config.ReasoningPersistent, clock: &testPersistentClock{},
			tools:   []*schema.ToolInfo{{Name: ClockTimeTool}, {Name: ClockSleepTool}, {Name: "curr_time"}},
			options: config.ResponsesOptions{CacheTTL: ttl},
		}
		req, err := m.request(messages, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		input := gjson.GetBytes(data, "input")
		outputs := input.Get(`#(type=="function_call_output")#`)
		clock := outputs.Get(`#(call_id=="time").output`)
		if clock.Type != gjson.String || clock.Str != result || outputs.Get(`#(call_id=="other").output.0.text`).Str != result ||
			outputs.Get(`#(call_id=="sleep").output.0.prompt_cache_breakpoint.ttl`).Str != ttl || input.Get("0.content.0.prompt_cache_breakpoint.ttl").Str != ttl {
			t.Fatalf("ttl %s: unexpected cached outputs or breakpoints: %s", ttl, input)
		}
	}
}

func TestPersistentReasoningLegacyHistoryAndNamespaceIsolation(t *testing.T) {
	msg := schema.AssistantMessage("ok", nil)
	msg.Extra = map[string]any{responseTailKey: []store.ResponseReasoningItem{
		{Type: "configuration_update"}, {Type: "clock_call"}, {Type: "clock_call_output"}, {Type: "reasoning_deadline"}, {Type: "current_time_reminder"},
		{Type: "reasoning", ID: "rs", Encrypted: "keep"}, {Type: "message", Phase: "final_answer", TextBytes: 2},
	}}
	replay, err := json.Marshal(responseAssistantInput(msg, true))
	if err != nil || gjson.GetBytes(replay, "#").Int() != 2 || gjson.GetBytes(replay, "0.encrypted_content").String() != "keep" || gjson.GetBytes(replay, "1.phase").String() != "final_answer" {
		t.Fatalf("legacy replay: %s %v", replay, err)
	}
	for _, tc := range []struct {
		ns, name string
		active   bool
	}{
		{"clock", "sleep", false}, {"unknown", "read", true}, {"clock", "bash", true}, {"", ClockSleepTool, true},
	} {
		result := &responses.Response{Output: []responses.ResponseOutputItemUnion{{Type: "function_call", CallID: "c", Namespace: tc.ns, Name: tc.name}}}
		if _, err := responseMessage(result, tc.active); err == nil {
			t.Fatalf("unexpected function dispatch: %+v", tc)
		}
	}
}

func TestPersistentClockStreamNamespaceOnDone(t *testing.T) {
	item := responses.ResponseOutputItemUnion{Type: "function_call", ID: "fc", CallID: "call", Name: "curr_time", Namespace: "clock"}
	s := responseStream{clock: &testPersistentClock{}, items: map[int64]responses.ResponseOutputItemUnion{0: item}}
	item.Namespace = ""
	msg, err := s.finish(responses.Response{Output: []responses.ResponseOutputItemUnion{item}})
	if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Name != ClockTimeTool {
		t.Fatalf("namespace lost: %+v, %v", msg, err)
	}
}

func TestPersistentClockStreamNamespaceDoesNotCrossCalls(t *testing.T) {
	done := responses.ResponseOutputItemUnion{Type: "function_call", CallID: "clock-call", Namespace: "clock", Name: "curr_time"}
	s := responseStream{clock: &testPersistentClock{}, items: map[int64]responses.ResponseOutputItemUnion{0: done}}
	other := responses.ResponseOutputItemUnion{Type: "function_call", CallID: "ordinary-call", Name: "read"}
	msg, err := s.finish(responses.Response{Output: []responses.ResponseOutputItemUnion{other}})
	if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != other.CallID || msg.ToolCalls[0].Function.Name != other.Name {
		t.Fatalf("different call inherited a clock namespace: %+v, %v", msg, err)
	}
}
