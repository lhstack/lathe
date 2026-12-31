package chat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
)

func writeControlCall(w http.ResponseWriter, name, args string) {
	calls, _ := json.Marshal([]schema.ToolCall{menuTool("one", name, args)})
	fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s},"finish_reason":"tool_calls"}]}`, calls)
}

func TestControlBashWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	var calls atomic.Int32
	s, session, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		switch calls.Add(1) {
		case 1:
			if !req.Get(`tools.#(function.name=="bash")`).Exists() {
				t.Error("missing gated bash tool")
			}
			writeControlCall(w, "bash", `{"command":"echo no > unwanted"}`)
		case 2:
			if !strings.Contains(req.Get("messages.3.content").Str, "未执行命令") {
				t.Error("ordinary call did not return authorization denial")
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"未授权"},"finish_reason":"stop"}]}`)
		case 3:
			if !req.Get(`tools.#(function.name=="bash").function.parameters.properties.timeout_seconds`).Exists() {
				t.Error("missing bash tool")
			}
			writeControlCall(w, "bash", `{"command":"cat fixture; exit 7","timeout_seconds":5}`)
		case 4:
			output := req.Get("messages.3.content").String()
			if !strings.Contains(output, "fixture-output") || !strings.Contains(output, "exit status 7") || !req.Get(`tools.#(function.name=="bash")`).Exists() {
				t.Error("lost command output or bash on followup", output)
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"命令退出码为 7"},"finish_reason":"stop"}]}`)
		default:
			t.Error("unexpected extra request")
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte("fixture-output"), 0600); err != nil {
		t.Fatal(err)
	}
	in := ControlRequest{ModelID: "m1", Text: "执行测试"}
	ctx := t.Context()
	grant, err := s.EnableControlBash(ctx, in.ModelID)
	if err != nil || grant.ID == "" {
		t.Fatal(err)
	}
	if out, err := s.ControlChat(ctx, in); err != nil || out.Text != "未授权" || out.Progress == nil || len(out.Progress.Tools) != 1 || out.Progress.Tools[0].Status != "error" {
		t.Fatal("ordinary call allowed bash", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unwanted")); !os.IsNotExist(err) {
		t.Fatal("ran ungranted command")
	}
	if _, err := s.ControlChatWithBash(ctx, "bad", in); err == nil {
		t.Fatal("invalid grant")
	}
	reply, err := s.ControlChatWithBash(ctx, grant.ID, in)
	if err != nil || reply.Progress == nil || len(reply.Progress.Tools) != 1 || reply.Progress.Tools[0].Status != "error" || !strings.Contains(reply.Progress.Tools[0].Content, "fixture-output") || !strings.Contains(reply.Progress.Tools[0].Arguments, "timeout_seconds") || reply.Text != "命令退出码为 7" {
		t.Fatalf("%+v %v", reply, err)
	}
	if len(s.approver.pendingApprovals(session)) != 0 || len(s.sessions) != 0 || len(s.procs) != 0 {
		t.Fatal("command touched project session")
	}
	s.DisableControlBash(grant.ID)
	if _, err := s.ControlChatWithBash(ctx, grant.ID, in); err == nil {
		t.Fatal("expired grant reused")
	}
}

func TestControlBashDisableStopsProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	for _, cause := range []string{"disable", "close", "cancel", "deadline"} {
		t.Run(cause, func(t *testing.T) { testControlBashStop(t, cause) })
	}
}

func testControlBashStop(t *testing.T, cause string) {
	t.Helper()
	s, _, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeControlCall(w, "bash", `{"command":"echo started > marker; sleep 15"}`)
	})
	grant, err := s.EnableControlBash(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	limit := 10 * time.Second
	if cause == "deadline" {
		limit = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	done := make(chan controlChatResult, 1)
	go func() {
		reply, err := s.ControlChatWithBash(ctx, grant.ID, ControlRequest{ModelID: "m1", Text: "执行测试"})
		done <- controlChatResult{reply, err}
	}()
	for {
		if _, err := os.Stat(filepath.Join(dir, "marker")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("not started")
		case <-time.After(10 * time.Millisecond):
		}
	}
	want := context.Canceled
	switch cause {
	case "disable":
		s.DisableControlBash(grant.ID)
	case "close":
		s.Close()
	case "cancel":
		cancel()
	case "deadline":
		want = context.DeadlineExceeded
	}
	select {
	case out := <-done:
		p := out.reply.Progress
		if !errors.Is(out.err, want) || p == nil || len(p.Tools) != 1 || p.Tools[0].Status != "interrupted" {
			t.Fatal("wrong command outcome", out.err, p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop command")
	}
}

func TestControlFilesScope(t *testing.T) {
	var calls atomic.Int32
	const secret = "fixture ordinary text"
	var filePath atomic.Value
	s, session, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		data, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(data)
		if calls.Add(1) == 1 {
			if strings.Contains(string(data), secret) || req.Get("tools.12.function.name").String() != "read" || strings.Contains(string(data), "read_attachment") {
				t.Error("unexpected initial file data")
			}
			path := controlTestPath(t, req.Get("messages.1.content").Raw, "test.txt")
			filePath.Store(path)
			writeControlCall(w, "read", fmt.Sprintf(`{"path":%q,"offset":2,"limit":1}`, path))
			return
		}
		if output := req.Get("messages.3.content").String(); !strings.Contains(output, "2:"+secret) || !strings.HasPrefix(output, "["+filePath.Load().(string)+"#") || strings.Contains(output, "not-selected") {
			t.Error("missing selected content")
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"read"},"finish_reason":"stop"}]}`)
	})
	in := ControlRequest{ModelID: "m1", Files: []Attachment{{Name: "test.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("not-selected\n" + secret + "\nnot-selected"))}}}
	reply, err := s.ControlChat(t.Context(), in)
	if err != nil || reply.Text != "read" || calls.Load() != 2 {
		t.Fatal(reply, err)
	}
	if messages, err := s.store.ListMessages(t.Context(), session); err != nil || len(messages) != 0 {
		t.Fatal("project history changed", err)
	}
	turn := controlDispatch{service: s}
	if _, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool("other", "read", controlTestArgs(filePath.Load().(string)))}); err == nil {
		t.Fatal("previous file accessible")
	}
	for _, file := range []Attachment{{Name: "../x", Base64Data: "dGVzdA=="}, {Name: "x.pdf", MimeType: "application/pdf", Base64Data: "dGVzdA=="}, {Name: "x.png", MimeType: "image/png", Base64Data: "dGVzdA=="}} {
		in.Files = []Attachment{file}
		if _, err := s.ControlChat(t.Context(), in); err == nil {
			t.Fatal("unexpected file accepted", file.Name)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("invalid attachment uploaded")
	}
}

func TestControlSessionRuntimeSnapshot(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, db, model).ID
	if _, err := s.claimRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.queue[id] = []QueuedMessage{{}, {}}
	s.mu.Unlock()
	snapshot, err := s.ControlStatus(t.Context())
	s.mu.Lock()
	delete(s.queue, id)
	s.mu.Unlock()
	s.finishRun(id, t.Context())
	if err != nil || snapshot.Running != 1 || snapshot.QueuedBySession[id] != 2 || snapshot.Queued != 2 {
		t.Fatal(snapshot, err)
	}
}

func TestControlBashRevalidatesModel(t *testing.T) {
	var calls atomic.Int32
	s, _, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		t.Error("request reached an unauthorized model")
	})
	ctx := t.Context()
	grant, err := s.EnableControlBash(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	in := ControlRequest{ModelID: "m1", Text: "执行测试"}
	in.Files = []Attachment{{Name: "x.txt", MimeType: "text/plain", Base64Data: "dGVzdA=="}}
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.ID, m.Name = "replacement-id", "replacement"
	other, err := s.store.CreateModel(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	in.ModelID = other.ID
	if _, err := s.ControlChatWithBash(ctx, grant.ID, in); err == nil || !strings.Contains(err.Error(), "已变更") || calls.Load() != 0 {
		t.Fatal("grant survived model switch", err)
	}
	in.ModelID = "m1"
	if reply, err := s.ControlChatWithBash(ctx, grant.ID, in); err == nil || !reply.BashRevoked {
		t.Fatal("revoked grant reactivated")
	}
	grant, err = s.EnableControlBash(ctx, in.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	p, err := s.store.GetProvider(ctx, m.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	p.BaseURL += "/replacement"
	if err := s.store.UpdateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlChatWithBash(ctx, grant.ID, in); err == nil || !strings.Contains(err.Error(), "已变更") || calls.Load() != 0 {
		t.Fatal("grant survived provider endpoint change", err)
	}
}

func TestControlBashRepeatAndInvalidFollowup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	var calls atomic.Int32
	s, _, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1) == 1 {
			writeControlCall(w, "bash", `{"command":"cat fixture"}`)
			return
		}
		req := gjson.ParseBytes(body)
		if req.Get("messages.3.content").String() != "LOCAL_ONLY" || !req.Get(`tools.#(function.name=="bash")`).Exists() {
			t.Error("missing first tool output or bash")
		}
		if calls.Load() == 2 {
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"two","type":"function","function":{"name":"bash","arguments":"{\"command\":\"printf second\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		if req.Get("messages.5.content").String() != "second" {
			t.Error("missing second tool output")
		}
		// 复用第一步的调用 ID，应拒绝而不是重复执行。
		writeControlCall(w, "bash", `{"command":"echo no > unwanted"}`)
	})
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte("LOCAL_ONLY"), 0600); err != nil {
		t.Fatal(err)
	}
	grant, err := s.EnableControlBash(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	reply, err := s.ControlChatWithBash(t.Context(), grant.ID, ControlRequest{ModelID: "m1", Text: "执行测试"})
	if !errors.Is(err, errControlAction) || calls.Load() != 3 || reply.Progress == nil || len(reply.Progress.Tools) != 2 || reply.Progress.Tools[0].Content != "LOCAL_ONLY" || reply.Progress.Tools[1].Content != "second" {
		t.Fatalf("missing local result after failed followup: %+v %v", reply, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unwanted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("executed a duplicate command")
	}
}

func TestControlMediaAttachmentNotReplayed(t *testing.T) {
	var audioArgs atomic.Value
	var calls atomic.Int32
	wav := controlSilence(3244)
	s, in := controlAudioGateway(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		data, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			if strings.Contains(string(data), wav) || strings.Contains(string(data), "input_audio") ||
				!gjson.GetBytes(data, `tools.#(function.name=="read_audio")`).Exists() {
				t.Error("first request must contain metadata and the audio reader only")
			}
			args := controlTestArgs(controlTestPath(t, string(data), "recording.wav"))
			audioArgs.Store(args)
			writeControlCall(w, "read_audio", args)
			return
		case 2:
			if strings.Count(string(data), wav) != 1 || !strings.Contains(string(data), "input_audio") || !strings.Contains(string(data), "已读取") {
				t.Error("missing requested audio or wrong number of copies")
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"two","type":"function","function":{"name":"read_audio","arguments":%q}}]},"finish_reason":"tool_calls"}]}`, audioArgs.Load().(string))
			return
		}
		if strings.Contains(string(data), wav) || strings.Contains(string(data), "input_audio") || !strings.Contains(string(data), "不重复发送") {
			t.Error("replayed media on followup")
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	})
	in.Audio = nil
	in.Personal = true
	in.Files = []Attachment{{Name: "recording.wav", MimeType: "audio/wav", Base64Data: "data:audio/wav;base64," + wav}}
	reply, err := s.ControlChat(t.Context(), in)
	if err != nil || reply.Text != "ok" || calls.Load() != 3 || reply.Progress == nil || len(reply.Progress.Tools) != 2 || reply.Progress.Tools[0].Name != "read_audio" || reply.Progress.Tools[0].Status != "ok" || reply.Progress.Tools[1].Status != "error" {
		t.Fatal(reply, err)
	}
}
