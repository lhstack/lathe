package chat

import (
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/cli"
)

func TestCLIUsageContextAndCacheStorage(t *testing.T) {
	ctx := t.Context()
	s, db, _, mid := newTestService(t)
	t.Cleanup(s.Close)
	id := newSession(t, db, mid).ID
	usage := &turnUsage{threshold: 1800}
	for i, reported := range []bool{true, false, true} {
		turn := &assistantTurn{}
		turn.add(schema.AssistantMessage("ok", nil))
		end := schema.AssistantMessage("", nil)
		u := &schema.TokenUsage{PromptTokens: 2300, CompletionTokens: 200, TotalTokens: 2500}
		if i == 0 {
			u.PromptTokenDetails.CachedTokens = 480
			u.PromptTokenDetails.CacheWriteTokens = 10
		}
		end.ResponseMeta = &schema.ResponseMeta{Usage: u, FinishReason: "stop"}
		end.Extra = map[string]any{cli.UsageKey: cli.UsageDetails{ContextTokens: 1400, CachedReported: reported, WriteReported: reported}}
		turn.add(end)
		row, err := s.flushAssistant(ctx, id, turn, usage, false)
		if err != nil {
			t.Fatal(err)
		}
		if row.PromptTokens != 2300 || row.CompletionTokens != 200 || row.ContextTokens == nil || *row.ContextTokens != 1400 || usage.compactAfterReply || usage.context != 1400 {
			t.Fatalf("step %d: prompt=%d output=%d context=%d compact=%t", i, row.PromptTokens, row.CompletionTokens, usage.context, usage.compactAfterReply)
		}
		if (row.CacheWriteTokens != nil) != reported || (reported && *row.CacheWriteTokens != int64(u.PromptTokenDetails.CacheWriteTokens)) {
			t.Fatalf("step %d: writes=%v", i, row.CacheWriteTokens)
		}
		end.Extra[cli.UsageKey] = cli.UsageDetails{}
		if agent.ContextTokens(end) != 0 {
			t.Fatal("cumulative usage became a context anchor")
		}
	}
	totals, err := db.UsageTotals(ctx, id)
	if err != nil || totals.PromptTokens != 6900 || totals.CompletionTokens != 600 || totals.CachedTokens != 480 || totals.CacheInputTokens != 4600 || totals.CacheWriteTokens == nil || *totals.CacheWriteTokens != 10 {
		t.Fatalf("totals=%+v err=%v", totals, err)
	}
}
