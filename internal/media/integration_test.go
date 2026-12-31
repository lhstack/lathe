package media

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/store"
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

type countedAttachments struct {
	*fakeAttachments
	reads     atomic.Int32
	failFirst bool
}

func (f *countedAttachments) ReadAttachmentBytes(item store.Attachment) ([]byte, error) {
	if f.reads.Add(1) == 1 && f.failFirst {
		return nil, errors.New("fixture failure")
	}
	return f.fakeAttachments.ReadAttachmentBytes(item)
}

func TestAttachmentReadOncePerTurn(t *testing.T) {
	for _, kind := range []Kind{KindImage, KindAudio, KindVideo} {
		t.Run(string(kind), func(t *testing.T) {
			items := &countedAttachments{fakeAttachments: newFakeAttachments(), failFirst: true}
			loader := NewLoader()
			opts := Options{Loader: loader, Attachments: items, DeduplicateAttachments: true}
			switch kind {
			case KindAudio:
				items.item.MimeType = "audio/wav"
			case KindVideo:
				items.item.MimeType = "video/mp4"
				opts.InspectVideo = func(_ context.Context, _, _, focus string, _ []byte) (string, error) {
					return focus, nil
				}
			}
			built := &testTool{item: Tools([]string{string(kind)}, opts)[0]}
			node, err := compose.NewToolNode(t.Context(), &compose.ToolsNodeConfig{Tools: []tool.BaseTool{built}})
			if err != nil {
				t.Fatal(err)
			}
			call := func(id, path, focus string) schema.ToolCall {
				return schema.ToolCall{ID: id, Type: "function", Function: schema.FunctionCall{
					Name: built.item.Name, Arguments: fmt.Sprintf(`{"path":%q,"focus":%q}`, path, focus),
				}}
			}
			invoke := func(calls ...schema.ToolCall) []*schema.Message {
				t.Helper()
				results, err := node.Invoke(t.Context(), schema.AssistantMessage("", calls))
				if err != nil || len(results) != len(calls) {
					t.Fatalf("invoke: %v, results=%d", err, len(results))
				}
				return results
			}
			fail := invoke(call("failed", items.item.Name, "first"))
			if !strings.Contains(fail[0].Content, "fixture failure") || len(loader.Peek("failed")) != 0 {
				t.Fatal("failed read registered content")
			}
			batch := invoke(call("one", items.item.Name, "first"), call("two", items.item.Path, "first"))
			again := invoke(call("three", items.item.Path, "first"))
			if items.reads.Load() != 2 || len(loader.Peek("one"))+len(loader.Peek("two")) != 1 ||
				len(loader.Peek("three")) != 0 || !strings.Contains(again[0].Content, "无需重复读取") {
				t.Fatalf("unexpected repeated read, calls=%d: %+v", items.reads.Load(), again)
			}
			loader.Inject(batch)
			if (len(batch[0].UserInputMultiContent) > 0) == (len(batch[1].UserInputMultiContent) > 0) {
				t.Fatal("expected exactly one multimodal tool result")
			}
			if kind == KindVideo {
				invoke(call("other-focus", items.item.Path, "second"))
				if len(loader.Peek("other-focus")) != 1 {
					t.Fatal("different question was silently skipped")
				}
			}
			items.item.ID = "different"
			invoke(call("same-name", items.item.Name, "first"))
			if len(loader.Peek("same-name")) != 1 {
				t.Fatal("file name used as identity")
			}
			loader.Reset()
			invoke(call("next", items.item.Path, "first"))
			if len(loader.Peek("next")) != 1 {
				t.Fatal("read marker leaked to next turn")
			}
		})
	}
}

func TestAttachmentReadCancellation(t *testing.T) {
	l := NewLoader()
	key := attachmentRead{id: "one"}
	finish, err := l.beginRead(t.Context(), key)
	if err != nil || finish == nil {
		t.Fatal("first read did not acquire attachment")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.beginRead(ctx, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
	finish(false)
	retry, err := l.beginRead(t.Context(), key)
	if err != nil || retry == nil {
		t.Fatal("cancelled read blocked retry")
	}
	retry(true)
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
