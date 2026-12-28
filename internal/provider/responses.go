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
)

// responsesModel 只在供应商边界转换消息。历史由宿主管理，不引用上次 response_id。
type responsesModel struct {
	api            responses.ResponseService
	options        config.ResponsesOptions
	clock          PersistentClock
	outputSchema   *OutputSchema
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
	prompt         promptObserver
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
	client := http.DefaultClient
	if creds.SingleUpload {
		client = &http.Client{CheckRedirect: rejectUploadRedirect}
	}
	// 直接构造 service，不让环境变量中的组织、项目和凭据污染自定义网关。
	opts := []option.RequestOption{option.WithBaseURL(base + "/"), option.WithAPIKey(creds.APIKey),
		option.WithHTTPClient(client), option.WithMaxRetries(0)}
	// v4 仅为本机直连网关放行明文 HTTP，保留 SDK 的回环地址二次校验。
	if strings.HasPrefix(strings.ToLower(base), "http://") && config.ValidateResponsesURL(base) == nil {
		opts = append(opts, option.WithUnsafeAllowHTTP())
	}
	return opts
}

func newResponsesModel(creds Credentials) *responsesModel {
	opts := responseOptions(creds)
	transport := creds.Responses.Transport
	if transport == "" {
		transport = config.TransportSSE
	}
	prompt := newPromptObserver(creds, transport)
	// SDK 对回环 HTTP 强制直连，不经过自定义 RoundTripper。仅模型请求在
	// SDK 中间件内观察一次；不绕过安全检查，也不拦截 Files 上传。
	if prompt.log != nil && prompt.log.Enabled() && transport != config.TransportWS {
		opts = append(opts, option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
			return prompt.observe(req, next)
		}))
	}
	return &responsesModel{
		options:        creds.Responses,
		clock:          creds.Clock,
		outputSchema:   creds.OutputSchema,
		comparison:     newCacheComparison(creds),
		api:            responses.NewResponseService(opts...),
		deepSeek:       config.Protocol(creds.Protocol) == config.ProtocolDeepSeekResponses,
		nativeTarget:   config.NativeToolsFor(creds.Protocol, creds.BaseURL),
		webSearch:      creds.WebSearch,
		readURL:        creds.ReadURL,
		name:           creds.ModelName,
		effort:         creds.Reasoning,
		maxTokens:      creds.MaxOutputTokens,
		compaction:     creds.Compaction,
		promptCacheKey: creds.PromptCacheKey,
		prompt:         prompt,
	}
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
		msg, err = clockMessage(result, m.clock, false)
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
	if format := m.outputSchema; format != nil {
		definition, err := format.asMap()
		if err != nil {
			return req, fmt.Errorf("provider: Responses output schema: %w", err)
		}
		req.Text.Format = responses.ResponseFormatTextConfigParamOfJSONSchema(format.Name, definition)
		req.Text.Format.OfJSONSchema.Strict = param.NewOpt(true)
	}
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
		// persistent 是本地档位；仅在 Responses 出站边界映射成 Codex 的 disabled。
		req.Reasoning.Effort = "disabled"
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
	if err := setResponseTools(&req, options, m.clock != nil); err != nil {
		return req, err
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
		items, err := responseInput(msg, m.clock != nil)
		if err != nil {
			return req, fmt.Errorf("provider: Responses input: %w", err)
		}
		req.Input.OfMediaInputItemList = append(req.Input.OfMediaInputItemList, items...)
	}
	if len(instructions) > 0 {
		req.Instructions = param.NewOpt(strings.Join(instructions, "\n\n"))
	}
	// 兼容模式的时间提醒也是 user 消息，不能让它取代真实输入的缓存断点。
	if !m.deepSeek {
		m.configureCache(&req)
	}
	if m.clock != nil {
		if err := m.addTimeBudget(&req); err != nil {
			return req, err
		}
	}
	return req, nil
}

func setResponseTools(req *responses.ResponseNewParams, options *model.Options, persistent bool) error {
	if options.ToolChoice != nil {
		mode := map[schema.ToolChoice]responses.ToolChoiceOptions{
			schema.ToolChoiceAllowed: "auto", schema.ToolChoiceForced: "required", schema.ToolChoiceForbidden: "none",
		}[*options.ToolChoice]
		if mode == "" {
			return fmt.Errorf("provider: Responses 未知工具选择 %q", *options.ToolChoice)
		}
		req.ToolChoice.OfToolChoiceMode = param.NewOpt(mode)
	}
	var clockTools []responses.NamespaceToolToolUnionParam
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
		if name, ok := clockWireName(tool.Name); ok {
			if !persistent {
				return fmt.Errorf("provider: 非持续推理请求不能注册 %s", tool.Name)
			}
			clockTools = append(clockTools, clockFunction(name, tool.Desc, parameters))
			continue
		}
		// 本地工具有可选参数，不能让 Responses 默认转成严格模式。
		fn := responses.ToolParamOfFunction(tool.Name, parameters, false)
		fn.OfFunction.Description = param.NewOpt(tool.Desc)
		req.Tools = append(req.Tools, fn)
	}
	if len(clockTools) != 0 {
		req.Tools = append(req.Tools, responses.ToolParamOfNamespace("Local clock and interruptible timers.", "clock", clockTools))
	}
	if len(options.AllowedToolNames) > 0 && len(req.Tools) == 0 {
		return fmt.Errorf("provider: Responses 未找到指定的工具")
	}
	return nil
}
