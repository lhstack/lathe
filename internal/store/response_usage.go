package store

import "encoding/json"

// ResponseCounters 的 nil 对应 SQL NULL（未上报），与明确上报 0 区分。
// 写入是输入 token 的分类，不额外加到输入或总 token 里。
type ResponseCounters struct {
	CacheWriteTokens    *int64 `json:"cacheWriteTokens,omitempty"`
	CacheWrite30m       *int64 `json:"cacheWrite30m,omitempty"`
	CacheWrite12h       *int64 `json:"cacheWrite12h,omitempty"`
	WebSearchRequests   *int64 `json:"webSearchRequests,omitempty"`
	WebFetchRequests    *int64 `json:"webFetchRequests,omitempty"`
	ImageSearchRequests *int64 `json:"imageSearchRequests,omitempty"`
}

type CacheDiagnostic struct {
	Type           string `json:"type"`
	Reason         string `json:"reason,omitempty"`
	MissedTokens   *int64 `json:"missedTokens,omitempty"`
	ReusableTokens *int64 `json:"reusableTokens,omitempty"`
}

func (d *CacheDiagnostic) encode() string {
	if d == nil {
		return ""
	}
	b, _ := json.Marshal(d)
	return string(b)
}

func decodeDiagnostic(raw string) *CacheDiagnostic {
	var d CacheDiagnostic
	if raw == "" || json.Unmarshal([]byte(raw), &d) != nil {
		return nil
	}
	return &d
}
