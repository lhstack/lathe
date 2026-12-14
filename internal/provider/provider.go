// Package provider 把供应商配置构造为 eino 的 ChatModel，并提供模型探测。
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	claudemodel "github.com/cloudwego/eino-ext/components/model/claude"
	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/components/model"

	"lathe/internal/config"
	"lathe/internal/mockmodel"
	"lathe/internal/store"
)

// requestTimeout 是模型探测请求的超时时间。
const requestTimeout = 20 * time.Second

// anthropicMaxOutputTokens 是 Anthropic 请求 max_tokens 的上限。
//
// Anthropic 要求 max_tokens 必填；8192 是当前 Claude 全系都支持的输出上限。
// 实际下发取 min(模型的 context_window, 8192)：context_window 小于 8192 的自定义
// 模型不能照搬 8192，否则 max_tokens 超过上下文会被直接 400。
const anthropicMaxOutputTokens = 8192

// anthropicMaxTokensFor 算出 Anthropic 请求应下发的 max_tokens。
//
// contextWindow 是模型登记的输入容量；为 0 或异常值时回落到上限。
func anthropicMaxTokensFor(contextWindow int) int {
	if contextWindow <= 0 || contextWindow > anthropicMaxOutputTokens {
		return anthropicMaxOutputTokens
	}
	return contextWindow
}

// anthropicAPIVersion 是探测模型清单时必须声明的 API 版本。
// 对话请求由 SDK 自己带上，这里只有裸 HTTP 探测需要显式设置。
const anthropicAPIVersion = "2023-06-01"

// Credentials 是构造模型所需的连接信息。
type Credentials struct {
	ProviderName string
	BaseURL      string
	APIKey       string
	ModelName    string
	Reasoning    string
	// ContextWindow 是模型登记的输入容量，Anthropic 用它给 max_tokens 封顶。
	ContextWindow int
	// Protocol 是请求协议（config.ProtocolOpenAIChat / config.ProtocolAnthropic）。
	Protocol string
}

// FromStore 把持久化的供应商与模型组合成构造参数。
func FromStore(p store.Provider, m store.Model, reasoning string) Credentials {
	if strings.TrimSpace(reasoning) == "" {
		reasoning = m.Reasoning
	}
	return Credentials{
		ProviderName:  p.Name,
		BaseURL:       p.BaseURL,
		APIKey:        p.APIKey,
		ModelName:     m.Name,
		Reasoning:     reasoning,
		ContextWindow: m.ContextWindow,
		Protocol:      config.Protocol(p.Protocol),
	}
}

// MockProviderName 是内置离线供应商的保留名。
//
// 使用该名字的供应商不会走 HTTP，而是直接返回本地 Mock 模型，
// 用于在没有真实凭据时验证审批、工具链与事件推送。
const MockProviderName = "mock"

// MockModelName 是内置离线供应商默认登记的模型名。
const MockModelName = mockmodel.Name

// NewChatModel 构造一个支持工具调用、按推理级别配置的 ChatModel。
//
// 按协议分支，而不是靠 BaseURL 猜：
//   - openai-chat：OpenAI / 兼容网关的 chat completions，用 reasoning_effort；
//   - anthropic：Anthropic Messages，推理是「开关 + effort」两件事。
func NewChatModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	if strings.TrimSpace(creds.ProviderName) == MockProviderName {
		return mockmodel.ForModel(creds.ModelName), nil
	}
	if strings.TrimSpace(creds.APIKey) == "" {
		return nil, fmt.Errorf("provider: %s api key is empty", creds.ProviderName)
	}
	if strings.TrimSpace(creds.ModelName) == "" {
		return nil, fmt.Errorf("provider: %s model name is empty", creds.ProviderName)
	}

	switch config.Protocol(creds.Protocol) {
	case config.ProtocolAnthropic:
		return newAnthropicModel(ctx, creds)
	case config.ProtocolOpenAIChat:
		return newOpenAIChatModel(ctx, creds)
	default:
		return nil, fmt.Errorf("provider: unknown protocol %q", creds.Protocol)
	}
}

// newOpenAIChatModel 构造 chat completions 模型。
func newOpenAIChatModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	effort, err := toReasoningEffort(creds.Reasoning)
	if err != nil {
		return nil, err
	}
	cm, err := openai.NewChatModel(ctx, &openai.ChatModelConfig{
		APIKey:          creds.APIKey,
		BaseURL:         creds.BaseURL,
		Model:           creds.ModelName,
		ReasoningEffort: effort,
	})
	if err != nil {
		return nil, fmt.Errorf("provider: create chat model for %s: %w", creds.ProviderName, err)
	}
	return cm, nil
}

// newAnthropicModel 构造 Anthropic Messages 模型。
//
// Anthropic 的推理不是单一枚举，而是两件事：
//   - 开关：thinking = disabled / adaptive；
//   - 级别：output_config.effort = low|medium|high|xhigh|max。
//
// level 为空或 "none" 表示关闭；其余档位开 adaptive 并把档位直接当作 effort。
// eino-ext 的 claude 包没有 effort 的 option，因此 effort 走 AdditionalRequestFields，
// 它内部用 option.WithJSONSet 直接写进请求体。
func newAnthropicModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	level := strings.TrimSpace(creds.Reasoning)
	if !config.IsValidReasoningFor(config.ProtocolAnthropic, level) {
		return nil, fmt.Errorf("provider: 推理级别 %q 不适用于 Anthropic，可选：%s",
			level, strings.Join(config.ReasoningLevelsFor(config.ProtocolAnthropic), "|"))
	}

	cfg := &claudemodel.Config{
		APIKey:         creds.APIKey,
		Model:          creds.ModelName,
		MaxTokens:      anthropicMaxTokensFor(creds.ContextWindow),
		ThinkingConfig: anthropicThinkingConfig(level),
	}
	if baseURL := strings.TrimSpace(creds.BaseURL); baseURL != "" {
		cfg.BaseURL = &baseURL
	}
	if level != "" && level != config.ReasoningNone {
		cfg.AdditionalRequestFields = map[string]any{
			"output_config": map[string]any{"effort": level},
		}
	}

	cm, err := claudemodel.NewChatModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("provider: create claude model for %s: %w", creds.ProviderName, err)
	}
	return cm, nil
}

// anthropicThinkingConfig 把推理档位转成 Anthropic 的 thinking 开关。
//
// 空值与 "none" 都发 disabled：空值代表「跟随默认」，而默认应当是不思考，
// 让用户在菜单里选中的档位就是实际生效的档位。
func anthropicThinkingConfig(level string) *anthropic.ThinkingConfigParamUnion {
	if level == "" || level == config.ReasoningNone {
		return &anthropic.ThinkingConfigParamUnion{
			OfDisabled: &anthropic.ThinkingConfigDisabledParam{},
		}
	}
	return &anthropic.ThinkingConfigParamUnion{
		OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{},
	}
}

// NewReasoningOption 把 OpenAI chat 协议的推理级别转成运行期 model.Option。
//
// 只适用于 openai-chat：Anthropic 的推理是构造期配置（thinking + output_config），
// 不走这个 option。空级别返回 nil，表示不改动构造期配置。
func NewReasoningOption(level string) (*model.Option, error) {
	if strings.TrimSpace(level) == "" {
		return nil, nil
	}
	effort, err := toReasoningEffort(level)
	if err != nil {
		return nil, err
	}
	opt := openai.WithReasoningEffort(effort)
	return &opt, nil
}

// ProbeModels 列出供应商提供的模型 ID。
//
// 两个协议的认证方式与路径不同，不能都用 OpenAI 的 Bearer + /models：
//   - openai-chat：Authorization: Bearer <key>，GET {base}/models；
//   - anthropic：x-api-key + anthropic-version，GET {base}/v1/models。
//
// 两者的响应体都是 {data:[{id}]}，所以解析可共用。
func ProbeModels(ctx context.Context, protocol, baseURL, apiKey string) ([]string, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("provider: api key is required to probe models")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var endpoint string
	switch config.Protocol(protocol) {
	case config.ProtocolAnthropic:
		endpoint = base + "/v1/models"
	case config.ProtocolOpenAIChat:
		endpoint = base + "/models"
	default:
		return nil, fmt.Errorf("provider: unknown protocol %q", protocol)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("provider: build models request: %w", err)
	}
	if config.Protocol(protocol) == config.ProtocolAnthropic {
		req.Header.Set("x-api-key", strings.TrimSpace(apiKey))
		req.Header.Set("anthropic-version", anthropicAPIVersion)
	} else {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider: probe models: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("provider: read models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("provider: probe models failed with status %d: %s",
			resp.StatusCode, truncate(string(body), 300))
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("provider: decode models response: %w", err)
	}

	ids := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		ids = append(ids, item.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// truncate 截断过长的响应体用于错误提示。
func truncate(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}

// toReasoningEffort 把配置值转换为供应商实现所需的枚举。
//
// 驱动层的 ReasoningEffortLevel 是 string 别名，不做取值校验，
// 因此这里直接透传：协议内新增的级别不需要改驱动，
// 供应商不支持时由服务端报错。
func toReasoningEffort(level string) (openai.ReasoningEffortLevel, error) {
	trimmed := strings.TrimSpace(level)
	if trimmed == "" {
		return "", nil
	}
	if !config.IsValidReasoningLevel(trimmed) {
		return "", fmt.Errorf("provider: unknown reasoning level %q, allowed: %s",
			level, strings.Join(config.ReasoningLevels(), "|"))
	}
	return openai.ReasoningEffortLevel(trimmed), nil
}
