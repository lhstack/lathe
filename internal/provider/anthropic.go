package provider

import (
	"context"
	"net/url"
	"strings"
	"time"

	claudemodel "github.com/cloudwego/eino-ext/components/model/claude"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// Anthropic SDK 与模型探测都会自行追加 v1 路径。切换协议时保留网关前缀。
func anthropicBaseURL(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return base
	}
	for _, suffix := range []string{"/v1/messages", "/v1/models", "/v1"} {
		if strings.HasSuffix(u.EscapedPath(), suffix) {
			u.Path = strings.TrimSuffix(u.Path, suffix)
			u.RawPath = strings.TrimSuffix(u.RawPath, suffix)
			break
		}
	}
	return u.String()
}

// 停止时可能只落库了思考。回放不带思考签名，Claude 适配器会把这种助手行
// 序列化为非法的空 text 块。在协议边界过滤，历史和用量估算仍保留原消息。
type anthropicModel struct{ model.ToolCallingChatModel }

func anthropicInput(input []*schema.Message) []*schema.Message {
	var out []*schema.Message
	for i, msg := range input {
		if msg != nil && msg.Role == schema.Assistant && strings.TrimSpace(msg.Content) == "" &&
			len(msg.ToolCalls) == 0 && len(msg.AssistantGenMultiContent) == 0 && len(msg.MultiContent) == 0 && len(msg.Extra) == 0 {
			if out == nil {
				out = make([]*schema.Message, 0, len(input))
				out = append(out, input[:i]...)
			}
			continue
		}
		if out != nil {
			out = append(out, msg)
		}
	}
	if out == nil {
		return input
	}
	return out
}

func (m *anthropicModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.ToolCallingChatModel.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &anthropicModel{bound}, nil
}

func (m *anthropicModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	// 显式设置 SDK 超时，否则它会根据 max_tokens 在发送前拒绝大预算的同步请求。
	// 外层的取消和摘要总时限仍然生效，调用方传入的选项优先。
	opts = append([]model.Option{claudemodel.WithRequestTimeout(20 * time.Minute)}, opts...)
	return m.ToolCallingChatModel.Generate(ctx, anthropicInput(input), opts...)
}

func (m *anthropicModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return m.ToolCallingChatModel.Stream(ctx, anthropicInput(input), opts...)
}
