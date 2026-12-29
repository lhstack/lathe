package chat

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestControlAskPrivateRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, answer string }{
		{"multiple", `["选项一","自填"]`}, {"skip", "用户跳过此回答"}, {"stop", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.answer
			var calls atomic.Int32
			s, sessionID, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"type":"function","id":"provider-only","function":{"name":"ask_user","arguments":"{\"question\":\"选哪一项？\",\"options\":[\"选项一\",\"选项一\",\"选项二\"],\"multiple\":true}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
				} else {
					msg := gjson.GetBytes(body, "messages.3")
					if answer == "" || msg.Get("tool_call_id").Str != "provider-only" || msg.Get("content").Str != "用户的回答："+answer || strings.Contains(string(body), controlProgressID) {
						t.Error("unexpected question continuation")
					}
					fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"完成"},"finish_reason":"stop"}]}`+"\n\n")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			})
			done := startProgressChat(t, s, ControlRequest{ProgressID: controlProgressID, ModelID: "m1", Text: "需要选择"})
			p := waitProgress(t, s, func(p *ControlProgress) bool { return p.Ask != nil })
			ask := p.Ask
			if ask.Question != "选哪一项？" || !ask.Multiple || len(ask.Options) != 2 || ask.CallID != "" || ask.SessionID != "" || len(s.asker.list(sessionID)) != 0 {
				t.Fatalf("incorrect question %+v", ask)
			}
			if err := s.ResolveControlAsk(t.Context(), "other", ask.RequestID, "wrong"); err == nil {
				t.Fatal("other window answered")
			}
			if answer == "" {
				if err := s.StopControlReasoning(controlProgressID); err != nil {
					t.Fatal(err)
				}
			} else if err := s.ResolveControlAsk(t.Context(), controlProgressID, ask.RequestID, answer); err != nil {
				t.Fatal(err)
			}
			out := <-done
			if out.err != nil || out.reply.Progress == nil || out.reply.Progress.Ask != nil || len(out.reply.Progress.Tools) != 1 {
				t.Fatalf("result: %+v", out)
			}
			tool := out.reply.Progress.Tools[0]
			if answer == "" {
				if !out.reply.Stopped || calls.Load() != 1 || tool.Status != "interrupted" {
					t.Fatal("did not stop while waiting for the user", tool)
				}
			} else if calls.Load() != 2 || tool.Status != "ok" || out.reply.Text != "完成" {
				t.Fatal("did not resume after answer", tool)
			}
			if err := s.ResolveControlAsk(t.Context(), controlProgressID, ask.RequestID, "late"); err == nil {
				t.Fatal("stale question accepted")
			}
			if msgs, err := s.store.ListMessages(t.Context(), sessionID); err != nil || len(msgs) != 0 {
				t.Fatal("project history changed", err)
			}
		})
	}
}
