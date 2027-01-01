package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 从网关收到的文本字段提取工具参数，不依赖测试数据库或预先猜测文件名。
func controlTestPath(t *testing.T, raw, name string) string {
	t.Helper()
	var path string
	var visit func(gjson.Result)
	visit = func(v gjson.Result) {
		if v.IsArray() || v.IsObject() {
			v.ForEach(func(_, child gjson.Result) bool { visit(child); return path == "" })
			return
		}
		if v.Type != gjson.String {
			return
		}
		for _, line := range strings.Split(v.Str, "\n") {
			if !strings.HasPrefix(line, strconv.Quote(name)+" · ") {
				continue
			}
			_, val, ok := strings.Cut(line, "(path=")
			if !ok || !strings.HasSuffix(val, ")") || !strings.Contains(line, " 字节 · ") {
				continue
			}
			candidate, err := strconv.Unquote(strings.TrimSuffix(val, ")"))
			if err == nil {
				path = candidate
				return
			}
		}
	}
	visit(gjson.Parse(raw))
	if !filepath.IsAbs(path) || !strings.HasSuffix(filepath.ToSlash(filepath.Dir(path)), "/control/.lathe/attachments") {
		t.Errorf("missing absolute control path for %s", name)
		return ""
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Errorf("control path for %s does not address a file: %v", name, err)
	}
	return path
}

func controlTestArgs(path string) string {
	b, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func controlTestUpload(t *testing.T, uploads []Attachment, creds *provider.Credentials, caps string) (*controlFiles, string, error) {
	t.Helper()
	s, _, _, _ := newTestService(t)
	msg := schema.UserMessage("")
	files, err := s.prepareControlInput(t.Context(), ControlRequest{Files: uploads}, msg, creds, store.Model{Capabilities: caps})
	if err != nil {
		return nil, "", err
	}
	t.Cleanup(func() {
		if e := files.close(); e != nil {
			t.Error(e)
		}
	})
	return files, controlTestPath(t, strconv.Quote(msg.Content), uploads[0].Name), nil
}

func TestControlAttachmentHistoryRead(t *testing.T) {
	ctx := t.Context()
	const body = "only-from-the-second-turn-reader"
	const updated = "updated-copy-in-new-thread"
	var calls atomic.Int32
	var selectedPath atomic.Value
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(b)
		n := calls.Add(1)
		if strings.Contains(req.Get("tools").Raw, "control_attachments") {
			t.Error("obsolete listing tool registered")
		}
		if n != 3 && (strings.Contains(req.Raw, body) || strings.Contains(req.Raw, base64.StdEncoding.EncodeToString([]byte(body)))) || n != 6 && strings.Contains(req.Raw, updated) {
			t.Error("eager file content")
		}
		selected, _ := selectedPath.Load().(string)
		switch n {
		case 1:
			text := req.Get(`messages.#(role=="user").content`).String()
			if !strings.Contains(text, "text/plain") || strings.Count(text, "同名.txt") != 2 {
				t.Error("missing attachment metadata")
			}
			first := controlTestPath(t, req.Raw, "同名.txt")
			_, rest, ok := strings.Cut(text, `"同名.txt"`)
			if !ok {
				t.Error("missing name")
			}
			selected = controlTestPath(t, strconv.Quote(rest), "同名.txt")
			selectedPath.Store(selected)
			if first == selected {
				t.Error("ambiguous file identity")
			}
			if data, e := os.ReadFile(selected); e != nil || string(data) != body {
				t.Error("incorrect copy", e)
			}
		case 2:
			previous := req.Get(`messages.#(role=="user").content`)
			if !strings.Contains(previous.Str, "保存附件") || !strings.Contains(previous.Str, strconv.Quote(selected)) {
				t.Error("history metadata was not recalled")
			}
			writeControlCall(w, "read", controlTestArgs(selected))
			return
		case 3:
			if !strings.Contains(req.Get("messages.@reverse.0.content").String(), body) {
				t.Error("history file not read")
			}
		case 4:
			assistant := req.Get(`messages.#(role=="assistant")#.content`).String()
			if !strings.Contains(assistant, "read path=") || !strings.Contains(assistant, filepath.Base(selected)) {
				t.Error("missing historical read receipt")
			}
		case 5:
			if strings.Contains(req.Raw, filepath.Base(selected)) || strings.Contains(req.Raw, "同名.txt") || strings.Contains(req.Raw, "保存附件") || strings.Contains(req.Raw, "读上次第二份附件") || strings.Contains(req.Raw, "历史执行回执") {
				t.Error("old thread replayed automatically")
			}
			writeControlCall(w, "read", controlTestArgs(selected))
			return
		case 6:
			if !strings.Contains(req.Get("messages.@reverse.0.content").String(), updated) {
				t.Error("new thread did not read the updated workspace copy")
			}
		default:
			t.Error("unexpected request")
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	})
	send := func(text string, uploads ...Attachment) {
		t.Helper()
		reply, e := s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: "m1", Text: text, Files: uploads})
		if e != nil || reply.Text != "ok" {
			t.Fatal("control turn", calls.Load(), e)
		}
	}
	file := func(text string) Attachment {
		return Attachment{Name: "同名.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte(text))}
	}
	send("保存附件", file("a"), file(body))
	if strings.HasPrefix(selectedPath.Load().(string), work+string(filepath.Separator)) {
		t.Fatal("control used a session workspace")
	}
	if rows, e := s.store.ListMessages(ctx, id); e != nil || len(rows) != 0 {
		t.Fatal("project history changed", e)
	}
	send("读上次第二份附件")
	selected := selectedPath.Load().(string)
	history, err := s.ControlHistory(ctx, 0)
	if err != nil || len(history) != 2 || len(history[1].Receipts) != 1 {
		t.Fatal("unexpected control history", err)
	}
	if files := history[0].Attachments; len(files) != 2 || files[0].Name != "同名.txt" || files[0].WorkspacePath != "" || files[1].Path == "" || files[0].Path == files[1].Path {
		t.Fatal("expected separate attachment originals in control history")
	}
	receipt := history[1].Receipts[0]
	if receipt.Tool == nil || receipt.Tool.Name != "read" || receipt.Tool.Status != "ok" || receipt.Tool.Content != "" || !strings.Contains(receipt.Tool.Arguments, filepath.Base(selected)) {
		t.Fatal("expected read details without attachment body", receipt.Tool)
	}
	if receipt.Name != "read" || receipt.Target != "path="+strconv.Quote(selected) || receipt.Summary != "" {
		t.Fatalf("expected path-only read receipt: %+v", receipt)
	}
	send("刚才读的是什么路径？")
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(selected, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	send("新对话")
	if calls.Load() != 6 {
		t.Fatal(calls.Load())
	}
}

func TestControlAttachmentSharedPaths(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	defer s.Close()
	work := t.TempDir()
	session, err := db.CreateSession(ctx, store.Session{ID: "owner", Title: "source", WorkDir: work, ProviderID: "p1", ModelID: model})
	if err != nil {
		t.Fatal(err)
	}
	upload := []Attachment{{Name: "文件 one.txt", MimeType: "text/plain", Base64Data: "c2FtcGxl"}}
	batch := outgoingAttachments{service: s, sessionID: session.ID}
	project, err := batch.save(ctx, upload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.AppendMessage(ctx, store.Message{ID: "x1", SessionID: session.ID, Role: "user", Attachments: project}); err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(work, filepath.FromSlash(project[0].WorkspacePath))
	lines, err := s.sessionJSONL(ctx, controlArgs{SessionID: session.ID, Turns: 1})
	if err != nil || !strings.Contains(lines, strconv.Quote(actual)) || strings.Contains(lines, project[0].Path) {
		t.Fatal("unexpected session paths", err, lines)
	}
	rows, err := db.ListMessages(ctx, session.ID)
	if err != nil || len(rows) != 1 || rows[0].Attachments[0] != project[0] {
		t.Fatal("rewrote session metadata", err)
	}

	creds := provider.Credentials{Protocol: config.ProtocolOpenAIChat, BaseURL: "http://127.0.0.1"}
	var oldest string
	for i := 0; i < 7; i++ {
		id := fmt.Sprintf("ctl-%d", i)
		_, e := db.BeginControl(ctx, id, "保存")
		if e != nil {
			t.Fatal(e)
		}
		in := ControlRequest{personal: &personalTurn{id: id}, Files: upload}
		files, e := s.prepareControlInput(ctx, in, schema.UserMessage(""), &creds, store.Model{})
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			oldest = filepath.Join(files.dir, filepath.FromSlash(files.current[0].WorkspacePath))
		}
		if e = files.commit(ctx, id); e != nil {
			t.Fatal(e)
		}
		if e = files.close(); e != nil {
			t.Fatal(e)
		}
		if e = db.FinishControl(ctx, id, "ok", "ok", "摘要"); e != nil {
			t.Fatal(e)
		}
	}
	f, err := s.prepareControlInput(ctx, ControlRequest{personal: &personalTurn{}}, schema.UserMessage("读旧文件"), &creds, store.Model{})
	if err != nil || f == nil || f.private {
		t.Fatal("expected a reader without private input", err)
	}
	defer f.close()
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir = t.TempDir()
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	f.workDir, f.realWorkDir, err = s.controlWorkDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unlisted := filepath.Join(filepath.Dir(oldest), "other.txt")
	defaultFile := filepath.Join(f.workDir, "other.txt")
	if err = os.WriteFile(unlisted, []byte("unlisted"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(defaultFile, []byte("default"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := s.files.AbsolutePath(project[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{actual, original, project[0].Path, filepath.Join(f.dir, "other.txt"), "../other.txt", "missing.txt", "."} {
		if _, e := f.readText(path); e == nil {
			t.Fatal("invalid path accepted", path)
		}
	}
	if f.private {
		t.Fatal("failed reads marked the turn as private")
	}
	for path, want := range map[string]string{oldest: "sample", unlisted: "unlisted", defaultFile: "default", "other.txt": "default"} {
		if data, e := f.readText(path); e != nil || string(data) != want {
			t.Fatal("wrong content", path, e)
		}
	}
	if !f.private {
		t.Fatal("successful text read not protected")
	}
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := s.prepareControlInput(ctx, ControlRequest{personal: &personalTurn{}}, schema.UserMessage("新对话"), &creds, store.Model{})
	if err != nil || after == nil {
		t.Fatal("new thread missing shared reader", err)
	}
	defer after.close()
	if data, e := after.readText(oldest); e != nil || string(data) != "sample" {
		t.Fatal("new thread could not open the old file", e)
	}
}

func TestControlAttachmentRollback(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	creds := provider.Credentials{Protocol: config.ProtocolOpenAIChat, BaseURL: "http://127.0.0.1"}
	in := ControlRequest{Files: []Attachment{{Name: "note.txt", MimeType: "text/plain", Base64Data: "YQ=="}}}
	f, err := s.prepareControlInput(ctx, in, schema.UserMessage(""), &creds, store.Model{})
	if err != nil {
		t.Fatal(err)
	}
	item := f.current[0]
	addr := filepath.Join(f.dir, filepath.FromSlash(item.WorkspacePath))
	original, err := s.files.AbsolutePath(item.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.commit(ctx, "unregistered"); err == nil {
		t.Fatal("invalid owner accepted")
	}
	if err = f.close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{addr, original} {
		if _, e := os.Lstat(file); !os.IsNotExist(e) {
			t.Fatal("uncommitted attachment retained", file, e)
		}
	}
	for _, rel := range []string{"../a", ".lathe/attachments/..", ".lathe/attachments/./a", ".lathe/attachments/sub/a", original} {
		if _, e := controlFileAddress(f.dir, rel); e == nil {
			t.Fatal("invalid path accepted", rel)
		}
	}
}

func TestControlAttachmentRejectsLinkedDirectory(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(s.cfg.DataDir, "control")); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := s.controlAttachmentDir(); err == nil {
		t.Fatal("accepted symlink as attachment workspace")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) > 0 {
		t.Fatal("wrote outside workspace", err)
	}
}
