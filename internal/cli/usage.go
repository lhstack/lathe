package cli

import (
	"strconv"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
)

// The Eino usage is the amount consumed since the previous host tool handoff.
// It can include several model requests, so it is not a context window anchor.
const UsageKey = "lathe_cli_usage"

type UsageDetails struct {
	ContextTokens                 int // 0: no complete last request was reported
	CachedReported, WriteReported bool
}

type tokenCounts struct {
	input, output, total, cached, write, reasoning int
	readOK, writeOK                                bool
}

type usageSnapshot struct {
	tokenCounts
	last int
}

func tokenCount(v gjson.Result) (int, bool) {
	if v.Type != gjson.Number {
		return 0, false
	}
	n, err := strconv.Atoi(v.Raw)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func codexUsage(v gjson.Result) *usageSnapshot {
	total := v.Get("total")
	in, haveInput := tokenCount(total.Get("inputTokens"))
	out, haveOutput := tokenCount(total.Get("outputTokens"))
	if !haveInput || !haveOutput {
		return nil
	}
	u := &usageSnapshot{tokenCounts: tokenCounts{input: in, output: out}}
	u.total, _ = tokenCount(total.Get("totalTokens"))
	if u.total == 0 {
		u.total = in + out
	}
	u.cached, u.readOK = tokenCount(total.Get("cachedInputTokens"))
	u.write, u.writeOK = tokenCount(total.Get("cacheWriteInputTokens"))
	u.reasoning, _ = tokenCount(total.Get("reasoningOutputTokens"))
	last := v.Get("last")
	u.last, _ = tokenCount(last.Get("totalTokens"))
	if u.last == 0 {
		i, iOK := tokenCount(last.Get("inputTokens"))
		o, oOK := tokenCount(last.Get("outputTokens"))
		if iOK && oOK && i > 0 {
			u.last = i + o
		}
	}
	return u
}

// Only step owns this ledger. The protocol goroutine passes immutable snapshots
// through the same channel as tool calls; parallel tools share one settlement.
type usageLedger struct {
	current usageSnapshot
	sent    tokenCounts
}

func (l *usageLedger) attach(msg *schema.Message) {
	u, prev := l.current, l.sent
	if u.input < prev.input || u.output < prev.output || (u.input == prev.input && u.output == prev.output) {
		return
	}
	v := &schema.TokenUsage{PromptTokens: u.input - prev.input, CompletionTokens: u.output - prev.output, TotalTokens: u.total - prev.total}
	if v.TotalTokens <= 0 {
		v.TotalTokens = v.PromptTokens + v.CompletionTokens
	}
	d := UsageDetails{ContextTokens: u.last}
	read, write := u.cached-prev.cached, u.write-prev.write
	if u.readOK && (prev.readOK || prev.input == 0) && read >= 0 && read <= v.PromptTokens {
		v.PromptTokenDetails.CachedTokens, d.CachedReported = read, true
	}
	if u.writeOK && (prev.writeOK || prev.input == 0) && write >= 0 && write <= v.PromptTokens {
		v.PromptTokenDetails.CacheWriteTokens, d.WriteReported = write, true
	}
	if reasoning := u.reasoning - prev.reasoning; reasoning > 0 && reasoning <= v.CompletionTokens {
		v.CompletionTokensDetails.ReasoningTokens = reasoning
	}
	if msg.ResponseMeta == nil {
		msg.ResponseMeta = &schema.ResponseMeta{}
	}
	msg.ResponseMeta.Usage = v
	msg.Extra = map[string]any{UsageKey: d}
	l.sent = u.tokenCounts
}

// Claude sends cumulative message_delta counters, not increments. Do not add
// assistant blocks: parallel tool blocks may all describe the same message.
type claudeUsage struct {
	start     gjson.Result
	completed tokenCounts
	last      tokenCounts
}

func (c *claudeUsage) stream(event gjson.Result) *usageSnapshot {
	switch event.Get("type").Str {
	case "message_start":
		c.start = event.Get("message.usage")
		c.last = tokenCounts{}
	case "message_delta":
		if !c.start.IsObject() {
			return nil
		}
		if msg, ok := claudeCounts(event.Get("usage"), c.start); ok {
			c.last = msg
		}
	case "message_stop":
		if !c.start.IsObject() || c.last.total == 0 {
			return nil
		}
		c.start = gjson.Result{}
		msg, sum := c.last, &c.completed
		sum.readOK = msg.readOK && (sum.readOK || sum.input == 0)
		sum.writeOK = msg.writeOK && (sum.writeOK || sum.input == 0)
		sum.input += msg.input
		sum.output += msg.output
		sum.total += msg.total
		sum.cached += msg.cached
		sum.write += msg.write
		sum.reasoning += msg.reasoning
		return &usageSnapshot{*sum, msg.total}
	}
	return nil
}

func (c *claudeUsage) result(v gjson.Result) *usageSnapshot {
	total, ok := claudeCounts(v, gjson.Result{})
	if !ok {
		return nil
	}
	if !v.Get("output_tokens_details.thinking_tokens").Exists() && total.output == c.completed.output {
		total.reasoning = c.completed.reasoning
	}
	return &usageSnapshot{total, c.last.total}
}

func claudeCounts(v, start gjson.Result) (tokenCounts, bool) {
	read := func(name string) (int, bool) {
		field := v.Get(name)
		if !field.Exists() {
			field = start.Get(name)
		}
		return tokenCount(field)
	}
	in, iOK := read("input_tokens")
	out, oOK := tokenCount(v.Get("output_tokens"))
	if !iOK || !oOK {
		return tokenCounts{}, false
	}
	u := tokenCounts{input: in, output: out}
	u.cached, u.readOK = read("cache_read_input_tokens")
	u.write, u.writeOK = read("cache_creation_input_tokens")
	u.reasoning, _ = tokenCount(v.Get("output_tokens_details.thinking_tokens"))
	u.input += u.cached + u.write
	u.total = u.input + out
	return u, true
}
