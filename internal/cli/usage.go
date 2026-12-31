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
	if msg.Extra == nil {
		msg.Extra = make(map[string]any)
	}
	msg.Extra[UsageKey] = d
	l.sent = u.tokenCounts
}
