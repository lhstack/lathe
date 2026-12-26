package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/provider"
)

const polishFunction = "submit_polish"

// 所有协议共用五个必填字段；返回 RPC 时按这里的顺序排列，不依赖 JSON 键顺序。
var polishFields = [...]string{"concise", "structured", "steps", "constraints", "acceptance"}
var errPolishOutput = errors.New("润色模型未按要求返回五个不同的非空版本，请重新生成或更换模型")
var errPolishWindow = errors.New("当前上下文超过润色模型窗口，请先压缩会话或改用更大窗口的模型")

func (s *Service) generatePolish(ctx context.Context, trace *polishTrace, creds provider.Credentials, policy provider.RetryPolicy, draft *schema.Message) ([]string, error) {
	format := polishSchema()
	creds.OutputSchema = &provider.OutputSchema{Name: "polish", Schema: format}
	out, err := s.requestPolish(ctx, trace, creds, policy, draft, nil)
	if err == nil {
		return trace.validate(out, false)
	}
	if !provider.OutputSchemaUnsupported(err) {
		return nil, fmt.Errorf("润色请求失败：%w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 只传一个函数声明，不装配 Agent 或可执行工具。第二次请求不再带原生格式。
	trace.record("fallback", "scheduled", err, 0)
	creds.OutputSchema = nil
	tool := &schema.ToolInfo{Name: polishFunction, Desc: "提交五版完整改写", ParamsOneOf: schema.NewParamsOneOfByJSONSchema(format)}
	out, err = s.requestPolish(ctx, trace, creds, policy, draft, tool)
	if err != nil {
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
	cm, err := s.newSessionModel(ctx, creds, trace.entry.SessionID, "polish")
	if err != nil {
		return nil, err
	}
	trace.observe(&policy)
	cm, _ = conversationModel(cm, creds, policy, instruction)
	return cm.Generate(ctx, input, options...)
}

func polishResult(out *schema.Message, function bool) ([]string, error) {
	if out == nil {
		return nil, invalidPolish("empty_result")
	}
	if !function {
		if len(out.ToolCalls) != 0 {
			return nil, invalidPolish("unexpected_tool")
		}
		return parseSuggestions(out.Content)
	}
	if len(out.ToolCalls) != 1 || strings.TrimSpace(out.Content) != "" || len(out.AssistantGenMultiContent) != 0 || len(out.MultiContent) != 0 {
		return nil, invalidPolish("invalid_tool_output")
	}
	call := out.ToolCalls[0]
	if call.Function.Name != polishFunction || (call.Type != "" && call.Type != "function") {
		return nil, invalidPolish("wrong_function")
	}
	return parseSuggestions(call.Function.Arguments)
}

func parseSuggestions(text string) ([]string, error) {
	// 逐键读取以拒绝重复键、大小写变体和额外字段，避免 Unmarshal 静默覆盖。
	if !utf8.ValidString(text) || !json.Valid([]byte(text)) {
		return nil, invalidPolish("invalid_json")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, invalidPolish("not_object")
	}
	result := make([]string, len(polishFields))
	for range polishFields {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, invalidPolish("missing_field")
		}
		i := slices.Index(polishFields[:], name)
		var value string
		if i < 0 || result[i] != "" {
			return nil, invalidPolish("unexpected_field")
		}
		if dec.Decode(&value) != nil {
			return nil, invalidPolish("invalid_field_type")
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, invalidPolish("empty_version")
		}
		if slices.Contains(result, value) {
			return nil, invalidPolish("duplicate_version")
		}
		result[i] = value
	}
	if dec.More() {
		return nil, invalidPolish("unexpected_field")
	}
	return result, nil
}
