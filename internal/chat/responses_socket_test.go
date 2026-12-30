package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

// 走真实 ADK、工具执行、SQLite 回放和每轮不同的模型实例，检查物理握手及线上帧。
func TestResponsesSocketConversation(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	custom := strings.Repeat("这是一段长会话提示词。\n", 480) + "保留至末尾"
	var sockets, requests atomic.Int32
	closed := make(chan int32, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(2 << 20)
		num := sockets.Add(1)
		defer func() { closed <- num }()
		c, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		for {
			_, raw, err := conn.Read(c)
			if err != nil {
				return
			}
			req := gjson.ParseBytes(raw)
			n := requests.Add(1)
			prev := req.Get("previous_response_id")
			input := req.Get("input")
			t.Logf("handshake=%d create=%d parent=%q items=%d bytes=%d", num, n, prev.Str, len(input.Array()), len(raw))
			if req.Get("type").Str != "response.create" || req.Get("store").Raw != "false" || req.Get("stream").Exists() || req.Get("instructions").Exists() || !req.Get("tools.0").Exists() || !req.Get("prompt_cache_key").Exists() {
				t.Errorf("request %d: unexpected envelope", n)
			}
			items := input.Array()
			if len(items) == 0 || items[len(items)-1].Get("role").Str != "developer" || !strings.Contains(items[len(items)-1].Get("content").Str, "<current_time_reminder>") {
				t.Errorf("request %d: missing clock reminder at end", n)
			}
			output := `{"type":"reasoning","id":"rs_final","encrypted_content":"opaque","summary":[]},{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"ok"}]}`
			switch n {
			case 1, 4:
				prompt := input.Get("0.content").Str
				if len(items) != 3 || input.Get("0.role").Str != "developer" || !strings.HasPrefix(prompt, Instruction) || !strings.HasSuffix(prompt, "\n\n"+custom) || strings.Count(prompt, custom) != 1 {
					t.Errorf("request %d: missing or duplicate long developer instructions", n)
				}
				if prev.Exists() || input.Get("1.role").Str != "user" || input.Get("1.content.0.prompt_cache_breakpoint.ttl").Str != "30m" || num != 1+(n-1)/3 {
					t.Errorf("unexpected new chain %d", n)
				}
			case 2, 3:
				if len(items) != 2 || strings.Contains(input.Raw, "保留至末尾") {
					t.Errorf("request %d: unexpected history or repeated instructions", n)
				}
				if num != 1 || prev.Str != fmt.Sprintf("resp_%d", n-1) {
					t.Errorf("request %d lost socket or parent", n)
				}
				if n == 2 && (input.Get("0.call_id").Str != "c1" || input.Get("0.type").Str != "function_call_output" || !input.Get("0.output.0.prompt_cache_breakpoint").Exists()) {
					t.Error("lost tool output or cache breakpoint")
				}
				if n == 3 && (input.Get("0.role").Str != "user" || input.Get("0.content.0.text").Str != "follow up") {
					t.Error("expected new user message only")
				}
			default:
				t.Errorf("unexpected replay %d", n)
				return
			}
			if n == 1 {
				output = `{"type":"reasoning","id":"rs_1","encrypted_content":"opaque","summary":[]},{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"checking"}]},{"type":"function_call","id":"fc_1","call_id":"c1","name":"glob","arguments":"{}"}`
			} else {
				if err := conn.Write(c, websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"o"}`)); err != nil {
					t.Error(err)
					return
				}
			}
			frame := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[%s]}}`, n, output)
			if err := conn.Write(c, websocket.MessageText, []byte(frame)); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer server.Close()
	defer s.Close()
	options := config.ResponsesOptions{Transport: config.TransportWS, CacheTTL: "30m", Diagnostics: true, InstructionMode: config.InstructionDeveloper}
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL, Responses: options}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax = t.TempDir(), 0
	if err = s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	session := newSession(t, db, modelID)
	prompt, err := s.SavePrompt(ctx, store.Prompt{Name: "WS long prompt", Content: custom})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPrompt(ctx, session.ID, prompt.ID); err != nil {
		t.Fatal(err)
	}
	send := func(text string) {
		t.Helper()
		if err := s.Send(ctx, session.ID, text, config.ReasoningPersistent, nil); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, session.ID)
		got, _ := bus.last(events.NameAgentDone)
		if done, ok := got.(events.Done); !ok || done.Error != "" {
			t.Fatalf("failed turn: %+v", got)
		}
	}
	send("call glob")
	send("follow up")
	if requests.Load() != 3 || sockets.Load() != 1 {
		t.Fatalf("expected three creates on one socket, got %d on %d", requests.Load(), sockets.Load())
	}
	assertClosed := func(id int32) {
		t.Helper()
		select {
		case got := <-closed:
			if got != id {
				t.Fatalf("closed socket %d instead of %d", got, id)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("socket %d leaked", id)
		}
	}
	if err := s.ClearMessages(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	assertClosed(1)
	send("fresh")
	s.Close()
	assertClosed(2)
	if requests.Load() != 4 || sockets.Load() != 2 {
		t.Fatalf("unexpected requests or handshakes: %d on %d", requests.Load(), sockets.Load())
	}
}
