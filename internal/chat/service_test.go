package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/media"
	"lathe/internal/store"
)

// recordingEmitter 记录被推送的事件，测试中不触碰前端。
type recordingEmitter struct {
	mu       sync.Mutex
	names    []string
	payloads []any
}

func (r *recordingEmitter) Emit(name string, payload any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	r.payloads = append(r.payloads, payload)
}

// newTestService 构造指向临时数据库的服务，并预置一个供应商与模型。
func newTestService(t *testing.T) (*Service, *store.Store, *recordingEmitter, string) {
	t.Helper()
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p1", Name: "test", BaseURL: config.DefaultBaseURL, APIKey: "test-key",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m1", ProviderID: p.ID, Name: config.DefaultModelName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	emitter := &recordingEmitter{}
	cfg := &config.Config{DataDir: t.TempDir(), DeviceIDPath: filepath.Join(t.TempDir(), ".lathe-device-id")}
	return NewService(st, emitter, cfg), st, emitter, model.ID
}

// newSession 创建一个已绑定供应商与模型的会话。
func newSession(t *testing.T, st *store.Store, modelID string) store.Session {
	t.Helper()
	session, err := st.CreateSession(context.Background(), store.Session{
		ID: "s1", Title: "测试", ProviderID: "p1", ModelID: modelID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return session
}

func TestRunEmitsDoneWhenTranscriptFails(t *testing.T) {
	ctx := context.Background()
	service, st, emitter, modelID := newTestService(t)
	session := newSession(t, st, modelID)
	service.sessions[session.ID] = &runningSession{}
	badDataPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badDataPath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.cfg.DataDir = badDataPath

	service.run(ctx, session, "", session.Title, nil, store.Message{}, TurnOptions{}, nil)

	var doneEvents []events.Done
	for index, name := range emitter.names {
		if name != events.NameAgentDone {
			continue
		}
		done, ok := emitter.payloads[index].(events.Done)
		if !ok {
			t.Fatalf("agent:done payload type = %T", emitter.payloads[index])
		}
		doneEvents = append(doneEvents, done)
	}
	if len(doneEvents) != 1 || doneEvents[0].Error == "" {
		t.Fatalf("agent:done events = %+v, want exactly one failed completion", doneEvents)
	}
	if !service.sessions[session.ID].ended {
		t.Fatal("run state was not marked ended after early failure")
	}
}

func TestSaveSettingsMaxIterationsRange(t *testing.T) {
	service, _, _, _ := newTestService(t)
	ctx := t.Context()
	settings, err := service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.MaxIterations = config.MaxIterationsLimit
	if err := service.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int{-1, 0, config.MaxIterationsLimit + 1} {
		settings.MaxIterations = invalid
		if err := service.SaveSettings(ctx, settings); err == nil || !strings.Contains(err.Error(), "最大迭代次数") {
			t.Errorf("MaxIterations=%d, err=%v", invalid, err)
		}
	}
	got, err := service.Settings(ctx)
	if err != nil || got.MaxIterations != config.MaxIterationsLimit {
		t.Fatalf("无效值不应覆盖原设置，得到 %+v, err=%v", got, err)
	}
}

func TestSaveSettingsRejectsNegativeRetryMax(t *testing.T) {
	service, _, _, _ := newTestService(t)
	ctx := t.Context()
	settings, err := service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax = -1
	if err := service.SaveSettings(ctx, settings); err == nil || !strings.Contains(err.Error(), "重试次数不能小于 0") {
		t.Fatalf("RetryMax=-1, err=%v", err)
	}
	got, err := service.Settings(ctx)
	if err != nil || got.RetryMax != store.DefaultRetryMax {
		t.Fatalf("无效值不应覆盖默认重试次数，得到 %+v, err=%v", got, err)
	}
}

func TestSendRejectsEmptyContent(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	err := service.Send(ctx, session.ID, "   ", "", nil)
	if err == nil || !strings.Contains(err.Error(), "消息内容不能为空") {
		t.Fatalf("Send error = %v, want content is required", err)
	}
}

func TestSendRejectsUnknownSession(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	err := service.Send(ctx, "missing", "hi", "", nil)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Send error = %v, want ErrNotFound", err)
	}
}

func TestSendRejectsInvalidReasoningLevel(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	err := service.Send(ctx, session.ID, "hi", "ultra", nil)
	if err == nil || !strings.Contains(err.Error(), "推理级别") {
		t.Fatalf("Send error = %v, want invalid reasoning level", err)
	}
}

func TestSendChecksExplicitModelLevelBeforeQueueing(t *testing.T) {
	ctx := t.Context()
	service, st, emitter, _ := newTestService(t)
	m, err := st.CreateModel(ctx, store.Model{ID: "m2", ProviderID: "p1", Name: "glm-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	session := newSession(t, st, m.ID)
	// 保持会话忙碌，只检查入队，不启动供应商请求。
	service.sessions[session.ID] = &runningSession{}
	err = service.Send(ctx, session.ID, "hi", config.ReasoningMedium, nil)
	if err == nil || !strings.Contains(err.Error(), "推理级别") || len(emitter.names) != 0 {
		t.Fatalf("protocol-only level was not rejected before enqueue: %v, events=%v", err, emitter.names)
	}
	if err := service.Send(ctx, session.ID, "hi", config.ReasoningHigh, nil); err != nil {
		t.Fatal(err)
	}
	if queue := service.queue[session.ID]; len(queue) != 1 || queue[0].Reasoning != config.ReasoningHigh {
		t.Fatalf("unexpected queued overrides: %+v", queue)
	}
}

func TestSendRequiresSelectedModel(t *testing.T) {
	ctx := context.Background()
	service, st, _, _ := newTestService(t)
	session := newSession(t, st, "")

	err := service.Send(ctx, session.ID, "hi", "", nil)
	if err == nil || !strings.Contains(err.Error(), "还没有选择模型") {
		t.Fatalf("Send error = %v, want model is not selected", err)
	}
}

func TestSessionWebSearchChecksModelOnEnable(t *testing.T) {
	ctx := t.Context()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)
	if err := service.SetSessionWebSearch(ctx, session.ID, true); err == nil {
		t.Fatal("enabled search without model capability")
	}
	m, err := st.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,web_search"
	if err := st.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := service.SetSessionWebSearch(ctx, session.ID, true); err != nil {
		t.Fatal(err)
	}
	if s, err := service.GetSession(ctx, session.ID); err != nil || !s.WebSearch {
		t.Fatalf("enabled = %+v, err=%v", s, err)
	}
	m.Capabilities = "text"
	if err := st.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := service.SetSessionWebSearch(ctx, session.ID, false); err != nil {
		t.Fatal(err)
	}
}

func TestSetSessionModelRejectsMismatchedProvider(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	other, err := st.CreateProvider(ctx, store.Provider{
		ID: "p2", Name: "other", BaseURL: config.DefaultBaseURL, APIKey: "k",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}

	err = service.SetSessionModel(ctx, session.ID, other.ID, modelID, "")
	if err == nil || !strings.Contains(err.Error(), "不属于供应商") {
		t.Fatalf("SetSessionModel error = %v, want mismatch error", err)
	}
}

func TestCreateSessionFailsWithoutProvider(t *testing.T) {
	ctx := context.Background()
	_, st, _, _ := newTestService(t)
	if err := st.DeleteProvider(ctx, "p1"); err != nil {
		t.Fatalf("delete provider: %v", err)
	}

	emitter := &recordingEmitter{}
	service := NewService(st, emitter, &config.Config{DataDir: t.TempDir()})
	if _, err := service.CreateSession(ctx, "新对话", ""); err == nil ||
		!strings.Contains(err.Error(), "还没有配置任何供应商") {
		t.Fatalf("CreateSession error = %v, want no provider configured", err)
	}
}

func TestBeginRunRejectsConcurrentTurn(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	_, release, err := service.beginRun(ctx, "s1")
	if err != nil {
		t.Fatalf("first beginRun: %v", err)
	}
	defer release()

	_, _, err = service.beginRun(ctx, "s1")
	if err == nil || !strings.Contains(err.Error(), "上一轮还没结束") {
		t.Fatalf("second beginRun error = %v, want already running", err)
	}
}

func TestLoadHistorySkipsSummarizedMessages(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 先凑一整轮（提问 + 最终回答），压缩才会把边界推到它末尾。
	for i, role := range []string{"user", "assistant"} {
		if _, err := st.AppendMessage(ctx, store.Message{
			ID:        "m" + string(rune('0'+i)),
			SessionID: "s1",
			Role:      role,
			Content:   "内容",
		}); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}

	if _, err := st.MarkSummarized(ctx, "s1", "此前摘要"); err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	for i, msg := range []store.Message{
		{ID: "m2", Role: "user", Content: "新提问"},
		{ID: "m3", Role: "assistant", Content: "新回复"},
	} {
		msg.SessionID = "s1"
		if _, err := st.AppendMessage(ctx, msg); err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
	}

	history, err := service.loadHistory(ctx, "s1")
	if err != nil {
		t.Fatalf("load history: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("history len = %d, want 3 (摘要 + 压缩后的一整轮)", len(history))
	}
	if history[0].Content != "此前摘要" {
		t.Fatalf("history[0] = %q, want 此前摘要", history[0].Content)
	}
	if history[1].Role != schema.User || history[1].Content != "新提问" {
		t.Fatalf("history[1] = %v %q, want 新提问", history[1].Role, history[1].Content)
	}
	if history[2].Content != "新回复" {
		t.Fatalf("history[2] = %q, want 新回复", history[2].Content)
	}
}

// TestLoadHistoryStartsWithUserAfterMidTurnCompaction 守住压缩边界不得停在轮次中间。
//
// 压缩发生在模型连续调工具的途中时，库里最后一条常是 tool 行。
// 边界若直接取 MAX(seq)，回放就会以 assistant / tool 开头，
// Anthropic 适配器会以 first non-system message should be user message 拒绝整个请求。
func TestLoadHistoryStartsWithUserAfterMidTurnCompaction(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	appendMessage(t, st, "s1", "u1", "user", "第一轮提问")
	appendMessage(t, st, "s1", "a1", "assistant", "第一轮回答")
	appendMessage(t, st, "s1", "u2", "user", "第二轮提问")
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a2", SessionID: "s1", Role: "assistant", Content: "",
		ToolCalls: []store.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
	}); err != nil {
		t.Fatalf("append assistant with tool call: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "r1", SessionID: "s1", Role: "tool", Content: "文件内容", ToolCallID: "call_1",
	}); err != nil {
		t.Fatalf("append tool result: %v", err)
	}

	until, err := st.MarkSummarized(ctx, "s1", "此前摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	if until != 2 {
		t.Fatalf("boundary = %d, want 2（退到未收尾轮次的提问之前）", until)
	}

	history, err := service.loadHistory(ctx, "s1")
	if err != nil {
		t.Fatalf("load history: %v", err)
	}
	if len(history) < 2 || history[1].Role != schema.User {
		t.Fatalf("history[1] = %v, want user", history[1].Role)
	}
	if history[1].Content != "第二轮提问" {
		t.Fatalf("history[1] = %q, want 第二轮提问（不得把上一轮重新拉回回放）", history[1].Content)
	}
}

func TestEndOfStreamDistinguishesEOF(t *testing.T) {
	if err := endOfStream(io.EOF); err != nil {
		t.Fatalf("EOF should be swallowed, got %v", err)
	}
	realErr := errors.New("connection reset")
	if err := endOfStream(realErr); !errors.Is(err, realErr) {
		t.Fatalf("endOfStream = %v, want %v", err, realErr)
	}
}

func TestEmitSummaryIfChangedOnlyOnAdvance(t *testing.T) {
	ctx := context.Background()
	service, st, emitter, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 压缩边界只在轮次末尾推进，因此需要一整轮（提问 + 最终回答）。
	if _, err := st.AppendMessage(ctx, store.Message{ID: "m1", SessionID: "s1", Role: "user", Content: "hi"}); err != nil {
		t.Fatalf("append message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{ID: "m2", SessionID: "s1", Role: "assistant", Content: "回答"}); err != nil {
		t.Fatalf("append message: %v", err)
	}
	before, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}

	service.emitSummaryIfChanged(ctx, "s1", before)
	if len(emitter.names) != 0 {
		t.Fatalf("emitted %v, want no event when boundary unchanged", emitter.names)
	}

	if _, err := st.MarkSummarized(ctx, "s1", "摘要"); err != nil {
		t.Fatalf("mark summarized: %v", err)
	}
	service.emitSummaryIfChanged(ctx, "s1", before)
	// 水位在压缩完成和后续模型回报时实时推送；回合末尾不能再次归零。
	if len(emitter.names) != 1 || emitter.names[0] != "agent:summarize" {
		t.Fatalf("emitted %v, want [agent:summarize]", emitter.names)
	}
}

func TestToSchemaMessageRestoresToolCalls(t *testing.T) {
	service := NewService(nil, &recordingEmitter{}, &config.Config{DataDir: t.TempDir()})
	msg, err := service.toSchemaMessage(store.Message{
		Role:    "assistant",
		Content: "我查一下",
		ToolCalls: []store.ToolCall{
			{ID: "call_1", Name: "read", Arguments: `{"path":"a.txt"}`},
		},
	})
	if err != nil {
		t.Fatalf("to schema message: %v", err)
	}

	if msg.Role != schema.Assistant {
		t.Fatalf("role = %v, want assistant", msg.Role)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(msg.ToolCalls))
	}
	call := msg.ToolCalls[0]
	if call.ID != "call_1" || call.Function.Name != "read" ||
		call.Function.Arguments != `{"path":"a.txt"}` || call.Type != "function" {
		t.Fatalf("tool call = %+v", call)
	}
}

func TestToSchemaMessageKeepsToolCallPairing(t *testing.T) {
	// 回放「助手发起调用 + 工具返回」这一对消息时，ID 必须能配对，
	// 否则上游接口会以协议错误拒绝整个请求。
	service := NewService(nil, &recordingEmitter{}, &config.Config{DataDir: t.TempDir()})
	assistant, err := service.toSchemaMessage(store.Message{
		Role:      "assistant",
		Content:   "",
		ToolCalls: []store.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
	})
	if err != nil {
		t.Fatalf("to schema assistant: %v", err)
	}
	tool, err := service.toSchemaMessage(store.Message{
		Role:       "tool",
		Content:    "文件内容",
		ToolName:   "read",
		ToolCallID: "call_1",
	})
	if err != nil {
		t.Fatalf("to schema tool: %v", err)
	}

	if len(assistant.ToolCalls) != 1 {
		t.Fatalf("assistant tool calls = %d, want 1", len(assistant.ToolCalls))
	}
	if assistant.ToolCalls[0].ID != tool.ToolCallID {
		t.Fatalf("tool call id %q != tool message id %q",
			assistant.ToolCalls[0].ID, tool.ToolCallID)
	}
	if tool.Role != schema.Tool {
		t.Fatalf("tool role = %v, want tool", tool.Role)
	}
}

// 被停止的最新回复仍然是有效用量锚点；丢掉它会退回到压缩前的旧大上下文。
func TestToSchemaMessageKeepsStoppedContextUsage(t *testing.T) {
	service := NewService(nil, &recordingEmitter{}, &config.Config{DataDir: t.TempDir()})
	msg, err := service.toSchemaMessage(store.Message{
		Role: "assistant", Content: "已生成的部分回复", Stopped: true,
		PromptTokens: 27055, CompletionTokens: 149,
	})
	if err != nil {
		t.Fatalf("to schema message: %v", err)
	}
	if got := agent.ContextTokens(msg); got != 27204 {
		t.Fatalf("stopped context usage = %d, want 27204", got)
	}
}

// TestToSchemaMessageWritesAttachmentMetadataOnly 验证带附件的用户消息仍是纯文本：
// 正文只多出一行「文件名 / MIME / 大小 / 路径 / 可用工具」的清单，
// 绝不内联 base64。这段文本会落库并回放，一旦内联二进制会把整个会话历史撑爆。
func TestToSchemaMessageWritesAttachmentMetadataOnly(t *testing.T) {
	service := NewService(nil, &recordingEmitter{}, &config.Config{DataDir: t.TempDir()})
	msg, err := service.toSchemaMessage(store.Message{
		Role:    "user",
		Content: "这张图里是什么",
		Attachments: []store.Attachment{{
			ID:       "a1",
			Name:     "shot.png",
			MimeType: "image/png",
			Path:     "attachments/a1.png",
			Bytes:    2048,
		}},
	})
	if err != nil {
		t.Fatalf("to schema message: %v", err)
	}
	if msg.Role != schema.User {
		t.Fatalf("role = %v, want user", msg.Role)
	}
	if len(msg.UserInputMultiContent) != 0 {
		t.Fatalf("parts = %d, want 0（模态只由中间件注入）", len(msg.UserInputMultiContent))
	}
	for _, want := range []string{
		"这张图里是什么",
		"shot.png",
		"image/png",
		"2.0 KB",
		"attachments/a1.png",
		"read_img",
	} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("content 缺少 %q：%s", want, msg.Content)
		}
	}
}

// TestToSchemaMessageWithoutAttachmentsLeavesContentIntact 验证无附件时正文不被改写。
func TestToSchemaMessageWithoutAttachmentsLeavesContentIntact(t *testing.T) {
	service := NewService(nil, &recordingEmitter{}, &config.Config{DataDir: t.TempDir()})
	msg, err := service.toSchemaMessage(store.Message{Role: "user", Content: "随便聊聊"})
	if err != nil {
		t.Fatalf("to schema message: %v", err)
	}
	if msg.Content != "随便聊聊" {
		t.Fatalf("content = %q, want 原文", msg.Content)
	}
}

func TestValidateAttachmentsDoesNotFilterType(t *testing.T) {
	for _, mimeType := range []string{"image/png", "video/mp4", "audio/mpeg", "application/pdf", "text/plain", "", "application/octet-stream"} {
		if err := validateAttachments([]Attachment{{MimeType: mimeType, Base64Data: "YQ=="}}); err != nil {
			t.Fatalf("verify %s: %v", mimeType, err)
		}
	}
	if err := validateAttachments(nil); err != nil {
		t.Fatalf("verify nil: %v", err)
	}
}

// TestTextOnlyModelStillGetsAttachmentList 验证未声明图片能力的模型收到附件时，
// 正文清单照发、且不注册 read_img。这是「只发元数据 + 按能力注册工具」的合成断言：
// 用户能正常发送带图的消息，只是模型没有工具可读。
func TestTextOnlyModelStillGetsAttachmentList(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	model, err := st.GetModel(ctx, modelID)
	if err != nil {
		t.Fatalf("get model: %v", err)
	}
	model.Capabilities = config.CapabilityText
	if err := st.UpdateModel(ctx, model); err != nil {
		t.Fatalf("update model: %v", err)
	}

	if err := validateAttachments([]Attachment{{MimeType: "image/png", Base64Data: "YQ=="}}); err != nil {
		t.Fatalf("verify: %v", err)
	}

	msg, err := service.toSchemaMessage(store.Message{
		Role:    "user",
		Content: "这张图里是什么",
		Attachments: []store.Attachment{{
			ID:       "a1",
			Name:     "shot.png",
			MimeType: "image/png",
			Path:     "attachments/a1.png",
			Bytes:    2048,
		}},
	})
	if err != nil {
		t.Fatalf("to schema message: %v", err)
	}
	if !strings.Contains(msg.Content, "shot.png") || !strings.Contains(msg.Content, "attachments/a1.png") {
		t.Fatalf("content = %q, want 附件清单仍包含文件名与路径", msg.Content)
	}
	if len(msg.UserInputMultiContent) != 0 {
		t.Fatalf("multimodal parts = %d, want 0（模态内容只能由中间件注入）", len(msg.UserInputMultiContent))
	}

	if tools := media.Tools(config.SplitCapabilities(model.Capabilities), media.Options{}); len(tools) != 0 {
		t.Fatalf("text-only tools = %d, want 0", len(tools))
	}
}

func TestFlushAssistantMergesStreamChunks(t *testing.T) {
	ctx := context.Background()
	service, st, emitter, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 模拟流式片段：内容分段到达，tool_calls 以增量形式出现在中间与末尾。
	var turn assistantTurn
	turn.add(schema.AssistantMessage("我先", nil))
	turn.add(schema.AssistantMessage("看看目录", nil))
	turn.add(&schema.Message{
		Role: schema.Assistant,
		ToolCalls: []schema.ToolCall{{
			ID:       "call_1",
			Type:     "function",
			Function: schema.FunctionCall{Name: "read", Arguments: `{"path":"."}`},
		}},
	})

	if _, err := service.flushAssistant(ctx, "s1", &turn, &turnUsage{}, false); err != nil {
		t.Fatalf("flush assistant: %v", err)
	}
	if turn.pending() {
		t.Fatal("turn should be drained after flush")
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1 (整条合并后落库)", len(messages))
	}
	if messages[0].Content != "我先看看目录" {
		t.Fatalf("content = %q, want 我先看看目录", messages[0].Content)
	}
	if len(messages[0].ToolCalls) != 1 || messages[0].ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool calls = %+v, want call_1", messages[0].ToolCalls)
	}
	if len(emitter.names) != 1 || emitter.names[0] != "agent:usage" {
		t.Fatalf("flush should update usage once, got %v", emitter.names)
	}
	if state, err := st.GetSession(ctx, "s1"); err != nil || state.ContextUsed != 10 {
		t.Fatalf("missing usage should estimate text and tool call: %d, %v", state.ContextUsed, err)
	}
}

func TestFlushAssistantSkipsEmptyTurn(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	var turn assistantTurn
	if _, err := service.flushAssistant(ctx, "s1", &turn, &turnUsage{}, false); err != nil {
		t.Fatalf("flush empty turn: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("messages = %d, want 0", len(messages))
	}
}

func TestDeriveTitleTruncatesAndTakesFirstLine(t *testing.T) {
	if got := deriveTitle("第一行\n第二行"); got != "第一行" {
		t.Fatalf("deriveTitle = %q, want 第一行", got)
	}
	long := strings.Repeat("字", 40)
	got := deriveTitle(long)
	runes := []rune(got)
	if len(runes) != 25 || runes[24] != '…' {
		t.Fatalf("deriveTitle = %q (len %d), want 24 runes + …", got, len(runes))
	}
	if got := deriveTitle("   "); got != "" {
		t.Fatalf("blank content should yield empty title, got %q", got)
	}
}

func TestAutoTitleOnlyOnDefaultTitle(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	session, err := st.GetSession(ctx, "s1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.Title != "测试" {
		t.Fatalf("seed title = %q, want 测试", session.Title)
	}

	// 已有自定义标题时不得覆盖。
	title, err := service.autoTitle(ctx, session, "新的首条消息")
	if err != nil {
		t.Fatalf("autoTitle: %v", err)
	}
	if title != "" {
		t.Fatalf("title = %q, want empty (custom title kept)", title)
	}
}

func TestAutoTitleUpdatesDefaultTitle(t *testing.T) {
	ctx := context.Background()
	service, st, _, _ := newTestService(t)

	if _, err := st.CreateSession(ctx, store.Session{ID: "s2", Title: DefaultTitle}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	session, err := st.GetSession(ctx, "s2")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}

	title, err := service.autoTitle(ctx, session, "帮我看看这个报错")
	if err != nil {
		t.Fatalf("autoTitle: %v", err)
	}
	if title != "帮我看看这个报错" {
		t.Fatalf("title = %q, want 帮我看看这个报错", title)
	}

	stored, err := st.GetSession(ctx, "s2")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if stored.Title != title {
		t.Fatalf("stored title = %q, want %q", stored.Title, title)
	}
}

func TestRegenerateRejectsSessionWithoutOutput(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 没有任何用户消息时无从重做。
	err := service.Regenerate(ctx, "s1")
	if err == nil || !strings.Contains(err.Error(), "还没有提问") {
		t.Fatalf("Regenerate error = %v, want no user message", err)
	}

	// 只有用户消息、尚未产生输出时同样拒绝。
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "u1", SessionID: "s1", Role: "user", Content: "问题",
	}); err != nil {
		t.Fatalf("append user message: %v", err)
	}
	err = service.Regenerate(ctx, "s1")
	if err == nil || !strings.Contains(err.Error(), "还没得到回答") {
		t.Fatalf("Regenerate error = %v, want no output", err)
	}
}

func TestRegenerateRejectsSummarizedTurn(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "u1", SessionID: "s1", Role: "user", Content: "问题",
	}); err != nil {
		t.Fatalf("append user message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "回答",
	}); err != nil {
		t.Fatalf("append assistant message: %v", err)
	}
	// 摘要覆盖到最后一条消息后，原始用户消息已不在历史里，重跑会丢掉问题本身。
	if _, err := st.MarkSummarized(ctx, "s1", "此前摘要"); err != nil {
		t.Fatalf("mark summarized: %v", err)
	}

	err := service.Regenerate(ctx, "s1")
	if err == nil || !strings.Contains(err.Error(), "已被压缩进程摘要覆盖") {
		t.Fatalf("Regenerate error = %v, want compressed summary", err)
	}

	// 拒绝时不得删掉任何消息。
	remaining, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("messages = %d, want 2 kept intact", len(remaining))
	}
}

// TestBranchSessionRejectsEmptySession 验证空会话不能分支。
func TestBranchSessionRejectsEmptySession(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := service.BranchSession(ctx, "s1", 0); err == nil ||
		!strings.Contains(err.Error(), "没有任何消息，无法分支") {
		t.Fatalf("BranchSession error = %v, want no message to branch", err)
	}
}

// TestBranchSessionCopiesWholeHistoryAndTitles 验证默认取整个会话并生成分支标题。
func TestBranchSessionCopiesWholeHistoryAndTitles(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "u1", SessionID: "s1", Role: "user", Content: "问题",
	}); err != nil {
		t.Fatalf("append user message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "回答",
	}); err != nil {
		t.Fatalf("append assistant message: %v", err)
	}

	branch, err := service.BranchSession(ctx, "s1", 0)
	if err != nil {
		t.Fatalf("branch session: %v", err)
	}
	if branch.ID == "s1" {
		t.Fatal("branch reused source session id")
	}
	if branch.Title != "测试 · 分支" {
		t.Fatalf("branch title = %q, want 测试 · 分支", branch.Title)
	}
	copied, err := st.ListMessages(ctx, branch.ID)
	if err != nil {
		t.Fatalf("list branch messages: %v", err)
	}
	if len(copied) != 2 {
		t.Fatalf("branch messages = %d, want 2", len(copied))
	}
}

// TestBranchTitleStaysWithinLimit 验证长标题不会被后缀撞破长度上限。
func TestBranchTitleStaysWithinLimit(t *testing.T) {
	long := strings.Repeat("长", 40)
	got := branchTitle(long)
	if runes := []rune(got); len(runes) > 24 {
		t.Fatalf("title runes = %d, want <= 24", len(runes))
	}
	if !strings.HasSuffix(got, " · 分支") {
		t.Fatalf("title = %q, want branch suffix", got)
	}
	if empty := branchTitle(""); empty != DefaultTitle+" · 分支" {
		t.Fatalf("empty title = %q, want default prefix", empty)
	}
}

func TestAgentsMDInjectedWithoutTruncation(t *testing.T) {
	ctx := t.Context()
	service, st, _, modelID := newTestService(t)
	t.Cleanup(service.Close)
	workDir := t.TempDir()
	session, err := st.CreateSession(ctx, store.Session{
		ID: "s1", Title: "测试", ProviderID: "p1", ModelID: modelID, WorkDir: workDir,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// 用超过旧上限的多字节规则，验证末尾未被截断，界面也不把字节数当成字符数。
	rules := "# 工作区规则\n" + strings.Repeat("规则📝\n", 4096) + "必须保留的末尾规则"
	path := filepath.Join(workDir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("\n  "+rules+"\n\t"), 0o600); err != nil {
		t.Fatal(err)
	}

	instruction, err := service.instruction(ctx, session.ID)
	if err != nil {
		t.Fatalf("instruction: %v", err)
	}
	want := Instruction + "\n\n以下是当前工作区的项目约定，必须遵守：\n\n" + rules
	if instruction != want {
		t.Errorf("instruction did not include the full trimmed rules (got %d bytes, want %d)", len(instruction), len(want))
	}

	info, err := service.RuntimeInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("runtime info: %v", err)
	}
	if !info.AgentsMDInjected || info.AgentsMDPath != path || info.AgentsMDRunes != len([]rune(rules)) {
		t.Errorf("runtime rules = %t, %q, %d characters; want true, %q, %d characters",
			info.AgentsMDInjected, info.AgentsMDPath, info.AgentsMDRunes, path, len([]rune(rules)))
	}
}

// TestRuntimeInfoFallsBackToModelWindow 验证阈值回落在规则文件缺失时依然生效。
func TestRuntimeInfoFallsBackToModelWindow(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)

	// 工作目录里没有 AGENTS.md，阈值仍必须回落到模型窗口。
	info, err := service.RuntimeInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("runtime info: %v", err)
	}
	if info.AgentsMDInjected {
		t.Fatal("agents md injected, want false without file")
	}
	if info.ContextTokens != config.DefaultContextTokens {
		t.Fatalf("context tokens = %d, want %d", info.ContextTokens, config.DefaultContextTokens)
	}

	// 设置里的阈值优先于模型窗口。
	if err := st.SaveSettings(ctx, store.Settings{
		DefaultApproval: "suggest", ContextTokens: 128000,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	info, err = service.RuntimeInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("runtime info: %v", err)
	}
	if info.ContextTokens != 128000 {
		t.Fatalf("context tokens = %d, want 128000", info.ContextTokens)
	}
}

// TestEffectiveContextTokensNeverZero 守护阈值回落：模型窗口为 0 时
// 不能把 0 交给 eino 的 TriggerCondition（会在构造阶段报错）。
func TestEffectiveContextTokensNeverZero(t *testing.T) {
	cases := []struct {
		settings    int
		modelWindow int
		want        int
	}{
		{settings: 0, modelWindow: 0, want: config.DefaultContextTokens},
		{settings: 0, modelWindow: 200000, want: 200000},
		{settings: 128000, modelWindow: 0, want: 128000},
		{settings: 128000, modelWindow: 200000, want: 128000},
	}
	for _, c := range cases {
		if got := effectiveContextTokens(c.settings, c.modelWindow); got != c.want {
			t.Fatalf("effectiveContextTokens(%d, %d) = %d, want %d", c.settings, c.modelWindow, got, c.want)
		}
	}
}

// TestCreateSessionSnapshotsExplicitWorkDir 验证显式目录被快照且来源为会话。
func TestCreateSessionSnapshotsExplicitWorkDir(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	_ = modelID
	dir := t.TempDir()

	session, err := service.CreateSession(ctx, "新对话", dir)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if session.WorkDir != dir {
		t.Fatalf("workDir = %q, want %q", session.WorkDir, dir)
	}

	// 会话快照必须优先于设置里的默认值。
	other := t.TempDir()
	if err := st.SaveSettings(ctx, store.Settings{DefaultApproval: "suggest", WorkDir: other}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	workDir, source, err := service.workDirWithSource(ctx, session.ID)
	if err != nil {
		t.Fatalf("workDirWithSource: %v", err)
	}
	if workDir != dir || source != "session" {
		t.Fatalf("resolved = (%q, %q), want (%q, session)", workDir, source, dir)
	}
}

// TestCreateSessionFallsBackToDefaultWorkDir 验证空目录时取默认值并成为会话快照。
func TestCreateSessionFallsBackToDefaultWorkDir(t *testing.T) {
	ctx := context.Background()
	service, st, _, _ := newTestService(t)
	def := t.TempDir()
	if err := st.SaveSettings(ctx, store.Settings{DefaultApproval: "suggest", WorkDir: def}); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	session, err := service.CreateSession(ctx, "新对话", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	// 创建时就把默认值固化进会话，之后改默认不应影响它。
	if session.WorkDir != def {
		t.Fatalf("workDir = %q, want %q", session.WorkDir, def)
	}
	if err := st.SaveSettings(ctx, store.Settings{DefaultApproval: "suggest", WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("save settings again: %v", err)
	}
	workDir, source, err := service.workDirWithSource(ctx, session.ID)
	if err != nil {
		t.Fatalf("workDirWithSource: %v", err)
	}
	if workDir != def || source != "session" {
		t.Fatalf("resolved = (%q, %q), want (%q, session)", workDir, source, def)
	}
}

func TestDefaultDirectoryGrouping(t *testing.T) {
	ctx := t.Context()
	service, st, _, _ := newTestService(t)
	dir := t.TempDir()
	service.cfg.WorkDir = dir
	other, err := service.CreateSession(ctx, "默认", "")
	if err != nil || other.WorkDir != dir || !other.UseDefaultDir {
		t.Fatalf("default = %+v, err = %v", other, err)
	}
	project, err := service.CreateSession(ctx, "项目", dir)
	if err != nil || project.WorkDir != dir || project.UseDefaultDir {
		t.Fatalf("explicit = %+v, err = %v", project, err)
	}
	branch, err := st.BranchSession(ctx, other.ID, "branch", "分支", 0)
	if err != nil || !branch.UseDefaultDir || branch.WorkDir != dir {
		t.Fatalf("branch = %+v, err = %v", branch, err)
	}
	service.cfg.WorkDir = t.TempDir()
	list, err := st.ListSessions(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("sessions = %+v, err = %v", list, err)
	}
	for _, s := range list {
		if s.WorkDir != dir || s.UseDefaultDir != (s.ID != project.ID) {
			t.Fatalf("unexpected grouping after changing default: %+v", s)
		}
	}
	service.cfg.WorkDir = filepath.Join(dir, "removed")
	if _, err := service.CreateSession(ctx, "默认目录不存在", ""); err == nil {
		t.Fatal("missing default directory should be rejected")
	}
}

// TestCreateSessionRejectsMissingWorkDir 验证不存在的目录必须显式报错而不是静默回落。
func TestCreateSessionRejectsMissingWorkDir(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := service.CreateSession(ctx, "新对话", missing); err == nil {
		t.Fatalf("expected error for missing work dir")
	}
}

// TestWorkDirSourceResolvesSettingsThenEnv 验证无会话时的回落链与来源标记。
func TestWorkDirSourceResolvesSettingsThenEnv(t *testing.T) {
	ctx := context.Background()
	service, st, _, _ := newTestService(t)

	// 未设设置值时取启动参数。
	env := t.TempDir()
	service.cfg.WorkDir = env
	service.cfg.WorkDirSource = "env"
	dir, source, err := service.workDirWithSource(ctx, "")
	if err != nil {
		t.Fatalf("workDirWithSource: %v", err)
	}
	if dir != env || source != "env" {
		t.Fatalf("resolved = (%q, %q), want (%q, env)", dir, source, env)
	}

	// 设置值优先于启动参数。
	set := t.TempDir()
	if err := st.SaveSettings(ctx, store.Settings{DefaultApproval: "suggest", WorkDir: set}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	dir, source, err = service.workDirWithSource(ctx, "")
	if err != nil {
		t.Fatalf("workDirWithSource: %v", err)
	}
	if dir != set || source != "settings" {
		t.Fatalf("resolved = (%q, %q), want (%q, settings)", dir, source, set)
	}
}

func TestExportMarkdownIncludesToolCalls(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "u1", SessionID: "s1", Role: "user", Content: "读一下配置",
	}); err != nil {
		t.Fatalf("append user message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "好的",
		ToolCalls: []store.ToolCall{{ID: "c1", Name: "read", Arguments: `{"path":"a.go"}`}},
	}); err != nil {
		t.Fatalf("append assistant message: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "t1", SessionID: "s1", Role: "tool", ToolName: "read",
		ToolCallID: "c1", Content: "package main",
	}); err != nil {
		t.Fatalf("append tool message: %v", err)
	}

	_, markdown, err := service.exportMarkdown(ctx, "s1")
	if err != nil {
		t.Fatalf("export markdown: %v", err)
	}
	for _, want := range []string{"# 测试", "## 用户", "读一下配置", "## 助手", "好的", "read", "package main"} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("markdown missing %q:\n%s", want, markdown)
		}
	}
	// 参数应当被缩进成合法 JSON，而不是原样单行。
	if !strings.Contains(markdown, "\"path\": \"a.go\"") {
		t.Fatalf("tool arguments not indented:\n%s", markdown)
	}
}

// --- 手动压缩 ---

func TestCompactRejectsEmptyHistory(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	_, err := service.Compact(ctx, "s1")
	if err == nil || !strings.Contains(err.Error(), "还没有可压缩的历史消息") {
		t.Fatalf("Compact error = %v, want empty history", err)
	}
}

func TestCompactRejectsUnknownSession(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)

	if _, err := service.Compact(ctx, "missing"); err == nil {
		t.Fatal("want error for unknown session")
	}
}

// TestCompactRejectsWhileRunning 验证压缩与对话互斥：
// 两者都会重写历史，并发执行会把摘要边界和正在写的消息搅在一起。
func TestCompactRejectsWhileRunning(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	_, release, err := service.beginRun(ctx, "s1")
	if err != nil {
		t.Fatalf("begin run: %v", err)
	}
	defer release()

	if _, err := service.Compact(ctx, "s1"); err == nil || !strings.Contains(err.Error(), "上一轮还没结束") {
		t.Fatalf("Compact error = %v, want already running", err)
	}
}

// TestCompactFailureKeepsHistory 验证摘要生成失败时历史与摘要边界都不变。
func TestCompactFailureKeepsHistory(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	for _, msg := range []store.Message{
		{ID: "u1", SessionID: "s1", Role: "user", Content: "问题"},
		{ID: "a1", SessionID: "s1", Role: "assistant", Content: "回答"},
	} {
		if _, err := st.AppendMessage(ctx, msg); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}
	before, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}

	// 明确由本地端点拒绝摘要，不依赖外网是否可达或真实网关的超时策略。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "summary rejected", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIChat}); err != nil {
		t.Fatal(err)
	}
	// 失败必须在摘要阶段，不能停在构造阶段：阈值缺失曾让
	// /compact 直接报 “at least one of contextTokens or contextMessages ...”。
	if _, err := service.Compact(ctx, "s1"); err == nil {
		t.Fatal("want error when summary model is unreachable")
	} else if strings.Contains(err.Error(), "build summarization handler") {
		t.Fatalf("compact failed at handler construction: %v", err)
	} else if strings.Contains(err.Error(), "must be called within a ChatModelAgent") {
		// 手动压缩不在 Run() 上下文内，打开内部事件就会在这里挂掉。
		t.Fatalf("compact emitted internal events outside Run: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2 (压缩失败不得动历史)", len(messages))
	}
	after, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if after.SummarizedUntil != before.SummarizedUntil {
		t.Fatalf("boundary moved from %d to %d on failure", before.SummarizedUntil, after.SummarizedUntil)
	}
}

// --- 消息删除 ---

// appendMessage 往会话里追加一条消息，测试里省去重复的 ID 拼接。
func appendMessage(t *testing.T, st *store.Store, sessionID, id, role, content string) store.Message {
	t.Helper()
	msg, err := st.AppendMessage(context.Background(), store.Message{
		ID: id, SessionID: sessionID, Role: role, Content: content,
	})
	if err != nil {
		t.Fatalf("append message %s: %v", id, err)
	}
	return msg
}

// appendMessageSeq 按指定 seq 写入消息，用于模拟有空洞的既有会话。
func appendMessageSeq(t *testing.T, st *store.Store, sessionID, id, role, content string, seq int64) store.Message {
	t.Helper()
	msg, err := st.AppendMessage(context.Background(), store.Message{
		ID: id, SessionID: sessionID, Role: role, Content: content, Seq: seq,
	})
	if err != nil {
		t.Fatalf("append message %s: %v", id, err)
	}
	return msg
}

func TestDeleteMessageRejectsUnknownMessage(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "问题")

	err := service.DeleteMessage(ctx, "s1", "missing")
	if err == nil || !strings.Contains(err.Error(), "已不存在") {
		t.Fatalf("DeleteMessage error = %v, want not found", err)
	}
	if left, _ := st.ListMessages(ctx, "s1"); len(left) != 1 {
		t.Fatalf("messages = %d, want 1", len(left))
	}
}

// TestQueueingKeepsMessagesInsteadOfFailing 验证会话忙时发送返回成功并进入排队。
//
// 早前这里直接报「上一轮还没结束」，把并发限制泄露成了用户操作失败，
// 而用户真正的意图（「我还有一句话」）彻底丢了。
func TestQueueingKeepsMessagesInsteadOfFailing(t *testing.T) {
	ctx := context.Background()
	service, st, emitter, modelID := newTestService(t)
	newSession(t, st, modelID)

	_, release, err := service.beginRun(ctx, "s1")
	if err != nil {
		t.Fatalf("begin run: %v", err)
	}
	defer release()

	err = service.Send(ctx, "s1", "先看下 README", "", nil)
	if err != nil {
		t.Fatalf("Send while running error = %v, want queued", err)
	}
	if got := service.PendingMessages("s1"); got != 1 {
		t.Fatalf("pending = %d, want 1", got)
	}
	if !service.IsRunning("s1") {
		t.Fatal("IsRunning = false, want true")
	}
	found := false
	for _, name := range emitter.names {
		if name == "agent:queued" {
			found = true
		}
	}
	if !found {
		t.Fatalf("emitted %v, want agent:queued", emitter.names)
	}
}

// TestSteerPutsMessageAtFront 验证引导排在普通消息前，但不停止当前回合。
func TestSteerPutsMessageAtFront(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	_, release, err := service.beginRun(ctx, "s1")
	if err != nil {
		t.Fatalf("begin run: %v", err)
	}
	defer release()

	if err := service.Send(ctx, "s1", "排在后面的", "", nil); err != nil {
		t.Fatalf("queue send: %v", err)
	}
	if err := service.SendQueued(ctx, "s1", "改成这个", "", nil, true); err != nil {
		t.Fatalf("steer send: %v", err)
	}

	service.mu.Lock()
	queue := service.queue["s1"]
	stopped := service.sessions["s1"].stopped
	service.mu.Unlock()

	if len(queue) != 2 {
		t.Fatalf("queue = %d, want 2", len(queue))
	}
	if queue[0].Content != "改成这个" {
		t.Fatalf("queue head = %q, want steer message first", queue[0].Content)
	}
	if stopped || !queue[0].Steer {
		t.Fatal("steer must keep the current turn running")
	}
}

// TestRepairDanglingToolCallsWritesInterruptedResult 验证悬挂的 tool_call 会被补上结果。
//
// 不补的话：历史回放时界面永远把那张工具卡片画成「运行中」，
// 而且下一轮把「assistant 声明了 tool_calls、后面没有 tool 消息」发给模型会被直接拒。
func TestRepairDanglingToolCallsWritesInterruptedResult(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "我查一下",
		ToolCalls: []store.ToolCall{{ID: "call_1", Name: "read", Arguments: `{"path":"a.txt"}`}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	service.repairDanglingToolCalls(ctx, "s1")

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2 (assistant + repaired tool)", len(messages))
	}
	tool := messages[1]
	if tool.Role != "tool" || tool.ToolCallID != "call_1" || tool.ToolName != "read" {
		t.Fatalf("repaired tool = %+v, want paired tool message", tool)
	}
	if !strings.Contains(tool.Content, "本轮已停止") {
		t.Fatalf("repaired content = %q, want interruption notice", tool.Content)
	}

	// 再跑一次必须幂等：已经配对的不能重复补。
	service.repairDanglingToolCalls(ctx, "s1")
	again, _ := st.ListMessages(ctx, "s1")
	if len(again) != 2 {
		t.Fatalf("messages after second repair = %d, want 2", len(again))
	}
}

// TestRepairDanglingToolCallsSkipsAnsweredCalls 验证已有结果的调用不被改动。
func TestRepairDanglingToolCallsSkipsAnsweredCalls(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "我查一下",
		ToolCalls: []store.ToolCall{{ID: "call_1", Name: "read"}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "真实输出",
		ToolName: "read", ToolCallID: "call_1",
	}); err != nil {
		t.Fatalf("append tool: %v", err)
	}

	service.repairDanglingToolCalls(ctx, "s1")

	messages, _ := st.ListMessages(ctx, "s1")
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2 (nothing appended)", len(messages))
	}
	if messages[1].Content != "真实输出" {
		t.Fatalf("tool content = %q, want untouched", messages[1].Content)
	}
}

// TestDeleteMessageRejectsWhileRunning 验证运行中不允许删除（并发改写历史的硬约束）。
func TestDeleteMessageRejectsWhileRunning(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "问题")

	_, release, err := service.beginRun(ctx, "s1")
	if err != nil {
		t.Fatalf("begin run: %v", err)
	}
	defer release()

	if err := service.DeleteMessage(ctx, "s1", "u1"); err == nil || !strings.Contains(err.Error(), "上一轮还没结束") {
		t.Fatalf("DeleteMessage error = %v, want already running", err)
	}
}

// TestDeleteMessageAllowsSummarized 验证已被摘要覆盖的消息允许删除。
//
// 摘要不是原文的镜像：覆盖区的原文本来就不会再发给模型，删它既不改变
// 模型可见历史（仍只有摘要），也让「压缩过一次的会话就再也删不掉旧消息」不再成立。
// 但删除后摘要边界必须保持不变，否则回放边界会跟着消息消失而漂移。
func TestDeleteMessageAllowsSummarized(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "问题")
	appendMessage(t, st, "s1", "a1", "assistant", "回答")
	until, err := st.MarkSummarized(ctx, "s1", "摘要")
	if err != nil {
		t.Fatalf("mark summarized: %v", err)
	}

	if err := service.DeleteMessage(ctx, "s1", "u1"); err != nil {
		t.Fatalf("DeleteMessage error = %v, want success", err)
	}
	if left, _ := st.ListMessages(ctx, "s1"); len(left) != 0 {
		t.Fatalf("messages = %d, want 0 (whole turn removed)", len(left))
	}
	after, err := st.LoadSummary(ctx, "s1")
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if after.SummarizedUntil != until || after.Summary != "摘要" {
		t.Fatalf("summary = %+v, want unchanged (%d)", after, until)
	}
}

// TestDeleteMessageFromReplyRemovesWholeTurn 验证点回复时删的是整轮（含该轮提问）：
// 只删回复会留下没有回答的提问，界面上表现为「删了回复却还剩一条」。
func TestDeleteMessageFromReplyRemovesWholeTurn(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "第一轮提问")
	appendMessage(t, st, "s1", "a1", "assistant", "第一轮回答")
	appendMessage(t, st, "s1", "u2", "user", "第二轮提问")
	appendMessage(t, st, "s1", "a2", "assistant", "第二轮回答")

	if err := service.DeleteMessage(ctx, "s1", "a2"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 2 || left[0].ID != "u1" || left[1].ID != "a1" {
		t.Fatalf("messages = %+v, want 只剩第一轮（u2 必须跟着删）", left)
	}
}

// TestDeleteMessageRemovesPairedToolMessages 验证删助手消息会连带删掉它发起的
// 工具调用对应的 tool 消息与最终回答，不留半轮。
func TestDeleteMessageRemovesPairedToolMessages(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "读一下文件")

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant", Content: "",
		ToolCalls: []store.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "package main",
		ToolName: "read", ToolCallID: "call-1",
	}); err != nil {
		t.Fatalf("append tool: %v", err)
	}

	if err := service.DeleteMessage(ctx, "s1", "a1"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("messages = %+v, want 空（整轮含提问一起删）", left)
	}
}

// TestDeleteMessageRemovesWholeTurnOutput 验证一轮的多段输出会被一并删除。
//
// 带工具的对话会落多行（助手发起调用 → 工具结果 → 助手最终回答），
// 删除单位是整轮，否则界面上表现为「删了回复却还剩一段」。
func TestDeleteMessageRemovesWholeTurnOutput(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "先读文件再总结")

	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant",
		ToolCalls: []store.ToolCall{{ID: "call-1", Name: "read", Arguments: `{}`}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "package main",
		ToolName: "read", ToolCallID: "call-1",
	}); err != nil {
		t.Fatalf("append tool: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a2", SessionID: "s1", Role: "assistant", Content: "总结完毕",
	}); err != nil {
		t.Fatalf("append final answer: %v", err)
	}
	// 下一轮的提问：不能跟着被删。
	appendMessage(t, st, "s1", "u2", "user", "再问一句")

	if err := service.DeleteMessage(ctx, "s1", "a2"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 1 || left[0].ID != "u2" {
		t.Fatalf("messages = %+v, want 只剩下一轮的 u2（整轮含提问与工具记录一并删除）", left)
	}
}

// TestDeleteUserMessageRemovesItsOutput 验证删提问会连带删掉它自己的全部输出：
// 只删提问会留下没有提问的回答，回放时上下文直接错乱。
func TestDeleteUserMessageRemovesItsOutput(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "第一轮提问")
	appendMessage(t, st, "s1", "a1", "assistant", "第一轮回答")
	appendMessage(t, st, "s1", "u2", "user", "第二轮提问")
	appendMessage(t, st, "s1", "a2", "assistant", "第二轮回答")

	if err := service.DeleteMessage(ctx, "s1", "u1"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 2 || left[0].ID != "u2" || left[1].ID != "a2" {
		t.Fatalf("messages = %+v, want 只剩第二轮", left)
	}
}

// TestDeleteToolMessageRemovesAssistant 验证反方向：删 tool 消息会连带删掉
// 声明了同一 tool_call_id 的助手消息，避免留下孤立的 tool_calls。
func TestDeleteToolMessageRemovesAssistant(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "读一下文件")
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "a1", SessionID: "s1", Role: "assistant",
		ToolCalls: []store.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{
		ID: "t1", SessionID: "s1", Role: "tool", Content: "package main",
		ToolName: "read", ToolCallID: "call-1",
	}); err != nil {
		t.Fatalf("append tool: %v", err)
	}

	if err := service.DeleteMessage(ctx, "s1", "t1"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("messages = %+v, want 空（整轮含提问一起删）", left)
	}
}

// TestDeleteMessageHandlesSeqGaps 验证 seq 有空洞时不会误删别的轮次。
//
// seq 由 MAX(seq)+1 生成，删过消息后必然出现空洞，
// 因此边界必须用「下一条用户消息的 seq」，不能用 seq±1 之类的相邻值推导。
func TestDeleteMessageHandlesSeqGaps(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	appendMessage(t, st, "s1", "u1", "user", "第一轮提问")
	appendMessage(t, st, "s1", "a1", "assistant", "第一轮回答")

	// 把第二轮抬高到带空洞的序号，模拟「中间删过几条消息」的既有会话。
	appendMessageSeq(t, st, "s1", "u2", "user", "第二轮提问", 41)
	appendMessageSeq(t, st, "s1", "a2", "assistant", "第二轮回答", 42)

	if err := service.DeleteMessage(ctx, "s1", "u2"); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	left, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(left) != 2 || left[0].ID != "u1" || left[1].ID != "a1" {
		t.Fatalf("messages = %+v, want 只剩第一轮（seq 空洞不得导致误删）", left)
	}
}

// TestCancelToolRejectsFinishedTurn 验证「回合已结束」时的取消必须显式报错。
//
// 界面上的取消按钮属于上一轮留下的陈状态；这里静默成功会让用户以为
// 工具真的被拦住了，而实际上那一轮早就跑完了。
func TestCancelToolRejectsFinishedTurn(t *testing.T) {
	service, _, _, _ := newTestService(t)

	err := service.CancelTool("s1", "call_1")
	if err == nil || !strings.Contains(err.Error(), "已经结束") {
		t.Fatalf("CancelTool error = %v, want finished-turn rejection", err)
	}
}

// TestCancelToolRejectsEmptyCallID 验证缺标识时不做猜测。
func TestCancelToolRejectsEmptyCallID(t *testing.T) {
	service, _, _, _ := newTestService(t)

	err := service.CancelTool("s1", "  ")
	if err == nil || !strings.Contains(err.Error(), "缺少标识") {
		t.Fatalf("CancelTool error = %v, want missing-call-id rejection", err)
	}
}

func TestStopOnlyAcceptsActiveTurn(t *testing.T) {
	s, _, _, _ := newTestService(t)
	if err := s.Stop("s1"); err == nil {
		t.Fatal("accepted a missing turn")
	}
	ctx, finish, err := s.beginRun(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop("s1"); err != nil || ctx.Err() != context.Canceled || !s.takeStopped("s1") {
		t.Fatalf("stop: %v, context: %v", err, ctx.Err())
	}
	unregister := s.cancelsFor("s1").Register("late", func() { t.Fatal("late cancel") })
	if s.Stop("s1") == nil || s.CancelTool("s1", "late") == nil {
		t.Fatal("accepted a second stop or a late tool cancellation")
	}
	unregister()
	finish()
	ctx, finish, err = s.beginRun(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if s.takeStopped("s1") || s.Stop("s1") == nil || ctx.Err() != nil {
		t.Fatal("stop changed a finalized turn")
	}
}

// cancelEventRecorder 记录事件载荷，用于断言取消快照的状态字段。
type cancelEventRecorder struct {
	mu     sync.Mutex
	events []recordedPayload
}

type recordedPayload struct {
	name    string
	payload any
}

func (r *cancelEventRecorder) Emit(name string, payload any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recordedPayload{name: name, payload: payload})
}

func (r *cancelEventRecorder) find(name string) (any, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.name == name {
			return e.payload, true
		}
	}
	return nil, false
}

// TestCancelToolHitsRunningCall 验证取消能命中本轮登记的那次调用。
//
// 这层是「界面按钮 → 工具 context」的唯一通道：登记表建在 claimRun 里，
// 键是 callID，回合结束随登记一起消失。
func TestCancelToolHitsRunningCall(t *testing.T) {
	service, _, _, _ := newTestService(t)
	runCtx, release, err := service.beginRun(context.Background(), "s1")
	if err != nil {
		t.Fatalf("begin run: %v", err)
	}
	defer release()

	hit := make(chan struct{})
	unregister := service.sessions["s1"].cancels.Register("call_x", func() { close(hit) })
	t.Cleanup(unregister)

	if err := service.CancelTool("s1", "call_x"); err != nil {
		t.Fatalf("CancelTool: %v", err)
	}
	select {
	case <-hit:
	default:
		t.Fatal("取消没有触发登记的 cancel 函数")
	}
	if service.CancelTool("s1", "call_x") == nil {
		t.Fatal("单次调用在注销之前也只能取消一次")
	}
	// 注销后同一个 callID 不能再被命中：否则界面点旧卡片会取消到已结束的调用。
	unregister()
	if err := service.CancelTool("s1", "call_x"); err == nil {
		t.Fatal("已注销的调用不应还能取消")
	}
	if runCtx.Err() != nil {
		t.Fatal("单次取消不应取消整轮：这一轮还有后续输出")
	}
}

// TestEmitToolEndMarksCancelled 验证取消快照走 cancelled 状态而不是 error。
//
// 取消不是失败：标成 error 会让用户以为命令出错，
// 也会让模型看到一条错误的失败原因。
func TestEmitToolEndMarksCancelled(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	recorder := &cancelEventRecorder{}
	service := NewService(st, recorder, &config.Config{DataDir: t.TempDir()})
	service.emitToolEnd(context.Background(), "s1", 0, agent.ToolCallEvent{
		CallID:    "call_x",
		Name:      "bash",
		Cancelled: true,
		Output:    agent.CancelledOutput,
	})

	payload, ok := recorder.find(events.NameAgentTool)
	if !ok {
		t.Fatal("没有发出 agent:tool 事件")
	}
	tool, ok := payload.(events.Tool)
	if !ok {
		t.Fatalf("payload = %T, want events.Tool", payload)
	}
	if tool.Status != events.ToolStatusCancelled {
		t.Fatalf("Status = %q, want %q", tool.Status, events.ToolStatusCancelled)
	}
	if tool.Content != agent.CancelledOutput {
		t.Fatalf("Content = %q, want %q", tool.Content, agent.CancelledOutput)
	}
	if tool.Error != "" {
		t.Fatalf("Error = %q, want empty（取消不是失败）", tool.Error)
	}
}

// TestEmitToolEndMarksFailedKeepsReason 验证工具自失败仍画成 error，但回合继续。
//
// 失败文本已回传给模型（Output 以 ToolFailureMarker 开头），
// 界面上只需要一处原因，因此 Content 留空、Error 带原因。
func TestEmitToolEndMarksFailedKeepsReason(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	recorder := &cancelEventRecorder{}
	service := NewService(st, recorder, &config.Config{DataDir: t.TempDir()})
	service.emitToolEnd(context.Background(), "s1", 0, agent.ToolCallEvent{
		CallID: "call_f",
		Name:   "edit",
		Failed: true,
		Output: agent.ToolFailureMarker + "edit\n原因：参数不是合法的 JSON",
		Err:    errors.New("参数不是合法的 JSON"),
	})

	payload, ok := recorder.find(events.NameAgentTool)
	if !ok {
		t.Fatal("没有发出 agent:tool 事件")
	}
	tool, ok := payload.(events.Tool)
	if !ok {
		t.Fatalf("payload = %T, want events.Tool", payload)
	}
	if tool.Status != events.ToolStatusError {
		t.Fatalf("Status = %q, want %q", tool.Status, events.ToolStatusError)
	}
	if !strings.Contains(tool.Error, "合法的 JSON") {
		t.Fatalf("Error = %q, want the reason", tool.Error)
	}
	if tool.Content != "" {
		t.Fatalf("Content = %q, want empty（回传文本不进快照）", tool.Content)
	}
}

// TestEmitToolEndMarksInterruptedWhenStopped 验证「整轮停止」的工具快照。
//
// 停止整轮时工具调用确实返回了 error（子进程被杀），但那不是工具自己的失败：
// 快照必须是 interrupted，否则界面上会把一张「被停止」的卡片画成「失败」。
func TestEmitToolEndMarksInterruptedWhenStopped(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	recorder := &cancelEventRecorder{}
	service := NewService(st, recorder, &config.Config{DataDir: t.TempDir()})
	service.emitToolEnd(context.Background(), "s1", 0, agent.ToolCallEvent{
		CallID:  "call_y",
		Name:    "bash",
		Stopped: true,
		Err:     context.Canceled,
	})

	payload, ok := recorder.find(events.NameAgentTool)
	if !ok {
		t.Fatal("没有发出 agent:tool 事件")
	}
	tool, ok := payload.(events.Tool)
	if !ok {
		t.Fatalf("payload = %T, want events.Tool", payload)
	}
	if tool.Status != events.ToolStatusInterrupted {
		t.Fatalf("Status = %q, want %q（停止不是失败）", tool.Status, events.ToolStatusInterrupted)
	}
	if tool.Error != "" {
		t.Fatalf("Error = %q, want empty（不该把 context canceled 喷到界面）", tool.Error)
	}
}

// TestFlushAssistantKeepsChunksOnFailure 验证写库失败时不清空累积片段。
//
// 清空后再写库的旧顺序会让「停止时 ctx 已被取消」变成内容彻底丢失：
// 库里没有任何 assistant 行，界面切回来那一轮就像从未发生过。
func TestFlushAssistantKeepsChunksOnFailure(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	// 用一个已取消的 ctx 触发写库失败（模拟停止瞬间的 ctx）。
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("已经流完的一段回答", nil))
	usage := &turnUsage{}

	if _, err := service.flushAssistant(cancelledCtx, "s1", turn, usage, true); err == nil {
		t.Fatal("已取消的 ctx 写库应当失败")
	}
	if !turn.pending() {
		t.Fatal("写库失败后不能清空累积片段：收尾阶段还要重试落库")
	}
}

// 测试专用的占位回合。清理时不启动模拟队列中的请求。
func (s *Service) releaseRun(sessionID string) {
	s.mu.Lock()
	entry, ok := s.sessions[sessionID]
	if ok {
		delete(s.sessions, sessionID)
	}
	s.mu.Unlock()
	if ok {
		entry.cancel()
	}
}

func (s *Service) beginRun(ctx context.Context, sessionID string) (context.Context, func(), error) {
	runCtx, err := s.claimRun(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	return runCtx, func() { s.releaseRun(sessionID) }, nil
}

func TestRegenerateRejectsStaleQuestion(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	id := newSession(t, db, model).ID
	for _, n := range []string{"1", "2"} {
		appendMessage(t, db, id, "u"+n, "user", "ask"+n)
		appendMessage(t, db, id, "a"+n, "assistant", "answer"+n)
	}
	if err := s.RegenerateWithOptions(ctx, id, TurnOptions{ExpectedUserID: "u1"}); err == nil || !strings.Contains(err.Error(), "最后一轮已变化") {
		t.Fatalf("stale regenerate: %v", err)
	}
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 4 || rows[3].ID != "a2" || s.IsRunning(id) {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}
