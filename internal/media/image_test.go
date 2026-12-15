package media

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

var pngBytes = func() []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		panic(err)
	}
	return buf.Bytes()
}()

func TestValidateImage(t *testing.T) {
	// 只修改 IHDR 并修复校验和，不实际分配超大像素缓冲区。
	large := bytes.Clone(pngBytes)
	binary.BigEndian.PutUint32(large[16:20], 8192)
	binary.BigEndian.PutUint32(large[20:24], 8192)
	binary.BigEndian.PutUint32(large[29:33], crc32.ChecksumIEEE(large[12:29]))
	for _, tc := range []struct {
		name string
		body []byte
		mime string
		want string
	}{
		{"signature only", pngBytes[:8], "image/png", "图片头"},
		{"wrong type", pngBytes, "image/jpeg", "不符"},
		{"oversize", large, "image/png", "像素上限"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateImage(tc.body, tc.mime); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
		})
	}
}

func TestReadImageRejectsCorruptPixelsAndContinues(t *testing.T) {
	// 实际出错的 16×16 PNG：文件头可解码，像素流损坏。
	bad, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAYAAAAf8/9hAAAAJUlEQVR42u3NMQEAAAgDoJnc6BpjDyQgd2VJBgAAAAAAAAAAAAB4Nxm8AAH4m4V3AAAAAElFTkSuQmCC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(bad)); err != nil {
		t.Fatalf("expected readable PNG header: %v", err)
	}
	ctx := t.Context()
	loader := NewLoader()
	items := newFakeAttachments()
	items.data = bad
	items.item.Bytes = int64(len(bad))
	workspace := &fakeWorkspace{files: map[string]RawFile{
		"bad.png":  {Path: "bad.png", MimeType: "image/png", Data: bad, Size: int64(len(bad))},
		"good.png": {Path: "good.png", MimeType: "image/png", Data: pngBytes, Size: int64(len(pngBytes))},
	}}
	built := &testTool{item: imageTool(Options{Loader: loader, Attachments: items, Workspace: workspace})}
	node, err := compose.NewToolNode(ctx, &compose.ToolsNodeConfig{Tools: []tool.BaseTool{built}})
	if err != nil {
		t.Fatal(err)
	}
	state := &adk.ChatModelAgentState{}
	for _, path := range []string{"shot.png", "bad.png", "good.png"} {
		out, err := node.Invoke(ctx, schema.AssistantMessage("", []schema.ToolCall{{
			ID: path, Type: "function",
			Function: schema.FunctionCall{Name: ToolReadImage, Arguments: `{"path":"` + path + `"}`},
		}}))
		if err != nil || len(out) != 1 {
			t.Fatalf("%s: out=%v err=%v", path, out, err)
		}
		state.Messages = append(state.Messages, out[0])
		if path != "good.png" && (len(loader.Peek(path)) != 0 || !strings.Contains(out[0].Content, "无法完整解码")) {
			t.Fatalf("%s: expected text-only failure, got %q", path, out[0].Content)
		}
	}
	if _, _, err := NewInjectionHandler(loader).BeforeModelRewriteState(ctx, state, nil); err != nil {
		t.Fatal(err)
	}
	for _, msg := range state.Messages[:2] {
		if len(msg.UserInputMultiContent) != 0 || !strings.Contains(msg.Content, "未加入上下文") {
			t.Fatal("corrupt image reached the model input")
		}
	}
	parts := state.Messages[2].UserInputMultiContent
	if len(parts) != 2 || parts[1].Image == nil || parts[1].Image.Base64Data == nil ||
		*parts[1].Image.Base64Data != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatal("following valid image was not injected unchanged")
	}
}
