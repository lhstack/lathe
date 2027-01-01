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
	"github.com/cloudwego/eino/schema"
	openaisdk "github.com/openai/openai-go/v4"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/mockmodel"
	"lathe/internal/reqlog"
	"lathe/internal/store"
)

// requestTimeout 是模型探测请求的超时时间。
const requestTimeout = 20 * time.Second

// Anthropic 和 Gemini 共用未配置时的输出预算，同步和流式不做区分。
const defaultOutputBudget = 32768

// anthropicAPIVersion 是探测模型清单时必须声明的 API 版本。
// 对话请求由 SDK 自己带上，这里只有裸 HTTP 探测需要显式设置。
const anthropicAPIVersion = "2023-06-01"

// Credentials 是构造模型所需的连接信息。
type Credentials struct {
	Comparisons *CacheComparisons
	Sockets     *ResponseSockets // 仅对话链共享，独立任务使用自己的连接。
	// Clock 仅绑定到本轮对话客户端，不能传给摘要、子代理或媒体请求。
	Clock                PersistentClock
	OutputSchema         *OutputSchema // 仅用于要求原生结构化输出的独立请求。
	Responses            config.ResponsesOptions
	ProviderName         string
	CommandShell         string           `json:"-"` // configured host shell for local CLI clients
	CLIDataDir           string           `json:"-"`
	CodexProfile         cli.CodexProfile `json:"-"`
	CodexInputModalities string           `json:"-"`
	BaseURL              string
	APIKey               string
	ModelName            string
	Reasoning            string
	// ContextWindow 是模型登记的输入容量，Anthropic 用它给 max_tokens 封顶。
	ContextWindow int
	// MaxOutputTokens 是模型登记的单次回复输出预算，0 表示不指定。
	//
	// 它覆盖思考、正文与工具参数之和：长思考的模型给得太小会只产出思考。
	MaxOutputTokens int
	// NonStreaming 供请求日志记录调用模式；实际发送由 Generate / Stream 决定。
	NonStreaming bool
	// Compaction 标识摘要请求，允许在压缩期间统计网关返回的推理文字。
	Compaction bool
	// Protocol 是 config.Protocols 中的请求协议。
	Protocol string
	// PromptCacheKey 供 OpenAI 两种协议按会话和用途复用提示词前缀。
	PromptCacheKey string
	// WebSearch 仅在本轮主模型请求中启用，不从模型能力自动推导。
	WebSearch bool
	ReadURL   bool
	// SingleUpload 仅用于一次性私密输入：单独的客户端，拒绝重定向、重发和请求日志。
	SingleUpload bool
	// PromptLogger 记录实际发给供应商的请求正文到独立的 prompts 日志。
	// 只由宿主注入；未注入时不读取或保存请求正文。
	PromptLogger    *reqlog.Logger
	PromptSessionID string
	PromptPurpose   string
}

func (c *Credentials) SetNativeTools(tools config.NativeTools) {
	c.WebSearch = tools&config.NativeSearch != 0
	c.ReadURL = tools&config.NativeReadURL != 0
}

// NormalizeToolCallTypes 将完整回复中的 Gemini functionCall 和 Anthropic
// tool_use 映射为 Eino 的 function。两个适配器均未填写 Type；不改显式类型或调用 ID。
func NormalizeToolCallTypes(protocol string, calls []schema.ToolCall) {
	if protocol != config.ProtocolGemini && protocol != config.ProtocolAnthropic {
		return
	}
	for i := range calls {
		if calls[i].Type == "" && calls[i].Function.Name != "" {
			calls[i].Type = "function"
		}
	}
}

// OutputBudget 返回实际请求采用的输出上限，0 表示未指定。
func (c Credentials) OutputBudget() int {
	protocol := config.Protocol(c.Protocol)
	limit := max(0, config.MaxOutputTokensFor(protocol, c.MaxOutputTokens))
	if limit == 0 && (protocol == config.ProtocolAnthropic || protocol == config.ProtocolGemini) {
		limit = defaultOutputBudget
	}
	if protocol == config.ProtocolAnthropic && c.ContextWindow > 0 {
		return min(limit, c.ContextWindow)
	}
	return limit
}

// FromStore 把持久化的供应商与模型组合成构造参数。
func FromStore(p store.Provider, m store.Model, reasoning string) Credentials {
	if strings.TrimSpace(reasoning) == "" {
		reasoning = m.Reasoning
	}
	return Credentials{
		ProviderName:    p.Name,
		Responses:       p.Responses,
		BaseURL:         p.BaseURL,
		APIKey:          p.APIKey,
		ModelName:       m.Name,
		Reasoning:       reasoning,
		ContextWindow:   m.ContextWindow,
		MaxOutputTokens: config.MaxOutputTokensFor(p.Protocol, m.MaxOutputTokens),
		Protocol:        config.Protocol(p.Protocol),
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
func NewChatModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	if creds.SingleUpload {
		creds.PromptLogger = nil
	}
	cm, err := newProtocolModel(ctx, creds)
	if err != nil {
		return nil, err
	}
	if !creds.usesUserInstructions() {
		return cm, nil
	}
	return &instructionModel{ToolCallingChatModel: cm, firstRole: schema.User, prefix: creds.UserInstructionPrefix()}, nil
}

// CloseModel 在主控限步、审批中断等尚未走到 CLI 终态的路径也要回收进程。
func CloseModel(cm model.ToolCallingChatModel) {
	if client := cliClient(cm); client != nil {
		client.Close()
	}
}

// BindCodex configures the chat run before ADK binds its dynamic tools.
func BindCodex(cm model.ToolCallingChatModel, session *cli.CodexSession) error {
	client := cliClient(cm)
	if client == nil {
		return errors.New("当前客户端不支持 Codex 原生会话")
	}
	return client.BindCodex(session)
}

// MarkToolFailed forwards actual host outcomes, not heuristics based on output text.
func MarkToolFailed(cm model.ToolCallingChatModel, callID string) {
	if client := cliClient(cm); client != nil {
		client.MarkToolFailed(callID)
	}
}

func cliClient(cm model.ToolCallingChatModel) *cli.Model {
	switch m := cm.(type) {
	case *cli.Model:
		return m
	case *instructionModel:
		return cliClient(m.ToolCallingChatModel)
	case *retryableModel:
		return cliClient(m.inner)
	}
	return nil
}

func (c Credentials) CLIOptions() cli.Options {
	return cli.Options{Protocol: config.Protocol(c.Protocol), Source: c.Responses.CLIAuth,
		CodexAccountID: c.Responses.CodexAccountID, CodexProfile: c.CodexProfile, DataDir: c.CLIDataDir,
		InputModalities: c.CodexInputModalities,
		Model:           c.ModelName, ContextWindow: c.ContextWindow, Effort: strings.TrimSpace(c.Reasoning),
		BaseURL: c.BaseURL, APIKey: c.APIKey, CommandShell: c.CommandShell}
}

func newProtocolModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	if config.IsCLI(creds.Protocol) {
		if creds.ProviderName == MockProviderName {
			return nil, errors.New("离线 Mock 供应商不支持 CLI 协议")
		}
		if creds.SingleUpload {
			return nil, errors.New("CLI 无法保证附件仅上传一次，请移除附件或切换到 HTTP 模型")
		}
		searchTurn := creds.Protocol == config.ProtocolCodexCLI && (creds.PromptPurpose == "chat" || creds.PromptPurpose == "control" || creds.PromptPurpose == "schedule")
		if creds.ReadURL || creds.OutputSchema != nil || (creds.WebSearch && !searchTurn) {
			return nil, errors.New("CLI 仅在 Codex 主会话、主控和定时任务中支持原生搜索，不支持独立读取链接或结构化输出")
		}
		if err := cli.ValidateModel(creds.ModelName, creds.MaxOutputTokens); err != nil {
			return nil, err
		}
		if creds.PromptPurpose == "schedule" {
			return cli.NewScheduled(ctx, creds.CLIOptions(), creds.WebSearch, newWebSources(ctx).observe)
		}
		if creds.WebSearch && creds.PromptPurpose == "control" {
			return cli.NewControlSearch(ctx, creds.CLIOptions(), newWebSources(ctx).observe)
		}
		return cli.New(ctx, creds.CLIOptions())
	}
	if strings.TrimSpace(creds.ProviderName) == MockProviderName {
		return mockmodel.ForModel(creds.ModelName), nil
	}
	if strings.TrimSpace(creds.APIKey) == "" {
		return nil, fmt.Errorf("provider: %s api key is empty", creds.ProviderName)
	}
	if strings.TrimSpace(creds.ModelName) == "" {
		return nil, fmt.Errorf("provider: %s model name is empty", creds.ProviderName)
	}

	protocol := config.Protocol(creds.Protocol)
	opts, err := creds.Responses.ForProtocol(protocol)
	if err != nil {
		return nil, err
	}
	creds.Responses = opts
	target := config.NativeToolsFor(protocol, creds.BaseURL)
	if creds.ReadURL && target.Supported(creds.ModelName)&config.NativeReadURL == 0 {
		return nil, fmt.Errorf("provider: 当前协议或模型不支持读取链接")
	}
	if creds.WebSearch && target.Supported(creds.ModelName)&config.NativeSearch == 0 {
		return nil, fmt.Errorf("provider: 当前协议或模型不支持联网搜索")
	}
	if protocol == config.ProtocolGemini || config.IsResponsesProtocol(protocol) {
		creds.Reasoning = strings.TrimSpace(creds.Reasoning)
		if !config.IsValidReasoningFor(protocol, creds.Reasoning) {
			return nil, fmt.Errorf("provider: 推理级别 %q 不适用于 %s，可选：%s",
				creds.Reasoning, protocol, strings.Join(config.ReasoningLevelsFor(protocol), "|"))
		}
	}
	switch protocol {
	case config.ProtocolGemini:
		return newGeminiModel(ctx, creds)
	case config.ProtocolOpenAIResponses, config.ProtocolDeepSeekResponses:
		if err := config.ValidateResponsesURL(creds.BaseURL); err != nil {
			return nil, err
		}
		return newResponsesModel(creds), nil
	case config.ProtocolAnthropic:
		return newAnthropicModel(ctx, creds)
	case config.ProtocolOpenAIChat:
		return newOpenAIChatModel(ctx, creds)
	default:
		return nil, fmt.Errorf("provider: unknown protocol %q", creds.Protocol)
	}
}

// newOpenAIChatModel 构造 chat completions 模型。
//
// maxOutputTokens 为 0 时不下发：不同网关对 max_tokens / max_completion_tokens
// 的支持不一致，不指定就是跟随服务端默认。非 0 时走 max_completion_tokens，
// 它是新命名且能涵盖推理 token；老模型只认 max_tokens，因此两者不同时下发。
func newOpenAIChatModel(ctx context.Context, creds Credentials) (model.ToolCallingChatModel, error) {
	effort, err := toReasoningEffort(creds.Reasoning)
	if err != nil {
		return nil, err
	}
	cfg := &openai.ChatModelConfig{
		APIKey:          creds.APIKey,
		BaseURL:         creds.BaseURL,
		Model:           creds.ModelName,
		ReasoningEffort: effort,
		ExtraFields:     make(map[string]any),
		HTTPClient:      modelHTTPClient(creds, creds.WebSearch, http.DefaultTransport),
	}
	if format := creds.OutputSchema; format != nil {
		cfg.ResponseFormat = &openai.ChatCompletionResponseFormat{
			Type:       "json_schema",
			JSONSchema: &openai.ChatCompletionResponseFormatJSONSchema{Name: format.Name, JSONSchema: format.Schema, Strict: true},
		}
	}
	if creds.PromptCacheKey != "" {
		cfg.ExtraFields["prompt_cache_key"] = creds.PromptCacheKey
	}
	if creds.WebSearch {
		cfg.ExtraFields["web_search_options"] = map[string]any{}
		if creds.Reasoning == config.ReasoningNone {
			cfg.ReasoningEffort = ""
		}
	}
	if creds.MaxOutputTokens > 0 {
		limit := creds.MaxOutputTokens
		cfg.MaxCompletionTokens = &limit
	}
	cm, err := openai.NewChatModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("provider: create chat model for %s: %w", creds.ProviderName, err)
	}
	wrapped := &cacheUsageModel{cm}
	if creds.Responses.InstructionMode == config.InstructionDeveloper {
		return &instructionModel{ToolCallingChatModel: wrapped, firstRole: RoleDeveloper}, nil
	}
	return wrapped, nil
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
		APIKey:           creds.APIKey,
		Model:            creds.ModelName,
		MaxTokens:        creds.OutputBudget(),
		ThinkingConfig:   anthropicThinkingConfig(level),
		AutoCacheControl: &claudemodel.CacheControl{TTL: claudemodel.CacheTTL5m},
	}
	if baseURL := anthropicBaseURL(creds.BaseURL); baseURL != "" {
		cfg.BaseURL = &baseURL
	}
	cfg.HTTPClient = modelHTTPClient(creds, creds.WebSearch, anthropicModelTransport{})
	if format := creds.OutputSchema; format != nil {
		cfg.ResponseFormat = &claudemodel.ResponseFormat{Schema: format.Schema}
	}
	if level != "" && level != config.ReasoningNone {
		// 只写 effort 子键，不能覆盖 SDK 写入的 output_config.format。
		cfg.AdditionalRequestFields = map[string]any{"output_config.effort": level}
	}

	cm, err := claudemodel.NewChatModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("provider: create claude model for %s: %w", creds.ProviderName, err)
	}
	return &cacheUsageModel{&anthropicModel{cm}}, nil
}

// anthropicModelTransport 把对话与摘要的 HTTP 错误直接交给宿主的重试策略。
// Claude 适配器不暴露 SDK 的 WithMaxRetries；SDK 会优先按响应的
// X-Should-Retry 决定是否重试，有 HTTP 响应时不让它再消耗额外的次数。
// 没有 HTTP 响应的传输错误不在此边界内，原样交回 SDK。
type anthropicModelTransport struct{}

func (anthropicModelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		resp.Header.Set("X-Should-Retry", "false")
	}
	return resp, nil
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
// Gemini 需要单独处理分页和模型名，其他协议共用 data[].id 解析：
//   - OpenAI 与 DeepSeek Responses：Authorization: Bearer <key>，GET {base}/models；
//   - anthropic：x-api-key + anthropic-version，GET {base}/v1/models。
func ProbeModels(ctx context.Context, protocol, baseURL, apiKey string) ([]string, error) {
	if config.IsCLI(protocol) {
		return nil, errors.New("CLI 不使用 HTTP 模型列表，请检查客户端并手动添加模型")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("provider: api key is required to probe models")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var endpoint string
	switch config.Protocol(protocol) {
	case config.ProtocolGemini:
		return probeGeminiModels(reqCtx, base, strings.TrimSpace(apiKey))
	case config.ProtocolAnthropic:
		endpoint = anthropicBaseURL(base) + "/v1/models"
	case config.ProtocolOpenAIResponses, config.ProtocolDeepSeekResponses:
		if err := config.ValidateResponsesURL(base); err != nil {
			return nil, err
		}
		// 探测和实际请求使用同一套认证、HTTPS/回环地址校验与脱敏策略。
		api := openaisdk.NewModelService(responseOptions(Credentials{Protocol: protocol, BaseURL: base, APIKey: strings.TrimSpace(apiKey)})...)
		page, err := api.List(reqCtx)
		if err != nil {
			return nil, fmt.Errorf("provider: Responses probe: %w", err)
		}
		ids := make([]string, 0, len(page.Data))
		for _, m := range page.Data {
			if strings.TrimSpace(m.ID) != "" {
				ids = append(ids, m.ID)
			}
		}
		sort.Strings(ids)
		return ids, nil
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
