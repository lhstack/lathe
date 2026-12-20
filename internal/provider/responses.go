package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"

	"lathe/internal/config"
)

// responsesModel 只在供应商边界转换消息。历史由宿主管理，不引用上次 response_id。
type responsesModel struct {
	api            responses.ResponseService
	name           string
	effort         string
	maxTokens      int
	tools          []*schema.ToolInfo
	webSearch      bool
	compaction     bool
	promptCacheKey string
}

var _ model.ToolCallingChatModel = (*responsesModel)(nil)

func newResponsesModel(creds Credentials) *responsesModel {
	base := strings.TrimRight(strings.TrimSpace(creds.BaseURL), "/")
	if base == "" {
		base = config.DefaultBaseURL
	}
	// 直接构造 service，不让环境变量中的组织、项目和凭据污染自定义网关。
	return &responsesModel{
		api: responses.NewResponseService(option.WithBaseURL(base+"/"), option.WithAPIKey(creds.APIKey),
			option.WithHTTPClient(http.DefaultClient), option.WithMaxRetries(0)),
		webSearch: creds.WebSearch, name: creds.ModelName, effort: creds.Reasoning, maxTokens: creds.MaxOutputTokens,
		compaction:     creds.Compaction,
		promptCacheKey: creds.PromptCacheKey,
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
	result, err := m.api.New(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("provider: Responses generate: %w", err)
	}
	msg, err := responseMessage(result)
	if err == nil && m.webSearch {
		refs := newWebSources(ctx)
		refs.responses(result.Output)
		msg.Content += refs.markdown()
	}
	return msg, err
}

func (m *responsesModel) request(messages []*schema.Message, opts []model.Option) (responses.ResponseNewParams, error) {
	options := model.GetCommonOptions(&model.Options{Model: &m.name, MaxTokens: &m.maxTokens, Tools: m.tools}, opts...)
	req := responses.ResponseNewParams{
		Model: *options.Model, Store: param.NewOpt(false),
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
	}
	if len(options.Stop) > 0 {
		return req, fmt.Errorf("provider: Responses 不支持 stop")
	}
	if m.promptCacheKey != "" {
		req.PromptCacheKey = param.NewOpt(m.promptCacheKey)
	}
	if m.effort != "" {
		req.Reasoning.Effort = shared.ReasoningEffort(m.effort)
		if m.effort != config.ReasoningNone {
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
	if m.webSearch && len(options.AllowedToolNames) == 0 &&
		(options.ToolChoice == nil || *options.ToolChoice == schema.ToolChoiceAllowed) {
		req.Tools = append(req.Tools, responses.ToolParamOfWebSearch(responses.WebSearchToolTypeWebSearch))
		req.Include = append(req.Include, responses.ResponseIncludableWebSearchCallActionSources)
	}
	for _, msg := range messages {
		items, err := responseInput(msg)
		if err != nil {
			return req, fmt.Errorf("provider: Responses input: %w", err)
		}
		req.Input.OfInputItemList = append(req.Input.OfInputItemList, items...)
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
