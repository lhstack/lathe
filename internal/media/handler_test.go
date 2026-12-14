package media

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
	"lathe/internal/store"
)

// fakeAttachments 是只含一份图片的假附件源。
type fakeAttachments struct {
	item store.Attachment
	data []byte
}

func (f *fakeAttachments) AttachmentByPath(path string) (store.Attachment, bool) {
	if path == f.item.Path || path == f.item.Name {
		return f.item, true
	}
	return store.Attachment{}, false
}

func (f *fakeAttachments) ReadAttachmentBytes(store.Attachment) ([]byte, error) {
	return f.data, nil
}

func newFakeAttachments() *fakeAttachments {
	return &fakeAttachments{
		item: store.Attachment{
			ID:       "a1",
			Name:     "shot.png",
			MimeType: "image/png",
			Path:     "attachments/a1.png",
			Bytes:    4,
		},
		data: []byte{0x89, 0x50, 0x4e, 0x47},
	}
}

// toolContext 模拟工具调用上下文里的 tool call id。
//
// 生产环境由 eino 的 compose 层写入；这里只验证「拿不到 id 时不记录」的语义，
// 因此直接构造一个能返回空串的 context 就足够。
func TestReadMediaRecordsOnlyWithCallID(t *testing.T) {
	loader := NewLoader()
	tool := imageTool(Options{Loader: loader, Attachments: newFakeAttachments()})

	out, err := tool.Run(context.Background(), `{"path":"shot.png"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// 成功也必须是状态文本，绝不回传 base64。
	if strings.Contains(out, "base64") || strings.Contains(out, "iVBOR") {
		t.Fatalf("output leaked payload: %q", out)
	}
	// 不在工具调用上下文里，拿不到 call id，因此不记录任何内容。
	if parts := loader.Peek(""); parts != nil {
		t.Fatalf("unexpected record for empty call id")
	}
}

// TestReadMediaReportsUnknownPath 验证找不到附件时返回**文本**而非错误。
//
// 这是「整轮报错」的根因：回 error 会被 invokableTool 当宿主故障上抛，
// 用户只想看一眼图片，结果整个回答都没了。它同时是模型需要知道的信息：
// 路径猜错了就换一个，而不是把这一轮搞挂。
func TestReadMediaReportsUnknownPath(t *testing.T) {
	tool := imageTool(Options{Loader: NewLoader(), Attachments: newFakeAttachments()})
	out, err := tool.Run(context.Background(), `{"path":"other.png"}`)
	if err != nil {
		t.Fatalf("err = %v, 找不到附件不应当作宿主错误", err)
	}
	if !strings.Contains(out, "没有找到") {
		t.Fatalf("out = %q, want not-found 文本", out)
	}
}

// TestReadMediaReportsWrongModality 验证用图片工具打音频附件也被文本拒绝：
// 模态错配只会在上游换回一个 400，不如在工具层直接说清。
func TestReadMediaReportsWrongModality(t *testing.T) {
	items := newFakeAttachments()
	items.item.MimeType = "audio/mpeg"
	tool := imageTool(Options{Loader: NewLoader(), Attachments: items})

	out, err := tool.Run(context.Background(), `{"path":"shot.png"}`)
	if err != nil {
		t.Fatalf("err = %v, 模态不匹配不应当作宿主错误", err)
	}
	if !strings.Contains(out, "不能用 read_img") {
		t.Fatalf("out = %q, want modality mismatch 文本", out)
	}
}

// TestToolsFollowCapabilities 验证「不支持的模态连工具都不出现」。
func TestToolsFollowCapabilities(t *testing.T) {
	names := func(capabilities []string) []string {
		out := make([]string, 0, 3)
		for _, item := range Tools(capabilities, Options{}) {
			out = append(out, item.Name)
		}
		return out
	}

	if got := names(config.SplitCapabilities(config.CapabilityText)); len(got) != 0 {
		t.Fatalf("text-only tools = %v, want none", got)
	}

	got := names(config.SplitCapabilities(
		config.CapabilityText + "," + config.CapabilityImage + "," + config.CapabilityAudio))
	if len(got) != 2 || got[0] != ToolReadImage || got[1] != ToolReadAudio {
		t.Fatalf("tools = %v, want [read_img read_audio]", got)
	}
}

// TestInjectionHandlerRewritesToolMessage 验证注入把状态文本搬进多模态部分，
// 并清空 Content：同一条消息既带 content 又带 content 数组时，
// 上游 SDK 会以 ErrContentFieldsMisused 拒发整个请求。
func TestInjectionHandlerRewritesToolMessage(t *testing.T) {
	loader := NewLoader()
	loader.Record("call_1", []schema.MessageInputPart{{
		Type: schema.ChatMessagePartTypeImageURL,
		Image: &schema.MessageInputImage{
			MessagePartCommon: schema.MessagePartCommon{
				Base64Data: new(string),
				MIMEType:   "image/png",
			},
		},
	}})

	state := &adk.ChatModelAgentState{Messages: []*schema.Message{
		schema.UserMessage("这是什么"),
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{
			{ID: "call_1", Type: "function", Function: schema.FunctionCall{Name: ToolReadImage}},
		}},
		schema.ToolMessage("已读取 shot.png", "call_1"),
	}}

	handler := NewInjectionHandler(loader)
	_, out, err := handler.BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatalf("rewrite state: %v", err)
	}

	toolMsg := out.Messages[2]
	if toolMsg.Content != "" {
		t.Fatalf("content = %q, want empty", toolMsg.Content)
	}
	if len(toolMsg.UserInputMultiContent) != 2 {
		t.Fatalf("parts = %d, want text + image", len(toolMsg.UserInputMultiContent))
	}
	if toolMsg.UserInputMultiContent[0].Type != schema.ChatMessagePartTypeText ||
		toolMsg.UserInputMultiContent[0].Text != "已读取 shot.png" {
		t.Fatalf("first part = %+v, want status text", toolMsg.UserInputMultiContent[0])
	}
	// 用户消息不受影响。
	if out.Messages[0].Content != "这是什么" {
		t.Fatalf("user message changed: %+v", out.Messages[0])
	}
}

// TestInjectionHandlerIsIdempotent 验证多轮迭代重复注入不会堆叠文本。
func TestInjectionHandlerIsIdempotent(t *testing.T) {
	loader := NewLoader()
	loader.Record("call_1", []schema.MessageInputPart{{
		Type: schema.ChatMessagePartTypeText,
		Text: "payload",
	}})

	handler := NewInjectionHandler(loader)
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{
		schema.ToolMessage("状态", "call_1"),
	}}

	for i := 0; i < 3; i++ {
		_, next, err := handler.BeforeModelRewriteState(context.Background(), state, nil)
		if err != nil {
			t.Fatalf("rewrite #%d: %v", i, err)
		}
		state = next
	}
	if got := len(state.Messages[0].UserInputMultiContent); got != 2 {
		t.Fatalf("parts = %d, want 2 (text + payload)", got)
	}
}

// TestInjectionHandlerIgnoresUntouchedMessages 验证没读过模态的 tool 消息原样保留。
func TestInjectionHandlerIgnoresUntouchedMessages(t *testing.T) {
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{
		schema.ToolMessage("普通结果", "call_other"),
	}}
	_, out, err := NewInjectionHandler(NewLoader()).
		BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatalf("rewrite state: %v", err)
	}
	if out.Messages[0].Content != "普通结果" || len(out.Messages[0].UserInputMultiContent) != 0 {
		t.Fatalf("message changed: %+v", out.Messages[0])
	}
}
