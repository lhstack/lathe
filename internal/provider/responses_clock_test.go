package provider

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/coder/websocket"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

type testPersistentClock struct {
	deadline, reason string
	completed        bool
}

func (c *testPersistentClock) Begin(toolResults bool) bool { return toolResults }
func (c *testPersistentClock) Observe(deadline, reason string) {
	c.deadline, c.reason = deadline, reason
}
func (c *testPersistentClock) Complete(bool) { c.completed = true }

func TestPersistentReasoningSocketRenewal(t *testing.T) {
	const deadline = "2027-02-03T04:05:06.123Z"
	m := socketTestModel(t, func(ctx context.Context, conn *websocket.Conn, body []byte) {
		input := gjson.GetBytes(body, "input").Array()
		if len(input) != 4 || input[1].Get("type").String() != "function_call_output" || input[2].Get("role").String() != "user" || input[3].Get("type").String() != "configuration_update" || input[3].Get("reasoning.experimental.persistent.deadline").String() != "24h" || !gjson.GetBytes(body, `tools.#(type=="clock")`).Exists() {
			t.Errorf("unexpected input: %s", body)
		}
		for _, event := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning_deadline","id":"rd","reason":"updated","deadline":"` + deadline + `"}}`,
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
	if err != nil || !clock.completed || clock.deadline != deadline || clock.reason != "updated" {
		t.Fatalf("result %+v clock %+v err %v", msg, clock, err)
	}
	replay, err := json.Marshal(responseAssistantInput(msg, true))
	if err != nil || gjson.GetBytes(replay, "0.type").String() != "configuration_update" || gjson.GetBytes(replay, "1.deadline").String() != deadline || gjson.GetBytes(replay, "2.phase").String() != "final_answer" {
		t.Fatalf("final answer replay: %s %v", replay, err)
	}
}

func TestPersistentReasoningRequiresServerDeadline(t *testing.T) {
	observer := &testPersistentClock{}
	clock := responseClock{observer: observer, renewing: true}
	var result responses.Response
	if err := json.Unmarshal([]byte(`{"status":"completed","output":[
		{"type":"configuration_update","id":"cnfu","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}},
		{"type":"current_time_reminder","id":"now","current_time":"2027-02-03T04:05:06Z"},
		{"type":"message","content":[{"type":"output_text","text":"ok"}]}
	]}`), &result); err != nil {
		t.Fatal(err)
	}
	msg, err := clock.message(&result, true, false)
	if err != nil || !observer.completed || observer.deadline != "" {
		t.Fatalf("configuration echo is not a deadline: %+v, %v", observer, err)
	}
	for _, item := range responseAssistantInput(msg, true) {
		if in := item.OfResponseInputItemUnion; in != nil && in.OfConfigurationUpdate != nil {
			t.Fatal("unconfirmed update was replayed")
		}
	}
	if clock.observe(responses.ResponseOutputItemUnion{Type: "reasoning_deadline", Reason: "updated", Deadline: "24h"}) || observer.deadline != "" {
		t.Fatal("relative duration is not a UTC cutoff")
	}
}
