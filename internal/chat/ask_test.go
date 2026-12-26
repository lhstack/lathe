package chat

import (
	"context"
	"testing"
	"time"

	"lathe/internal/events"
)

func TestAskToolAnswerModes(t *testing.T) {
	for _, tc := range []struct {
		args, answer string
		multiple     bool
	}{
		{`{"question":"选一个","options":["A","B"]}`, "B", false},
		{`{"question":"选一个","multiple":false}`, "自填", false},
		{`{"question":"选多个","multiple":true,"options":["A","B","A"]}`, `["A","B","补充"]`, true},
		{`{"question":"选多个","multiple":true}`, "用户跳过此回答", true},
	} {
		emitter := &recordingEmitter{}
		s := &Service{asker: newAsker(emitter)}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		result := make(chan string, 1)
		go func() {
			text, err := askTool(s.asker, "s1").Run(ctx, tc.args)
			if err != nil {
				t.Error(err)
			}
			result <- text
		}()
		var pending []events.Ask
		for len(pending) == 0 && ctx.Err() == nil {
			pending = s.asker.list("s1")
			if len(pending) == 0 {
				time.Sleep(time.Millisecond)
			}
		}
		if len(pending) != 1 || pending[0].Multiple != tc.multiple || len(s.asker.list("s2")) != 0 {
			cancel()
			t.Fatalf("pending: %+v", pending)
		}
		id := pending[0].RequestID
		if err := s.ResolveAsk(ctx, id, tc.answer); err != nil {
			cancel()
			t.Fatal(err)
		}
		got := <-result
		cancel()
		if got != "用户的回答："+tc.answer || len(s.asker.list("s1")) != 0 {
			t.Fatal(got)
		}
		if len(emitter.names) != 1 || emitter.names[0] != events.NameAgentAsk {
			t.Fatal(emitter.names)
		}
		if ask := emitter.payloads[0].(events.Ask); ask.Multiple != tc.multiple || ask.RequestID != id {
			t.Fatal(ask)
		}
	}
}
