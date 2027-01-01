package chat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
)

const controlProgressID = "849a5a3358e0ceaf1964cce8812b83fa"

func TestControlPolishOnlyGlobalInput(t *testing.T) {
	ctx := t.Context()
	var n atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		if !strings.HasPrefix(r.URL.Path, "/main/") || req.Get("messages.#").Int() != 2 || req.Get("tools").Exists() || req.Get("prompt_cache_key").Exists() {
			t.Error("unexpected endpoint, context or tools")
		}
		msg := req.Get("messages.1.content").Str
		if !strings.Contains(msg, "本次草稿") || !strings.Contains(msg, "需求细节") || !strings.Contains(msg, "附件样本") || strings.Contains(msg, "会话") {
			t.Error("incorrect draft context")
		}
		w.Header().Set("Content-Type", "application/json")
		writePolishResponse(w, config.ProtocolOpenAIChat, false)
	})
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	prefs := info.Preferences
	prefs.PolishModelID = "m-sum"
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	in := PolishRequest{Text: "本次草稿", Extra: "需求细节", ModelID: "m1", Files: []Attachment{{Name: "note.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("附件样本"))}}}
	if _, err := s.PolishControlDraft(ctx, in); err == nil {
		t.Fatal("used session override without global configuration")
	}
	if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.PolishControlDraft(ctx, in)
	if err != nil || !slices.Equal(got, []string{"一", "二", "三", "四", "五"}) {
		t.Fatal(got, err)
	}
	if err := s.SaveDefaultPolishModel(ctx, "m-sum"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PolishControlDraft(ctx, in); err == nil || n.Load() != 1 {
		t.Fatal("stale model accepted", err, n.Load())
	}
	if msgs, err := s.store.ListMessages(ctx, id); err != nil || len(msgs) != 0 {
		t.Fatal("polish wrote to session", err)
	}
}

// 用真实 SDK 在本机暂停 SSE；取快照时请求还没有收到 completed。
func TestControlCodexSearchValidation(t *testing.T) {
	f := newCodexFixture(t)
	m, err := f.db.GetModel(f.ctx, "fixture")
	f.check(err)
	m.Capabilities = "text"
	f.check(f.s.UpdateModel(f.ctx, m))
	for _, tc := range []struct {
		tools config.NativeTools
		want  string
	}{
		{config.NativeSearch, "未声明联网搜索"},
		{config.NativeReadURL, "不支持所选原生工具"},
	} {
		in := ControlRequest{Personal: true, ModelID: m.ID, Text: "查询", NativeTools: tc.tools}
		if _, err = f.s.ControlChat(f.ctx, in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %s, got %v", tc.want, err)
		}
	}
}

func TestControlProgressNativeStream(t *testing.T) {
	ctx := t.Context()
	resume := make(chan struct{})
	var calls atomic.Int32
	const item = `{"type":"web_search_call","id":"fetch","kind":"read_link","status":"completed","action":{"type":"open_page","url":"https://example.org/doc"},"page":{"url":"https://example.org/doc","title":"资料"},"signature":"opaque-test-page"}`
	s, session, _ := contextGateway(t, config.ProtocolDeepSeekResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		if !req.Get("stream").Bool() || !req.Get(`tools.#(type=="deepseek_read_url")`).Exists() || !req.Get(`tools.#(type=="deepseek_web_search")`).Exists() || !req.Get(`tools.#(name=="bash")`).Exists() || strings.Contains(string(body), controlProgressID) {
			t.Error("invalid native permissions or leaked progress id")
		}
		if calls.Load() == 2 && (!req.Get(`tools.#(name=="read")`).Exists() || !strings.Contains(string(body), "网页、搜索摘要") || strings.Contains(string(body), "不能自行执行命令")) {
			t.Error("missing concurrent read or overwritten instructions")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"type":"response.reasoning_text.delta","output_index":0,"delta":"正在核对"}`+"\n\n")
		fmt.Fprint(w, "data: "+`{"type":"response.output_item.done","output_index":1,"item":`+item+`}`+"\n\n")
		fmt.Fprint(w, "data: "+`{"type":"response.output_text.delta","output_index":2,"delta":"完成"}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
		controlSSE(w, `{"type":"reasoning","id":"rs1","content":[{"type":"reasoning_text","text":"正在核对"}]},`+item+`,`+controlResponseText)
	})
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.Name, m.Capabilities = config.DeepSeekFlash, "text,web_search"
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	in := ControlRequest{ModelID: m.ID, Text: "查看资料", NativeTools: config.NativeReadURL | config.NativeSearch, ProgressID: controlProgressID}
	if _, err := s.ControlChat(ctx, in); err == nil {
		t.Fatal("undeclared read_url accepted")
	}
	m.Capabilities += ",read_url"
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	result := startProgressChat(t, s, in)
	live := waitProgress(t, s, func(p *ControlProgress) bool {
		return p.Text == "完成" && p.Reasoning == "正在核对" && len(p.Searches) == 1
	})
	if live.Searches[0].Status != "running" || s.ControlProgress(controlRunID, 0) != nil || s.ControlProgress(in.ProgressID, live.Revision) != nil {
		t.Fatal("crossed request or returned stale state", live)
	}
	if _, err := s.ControlChat(ctx, in); err == nil {
		t.Fatal("duplicate progress id accepted")
	}
	close(resume)
	out := <-result
	if out.err != nil || out.reply.Text != "完成" || calls.Load() != 1 || out.reply.Progress == nil {
		t.Fatal(out.reply, out.err, calls.Load())
	}
	p := out.reply.Progress
	if p.Reasoning != "正在核对" || p.Text != "" || len(p.Searches) != 1 || p.Searches[0].Status != "ok" || len(p.Searches[0].Pages) == 0 || live.Searches[0].Status != "running" {
		t.Fatalf("final snapshot: %+v", p)
	}
	grant, err := s.EnableControlBash(ctx, in.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	in.Files = []Attachment{{Name: "note.txt", MimeType: "text/plain", Base64Data: "bm90ZQ=="}}
	if reply, err := s.ControlChatWithBash(ctx, grant.ID, in); err != nil || reply.Text != "完成" || calls.Load() != 2 || reply.Progress == nil || len(reply.Progress.Searches) != 1 {
		t.Fatal("online tools and bash were not preserved together", err, reply)
	}
	data, _ := json.Marshal(p)
	if strings.Contains(string(data), "opaque-test-page") || s.ControlProgress(in.ProgressID, 0) != nil || len(s.emitter.(*eventBus).names()) > 0 {
		t.Fatal("leaked private progress")
	}
	if msgs, err := s.store.ListMessages(ctx, session); err != nil || len(msgs) != 0 {
		t.Fatal("wrote history", err)
	}
}

func TestControlProgressRetriesAndToolFailure(t *testing.T) {
	var n atomic.Int32
	resume := make(chan struct{})
	s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch n.Add(1) {
		case 1:
			fmt.Fprint(w, "data: "+`{"type":"response.reasoning_summary_text.delta","delta":"撤回"}`+"\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "data: "+`{"type":"response.failed","response":{"error":{"message":"private gateway error"}}}`+"\n\n")
		case 2:
			fmt.Fprint(w, "data: "+`{"type":"response.reasoning_summary_text.delta","delta":"已重试"}`+"\n\n")
			controlSSE(w, `{"type":"function_call","id":"fc1","name":"control","call_id":"do-not-expose","arguments":"{\"command\":\"status\"}"}`)
		default:
			fmt.Fprint(w, "data: "+`{"type":"response.output_text.delta","delta":"未完成"}`+"\n\ndata: "+`{"type":"response.failed","response":{"error":{"message":"private gateway error"}}}`+"\n\n")
		}
	})
	settings, err := s.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 5
	if err := s.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	result := startProgressChat(t, s, ControlRequest{ModelID: "m1", Text: "请求", ProgressID: controlProgressID})
	waitProgress(t, s, func(p *ControlProgress) bool { return p.Reasoning == "撤回" })
	close(resume)
	out := <-result
	p := out.reply.Progress
	if out.err == nil || strings.Contains(out.err.Error(), "private") || n.Load() != 4 || p == nil || p.Reasoning != "已重试" || p.Text != "未完成" || len(p.Tools) != 1 || p.Tools[0].Status != "ok" || !strings.Contains(p.Tools[0].Content, "runningSessions") || p.Tools[0].CallID == "do-not-expose" {
		t.Fatalf("progress=%+v, calls=%d err=%v", p, n.Load(), out.err)
	}
}

func TestControlProgressStopClock(t *testing.T) {
	s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		controlSSE(w, `{"type":"function_call","id":"fc1","call_id":"c1","namespace":"clock","name":"sleep","arguments":"{\"duration_ms\":60000}"}`)
	})
	result := startProgressChat(t, s, ControlRequest{ModelID: "m1", Text: "等待", ProgressID: controlProgressID, Reasoning: "persistent", RunID: controlRunID})
	waitProgress(t, s, func(p *ControlProgress) bool { return len(p.Tools) == 1 && p.Tools[0].Status == "running" })
	if s.StopControlReasoning(controlProgressID) == nil {
		t.Fatal("progress id cancelled a clock")
	}
	if err := s.StopControlReasoning(controlRunID); err != nil {
		t.Fatal(err)
	}
	out := <-result
	if out.err != nil || !out.reply.Stopped || out.reply.Progress.Tools[0].Status != "interrupted" || s.ControlProgress(controlProgressID, 0) != nil {
		t.Fatal(out.reply, out.err)
	}
}

func TestControlProgressStreamedToolAndSingleUpload(t *testing.T) {
	var requests atomic.Int32
	wav := controlSilence(3244)
	s, in := controlAudioGateway(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if !gjson.GetBytes(body, "stream").Bool() {
			t.Error("expected streamed request")
		}
		switch requests.Add(1) {
		case 1:
			if strings.Count(string(body), wav) != 1 {
				t.Error("missing or duplicate audio")
			}
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"type":"function","id":"first","function":{"name":"control","arguments":"{\"command\":"}}]}}]}`+"\n\n")
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"status\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		case 2:
			if strings.Contains(string(body), wav) || !strings.Contains(gjson.GetBytes(body, "messages.3.content").Str, "runningSessions") {
				t.Error("incorrect tool continuation")
			}
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"完成"},"finish_reason":"stop"}]}`+"\n\n")
		default:
			t.Error("unexpected extra request")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	in.ProgressID = controlProgressID
	out, err := s.ControlChat(t.Context(), in)
	if err != nil || out.Text != "完成" || out.Progress == nil || len(out.Progress.Tools) != 2 || out.Progress.Tools[0].Name != "read_audio" || out.Progress.Tools[0].Status != "ok" || out.Progress.Tools[1].Name != "control" || requests.Load() != 2 {
		t.Fatal("failed streamed tool", err, out.Progress, requests.Load())
	}
}

func TestControlProgressBashArgumentsAndOutput(t *testing.T) {
	p := &controlProgress{}
	args := `{"command":"printf fixture","timeout_seconds":5}`
	tool := p.startTool("private-id", "bash", args)
	before := p.snapshot()
	p.endTool(tool, "fixture", 2*time.Millisecond, nil, false)
	after := p.snapshot()
	if before.Tools[0].Status != "running" || before.Tools[0].Arguments != args || len(after.Tools) != 1 || after.Tools[0].Content != "fixture" || after.Tools[0].Status != "ok" || before.Tools[0].CallID != after.Tools[0].CallID {
		t.Fatal("missing real tool arguments or output", after)
	}
}

func TestControlProgressFileAndAudioIsolation(t *testing.T) {
	var n atomic.Int32
	wav := controlSilence(3244)
	s, in := controlAudioGateway(t, config.ProtocolOpenAIResponses, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Count(string(body), wav) != 1 {
			t.Error("invalid upload count")
		}
		n.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{wav[:32], wav[32:]} {
			fmt.Fprintf(w, `data: {"type":"response.output_text.delta","delta":%q}`+"\n\n", part)
		}
		controlSSE(w, fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}`, wav))
	})
	in.ProgressID = controlProgressID
	out, err := s.ControlChat(t.Context(), in)
	if err == nil || !strings.Contains(err.Error(), "原始录音") || n.Load() != 1 || out.Progress == nil || out.Progress.Text != "" {
		t.Fatal("audio not protected", err, n.Load())
	}
	creds := provider.Credentials{BaseURL: "http://127.0.0.1", Protocol: config.ProtocolOpenAIChat}
	files, path, err := controlTestUpload(t, []Attachment{{Name: "note.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("fixture text"))}}, &creds, "text")
	if err != nil {
		t.Fatal(err)
	}
	turn := controlDispatch{progress: &controlProgress{}, files: files}
	if _, err := turn.setupTools(t.Context(), creds, "text"); err != nil {
		t.Fatal(err)
	}
	args := controlTestArgs(path)
	results, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool("private-id", "read", args), menuTool("other", "read", `{"path":"../note.txt"}`)})
	if err != nil || len(results) != 2 || !strings.Contains(results[0].Content, "fixture text") || !strings.Contains(results[1].Content, "只能读取本轮") {
		t.Fatal("incorrect file scope", err, results)
	}
	if _, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool("old", "read_attachment", `{"ref":"F1"}`)}); err == nil {
		t.Fatal("obsolete attachment tool accepted")
	}
	p := turn.progress.snapshot()
	data, err := json.Marshal(p)
	if err != nil || len(p.Tools) != 2 || p.Tools[0].Arguments != args || p.Tools[0].Content != results[0].Content || p.Tools[1].Status != "error" || strings.Contains(string(data), "private-id") {
		t.Fatal("incorrect tool card", err, p)
	}
}

func TestControlProgressSplitMedia(t *testing.T) {
	p := &controlProgress{}
	wav := controlSilence(3244)
	p.protectMedia(wav)
	p.consume(&schema.Message{Content: "普通文字" + wav[:5], ReasoningContent: "音频分析" + wav[:2]})
	before := p.snapshot()
	if before.Text != "普通文字" || before.Reasoning != "音频分析" {
		t.Fatal("partial media in preview")
	}
	p.consume(&schema.Message{Content: wav[5:], ReasoningContent: wav[2:]})
	p.observeSearch(events.SearchRecord{ID: "s", Revision: 1, Status: "running", Steps: []events.SearchStep{{Query: wav}}})
	after := p.snapshot()
	if after.Text != before.Text || after.Reasoning != before.Reasoning || after.Searches[0].Status != "error" {
		t.Fatal("split echo was visible")
	}
	p.resetStep()
	p.consume(&schema.Message{Content: "正常U"})
	p.consume(&schema.Message{Content: "RL"})
	if p.snapshot().Text != "正常URL" {
		t.Fatal("lost benign text")
	}
	if !controlEchoedMedia(&schema.Message{ToolCalls: []schema.ToolCall{menuTool("a", "bash", wav)}}, wav) {
		t.Fatal("tool replayed raw data")
	}
}

func TestControlProgressRevisionAndIsolation(t *testing.T) {
	s := &Service{}
	for _, id := range []string{"bad", strings.Repeat("z", 32), controlRunID} {
		if _, err := s.startControlProgress(ControlRequest{RunID: controlRunID, ProgressID: id}, nil); err == nil {
			t.Fatal("invalid progress id")
		}
	}
	p, err := s.startControlProgress(ControlRequest{ProgressID: controlProgressID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.startControlProgress(ControlRequest{ProgressID: controlRunID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.observeSearch(events.SearchRecord{ID: "one", Status: "running", Revision: 2})
	p.observeSearch(events.SearchRecord{ID: "one", Status: "ok", Revision: 1})
	p.retry(1, 1, io.ErrUnexpectedEOF, 0)
	p.observeSearch(events.SearchRecord{ID: "one", Status: "ok", Revision: 3})
	p.preview(t.Context(), &schema.Message{ReasoningContent: "甲", Content: "ABC"})
	p.consume(&schema.Message{ReasoningContent: "甲乙", Content: "AB"})
	p.consume(&schema.Message{Content: "CD"})
	other.consume(&schema.Message{Content: "other"})
	got := s.ControlProgress(controlProgressID, 0)
	if got.Reasoning != "甲乙" || got.Text != "ABCD" || got.Searches[0].Status != "retried" || s.ControlProgress(controlRunID, 0).Text != "other" {
		t.Fatal("snapshots mixed", got)
	}
	var reply ControlReply
	s.finishControlProgress(controlProgressID, p, &reply, context.Canceled)
	p.observeSearch(events.SearchRecord{ID: "late", Status: "running", Revision: 1})
	if len(reply.Progress.Searches) != 1 || s.ControlProgress(controlProgressID, 0) != nil {
		t.Fatal("late callback")
	}
}

func controlSSE(w http.ResponseWriter, output string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[%s]}}`+"\n\n", output)
}

type controlChatResult struct {
	reply ControlReply
	err   error
}

func startProgressChat(t *testing.T, s *Service, in ControlRequest) <-chan controlChatResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	result := make(chan controlChatResult, 1)
	go func() { reply, err := s.ControlChat(ctx, in); result <- controlChatResult{reply, err} }()
	return result
}

func waitProgress(t *testing.T, s *Service, check func(*ControlProgress) bool) *ControlProgress {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p := s.ControlProgress(controlProgressID, 0); p != nil && check(p) {
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no live snapshot matching condition: %+v", s.ControlProgress(controlProgressID, 0))
	return nil
}
