package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cloudwego/eino-ext/components/model/gemini"
	"github.com/cloudwego/eino/components/model"
	"google.golang.org/genai"

	"lathe/internal/config"
)

func newGeminiModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	client, err := geminiClient(ctx, creds)
	if err != nil {
		return nil, err
	}
	limit := creds.OutputBudget()
	cfg := &gemini.Config{Client: client, Model: strings.TrimPrefix(creds.ModelName, "models/"), MaxTokens: &limit}
	if format := creds.OutputSchema; format != nil {
		cfg.ResponseJSONSchema = format.Schema
	}
	if creds.WebSearch {
		cfg.EnableGoogleSearch = &genai.GoogleSearch{}
	}
	if creds.Reasoning != "" {
		cfg.ThinkingConfig = geminiThinking(cfg.Model, creds.Reasoning)
	}
	cm, err := gemini.NewChatModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("provider: create Gemini model: %w", err)
	}
	return &cacheUsageModel{cm}, nil
}

// 2.5 使用 token 预算而非 level；最小档也要满足 Pro 的 128 token 下限。
func geminiThinking(name, level string) *genai.ThinkingConfig {
	thinking := &genai.ThinkingConfig{IncludeThoughts: true}
	if strings.HasPrefix(strings.ToLower(name), "gemini-2.5-") {
		budget := map[string]int32{
			config.ReasoningMinimal: 128, config.ReasoningLow: 1024,
			config.ReasoningMedium: 4096, config.ReasoningHigh: 8192,
			config.ReasoningXHigh: 16384, config.ReasoningMax: 24576,
		}[level]
		if level == config.ReasoningMax && strings.HasPrefix(strings.ToLower(name), "gemini-2.5-pro") {
			budget = 32768
		}
		thinking.ThinkingBudget = &budget
	} else {
		thinking.ThinkingLevel = genai.ThinkingLevel(strings.ToUpper(level))
	}
	return thinking
}

// 兼容原生分页、未声明能力的精简网关和返回 data[].id 的代理。
// 只有明确声明不支持生成的模型才排除；SDK 的 Models.All 会丢失非原生字段。
func probeGeminiModels(ctx context.Context, base, key string) ([]string, error) {
	root, version := geminiEndpoint(base)
	endpoint := root + "/" + version + "/models"
	seen := make(map[string]bool)
	ids := []string{}
	for token := ""; ; {
		page, err := getGeminiPage(ctx, endpoint, key, token)
		// 仅第三方网关明确未提供原生目录时，试同一前缀的 v1 共享目录。
		// 不切换生成协议，不掩盖鉴权、限流、超时或第二页失败。
		var status *geminiListError
		if token == "" && version != "v1" && root != config.DefaultGeminiBaseURL && errors.As(err, &status) &&
			(status.code == http.StatusNotFound || status.code == http.StatusMethodNotAllowed) {
			endpoint = root + "/v1/models"
			page, err = getGeminiPage(ctx, endpoint, key, "")
			if err != nil {
				return nil, fmt.Errorf("provider: Gemini 原生目录失败（%v），共享目录也不可用：%w", status, err)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("provider: probe Gemini models: %w", err)
		}
		for _, m := range page.Models {
			if len(m.Methods) > 0 && !slices.Contains(m.Methods, "generateContent") && !slices.Contains(m.Methods, "streamGenerateContent") {
				continue
			}
			if id := strings.TrimPrefix(strings.TrimSpace(m.Name), "models/"); id != "" {
				ids = append(ids, id)
			}
		}
		for _, item := range page.Data {
			if id := strings.TrimPrefix(strings.TrimSpace(item.ID), "models/"); id != "" {
				ids = append(ids, id)
			}
		}
		token = page.NextPageToken
		if token == "" {
			break
		}
		if seen[token] {
			return nil, fmt.Errorf("provider: Gemini 模型列表返回了重复的分页标记")
		}
		seen[token] = true
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

type geminiPage struct {
	Models []struct {
		Name    string   `json:"name"`
		Methods []string `json:"supportedGenerationMethods"`
	} `json:"models"`
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	NextPageToken string `json:"nextPageToken"`
}

type geminiListError struct {
	code   int
	detail string
}

func (e *geminiListError) Error() string {
	return fmt.Sprintf("status %d: %s", e.code, e.detail)
}

func getGeminiPage(ctx context.Context, endpoint, key, token string) (*geminiPage, error) {
	if token != "" {
		endpoint += "?pageToken=" + url.QueryEscape(token)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-goog-api-key", key)
	if !strings.EqualFold(req.URL.Hostname(), "generativelanguage.googleapis.com") {
		// 部分代理的共享模型目录只认 Bearer，不把密钥放在 URL 中。
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &geminiListError{code: resp.StatusCode, detail: truncate(string(body), 300)}
	}
	var page geminiPage
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	if page.Models == nil && page.Data == nil {
		return nil, fmt.Errorf("未识别的 Gemini 模型列表：%s", truncate(string(body), 300))
	}
	return &page, nil
}

// SDK 自行拼版本号；允许用户填写带版本的网关地址，保留前面的路径前缀。
func geminiEndpoint(base string) (string, string) {
	base = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(base), "/"), "/models")
	if base == "" {
		base = config.DefaultGeminiBaseURL
	}
	version := "v1beta"
	for _, v := range []string{"v1beta", "v1", "v1alpha"} {
		if strings.HasSuffix(base, "/"+v) {
			version, base = v, strings.TrimSuffix(base, "/"+v)
			break
		}
	}
	return base, version
}

func geminiClient(ctx context.Context, creds Credentials) (*genai.Client, error) {
	base, version := geminiEndpoint(creds.BaseURL)
	cfg := &genai.ClientConfig{
		APIKey: creds.APIKey, Backend: genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: base + "/", APIVersion: version},
	}
	cfg.HTTPClient = modelHTTPClient(creds, creds.WebSearch, http.DefaultTransport)
	client, err := genai.NewClient(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("provider: create Gemini client: %w", err)
	}
	return client, nil
}
