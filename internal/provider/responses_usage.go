package provider

import (
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/cli"
	"lathe/internal/store"
)

const responseUsageKey = "lathe_responses_usage"

type responseUsage struct {
	counters       store.ResponseCounters
	cachedReported bool
	diagnostic     *store.CacheDiagnostic
	nativeOutput   *NativeOutput
}

func reported(n int64, present bool) *int64 {
	if !present || n < 0 {
		return nil
	}
	return &n
}

// 只从请求终态读取一次。搜索事件、查询词、引用和页面数都不是计费请求数。
func responseUsageExtra(r *responses.Response, cachedReported bool, write *int64) map[string]any {
	input := r.Usage.InputTokensDetails
	ttl := input.CacheWriteTokensDetails
	web := r.ToolUsage.WebSearch
	u := responseUsage{cachedReported: cachedReported, counters: store.ResponseCounters{
		CacheWriteTokens:  write,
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

func messageUsage(msg *schema.Message) (responseUsage, bool) {
	if d, ok := msg.Extra[cli.UsageKey].(cli.UsageDetails); ok && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
		write := msg.ResponseMeta.Usage.PromptTokenDetails.CacheWriteTokens
		return responseUsage{cachedReported: d.CachedReported, counters: store.ResponseCounters{
			CacheWriteTokens: reported(int64(write), d.WriteReported),
		}}, true
	}
	u, ok := msg.Extra[responseUsageKey].(responseUsage)
	return u, ok
}

// WithResponseUsage 只复制白名单中的用量。未上报的输入不参与命中率分母。
func WithResponseUsage(row store.Message, msg *schema.Message) store.Message {
	u, ok := messageUsage(msg)
	if ok {
		row.ResponseCounters, row.CacheDiagnostic = u.counters, u.diagnostic
	}
	if row.CacheWriteTokens == nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
		write := msg.ResponseMeta.Usage.PromptTokenDetails.CacheWriteTokens
		row.CacheWriteTokens = reported(int64(write), write > 0)
	}
	if (!u.cachedReported && row.CachedTokens == 0) || row.CachedTokens < 0 || row.CachedTokens > row.PromptTokens {
		row.CachedTokens = 0
		row = row.WithoutCacheReport()
	}
	return row
}
