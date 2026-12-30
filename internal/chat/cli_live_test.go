//go:build !web

package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// Explicit opt-in: real, installed clients, but never the user's account or an
// upstream model. The test server scripts SSE only; it cannot execute tools.
func TestLiveCLI(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires both local clients and node; set LATHE_TEST_CLI=1")
	}
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		t.Run(protocol, func(t *testing.T) { exerciseCLI(t, protocol) })
	}
}

// Exercise the zero-tool path used by non-agent requests. A 401 must end the
// request even when the caller configured normal HTTP retries.
func TestLiveCLIWithoutTools(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires both local clients; set LATHE_TEST_CLI=1")
	}
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		t.Run(protocol, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			cx := protocol == config.ProtocolCodexCLI
			model, path, header, key := "claude-sonnet-4-6", "/v1/messages", "x-api-key", "synthetic-key"
			if cx {
				model, path, header, key = "gpt-5.4", "/v1/responses", "Authorization", "Bearer synthetic-key"
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
				if err != nil || r.URL.Path != path || r.Header.Get(header) != key || !gjson.ValidBytes(body) || len(gjson.GetBytes(body, "tools").Array()) != 0 {
					t.Error("unexpected endpoint, credentials or tools in text-only request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if bytes.Contains(body, []byte("reject-fixture")) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"fixture-private-error"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				cliSSE(w, cx, model, "text", "", "text-only-ok")
			}))
			defer srv.Close()
			endpoint := srv.URL
			if cx {
				endpoint += "/v1"
			}
			cm, err := provider.NewChatModel(ctx, provider.Credentials{ProviderName: "fixture", Protocol: protocol, ModelName: model, BaseURL: endpoint, APIKey: "synthetic-key", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}})
			if err != nil {
				t.Fatal(err)
			}
			cm = provider.WithRetry(cm, provider.RetryPolicy{Max: 2})
			defer provider.CloseModel(cm)
			out, err := cm.Generate(ctx, []*schema.Message{schema.UserMessage("plain-fixture")})
			if err != nil || out == nil || out.Content != "text-only-ok" || len(out.ToolCalls) != 0 || requests.Load() != 1 {
				t.Fatalf("text-only: %v, requests=%d", err, requests.Load())
			}
			_, err = cm.Generate(ctx, []*schema.Message{schema.UserMessage("reject-fixture")})
			if err == nil || ctx.Err() != nil || strings.Contains(err.Error(), "fixture-private-error") || requests.Load() != 2 {
				t.Fatalf("401 not handled as a single redacted failure, requests=%d", requests.Load())
			}
		})
	}
}

type cliJSON = map[string]any
type cliStep struct {
	name string
	args cliJSON
	want string
}

func exerciseCLI(t *testing.T, protocol string) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	work := t.TempDir()
	s, db, _, _ := newTestService(t)
	cx := protocol == config.ProtocolCodexCLI
	modelName := "claude-sonnet-4-6"
	if cx {
		modelName = "gpt-5.4"
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(img.Bytes())
	files := map[string]string{".lathe/skills/cli-probe/SKILL.md": "---\nname: cli-probe\ndescription: probe-index\n---\nprobe-body\n", ".lathe/skills/cli-probe/references/check.md": "probe-resource\n", "pic.png": img.String()}
	for name, body := range files {
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mini, err := filepath.Abs("../mcps/testdata/mini-server.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveMCPServer(ctx, work, mcps.ServerConfig{Name: "mini", Transport: mcps.TransportStdio, Command: "node", Args: []string{mini}}, string(mcps.ScopeProject)); err != nil {
		t.Fatal(err)
	}
	steps := []cliStep{
		{"write", cliJSON{"path": "probe.txt", "content": "one\n"}, "probe.txt"},
		{"read", cliJSON{"path": "probe.txt"}, "1:one"},
		{"edit", cliJSON{"path": "probe.txt", "ops": "PUT 1.=1:\n+two"}, "probe.txt"},
		{"glob", cliJSON{"pattern": "*.txt"}, "probe.txt"},
		{"grep", cliJSON{"pattern": "two", "path": "probe.txt"}, "two"},
		{"bash", cliJSON{"command": "echo cli-local"}, "cli-local"},
		{"write", cliJSON{"path": "denied.txt", "content": "must not run"}, "DENY_TEST"},
		{"ask_user", cliJSON{"question": "cancel?"}, "用户手动取消"},
		{"ask_user", cliJSON{"question": "choose?", "options": []string{"yes", "no"}}, "yes"},
		{"todo_write", cliJSON{"todos": []cliJSON{{"id": "1", "content": "sample", "status": "completed"}}}, "1"},
		{"read_skill", cliJSON{"name": "cli-probe"}, "probe-body"},
		{"read_skill", cliJSON{"name": "cli-probe", "path": "references/check.md"}, "probe-resource"},
		{"mcp__mini__echo", cliJSON{"text": "cli-mcp"}, "echo: cli-mcp"},
		{"read_img", cliJSON{"path": "pic.png"}, data},
		{"list_subagents", cliJSON{}, "cli-child"},
		{"run_subagent", cliJSON{"name": "cli-child", "prompt": "child-request"}, "child-done"},
		{"read", cliJSON{}, "1:attachment-value"},
		{"run_command_background", cliJSON{"command": "echo cli-background"}, "id"},
	}
	var mu sync.Mutex
	step := 0
	id := func(n int) string { return fmt.Sprintf("call_lathe_%d", n) }
	controlCalls := 0
	stopStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil || !gjson.ValidBytes(body) || (cx && (r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-local")) || (!cx && (r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "synthetic-local")) {
			t.Errorf("wrong request path or fixture authentication: %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		if bytes.Contains(body, []byte("wait-for-stop")) {
			stopStarted <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(12 * time.Second):
				t.Error("CLI not stopped")
			}
			return
		}
		mu.Lock()
		defer mu.Unlock()
		req := gjson.ParseBytes(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if bytes.Contains(body, []byte("fixture-private")) {
			t.Error("private input sent")
			w.WriteHeader(400)
			return
		}
		if bytes.Contains(body, []byte("control-request")) {
			controlCalls++
			if !bytes.Contains(body, []byte("history-answer")) {
				t.Error("control history missing")
			}
			if controlCalls == 1 {
				prefix := ""
				if !cx {
					prefix = "mcp__lathe__"
				}
				cliSSE(w, cx, modelName, "control1", prefix+"control", `{"command":"status"}`, cliStep{prefix + "tasks", cliJSON{"command": "pending"}, "control2"})
			} else {
				if !strings.Contains(cliOutput(req, cx, "control1"), "runningSessions") || !strings.Contains(cliOutput(req, cx, "control2"), "approvals") {
					t.Error("missing control tool results by id")
				}
				cliSSE(w, cx, modelName, "control3", "", "control-done")
			}
			return
		}
		if !strings.Contains(string(body), "root-request") && strings.Contains(string(body), "child-request") {
			cliSSE(w, cx, req.Get("model").String(), "child", "", "child-done")
			return
		}
		n := step
		step++
		if n > len(steps) {
			if !bytes.Contains(body, []byte("cli-background")) || !bytes.Contains(body, []byte("后台任务通知")) {
				t.Error("missing background continuation")
			}
			cliSSE(w, cx, modelName, id(n), "", "task-done")
			return
		}
		if !bytes.Contains(body, []byte("root-request")) || !bytes.Contains(body, []byte("probe-index")) {
			t.Error("missing prompt or skill index")
		}
		if n == 0 && (bytes.Contains(body, []byte("probe-body")) || bytes.Contains(body, []byte("probe-resource"))) {
			t.Error("eager skill content")
		}
		if n == 0 {
			if bytes.Contains(body, []byte("attachment-value")) {
				t.Error("text attachment was inlined")
			}
			match := regexp.MustCompile(`path=(\.lathe/attachments/[^，\\"\s]+)`).FindSubmatch(body)
			if len(match) != 2 {
				t.Error("attachment path missing")
				w.WriteHeader(400)
				return
			}
			steps[len(steps)-2].args["path"] = string(match[1])
		}
		if n > 0 {
			last := steps[n-1]
			output := cliOutput(req, cx, id(n-1))
			if !strings.Contains(output, last.want) {
				t.Errorf("%s: missing result for %s (%d bytes)", last.name, id(n-1), len(output))
			}
			if !cx && (n == 7 || n == 8) {
				if !req.Get(`messages.#.content|@flatten|#(tool_use_id=="` + id(n-1) + `").is_error`).Bool() {
					t.Error("missing Claude failure flag", id(n-1))
				}
			}
			if n == 2 {
				tag := regexp.MustCompile(`probe\.txt#([0-9A-Fa-f]{4})`).FindStringSubmatch(output)
				if len(tag) != 2 {
					t.Error("missing read tag")
					w.WriteHeader(400)
					return
				}
				steps[n].args["tag"] = tag[1]
			}
		}
		if n == len(steps) {
			cliSSE(w, cx, modelName, id(n), "", "root-done")
			return
		}
		call := steps[n]
		name := call.name
		if !cx {
			name = "mcp__lathe__" + name
		} else if strings.HasPrefix(name, "mcp__") {
			name = fmt.Sprintf("lathe_%x", sha256.Sum256([]byte(name)))[:31]
		}
		found := false
		for _, tool := range req.Get("tools").Array() {
			wire := tool.Get("name").String()
			if wire == name {
				found = true
			}
			switch strings.TrimPrefix(wire, "mcp__lathe__") {
			case "read_attachment", "read_audio", "read_video", "Bash", "Read", "shell", "apply_patch":
				t.Errorf("unexpected tool %q", wire)
			}
		}
		if !found {
			t.Errorf("missing tool %s", name)
			w.WriteHeader(400)
			return
		}
		raw, _ := json.Marshal(call.args)
		cliSSE(w, cx, modelName, id(n), name, string(raw))
	}))
	defer server.Close()
	defer s.Close()
	url := server.URL
	if cx {
		url += "/v1"
	}
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "cli-test", Protocol: protocol, BaseURL: url, APIKey: "synthetic-local", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(ctx, store.Model{ID: "fixture", ProviderID: "p1", Name: modelName, ContextWindow: 200000, Capabilities: config.CapabilityImage})
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateSession(ctx, store.Session{ID: "cli", ProviderID: "p1", ModelID: m.ID, Title: "cli", WorkDir: work, Approval: config.ApprovalSuggest})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "cli-child", ProviderID: "p1", ModelID: m.ID, Instruction: "child system"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetSessionSubAgents(ctx, session.ID, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	queue := make(chan any, 256)
	status := map[string]string{}
	s.emitter = queueHook(func(name string, payload any) {
		switch payload.(type) {
		case events.Approval, events.Ask, events.Tool, events.Done:
			queue <- payload
		}
	})
	s.approver = newApprovalRequester(s.emitter, db)
	s.asker = newSessionAsker(s.emitter, db)
	fileInput := Attachment{Name: "sample.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("attachment-value"))}
	if err := s.Send(ctx, session.ID, "root-request", "", []Attachment{fileInput}); err != nil {
		t.Fatal(err)
	}
	for finished := 0; finished < 2; {
		var payload any
		select {
		case <-ctx.Done():
			_ = s.Stop(session.ID)
			t.Fatal(ctx.Err())
		case payload = <-queue:
		}
		switch v := payload.(type) {
		case events.Approval:
			if err := s.ResolveApproval(ctx, v.RequestID, v.CallID != id(6), false, "DENY_TEST"); err != nil {
				t.Error(err)
			}
		case events.Ask:
			if v.CallID == id(7) {
				if err := s.CancelTool(session.ID, v.CallID); err != nil {
					t.Error(err)
				}
			} else if err := s.ResolveAsk(ctx, v.RequestID, "yes"); err != nil {
				t.Error(err)
			}
		case events.Tool:
			if v.Status != events.ToolStatusRunning {
				if status[v.CallID] != "" {
					t.Errorf("duplicate end event: %s", v.CallID)
				}
				status[v.CallID] = v.Status
				t.Log(v.ToolName, v.Status)
			}
		case events.Done:
			finished++
			if v.Error != "" {
				t.Fatal(v.Error)
			}
		}
	}
	waitIdleSession(t, s, session.ID)
	for n, call := range steps {
		want := events.ToolStatusOK
		if n == 6 {
			want = events.ToolStatusDenied
		}
		if n == 7 {
			want = events.ToolStatusCancelled
		}
		if status[id(n)] != want {
			t.Errorf("%s: %s, want %s", call.name, status[id(n)], want)
		}
	}
	if _, err = os.Stat(filepath.Join(work, "denied.txt")); !os.IsNotExist(err) {
		t.Fatal("denied write reached filesystem")
	}
	if b, err := os.ReadFile(filepath.Join(work, "probe.txt")); err != nil || strings.TrimSpace(string(b)) != "two" {
		t.Fatal("edit not applied")
	}
	if todos, err := s.SessionTodos(ctx, session.ID); err != nil || len(todos) != 1 {
		t.Fatal("missing todo", err)
	}
	if audits, err := s.ListApprovals(ctx, session.ID, 20); err != nil || len(audits) < 4 {
		t.Fatal("missing approval log", err)
	}
	rows, err := s.ListMessages(ctx, session.ID)
	if err != nil || len(rows) < 3 || rows[len(rows)-1].Content != "task-done" || rows[len(rows)-2].Role != store.RoleTask || rows[len(rows)-3].Content != "root-done" {
		t.Fatal("wrong task history", err)
	}
	// Run the control center via a synthetic local config rather than an
	// explicit key. The mock server checks both URL and credentials again.
	dir := t.TempDir()
	file := "settings.json"
	body := `{"env":{"ANTHROPIC_API_KEY":"synthetic-local","ANTHROPIC_BASE_URL":"` + url + `"}}`
	if cx {
		t.Setenv("CODEX_HOME", dir)
		file = "config.toml"
		body = "model_provider=\"test\"\n[model_providers.test]\nbase_url=\"" + url + "\"\nexperimental_bearer_token=\"synthetic-local\"\n"
	} else {
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cli.Check(ctx, cli.Options{Protocol: protocol, Source: config.CLIAuthLocal}); err != nil {
		t.Fatal("synthetic local client check failed", err)
	}
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "cli-test", Protocol: protocol, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthLocal}}); err != nil {
		t.Fatal(err)
	}
	for _, private := range []ControlRequest{{ModelID: m.ID, Text: "fixture-private", Audio: &ControlAudio{}}, {ModelID: m.ID, Text: "fixture-private", Files: []Attachment{{Name: "private"}}}} {
		if _, err := s.ControlChat(ctx, private); err == nil || !strings.Contains(err.Error(), "仅上传一次") {
			t.Fatalf("privacy check: %v", err)
		}
	}
	reply, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, Text: "control-request", History: []ControlTurn{{Question: "history-question", Answer: "history-answer"}}})
	if err != nil || reply.Text != "control-done" || len(reply.Queries) != 2 {
		t.Fatalf("control reply failed: %v (queries %d)", err, len(reply.Queries))
	}
	t.Log("control: two calls in one model response, both returned by ID")
	if err = s.Send(ctx, session.ID, "wait-for-stop", "", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopStarted:
	case <-time.After(12 * time.Second):
		t.Fatal("no model request to stop")
	}
	if err = s.Stop(session.ID); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, session.ID)
}

func cliOutput(r gjson.Result, cx bool, id string) string {
	if cx {
		for _, m := range r.Get("input").Array() {
			if m.Get("type").String() == "function_call_output" && m.Get("call_id").String() == id {
				return m.Get("output").String()
			}
		}
	}
	for _, m := range r.Get("messages").Array() {
		for _, b := range m.Get("content").Array() {
			if b.Get("type").String() == "tool_result" && b.Get("tool_use_id").String() == id {
				return b.Get("content").String()
			}
		}
	}
	return ""
}

func cliSSE(w http.ResponseWriter, cx bool, model, id, name, value string, extra ...cliStep) {
	seq := 0
	emit := func(kind string, fields cliJSON) {
		fields["type"] = kind
		if cx {
			fields["sequence_number"] = seq
			seq++
		}
		raw, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	usage := cliJSON{"input_tokens": 321, "output_tokens": 23, "total_tokens": 344}
	if !cx {
		emit("message_start", cliJSON{"message": cliJSON{"id": "msg_" + id, "type": "message", "role": "assistant", "model": model, "content": []any{}, "usage": usage}})
		start, delta, stop := cliJSON{"type": "text", "text": ""}, cliJSON{"type": "text_delta", "text": value}, "end_turn"
		if name != "" {
			start = cliJSON{"type": "tool_use", "name": name, "id": id, "input": cliJSON{}}
			delta = cliJSON{"type": "input_json_delta", "partial_json": value}
			stop = "tool_use"
		}
		emit("content_block_start", cliJSON{"index": 0, "content_block": start})
		emit("content_block_delta", cliJSON{"index": 0, "delta": delta})
		emit("content_block_stop", cliJSON{"index": 0})
		for i, call := range extra {
			raw, _ := json.Marshal(call.args)
			emit("content_block_start", cliJSON{"index": i + 1, "content_block": cliJSON{"type": "tool_use", "name": call.name, "id": call.want, "input": cliJSON{}}})
			emit("content_block_delta", cliJSON{"index": i + 1, "delta": cliJSON{"type": "input_json_delta", "partial_json": string(raw)}})
			emit("content_block_stop", cliJSON{"index": i + 1})
		}
		emit("message_delta", cliJSON{"delta": cliJSON{"stop_reason": stop, "stop_sequence": nil}, "usage": usage})
		emit("message_stop", cliJSON{})
		return
	}
	if model == "gpt-6.3-astra" {
		usage["input_tokens_details"] = cliJSON{"cached_tokens": 64}
		usage["output_tokens_details"] = cliJSON{"reasoning_tokens": 7}
	}
	response := cliJSON{"id": "resp_" + id, "object": "response", "created_at": time.Now().Unix(), "model": model, "status": "in_progress", "output": []any{}}
	emit("response.created", cliJSON{"response": response})
	item := cliJSON{"type": "message", "role": "assistant", "content": []any{}, "id": "msg_" + id, "status": "in_progress"}
	if name != "" {
		item = cliJSON{"type": "function_call", "name": name, "call_id": id, "arguments": "", "id": "fc_" + id, "status": "in_progress"}
		if model == "gpt-6.3-astra" {
			item["namespace"] = "functions"
		}
	}
	emit("response.output_item.added", cliJSON{"output_index": 0, "item": item})
	if name != "" {
		item["arguments"] = value
		emit("response.function_call_arguments.delta", cliJSON{"output_index": 0, "item_id": item["id"], "delta": value})
		emit("response.function_call_arguments.done", cliJSON{"output_index": 0, "item_id": item["id"], "arguments": value})
	} else {
		part := cliJSON{"type": "output_text", "text": "", "annotations": []any{}}
		emit("response.content_part.added", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "part": part})
		emit("response.output_text.delta", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "delta": value})
		part["text"] = value
		item["content"] = []any{part}
		emit("response.output_text.done", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "text": value})
		emit("response.content_part.done", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "part": part})
	}
	item["status"] = "completed"
	emit("response.output_item.done", cliJSON{"output_index": 0, "item": item})
	items := []cliJSON{item}
	for i, call := range extra {
		raw, _ := json.Marshal(call.args)
		next := cliJSON{"type": "function_call", "name": call.name, "call_id": call.want, "arguments": "", "id": "fc_" + call.want, "status": "in_progress"}
		emit("response.output_item.added", cliJSON{"output_index": i + 1, "item": next})
		next["arguments"], next["status"] = string(raw), "completed"
		emit("response.function_call_arguments.delta", cliJSON{"output_index": i + 1, "item_id": next["id"], "delta": string(raw)})
		emit("response.function_call_arguments.done", cliJSON{"output_index": i + 1, "item_id": next["id"], "arguments": string(raw)})
		emit("response.output_item.done", cliJSON{"output_index": i + 1, "item": next})
		items = append(items, next)
	}
	response["status"], response["output"], response["usage"] = "completed", items, usage
	emit("response.completed", cliJSON{"response": response})
}

// Exercise the desktop send path with the installed app-server. The loopback
// server supplies a search item, not a live web request. Only the Lathe clock
// is invoked, through the regular thread's functions.exec or the isolated API.
func TestLiveCLICodexSearch(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex; set LATHE_TEST_CLI=1")
	}
	for _, web := range []bool{true, false} {
		t.Run(fmt.Sprintf("search=%t", web), func(t *testing.T) { exerciseCodexSearch(t, web) })
	}
}

func exerciseCodexSearch(t *testing.T, web bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s, db, _, _ := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const modelName = "gpt-6.3-astra"
	const id = "codex-search"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-search" || !gjson.ValidBytes(body) {
			t.Error("unexpected endpoint or credentials")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := requests.Add(1)
		req := gjson.ParseBytes(body)
		input := req.Get("input")
		tools := input.Get(`#(type=="additional_tools")#.tools`).Raw
		if req.Get("model").Str != modelName || !strings.Contains(tools, "clock_curr_time") || strings.Contains(tools, "web.run") != web ||
			req.Get("reasoning.effort").Str != "disabled" || req.Get("reasoning.context").Str != "all_turns" ||
			!strings.Contains(input.Raw, "current_time_reminder") || !strings.Contains(input.Raw, "The task deadline is ") {
			t.Errorf("request %d: wrong model, tool set or persistent mode", n)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			if web {
				cliCodexSearchSSE(w, modelName)
			} else {
				cliSSE(w, true, modelName, "time", "clock_curr_time", `{}`)
			}
		case 2:
			out := cliOutput(req, true, "time")
			if web {
				out = input.Get(`#(type=="custom_tool_call_output")#|#(call_id=="time").output`).String()
			}
			if !strings.Contains(out, "current_time") {
				t.Error("missing matching Lathe clock reply")
			}
			cliSSE(w, true, modelName, "done", "", "search-fixture-ok")
		default:
			t.Error("unexpected extra model request")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	defer s.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "search", Protocol: config.ProtocolCodexCLI, BaseURL: server.URL + "/v1", APIKey: "synthetic-search", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(ctx, store.Model{ID: id, ProviderID: "p1", Name: modelName, ContextWindow: 200000, Capabilities: "text,web_search", NativeTools: `{"codex-cli":["web_search"]}`, Reasoning: config.ReasoningPersistent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(ctx, store.Session{ID: id, ProviderID: "p1", ModelID: m.ID, Title: id, WorkDir: t.TempDir(), Approval: config.ApprovalSuggest}); err != nil {
		t.Fatal(err)
	}
	if err := s.SendWithOptions(ctx, id, "synthetic-turn", "", "", nil, TurnOptions{WebSearch: web}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	value, _ := bus.last(events.NameAgentDone)
	done, ok := value.(events.Done)
	if !ok || done.Error != "" || done.Content != "search-fixture-ok" || done.Persistent == nil || done.Persistent.Status != "completed" || requests.Load() != 2 {
		t.Fatalf("Codex search turn: %s, loopback requests=%d", done.Error, requests.Load())
	}
	first, hasSearch := bus.find(events.NameAgentSearch)
	if hasSearch != web || !web && len(done.Searches) != 0 {
		t.Fatal("search observer did not follow the session switch")
	}
	if web {
		start := first.(events.Search).Search
		if start.Status != "running" || len(done.Searches) != 1 || done.Searches[0].ID != start.ID || done.Searches[0].Status != "ok" || len(done.Searches[0].Steps) != 1 || done.Searches[0].Steps[0].Query != "fixture-only" {
			t.Fatal("missing or unpaired native search card")
		}
	}
	totals, err := db.UsageTotals(ctx, id)
	if err != nil || totals.PromptTokens != 642 || totals.CompletionTokens != 46 || totals.CachedTokens != 128 {
		t.Fatal("unexpected usage across clock handoff", err)
	}
}

func cliCodexSearchSSE(w http.ResponseWriter, modelName string) {
	seq := 0
	emit := func(kind string, fields cliJSON) {
		fields["type"], fields["sequence_number"] = kind, seq
		seq++
		raw, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	response := cliJSON{"id": "resp_search", "object": "response", "model": modelName, "created_at": time.Now().Unix(), "status": "in_progress", "output": []any{}}
	emit("response.created", cliJSON{"response": response})
	search := cliJSON{"type": "web_search_call", "id": "ws_fixture", "status": "in_progress"}
	emit("response.output_item.added", cliJSON{"output_index": 0, "item": search})
	search["status"], search["action"] = "completed", cliJSON{"type": "search", "query": "fixture-only"}
	emit("response.output_item.done", cliJSON{"output_index": 0, "item": search})
	clock := cliJSON{"type": "custom_tool_call", "namespace": "functions", "name": "exec", "id": "ctc_time", "call_id": "time", "input": "", "status": "in_progress"}
	emit("response.output_item.added", cliJSON{"output_index": 1, "item": clock})
	clock["status"], clock["input"] = "completed", `text(JSON.stringify(await tools.clock_curr_time({})))`
	emit("response.output_item.done", cliJSON{"output_index": 1, "item": clock})
	response["status"], response["output"] = "completed", []cliJSON{search, clock}
	response["usage"] = cliJSON{"input_tokens": 321, "output_tokens": 23, "total_tokens": 344, "input_tokens_details": cliJSON{"cached_tokens": 64}, "output_tokens_details": cliJSON{"reasoning_tokens": 7}}
	emit("response.completed", cliJSON{"response": response})
}

// TestLiveCLICodexAdvanced verifies the actual Responses payload emitted by the
// installed app-server, not just the arguments sent to turn/start.
func TestLiveCLICodexAdvanced(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex; set LATHE_TEST_CLI=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	s, db, _, _ := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const modelName = "gpt-6.3-astra"
	const wav = "UklGRiYAAABXQVZFZm10IBAAAAABAAEAQB8AAIA+AAACABAAZGF0YQIAAAAAAA=="
	const id = "codex-advanced"
	var requests atomic.Int32
	forbidden := regexp.MustCompile(`"(?:type|name)"\s*:\s*"(?:web_search[^" ]*|read_url|read_attachment|read_video|shell|apply_patch)"`)
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-advanced" || !gjson.ValidBytes(body) {
			t.Error("unexpected model endpoint or request")
			w.WriteHeader(400)
			return
		}
		n := requests.Add(1)
		req := gjson.ParseBytes(body)
		tools := req.Get("tools").Raw
		for _, input := range req.Get("input").Array() {
			if input.Get("type").Str == "additional_tools" {
				tools += input.Raw
			}
		}
		if req.Get("model").Str != modelName || forbidden.MatchString(tools) {
			t.Errorf("request %d: wrong model or unapproved tools", n)
		}
		clock := strings.Contains(tools, `"clock_curr_time"`) && strings.Contains(tools, `"clock_sleep"`)
		audio := strings.Contains(tools, `"read_audio"`)
		text := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 5 {
			if req.Get("reasoning.effort").Str != "max" || clock || strings.Contains(text, "The task deadline is ") || strings.Contains(text, wav) {
				t.Error("max was downgraded or inherited persistent state/media")
			}
			cliSSE(w, true, modelName, "max", "", "max-ok")
			return
		}
		if n >= 7 && n <= 9 {
			if clock || audio || strings.Contains(text, "The task deadline is ") || req.Get("reasoning.context").Str != "all_turns" || req.Get("reasoning.effort").Str != "disabled" {
				t.Errorf("independent request %d inherited a clock or lost its native effort", n)
			}
			cliSSE(w, true, modelName, "independent", "", "independent-ok")
			return
		}
		if !clock || req.Get("reasoning.effort").Str != "disabled" || req.Get("reasoning.context").Str != "all_turns" || !strings.Contains(text, "current_time_reminder") || !strings.Contains(text, "The task deadline is ") {
			t.Errorf("request %d: missing native persistent mode, tools or budget (clock=%v)", n, clock)
		}
		switch n {
		case 1:
			q, _, _, _ := s.RunSnapshot(id)
			c := q.Persistent
			if !audio || c == nil || c.Status != "running" || strings.Contains(text, wav) || strings.Count(text, "The task deadline is ") != 1 {
				t.Errorf("initial clock or audio declaration invalid (audio=%v)", audio)
				w.WriteHeader(400)
				return
			}
			// Advance only this test clock so renewal is distinguishable at second resolution.
			s.mu.Lock()
			s.clocks[id].now = func() time.Time { return time.Now().Add(time.Minute) }
			s.mu.Unlock()
			if err := s.RenewPersistentReasoning(id, c.RunID, c.Deadline); err != nil {
				t.Error(err)
			}
			cliSSE(w, true, modelName, "time", "clock_curr_time", `{}`)
		case 2:
			q, _, _, _ := s.RunSnapshot(id)
			if q.Persistent == nil || q.Persistent.Reason != "manual" || q.Persistent.Status != "running" {
				t.Error("tool resume lost the active budget")
				w.WriteHeader(400)
				return
			}
			when, _ := time.Parse(time.RFC3339Nano, q.Persistent.Deadline)
			deadline := when.UTC().Format(provider.UTCClockFormat)
			out := cliOutput(req, true, "time")
			if !strings.Contains(out, "current_time") || !strings.Contains(out, deadline) {
				t.Error("missing clock tool reply or refreshed deadline")
			}
			cliSSE(w, true, modelName, "audio", "read_audio", `{"path":"tone.wav"}`)
		case 3:
			out := cliOutput(req, true, "audio")
			if !strings.Contains(out, "data:audio/wav;base64,"+wav) || strings.Contains(out, "The task deadline is ") {
				t.Error("WAV missing from matching tool reply or unchanged budget repeated")
			}
			cliSSE(w, true, modelName, "sleep", "clock_sleep", `{"duration_ms":1}`)
		case 4:
			if !strings.Contains(cliOutput(req, true, "sleep"), "Sleep completed.") {
				t.Error("missing sleep result")
			}
			cliSSE(w, true, modelName, "done", "", "persistent-ok")
		case 6:
			if audio || strings.Contains(text, wav) || strings.Contains(text, controlRunID) {
				t.Error("control exposed private inputs or run ID")
			}
			cliSSE(w, true, modelName, "control", "", "control-ok")
		case 10:
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(12 * time.Second):
				t.Error("Codex did not interrupt the request")
			}
		default:
			t.Errorf("unexpected model request %d", n)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	defer s.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "advanced", Protocol: config.ProtocolCodexCLI, BaseURL: server.URL + "/v1", APIKey: "synthetic-advanced", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: id, ProviderID: "p1", Name: modelName, ContextWindow: 200000, Capabilities: "text,image,audio", Reasoning: config.ReasoningPersistent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(ctx, store.Session{ID: id, ProviderID: "p1", ModelID: model.ID, Title: id, WorkDir: t.TempDir(), Approval: config.ApprovalSuggest}); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, id, "test-budget", "", []Attachment{{Name: "tone.wav", MimeType: "audio/wav", Base64Data: wav}}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	value, _ := bus.last(events.NameAgentDone)
	done, ok := value.(events.Done)
	if !ok || done.Error != "" || done.Content != "persistent-ok" || done.Persistent == nil || done.Persistent.Status != "completed" || done.Persistent.Reason != "manual" {
		t.Fatalf("persistent execution: %s, requests=%d, state=%+v", done.Error, requests.Load(), done.Persistent)
	}
	// Four real client requests against the loopback fixture. Usage is
	// cumulative across tools; the last completed request sets the window.
	totals, err := db.UsageTotals(ctx, id)
	if err != nil || totals.PromptTokens != 4*321 || totals.CompletionTokens != 4*23 || totals.CachedTokens != 4*64 {
		t.Fatalf("Codex usage over tool steps: input=%d output=%d cached=%d error=%v", totals.PromptTokens, totals.CompletionTokens, totals.CachedTokens, err)
	}
	rows, err := s.ListMessages(ctx, id)
	if err != nil || len(rows) == 0 {
		t.Fatal("missing assistant history", err)
	}
	if anchor := rows[len(rows)-1].ContextTokens; anchor == nil || *anchor != 344 {
		t.Fatal("last request context was not 344 tokens")
	}
	if err := s.Send(ctx, id, "test-max", config.ReasoningMax, nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	value, _ = bus.last(events.NameAgentDone)
	if done := value.(events.Done); done.Error != "" || done.Content != "max-ok" || done.Persistent != nil {
		t.Fatalf("max: %s", done.Error)
	}
	control, err := s.ControlChat(ctx, ControlRequest{ModelID: model.ID, Text: "test-control", RunID: controlRunID})
	if err != nil || control.Text != "control-ok" || s.StopControlReasoning(controlRunID) == nil {
		t.Fatalf("control: %v", err)
	}
	for _, purpose := range []string{"summary", "subagent", "polish"} {
		creds, _, err := s.credentials(ctx, model.ProviderID, model.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		// This unstarted clock would fail Begin if it reached the child client.
		creds.Clock = newReasoningClock(s, id)
		creds.SetNativeTools(config.NativeSearch)
		cm, err := s.newSessionModel(ctx, creds, id, purpose)
		if err != nil {
			t.Fatal(err)
		}
		out, err := cm.Generate(ctx, []*schema.Message{schema.UserMessage("test-" + purpose)})
		provider.CloseModel(cm)
		if err != nil || out == nil || out.Content != "independent-ok" {
			t.Fatalf("%s: %v", purpose, err)
		}
	}
	if err := s.Send(ctx, id, "test-stop", config.ReasoningPersistent, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		t.Fatal("stop test request did not start")
	}
	q, _, _, _ := s.RunSnapshot(id)
	if q.Persistent == nil || s.StopPersistentReasoning(id, q.Persistent.RunID) != nil {
		t.Fatal("stop failed")
	}
	waitIdleSession(t, s, id)
	q, _, _, _ = s.RunSnapshot(id)
	if q.Persistent == nil || q.Persistent.Status != "stopped" || requests.Load() != 10 {
		t.Fatal("unexpected cancellation state or extra requests")
	}
}

// A real app-server can strip HTTP status or return JSON encoded inside
// TurnError.message. Exercise the whole path through the ADK and request log.
func TestLiveCLICodexFailureLog(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex; set LATHE_TEST_CLI=1")
	}
	t.Setenv("OPENAI_API_KEY", "unrelated-parent-key")
	for _, tc := range []struct {
		status     int
		code, hint string
	}{
		{400, "unsupported_parameter", "reasoning.effort"},
		{401, "http_401", "鉴权"},
		{403, "http_403", "权限"},
		{404, "http_404", "Base URL"},
		{429, "http_429", "限流"},
		{500, "codex_internalServerError", "上游服务"},
		{200, "stream_disconnected", "断开"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
				if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-codex-key" || gjson.GetBytes(body, "model").Str != "gpt-6.1-sol" {
					t.Error("incorrect path, credential or selected model")
					w.WriteHeader(400)
					return
				}
				if tc.status == 200 {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_t\",\"status\":\"in_progress\"}}\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Request-Id", "req_1234abcdef")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"Unsupported parameter: 'reasoning.effort'. secret-response pending question Bearer synthetic-codex-key"}}`)
			}))
			defer server.Close()
			s, db, _, _ := newTestService(t)
			defer s.Close()
			bus := newEventBus()
			s.emitter = bus
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "failure", Protocol: config.ProtocolCodexCLI, BaseURL: server.URL + "/v1/", APIKey: "synthetic-codex-key", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
				t.Fatal(err)
			}
			m, err := db.CreateModel(ctx, store.Model{ID: "codex-errors", ProviderID: "p1", Name: "gpt-6.1-sol", ContextWindow: 200000, Capabilities: "text"})
			if err != nil {
				t.Fatal(err)
			}
			session, err := db.CreateSession(ctx, store.Session{ID: "error-test", Title: "error-test", ProviderID: "p1", ModelID: m.ID, WorkDir: t.TempDir(), Approval: config.ApprovalSuggest})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Send(ctx, session.ID, "pending question", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, session.ID)
			value, _ := bus.last(events.NameAgentDone)
			done, ok := value.(events.Done)
			if !ok || done.Stopped || !strings.Contains(done.Error, tc.hint) || calls.Load() != 1 {
				t.Fatalf("visible error=%q calls=%d", done.Error, calls.Load())
			}
			entries := requestLogEntries(t, s)
			var finishes int
			for _, entry := range entries {
				if entry.Phase != "finish" {
					continue
				}
				finishes++
				d := entry.ErrorDetail
				if entry.Err != tc.code || entry.Protocol != config.ProtocolCodexCLI || d == nil || d.Event != "error" || !strings.Contains(d.Message, tc.hint) {
					t.Fatalf("wrong log code %q detail=%+v", entry.Err, d)
				}
				if tc.status == 400 && (d.Param != "reasoning.effort" || d.Type != "invalid_request_error") {
					t.Fatal("lost nested provider rejection")
				}
				if (tc.status == 401 || tc.status == 403 || tc.status == 404 || tc.status == 429) && (d.Status != tc.status || d.RequestID != "req_1234abcdef") {
					t.Fatalf("lost HTTP diagnostics: %+v", d)
				}
			}
			if finishes != 1 {
				t.Fatalf("got %d finish logs", finishes)
			}
			data, _ := json.Marshal(entries)
			for _, private := range []string{"synthetic-codex-key", "secret-response", "pending question", "unrelated-parent-key", server.URL} {
				if strings.Contains(string(data)+done.Error, private) {
					t.Fatal("private field reached public error or request log")
				}
			}
			if tc.status == 401 {
				_, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, Text: "private-control"})
				if err == nil || !strings.Contains(err.Error(), "鉴权") || strings.Contains(err.Error(), "secret-response") || calls.Load() != 2 {
					t.Fatalf("control failure: %v", err)
				}
			}
		})
	}
}

func TestLiveCLICodexReconnectAndCancel(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex; set LATHE_TEST_CLI=1")
	}
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	creds := provider.Credentials{ProviderName: "isolated", Protocol: config.ProtocolCodexCLI, ModelName: "gpt-6.1-sol", BaseURL: server.URL + "/v1", APIKey: "synthetic-test", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}
	cm, err := provider.NewChatModel(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	defer provider.CloseModel(cm)
	s, _, _, _ := newTestService(t)
	defer s.Close()
	var trace requestTrace
	trace.Kind, trace.Detail = "run", "chat"
	policy := provider.RetryPolicy{Max: 3}
	s.trackRequests(&policy, &trace, "p1", creds)
	logRetry := policy.OnCodexRetry
	policy.OnCodexRetry = func(err error) { logRetry(err); cancel() }
	cm, err = provider.WithRetry(cm, policy).WithTools([]*schema.ToolInfo{{Name: "test_tool"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cm.Generate(ctx, []*schema.Message{schema.UserMessage("pending question")})
	if err != context.Canceled {
		t.Fatalf("user stop: %v", err)
	}
	entries := requestLogEntries(t, s)
	if len(entries) != 2 || entries[1].Phase != "retry" || entries[1].Err != "connection_failed" || entries[0].RequestID != entries[1].RequestID {
		t.Fatalf("reconnect: %+v", entries)
	}
}
