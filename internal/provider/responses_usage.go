package provider

import (
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/store"
)

const responseUsageKey = "lathe_responses_usage"

type responseUsage struct {
	counters       store.ResponseCounters
	cachedReported bool
	diagnostic     *store.CacheDiagnostic
}

func reported(n int64, present bool) *int64 {
	if !present || n < 0 {
		return nil
	}
	return &n
}

// 只从请求终态读取一次。搜索事件、查询词、引用和页面数都不是计费请求数。
func responseUsageExtra(r *responses.Response) map[string]any {
	input := r.Usage.InputTokensDetails
	ttl := input.CacheWriteTokensDetails
	web := r.ToolUsage.WebSearch
	u := responseUsage{cachedReported: input.JSON.CachedTokens.Valid(), counters: store.ResponseCounters{
		CacheWriteTokens:  reported(input.CacheWriteTokens, input.JSON.CacheWriteTokens.Valid()),
		CacheWrite30m:     reported(ttl.Ttl30mTokens, ttl.JSON.Ttl30mTokens.Valid()),
		CacheWrite12h:     reported(ttl.Ttl12hTokens, ttl.JSON.Ttl12hTokens.Valid()),
		WebSearchRequests: reported(web.NumRequests, web.JSON.NumRequests.Valid()),
	}}
	d := r.PromptCacheDiagnostics
	switch d.Type {
	case "cache_hit", "cache_miss", "comparison_response_not_found", "unavailable":
		u.diagnostic = &store.CacheDiagnostic{Type: d.Type, MissedTokens: reported(d.CacheMissedTokens, d.JSON.CacheMissedTokens.Valid()), ReusableTokens: reported(d.ComparisonReusableTokens, d.JSON.ComparisonReusableTokens.Valid())}
		// 不保存网关的自由文本、请求或比较 ID。
		switch d.Reason {
		case "model_changed", "prompt_cache_key_changed", "tools_changed", "text_format_changed", "reasoning_effort_changed", "verbosity_changed", "context_compacted", "input_changed", "service_tier_changed":
			u.diagnostic.Reason = d.Reason
		}
	}
	return map[string]any{responseUsageKey: u}
}

// WithResponseUsage 只复制白名单中的用量。普通 Eino 模型沿用各自既有的统计规则。
func WithResponseUsage(row store.Message, msg *schema.Message) store.Message {
	if u, ok := msg.Extra[responseUsageKey].(responseUsage); ok {
		row.ResponseCounters, row.CacheDiagnostic = u.counters, u.diagnostic
		if !u.cachedReported {
			row = row.WithoutCacheReport()
		}
	}
	return row
}
