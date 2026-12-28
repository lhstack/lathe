package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func menuTool(id, menu, args string) schema.ToolCall {
	return schema.ToolCall{ID: id, Type: "function", Function: schema.FunctionCall{Name: menu, Arguments: args}}
}

func TestControlMenuRegistry(t *testing.T) {
	s, st, _, model := newTestService(t)
	defer s.Close()
	newSession(t, st, model)
	want := strings.Fields("control chat providers model_catalog prompts mcp skills tasks usage terminal files settings")
	tools := controlTools()
	if len(tools) != len(want) {
		t.Fatal(len(tools))
	}
	for i, name := range want {
		if tools[i].Name != name {
			t.Fatal(tools[i].Name)
		}
		for _, cmd := range controlMenus[i].all() {
			t.Run(name+"/"+cmd.name, func(t *testing.T) {
				turn := controlDispatch{service: s}
				results, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool("c1", name, fmt.Sprintf(`{"command":%q}`, cmd.name))})
				if err != nil || turn.reply.Proposal != cmd.action {
					t.Fatal(err, turn.reply.Proposal)
				}
				if cmd.action != "" {
					if len(results) != 0 {
						t.Fatal("action treated as query")
					}
					return
				}
				if len(results) != 1 || results[0].ToolCallID != "c1" || !json.Valid([]byte(results[0].Content)) {
					t.Fatal("missing tool result")
				}
				if cmd.name == "help" && !strings.Contains(results[0].Content, "permission") {
					t.Fatal("help must describe permissions")
				}
			})
		}
	}
	if sessions, err := s.ListSessions(t.Context()); err != nil || len(sessions) != 1 || len(s.procs) != 0 {
		t.Fatal("unexpected changes")
	}
}

func TestControlDispatchAudioOnce(t *testing.T) {
	var requests atomic.Int32
	var privatePath atomic.Value
	s, in := controlAudioGateway(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		data := gjson.ParseBytes(raw)
		if strings.Contains(data.Raw, controlSilence(3244)) != (n == 1) || strings.Contains(data.Raw, privatePath.Load().(string)) || strings.Contains(data.Raw, "test-key") {
			t.Error("leaked private data or replayed recording")
		}
		w.Header().Set("Content-Type", "application/json")
		var calls []schema.ToolCall
		switch n {
		case 1:
			calls = []schema.ToolCall{menuTool("a", "chat", `{"command":"help"}`), menuTool("b", "tasks", `{"command":"pending"}`)}
		case 2:
			if data.Get("messages.3.tool_call_id").String() != "a" || data.Get("messages.4.tool_call_id").String() != "b" {
				t.Error("tool result pairing")
			}
			calls = []schema.ToolCall{menuTool("c", "chat", `{"command":"list"}`)}
		case 3:
			result := data.Get("messages.6.content").String()
			if !strings.Contains(result, `"ref":"S1"`) || strings.Contains(result, "s1") {
				t.Error("invalid reference")
			}
			calls = []schema.ToolCall{menuTool("d", "chat", `{"command":"delete","ref":"S1"}`)}
		default:
			t.Error("unexpected retry")
		}
		b, err := json.Marshal(calls)
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s},"finish_reason":"tool_calls"}]}`, b)
	})
	prefs, err := s.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	privatePath.Store(prefs.WorkDir)
	reply, err := s.ControlChat(t.Context(), in)
	if err != nil || requests.Load() != 3 || reply.TargetRef != "S1" || reply.Proposal != "delete" || len(reply.References) != 1 || reply.References[0].SessionID != "s1" || len(reply.Queries) != 3 {
		t.Fatal(reply, err, requests.Load())
	}
	if _, err = s.store.GetSession(t.Context(), "s1"); err != nil {
		t.Fatal("model executed delete")
	}
}

func TestControlDispatchReferenceBoundary(t *testing.T) {
	ctx := context.Background()
	turn := controlDispatch{}
	ref := turn.reference("s", &ControlTask{ID: "proc", SessionID: "s", Kind: "command"})
	stop := menuTool("1", "tasks", fmt.Sprintf(`{"command":"stop","ref":%q}`, ref))
	if _, err := turn.dispatch(ctx, []schema.ToolCall{stop}); err != nil || turn.reply.TargetRef != ref {
		t.Fatal(err)
	}
	for _, calls := range [][]schema.ToolCall{
		{stop}, {menuTool("1", "chat", `{"command":"delete","ref":"T1"}`)},
		{menuTool("1", "tasks", `{"command":"list"}`), menuTool("2", "tasks", `{"command":"stop"}`)},
		{menuTool("1", "control", `{"command":"help"}`), menuTool("1", "usage", `{"command":"totals"}`)},
	} {
		other := controlDispatch{}
		if _, err := other.dispatch(ctx, calls); err == nil {
			t.Fatal("accepted unsafe call")
		}
	}
}

func TestControlDispatchBounded(t *testing.T) {
	var requests atomic.Int32
	s, _, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c%d","type":"function","function":{"name":"control","arguments":"{\"command\":\"help\"}"}}]},"finish_reason":"tool_calls"}]}`, requests.Add(1))
	})
	if _, err := s.ControlChat(t.Context(), ControlRequest{ModelID: "m1", Text: "help"}); err == nil || !strings.Contains(err.Error(), "步骤过多") || requests.Load() != 6 {
		t.Fatal(err, requests.Load())
	}
}
