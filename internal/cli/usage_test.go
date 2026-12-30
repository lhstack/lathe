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
	pending, err := live.step(t.Context(), nil, catalog{}, writer, nil)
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
	pending, err = live.step(t.Context(), nil, catalog{}, writer, nil)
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

func TestCLIClaudeUsageSnapshots(t *testing.T) {
	const init = `{"type":"system","subtype":"init","permissionMode":"dontAsk","mcp_servers":[],"tools":[]}`
	p, _ := catalogProcess(t, init,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"one","usage":{"input_tokens":70,"cache_read_input_tokens":20,"cache_creation_input_tokens":10,"output_tokens":1}}}}`,
		`{"type":"assistant","message":{"id":"one","usage":{"output_tokens":1}}}`,
		`{"type":"assistant","message":{"id":"one","usage":{"output_tokens":1}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":3}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":5,"output_tokens_details":{"thinking_tokens":2}}}}`,
		`{"type":"stream_event","event":{"type":"message_stop"}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"two","usage":{"input_tokens":20,"cache_read_input_tokens":100,"cache_creation_input_tokens":0}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":8,"output_tokens_details":{"thinking_tokens":3}}}}`,
		`{"type":"stream_event","event":{"type":"message_stop"}}`,
		`{"type":"result","subtype":"success","result":"ok","usage":{"input_tokens":90,"output_tokens":13,"cache_read_input_tokens":120,"cache_creation_input_tokens":10}}`)
	live := &turn{ctx: t.Context(), events: make(chan event, 10)}
	if err := live.claudeEvents(p, &mcpBridge{ready: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	var ledger usageLedger
	for i := 0; i < 3; i++ {
		if len(live.events) == 0 {
			t.Fatalf("missing Claude event %d", i)
		}
		e := <-live.events
		if e.usage == nil {
			t.Fatalf("missing snapshot %d", i)
		}
		ledger.current = *e.usage
		if i == 1 {
			continue
		} // terminal result repeats the last message_stop
		msg := schema.AssistantMessage("ok", nil)
		ledger.attach(msg)
		if i == 0 {
			checkCLIUsage(t, msg, 100, 5, 20, 10, 2, 105)
		} else {
			checkCLIUsage(t, msg, 120, 8, 100, 0, 3, 128)
		}
	}
}

func TestCLIMissingUsage(t *testing.T) {
	if codexUsage(gjson.Parse(`{"total":{"inputTokens":-1,"outputTokens":3}}`)) != nil {
		t.Fatal("invalid counters accepted")
	}
	for _, report := range []*usageSnapshot{
		codexUsage(gjson.Parse(`{"total":{"inputTokens":500,"outputTokens":6}}`)),
		new(claudeUsage).result(gjson.Parse(`{"input_tokens":500,"output_tokens":6}`)),
	} {
		l := usageLedger{current: *report}
		m := schema.AssistantMessage("ok", nil)
		l.attach(m)
		if d, ok := m.Extra[UsageKey].(UsageDetails); !ok || d != (UsageDetails{}) {
			t.Fatalf("fabricated report %+v", d)
		}
	}
}

func TestCLICodexUsageBeforeFailure(t *testing.T) {
	const report = `{"method":"thread/tokenUsage/updated","params":{"threadId":"thread","turnId":"turn","tokenUsage":{"total":{"inputTokens":120,"outputTokens":5,"cachedInputTokens":0,"cacheWriteInputTokens":0,"reasoningOutputTokens":2},"last":{"totalTokens":125}}}}`
	const failure = `{"method":"turn/completed","params":{"turn":{"id":"turn","status":"failed","error":{"codexErrorInfo":"serverError"}}}}`
	for _, frames := range [][]string{{failure}, {report, report, failure}} {
		live := &turn{ctx: t.Context(), events: make(chan event, 4)}
		p, _ := catalogProcess(t, frames...)
		failureErr := live.codexEvents(p, "thread", "turn")
		if failureErr == nil {
			t.Fatal("expected failed turn")
		}
		live.emit(event{err: failureErr})
		reader, writer := schema.Pipe[*schema.Message](2)
		pending, err := live.step(t.Context(), nil, catalog{}, writer, nil)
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
