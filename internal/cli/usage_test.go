package cli

import (
	"errors"
	"io"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
)

func TestCLICodexUsageAtToolHandoff(t *testing.T) {
	const first = `{"total":{"inputTokens":1000,"outputTokens":100,"cachedInputTokens":80,"cacheWriteInputTokens":10,"reasoningOutputTokens":30,"totalTokens":1100},"last":{"totalTokens":1100}}`
	const final = `{"total":{"inputTokens":2300,"outputTokens":200,"cachedInputTokens":480,"cacheWriteInputTokens":10,"reasoningOutputTokens":70,"totalTokens":2500},"last":{"inputTokens":1300,"outputTokens":100,"totalTokens":1400}}`
	live := &turn{ctx: t.Context(), events: make(chan event, 6), seen: map[string]bool{}}
	for range 2 {
		live.emit(event{usage: codexUsage(gjson.Parse(first))})
	}
	for _, id := range []string{"a", "b"} {
		live.emit(event{call: &invocation{id: id, name: "read", args: []byte(`{}`)}})
	}
	reader, writer := schema.Pipe[*schema.Message](1)
	defer reader.Close()
	defer writer.Close()
	pending, err := live.step(t.Context(), nil, catalog{}, writer)
	if !pending || err != nil {
		t.Fatal(pending, err)
	}
	msg, err := reader.Recv()
	if err != nil || len(msg.ToolCalls) != 2 {
		t.Fatal(err)
	}
	checkCLIUsage(t, msg, 1000, 100, 80, 10, 30, 1100)
	// Resume is tested separately. A duplicate snapshot after the host ran
	// two tools does not create another charge.
	live.waiting = nil
	live.emit(event{usage: codexUsage(gjson.Parse(first))})
	live.emit(event{usage: codexUsage(gjson.Parse(final))})
	live.emit(event{chunk: schema.AssistantMessage("ok", nil), final: true})
	pending, err = live.step(t.Context(), nil, catalog{}, writer)
	if pending || err != nil {
		t.Fatal(pending, err)
	}
	msg, err = reader.Recv()
	if err != nil {
		t.Fatal(err)
	}
	checkCLIUsage(t, msg, 1300, 100, 400, 0, 40, 1400)
	var single usageLedger
	single.current = *codexUsage(gjson.Parse(final))
	one := schema.AssistantMessage("ok", nil)
	single.attach(one)
	checkCLIUsage(t, one, 2300, 200, 480, 10, 70, 1400)
	duplicate := schema.AssistantMessage("", nil)
	single.attach(duplicate)
	if duplicate.ResponseMeta != nil {
		t.Fatal("charged a second time")
	}
}

func checkCLIUsage(t *testing.T, msg *schema.Message, in, out, read, write, reasoning, anchor int) {
	t.Helper()
	if msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		t.Fatal("missing usage")
	}
	u := msg.ResponseMeta.Usage
	d, ok := msg.Extra[UsageKey].(UsageDetails)
	if !ok || d.ContextTokens != anchor || !d.CachedReported || !d.WriteReported || u.PromptTokens != in || u.CompletionTokens != out || u.TotalTokens != in+out || u.PromptTokenDetails.CachedTokens != read || u.PromptTokenDetails.CacheWriteTokens != write || u.CompletionTokensDetails.ReasoningTokens != reasoning {
		t.Fatalf("usage=%+v details=%+v", u, d)
	}
}

func TestCLIMissingUsage(t *testing.T) {
	if codexUsage(gjson.Parse(`{"total":{"inputTokens":-1,"outputTokens":3}}`)) != nil {
		t.Fatal("invalid counters accepted")
	}
	report := codexUsage(gjson.Parse(`{"total":{"inputTokens":500,"outputTokens":6}}`))
	if report == nil {
		t.Fatal("dropped valid usage without cache counters")
	}
	l := usageLedger{current: *report}
	m := schema.AssistantMessage("ok", nil)
	l.attach(m)
	if d, ok := m.Extra[UsageKey].(UsageDetails); !ok || d != (UsageDetails{}) {
		t.Fatalf("fabricated report %+v", d)
	}
}

func TestCLICodexUsageBeforeFailure(t *testing.T) {
	const report = `{"method":"thread/tokenUsage/updated","params":{"threadId":"thread","turnId":"turn","tokenUsage":{"total":{"inputTokens":120,"outputTokens":5,"cachedInputTokens":0,"cacheWriteInputTokens":0,"reasoningOutputTokens":2},"last":{"totalTokens":125}}}}`
	const failure = `{"method":"turn/completed","params":{"turn":{"id":"turn","status":"failed","error":{"codexErrorInfo":"serverError"}}}}`
	for _, frames := range [][]string{{failure}, {report, report, failure}} {
		live := &turn{ctx: t.Context(), events: make(chan event, 4)}
		p := &process{frames: make(chan []byte, len(frames))}
		for _, frame := range frames {
			p.frames <- []byte(frame)
		}
		close(p.frames)
		failureErr := live.codexEvents(p, "thread", "turn")
		if failureErr == nil {
			t.Fatal("expected failed turn")
		}
		live.emit(event{err: failureErr})
		reader, writer := schema.Pipe[*schema.Message](2)
		pending, err := live.step(t.Context(), nil, catalog{}, writer)
		writer.Close()
		defer reader.Close()
		if pending || !errors.Is(err, failureErr) {
			t.Fatal("lost terminal error", err)
		}
		if len(frames) > 1 {
			msg, err := reader.Recv()
			if err != nil {
				t.Fatal(err)
			}
			checkCLIUsage(t, msg, 120, 5, 0, 0, 2, 125)
		}
		if _, err := reader.Recv(); err != io.EOF {
			t.Fatal("duplicate or invented usage on failure", err)
		}
	}
}
