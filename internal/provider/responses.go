package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"

	"lathe/internal/config"
	"lathe/internal/reqlog"
)

// responsesModel 只在供应商边界转换消息。历史由宿主管理，不引用上次 response_id。
type responsesModel struct {
	api            responses.ResponseService
	options        config.ResponsesOptions
	clock          PersistentClock
	comparison     cacheComparison
	name           string
	effort         string
	maxTokens      int
	tools          []*schema.ToolInfo
	deepSeek       bool
	nativeTarget   config.NativeToolTarget
	webSearch      bool
	readURL        bool
	compaction     bool
	promptCacheKey string
	promptLogger   *reqlog.Logger
	promptSession  string
	promptPurpose  string
	promptProvider string
}

var _ model.ToolCallingChatModel = (*responsesModel)(nil)

func responseOptions(creds Credentials) []option.RequestOption {
	base := strings.TrimRight(strings.TrimSpace(creds.BaseURL), "/")
	if base == "" {
		base = config.DefaultBaseURL
		if config.Protocol(creds.Protocol) == config.ProtocolDeepSeekResponses {
			base = config.DefaultDeepSeekBaseURL
		}
	}
	// 直接构造 service，不让环境变量中的组织、项目和凭据污染自定义网关。
	client := http.DefaultClient
	if creds.PromptLogger != nil && creds.PromptLogger.Enabled() {
		transport := creds.Responses.Transport
		if transport == "" {
			transport = config.TransportSSE
		}
		copyClient := *http.DefaultClient
		copyClient.Transport = newPromptTransport(creds, transport, http.DefaultTransport)
		client = &copyClient
	}
	opts := []option.RequestOption{option.WithBaseURL(base + "/"), option.WithAPIKey(creds.APIKey),
		option.WithHTTPClient(client), option.WithMaxRetries(0)}
	// v4 仅为本机直连网关放行明文 HTTP，保留 SDK 的回环地址二次校验。
	if strings.HasPrefix(strings.ToLower(base), "http://") && config.ValidateResponsesURL(base) == nil {
		opts = append(opts, option.WithUnsafeAllowHTTP())
	}
	return opts
}

func newResponsesModel(creds Credentials) *responsesModel {
	return &responsesModel{
		options:        creds.Responses,
		clock:          creds.Clock,
		comparison:     newCacheComparison(creds),
		api:            responses.NewResponseService(responseOptions(creds)...),
		deepSeek:       config.Protocol(creds.Protocol) == config.ProtocolDeepSeekResponses,
		nativeTarget:   config.NativeToolsFor(creds.Protocol, creds.BaseURL),
		webSearch:      creds.WebSearch,
		readURL:        creds.ReadURL,
		name:           creds.ModelName,
		effort:         creds.Reasoning,
		maxTokens:      creds.MaxOutputTokens,
		compaction:     creds.Compaction,
		promptCacheKey: creds.PromptCacheKey,
		promptLogger:   creds.PromptLogger,
		promptSession:  creds.PromptSessionID,
		promptPurpose:  creds.PromptPurpose,
		promptProvider: creds.ProviderName,
	}
}

func (m *responsesModel) logPrompt(method, transport string, body []byte) {
	if m.promptLogger == nil || !m.promptLogger.Enabled() {
		return
	}
	m.promptLogger.WritePrompt(reqlog.PromptEntry{
		SessionID: m.promptSession,
		Purpose:   m.promptPurpose,
		Provider:  m.promptProvider,
		Protocol: config.Protocol(func() string {
			if m.deepSeek {
				return config.ProtocolDeepSeekResponses
			}
			return config.ProtocolOpenAIResponses
		}()),
		Model:     m.name,
		Transport: transport,
		Method:    method,
	}, body)
}

func (m *responsesModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound := *m
	bound.tools = slices.Clone(tools)
	return &bound, nil
}

func (m *responsesModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	req, err := m.request(messages, opts)
	if err != nil {
		return nil, err
	}
	return m.generate(ctx, req)
}

func (m *responsesModel) generate(ctx context.Context, req responses.ResponseNewParams) (*schema.Message, error) {
	if m.options.Transport == config.TransportWS {
		reader, err := m.streamRequest(ctx, req)
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		var chunks []*schema.Message
		for {
			chunk, err := reader.Recv()
			if err == io.EOF {
				return schema.ConcatMessages(chunks)
			}
			if err != nil {
				return nil, err
			}
			chunks = append(chunks, chunk)
		}
	}
	result, err := m.api.New(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("provider: Responses generate: %w", err)
	}
	var msg *schema.Message
	if m.deepSeek {
		msg, err = deepSeekResponseMessage(result)
		if err != nil {
			m.reportFailedToolUsage(ctx, result)
		}
	} else {
		msg, err = m.requestClock(req).message(result, req.Reasoning.Experimental.Persistent.Deadline != "", false)
	}
	if err == nil {
		m.comparison.remember(result.ID)
	} else {
		observeFailedResponse(ctx, result)
	}
	if err == nil && (m.webSearch || m.readURL) {
		refs := newResponseSources(ctx, m.deepSeek)
		refs.snapshot(result.Output)
		refs.finish()
	}
	return msg, err
}

func (m *responsesModel) request(messages []*schema.Message, opts []model.Option) (responses.ResponseNewParams, error) {
	options := model.GetCommonOptions(&model.Options{Model: &m.name, MaxTokens: &m.maxTokens, Tools: m.tools}, opts...)
	req := responses.ResponseNewParams{Model: *options.Model}
	if !m.deepSeek {
		req.Store = param.NewOpt(false)
		req.Include = []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent}
	}
	if len(options.Stop) > 0 {
		return req, fmt.Errorf("provider: Responses 不支持 stop")
	}
	if !m.deepSeek && m.promptCacheKey != "" {
		req.PromptCacheKey = param.NewOpt(m.promptCacheKey)
	}
	if m.effort == config.ReasoningPersistent {
		req.Reasoning.Experimental.Persistent.Deadline = persistentDeadline
		req.Reasoning.Summary = "auto"
	} else if m.effort != "" {
		req.Reasoning.Effort = shared.ReasoningEffort(m.effort)
		if !m.deepSeek && m.effort != config.ReasoningNone {
			req.Reasoning.Summary = "auto"
		}
	}
	if *options.MaxTokens > 0 {
		req.MaxOutputTokens = param.NewOpt(int64(*options.MaxTokens))
	}
	if options.Temperature != nil {
		req.Temperature = param.NewOpt(float64(*options.Temperature))
	}
	if options.TopP != nil {
		req.TopP = param.NewOpt(float64(*options.TopP))
	}
	if err := setResponseTools(&req, options); err != nil {
		return req, err
	}
	if m.effort == config.ReasoningPersistent {
		req.Tools = append(req.Tools, responses.ToolUnionParam{OfClock: &responses.ClockToolParam{}})
	}
	allowSearch := (m.webSearch || m.readURL) && len(options.AllowedToolNames) == 0 &&
		(options.ToolChoice == nil || *options.ToolChoice == schema.ToolChoiceAllowed)
	if allowSearch {
		if m.deepSeek {
			// 使用实际请求的模型 ID（包括调用选项覆盖的 ID）判断工具格式，绝不重写网关 ID。
			supported := m.nativeTarget.Supported(req.Model)
			if m.readURL && supported&config.NativeReadURL == 0 || m.webSearch && supported&config.NativeSearch == 0 {
				return req, fmt.Errorf("provider: DeepSeek 联网工具未适配模型 %q", req.Model)
			}
			if req.Model == config.DeepSeekPro {
				req.Tools = append(req.Tools, responses.ToolParamOfWebSearch(responses.WebSearchToolTypeWebSearch))
			} else {
				if m.webSearch {
					req.Tools = append(req.Tools, deepSeekWebTool("deepseek_web_search"))
				}
				if m.readURL {
					req.Tools = append(req.Tools, deepSeekWebTool("deepseek_read_url"))
				}
			}
		} else {
			req.Tools = append(req.Tools, responses.ToolParamOfWebSearch(responses.WebSearchToolTypeWebSearch))
			req.Include = append(req.Include, responses.ResponseIncludableWebSearchCallActionSources)
		}
	}
	var instructions []string
	for _, msg := range messages {
		if msg.Role == schema.System {
			if strings.TrimSpace(msg.Content) != "" {
				instructions = append(instructions, msg.Content)
			}
			continue
		}
		if m.deepSeek && msg.Role == schema.Assistant {
			req.Input.OfMediaInputItemList = append(req.Input.OfMediaInputItemList, deepSeekAssistantInput(msg)...)
			continue
		}
		items, err := responseInput(msg, m.effort == config.ReasoningPersistent)
		if err != nil {
			return req, fmt.Errorf("provider: Responses input: %w", err)
		}
		req.Input.OfMediaInputItemList = append(req.Input.OfMediaInputItemList, items...)
	}
	if len(instructions) > 0 {
		req.Instructions = param.NewOpt(strings.Join(instructions, "\n\n"))
	}
	if m.effort == config.ReasoningPersistent && m.clock != nil && m.clock.Begin() {
		req.Input.OfMediaInputItemList = append(req.Input.OfMediaInputItemList, renewalItem(""))
	}
	if !m.deepSeek {
		m.configureCache(&req)
	}
	return req, nil
}

func setResponseTools(req *responses.ResponseNewParams, options *model.Options) error {
	if options.ToolChoice != nil {
		mode := map[schema.ToolChoice]responses.ToolChoiceOptions{
			schema.ToolChoiceAllowed: "auto", schema.ToolChoiceForced: "required", schema.ToolChoiceForbidden: "none",
		}[*options.ToolChoice]
		if mode == "" {
			return fmt.Errorf("provider: Responses 未知工具选择 %q", *options.ToolChoice)
		}
		req.ToolChoice.OfToolChoiceMode = param.NewOpt(mode)
	}
	for _, tool := range options.Tools {
		if len(options.AllowedToolNames) > 0 && !slices.Contains(options.AllowedToolNames, tool.Name) {
			continue
		}
		parameters := map[string]any{"type": "object", "properties": map[string]any{}}
		if tool.ParamsOneOf != nil {
			definition, err := tool.ParamsOneOf.ToJSONSchema()
			if err != nil {
				return fmt.Errorf("provider: Responses tool %s: %w", tool.Name, err)
			}
			raw, err := json.Marshal(definition)
			if err != nil {
				return fmt.Errorf("provider: encode tool %s: %w", tool.Name, err)
			}
			if err := json.Unmarshal(raw, &parameters); err != nil {
				return fmt.Errorf("provider: decode tool %s: %w", tool.Name, err)
			}
		}
		// 本地工具有可选参数，不能让 Responses 默认转成严格模式。
		fn := responses.ToolParamOfFunction(tool.Name, parameters, false)
		fn.OfFunction.Description = param.NewOpt(tool.Desc)
		req.Tools = append(req.Tools, fn)
	}
	if len(options.AllowedToolNames) > 0 && len(req.Tools) == 0 {
		return fmt.Errorf("provider: Responses 未找到指定的工具")
	}
	return nil
}
