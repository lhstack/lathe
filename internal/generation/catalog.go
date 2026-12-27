package generation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// A listing API describes discovery, not the transport of every model on a gateway.
const (
	OpenAIList = "openai"
	GeminiList = "gemini"
)

type Pick struct {
	Name     string `json:"name"`
	PresetID string `json:"presetId"`
}

func (p Provider) ListAPIs() []string {
	protocols := p.Protocols()
	var apis = []string{}
	if slices.Contains(protocols, OpenAI) {
		apis = append(apis, OpenAIList)
	}
	if slices.Contains(protocols, Gemini) {
		apis = append(apis, GeminiList)
	}
	return apis
}

func (p Provider) RemoteNames(ctx context.Context, api string) ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !slices.Contains(p.ListAPIs(), api) {
		return nil, errors.New("该供应商不支持所选列表接口，请手动添加模型")
	}
	if p.Key == "" && strings.HasPrefix(p.BaseURL, "https://") {
		return nil, errors.New("请先配置生成供应商 API Key")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	seen := map[string]bool{}
	cursors := map[string]bool{}
	var names []string
	cursor := ""
	for page := 0; page < 40; page++ {
		ids, next, err := p.modelPage(ctx, api, cursor)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			id = strings.TrimSpace(id)
			key := strings.ToLower(id)
			if !validText(id, 160) || seen[key] {
				continue
			}
			if p.Key != "" && strings.Contains(id, p.Key) {
				return nil, errors.New("模型列表包含敏感信息，已拒绝导入")
			}
			seen[key] = true
			names = append(names, id)
		}
		if len(names) > 10000 || cursors[next] || len(next) > 4096 {
			return nil, errors.New("远端模型过多或分页标记异常")
		}
		if next == "" {
			sort.Strings(names)
			return names, nil
		}
		cursors[next] = true
		cursor = next
	}
	return nil, errors.New("远端模型列表超过 40 页")
}

func (p Provider) modelPage(ctx context.Context, api, cursor string) ([]string, string, error) {
	endpoint := p.BaseURL + "/models"
	if cursor != "" {
		param := "after"
		if api == GeminiList {
			param = "pageToken"
		}
		endpoint += "?" + param + "=" + url.QueryEscape(cursor)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", errors.New("模型列表地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if p.Key != "" {
		if api == GeminiList {
			req.Header.Set("x-goog-api-key", p.Key)
		} else {
			req.Header.Set("Authorization", "Bearer "+p.Key)
		}
	}
	b, err := sendLimitedRequest(req, 4<<20)
	if err != nil {
		return nil, "", err
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		More bool   `json:"has_more"`
		Last string `json:"last_id"`
	}
	if json.Unmarshal(b, &payload) != nil || (api == GeminiList && payload.Models == nil) || (api == OpenAIList && payload.Data == nil) {
		return nil, "", errors.New("无法解析模型列表，请核对 API 根地址和列表协议")
	}
	var ids []string
	if api == GeminiList {
		for _, item := range payload.Models {
			ids = append(ids, strings.TrimPrefix(item.Name, "models/"))
		}
		return ids, payload.Next, nil
	}
	for _, item := range payload.Data {
		ids = append(ids, item.ID)
	}
	if !payload.More {
		return ids, "", nil
	}
	if payload.Last == "" {
		return nil, "", errors.New("远端模型列表缺少分页标记")
	}
	return ids, payload.Last, nil
}

type Matcher struct {
	entries []matchEntry
}
type matchEntry struct {
	model Model
	keys  []string
}

func (p Provider) Matcher(api string, presets []Model) (Matcher, error) {
	var matcher Matcher
	if !slices.Contains(p.ListAPIs(), api) {
		return matcher, errors.New("模型列表协议与供应商不匹配")
	}
	for _, m := range presets {
		if m.ProviderID != "" || p.CheckModel(m) != nil || (api == GeminiList && m.Protocol != Gemini && m.Protocol != Omni) {
			continue
		}
		if err := m.Validate(); err != nil {
			return Matcher{}, err
		}
		entry := matchEntry{model: m, keys: []string{strings.ToLower(m.Name)}}
		for alias := range strings.SplitSeq(m.Aliases, ",") {
			if alias != "" {
				entry.keys = append(entry.keys, strings.ToLower(strings.TrimSpace(alias)))
			}
		}
		matcher.entries = append(matcher.entries, entry)
	}
	return matcher, nil
}

// Exact canonical IDs win; ties between distinct presets are not safe to auto-import.
func (m Matcher) Match(name string) (Model, bool) {
	if !validText(name, 160) {
		return Model{}, false
	}
	id := strings.ToLower(name)
	var best Model
	score := 0
	ambiguous := false
	for _, e := range m.entries {
		for i, key := range e.keys {
			if key == "" || !strings.Contains(id, key) {
				continue
			}
			weight := len(key)
			if i == 0 && id == key {
				weight = len(id) + 1
			}
			if weight > score {
				best, score, ambiguous = e.model, weight, false
			} else if weight == score && e.model.ID != best.ID {
				ambiguous = true
			}
		}
	}
	if score == 0 || ambiguous {
		return Model{}, false
	}
	// A deleted known model cannot be silently replaced by a shorter family ID.
	for _, builtin := range Presets() {
		if strings.EqualFold(name, builtin.Name) && !strings.EqualFold(best.Name, name) {
			return Model{}, false
		}
	}
	candidate := best
	candidate.Name = name
	candidate.Aliases = ""
	return best, candidate.Validate() == nil
}
