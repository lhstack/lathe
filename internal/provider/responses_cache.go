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
	// instructions 是顶层字符串，不重复塞回 input。只给最新用户输入和工具结果标显式断点。
	var user *responses.EasyInputMessageParam
	var tool *responses.ResponseInputItemFunctionCallOutputParam
	clockTimeCalls := make(map[string]bool)
	for _, entry := range req.Input.OfMediaInputItemList {
		item := entry.OfResponseInputItemUnion
		if item == nil {
			continue
		}
		if msg := item.OfMessage; msg != nil && msg.Role == responses.EasyInputMessageRoleUser {
			if msg.Content.OfString.Valid() {
				msg.Content = responses.EasyInputMessageContentUnionParam{OfInputItemContentList: responses.ResponseInputMessageContentListParam{responses.ResponseInputContentParamOfInputText(msg.Content.OfString.Value)}}
			}
			user = msg
		}
		// clock.curr_time 声明了 output_schema，结果必须是 JSON 字符串，不能为了标断点改成内容数组。
		if call := item.OfFunctionCall; call != nil && call.Namespace.Value == "clock" && call.Name == "curr_time" && call.CallID != "" {
			clockTimeCalls[call.CallID] = true
		}
		if out := item.OfFunctionCallOutput; out != nil {
			if clockTimeCalls[out.CallID.Value] {
				delete(clockTimeCalls, out.CallID.Value)
				continue
			}
			if out.Output.OfString.Valid() {
				out.Output = responses.ResponseInputItemFunctionCallOutputOutputUnionParam{OfResponseFunctionCallOutputItemArray: responses.ResponseFunctionCallOutputItemListParam{
					{OfInputText: &responses.ResponseInputTextContentParam{Text: out.Output.OfString.Value}},
				}}
			}
			tool = out
		}
	}
	if user != nil && len(user.Content.OfInputItemContentList) != 0 {
		parts := user.Content.OfInputItemContentList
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
