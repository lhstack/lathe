package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/provider"
)

const polishFunction = "submit_polish"

// 所有协议共用五个必填字段；返回 RPC 时按这里的顺序排列，不依赖 JSON 键顺序。
var polishFields = [...]string{"concise", "structured", "steps", "constraints", "acceptance"}
var errPolishWindow = errors.New("当前上下文超过润色模型窗口，请先压缩会话或改用更大窗口的模型")

func (s *Service) generatePolish(ctx context.Context, trace *polishTrace, creds provider.Credentials, policy provider.RetryPolicy, draft *schema.Message, useFunction bool) ([]string, error) {
	format := polishSchema()
	// Codex CLI 的隔离线程只支持动态工具。首次就用函数参数提交，不发送不支持的 OutputSchema。
	useFunction = useFunction || creds.Protocol == config.ProtocolCodexCLI
	if !useFunction {
		creds.OutputSchema = &provider.OutputSchema{Name: "polish", Schema: format}
		out, err := s.requestPolish(ctx, trace, creds, policy, draft, nil)
		if err == nil {
			result, err := trace.validate(out, false)
			if errors.Is(err, errPolishOutput) {
				// Web 和 Wails 均以文本传递错误。此标记仅供 UI 提示手动重试，绝不自动重发。
				return nil, fmt.Errorf("[POLISH_SCHEMA_INVALID] %w", err)
			}
			return result, err
		}
		if !provider.OutputSchemaUnsupported(err) {
			return nil, fmt.Errorf("润色请求失败：%w", err)
		}
		if creds.SingleUpload {
			return nil, errors.New("[POLISH_SCHEMA_INVALID] 接口不支持原生结构化输出，附件未自动重发")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		trace.record("fallback", "scheduled", err, 0)
	}

	// Codex、主动重试和接口明确拒绝原生格式时共用此路径，不装配 Agent 或可执行工具。
	creds.OutputSchema = nil
	tool := &schema.ToolInfo{Name: polishFunction, Desc: "提交五版完整改写", ParamsOneOf: schema.NewParamsOneOfByJSONSchema(format)}
	out, err := s.requestPolish(ctx, trace, creds, policy, draft, tool)
	if err != nil {
		if useFunction {
			return nil, fmt.Errorf("润色函数提交失败：%w", err)
		}
		return nil, fmt.Errorf("润色接口不支持原生结构化输出，改用函数提交也失败：%w", err)
	}
	return trace.validate(out, true)
}

func polishSchema() *jsonschema.Schema {
	fields := jsonschema.NewProperties()
	for _, name := range polishFields {
		fields.Set(name, &jsonschema.Schema{Type: "string"})
	}
	return &jsonschema.Schema{Type: "object", Properties: fields, Required: slices.Clone(polishFields[:]), AdditionalProperties: jsonschema.FalseSchema}
}

func (s *Service) requestPolish(ctx context.Context, trace *polishTrace, creds provider.Credentials, policy provider.RetryPolicy, draft *schema.Message, tool *schema.ToolInfo) (*schema.Message, error) {
	trace.beginRequest(tool != nil)
	instruction := polishInstruction + "只返回符合指定 JSON Schema 的对象。"
	var tools []*schema.ToolInfo
	var options []model.Option
	if tool != nil {
		instruction = polishInstruction + "仅调用一次 submit_polish 提交五版，不输出正文。"
		tools = []*schema.ToolInfo{tool}
		options = []model.Option{model.WithTools(tools), model.WithToolChoice(schema.ToolChoiceForced, tool.Name)}
	}
	input := []*schema.Message{schema.SystemMessage(instruction), draft}
	if estimate, _, _ := agent.EstimateRequest(input, tools, true); creds.ContextWindow > 0 && estimate >= creds.ContextWindow {
		return nil, errPolishWindow
	}
	trace.entry.Stage = "initialize"
	var cm model.ToolCallingChatModel
	var err error
	if trace.entry.SessionID == "" {
		// 主控不使用项目缓存、设备标识和请求正文日志。
		cm, err = provider.NewChatModel(ctx, creds)
	} else {
		cm, err = s.newSessionModel(ctx, creds, trace.entry.SessionID, "polish")
	}
	if err != nil {
		return nil, err
	}
	defer provider.CloseModel(cm)
	trace.observe(&policy)
	cm, _ = conversationModel(cm, creds, policy, instruction)
	out, err := cm.Generate(ctx, input, options...)
	if errors.Is(err, provider.ErrOutputLimit) || errors.Is(err, provider.ErrResponsesOutputLimit) {
		return nil, polishTruncated{cause: err}
	}
	if err != nil && trace.entry.SessionID == "" && (tool != nil || !provider.OutputSchemaUnsupported(err)) {
		return nil, errors.New("请检查全局润色模型、网络和供应商设置")
	}
	return out, err
}

type polishTruncated struct{ cause error }

func (polishTruncated) Error() string {
	return "润色结果达到输出上限，内容已截断，请调高模型的最大输出或降低推理级别"
}

func (e polishTruncated) Unwrap() error { return e.cause }
