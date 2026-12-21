package provider

import (
	"crypto/sha256"
	"strings"
	"sync"

	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
)

// CacheComparisons 仅保存用来诊断的最近响应 ID，不是会话历史，也不参与续写。
// 不将 ID、凭据或提示词落盘；会话/用途的 cache key、网关与账号均隔离。
type CacheComparisons struct {
	mu  sync.Mutex
	ids map[[32]byte]string
}

type cacheComparison struct {
	cache *CacheComparisons
	key   [32]byte
}

func newCacheComparison(c Credentials) cacheComparison {
	if !c.Responses.Diagnostics || c.PromptCacheKey == "" {
		return cacheComparison{}
	}
	tracker := c.Comparisons
	if tracker == nil {
		tracker = &CacheComparisons{}
	}
	key := sha256.Sum256([]byte(strings.Join([]string{c.PromptCacheKey, c.ProviderName, c.BaseURL, c.APIKey, c.ModelName}, "\x00")))
	return cacheComparison{tracker, key}
}

func (c cacheComparison) previous() string {
	if c.cache == nil {
		return ""
	}
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	return c.cache.ids[c.key]
}

func (c cacheComparison) remember(id string) {
	if c.cache == nil || id == "" || len(id) > 256 {
		return
	}
	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	if c.cache.ids == nil {
		c.cache.ids = make(map[[32]byte]string)
	}
	if _, exists := c.cache.ids[c.key]; !exists && len(c.cache.ids) >= 512 {
		for key := range c.cache.ids {
			delete(c.cache.ids, key)
			break
		}
	}
	c.cache.ids[c.key] = id
}

func (m *responsesModel) configureCache(req *responses.ResponseNewParams) {
	if id := m.comparison.previous(); id != "" {
		req.PromptCacheOptions.ComparisonResponseID = param.NewOpt(id)
	}
	ttl := m.options.CacheTTL
	if ttl == "" {
		return
	}
	req.PromptCacheOptions.Mode = "implicit"
	req.PromptCacheOptions.Ttl = ttl
	// 隐式缓存之外，按完整内容块而不是估算 token 截断。保留系统前缀、最新用户输入、
	// 最新工具结果（至多三个显式断点）。历史中未标记的文本也使用相同的内容数组形式。
	var system, user *responses.EasyInputMessageParam
	var tool *responses.ResponseInputItemFunctionCallOutputParam
	for _, entry := range req.Input.OfMediaInputItemList {
		item := entry.OfResponseInputItemUnion
		if item == nil {
			continue
		}
		if msg := item.OfMessage; msg != nil && (msg.Role == "user" || msg.Role == "system") {
			if msg.Content.OfString.Valid() {
				msg.Content = responses.EasyInputMessageContentUnionParam{OfInputItemContentList: responses.ResponseInputMessageContentListParam{responses.ResponseInputContentParamOfInputText(msg.Content.OfString.Value)}}
			}
			if msg.Role == "user" {
				user = msg
			} else {
				system = msg
			}
		}
		if out := item.OfFunctionCallOutput; out != nil {
			if out.Output.OfString.Valid() {
				out.Output = responses.ResponseInputItemFunctionCallOutputOutputUnionParam{OfResponseFunctionCallOutputItemArray: responses.ResponseFunctionCallOutputItemListParam{
					{OfInputText: &responses.ResponseInputTextContentParam{Text: out.Output.OfString.Value}},
				}}
			}
			tool = out
		}
	}
	for _, msg := range []*responses.EasyInputMessageParam{system, user} {
		if msg == nil {
			continue
		}
		parts := msg.Content.OfInputItemContentList
		if len(parts) == 0 {
			continue
		}
		last := parts[len(parts)-1]
		switch {
		case last.OfInputText != nil:
			last.OfInputText.PromptCacheBreakpoint.Ttl = ttl
		case last.OfInputImage != nil:
			last.OfInputImage.PromptCacheBreakpoint.Ttl = ttl
		case last.OfInputAudio != nil:
			last.OfInputAudio.PromptCacheBreakpoint.Ttl = ttl
		}
	}
	if tool == nil {
		return
	}
	parts := tool.Output.OfResponseFunctionCallOutputItemArray
	if len(parts) == 0 {
		return
	}
	last := parts[len(parts)-1]
	switch {
	case last.OfInputText != nil:
		last.OfInputText.PromptCacheBreakpoint.Ttl = ttl
	case last.OfInputImage != nil:
		last.OfInputImage.PromptCacheBreakpoint.Ttl = ttl
	case last.OfInputAudio != nil:
		last.OfInputAudio.PromptCacheBreakpoint.Ttl = ttl
	}
}
