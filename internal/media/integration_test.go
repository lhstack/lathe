package media

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
)

// TestReadMediaRecordsUnderRealCallID 走真实 ToolsNode，验证整条链路：
// eino 写入的 tool call id → 工具登记模态内容 → 中间件按同一 id 注入。
//
// 这是本设计里唯一无法靠单测替代的关键环节：
// 一旦 call id 取不到，模态内容就永远注入不进去，而工具仍会返回成功。
func TestReadMediaRecordsUnderRealCallID(t *testing.T) {
	ctx := context.Background()
	loader := NewLoader()
	items := newFakeAttachments()

	built := &testTool{item: agent.Tool{
		Name:        ToolReadImage,
		Description: "查看图片",
		Policy:      agent.PolicyRead,
		Run: func(ctx context.Context, arguments string) (string, error) {
			return readMedia(ctx, arguments,
				Options{Loader: loader, Attachments: items}, KindImage, maxImageBytes)
		},
	}}

	node, err := compose.NewToolNode(ctx, &compose.ToolsNodeConfig{Tools: []tool.BaseTool{built}})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}

	out, err := node.Invoke(ctx, &schema.Message{
		Role: schema.Assistant,
		ToolCalls: []schema.ToolCall{{
			ID:   "call_real",
			Type: "function",
			Function: schema.FunctionCall{
				Name:      ToolReadImage,
				Arguments: `{"path":"shot.png"}`,
			},
		}},
	})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("results = %d, want 1", len(out))
	}
	// 工具结果只能是状态文本。
	if strings.Contains(out[0].Content, "iVBOR") {
		t.Fatalf("tool result leaked payload: %q", out[0].Content)
	}

	parts := loader.Peek("call_real")
	if len(parts) != 1 || parts[0].Type != schema.ChatMessagePartTypeImageURL {
		t.Fatalf("recorded parts = %+v, want one image part", parts)
	}
}

// testTool 是只保留「能被 ToolsNode 调用」这一最小能力的包装。
//
// 生产路径的包装在 internal/agent（含审批与事件），
// 这里刻意不引入它：测试只关心 call id 是否传到了工具里。
type testTool struct {
	item agent.Tool
}

func (t *testTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	info := &schema.ToolInfo{Name: t.item.Name, Desc: t.item.Description}
	if t.item.Params != nil {
		info.ParamsOneOf = schema.NewParamsOneOfByJSONSchema(t.item.Params)
	}
	return info, nil
}

func (t *testTool) InvokableRun(ctx context.Context, arguments string, _ ...tool.Option) (string, error) {
	return t.item.Run(ctx, arguments)
}
