package provider

import (
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/cli"
)

func TestCLIUsageObservation(t *testing.T) {
	for _, reported := range []bool{false, true} {
		var o attemptObserver
		msg := schema.AssistantMessage("ok", nil)
		u := &schema.TokenUsage{PromptTokens: 210, CompletionTokens: 15, TotalTokens: 225}
		u.CompletionTokensDetails.ReasoningTokens = 7
		msg.ResponseMeta = &schema.ResponseMeta{Usage: u}
		msg.Extra = map[string]any{cli.UsageKey: cli.UsageDetails{ContextTokens: 120, CachedReported: reported, WriteReported: reported}}
		o.add(msg)
		if !o.usage.Reported || o.usage.Total != 225 || o.usage.Reasoning != 7 || o.usage.CachedReported != reported || o.usage.WriteReported != reported {
			t.Fatalf("observation %+v", o.usage)
		}
	}
}
