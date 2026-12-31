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

// A real native sleep is not a Lathe dynamic tool. Release the background
// command only after the CLI has started sleeping; never race a fixed delay.
func TestLiveCodexTaskSleep(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI; set LATHE_TEST_CLI=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const model = "gpt-6.3-astra"
	command, err := json.Marshal(cliJSON{"command": gatedCommand()})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(body) {
			t.Error("unexpected request to offline gateway")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			cliSSE(w, true, model, "launch", "run_command_background", string(command))
		case 2:
			if !strings.Contains(cliOutput(gjson.ParseBytes(body), true, "launch"), "任务 id") {
				t.Error("background tool did not start")
			}
			cliSSE(w, true, model, "pause", "clock.sleep", `{"duration_ms":60000}`)
		case 3:
			input := gjson.GetBytes(body, "input").Raw
			if !strings.Contains(input, "Sleep interrupted by new input.") || strings.Count(input, "[后台任务通知") != 1 ||
				strings.Count(input, "gated-report") != 1 {
				t.Error("sleep returned without exactly one background result")
			}
			cliSSE(w, true, model, "finish", "", "received")
		default:
			t.Error("unexpected follow-up request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s, db, _, _ := newTestService(t)
	defer s.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "offline", Protocol: config.ProtocolCodexCLI,
		BaseURL: server.URL + "/v1", APIKey: "synthetic-local", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(ctx, store.Model{ID: "clock", Name: model, ProviderID: "p1", ContextWindow: 200000})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	session, err := db.CreateSession(ctx, store.Session{ID: "sleep", ProviderID: "p1", ModelID: m.ID, WorkDir: work,
		Title: "sleep", Reasoning: config.ReasoningPersistent, Approval: config.ApprovalSuggest})
	if err != nil {
		t.Fatal(err)
	}
	queue := make(chan any, 64)
	s.emitter = queueHook(func(_ string, v any) {
		switch v.(type) {
		case events.Tool, events.Task, events.Approval, events.Done:
			queue <- v
		}
	})
	s.approver = newApprovalRequester(s.emitter, db)
	if err := s.Send(ctx, session.ID, "task-sleep", config.ReasoningPersistent, nil); err != nil {
		t.Fatal(err)
	}
	var started time.Time
	var notices int
	for {
		select {
		case <-ctx.Done():
			_ = s.Stop(session.ID)
			t.Fatal(ctx.Err())
		case event := <-queue:
			switch v := event.(type) {
			case events.Approval:
				if v.ToolName != "run_command_background" || v.CallID != "launch" {
					t.Fatal("unexpected approval")
				}
				if err := s.ResolveApproval(ctx, v.RequestID, true, false, ""); err != nil {
					t.Fatal(err)
				}
			case events.Tool:
				if v.ToolName != "codex_wait" {
					continue
				}
				if v.Status == events.ToolStatusRunning {
					started = time.Now()
					if err := os.WriteFile(filepath.Join(work, "release"), []byte("gated-report"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					t.Logf("native sleep: %s in %v", v.Status, time.Since(started))
				}
			case events.Task:
				if v.InTurnSeq == 0 || v.SessionID != session.ID || !strings.Contains(v.Content, "gated-report") {
					t.Fatal("background notification not delivered to the original turn")
				}
				notices++
			case events.Done:
				if v.Error != "" || v.Stopped || v.More || v.TaskTurn || notices != 1 || v.Content != "received" || requests.Load() != 3 {
					t.Fatalf("wrong outcome: error=%q more=%v notices=%d requests=%d", v.Error, v.More, notices, requests.Load())
				}
				waitIdleSession(t, s, session.ID)
				rows, err := db.ListMessages(ctx, session.ID)
				if err != nil || len(rows) != 5 || rows[3].Role != store.RoleTaskResult || rows[4].Content != "received" {
					t.Fatalf("unexpected history: rows=%d err=%v", len(rows), err)
				}
				return
			}
		}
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
	if cx {
		// Native tools execute inside the CLI and have no host call IDs. Keep
		// the host cancellation, question, MCP, subagent and background probes.
		steps = []cliStep{steps[7], steps[8], steps[12], steps[14], steps[15], steps[17]}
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
			if n != len(steps)+1 || !bytes.Contains(body, []byte("cli-background")) || bytes.Count(body, []byte("[后台任务通知")) != 1 {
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
			if !cx {
				steps[len(steps)-2].args["path"] = string(match[1])
			}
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
			if !cx && n == 2 {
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
			if cx && bytes.Contains(body, []byte("[后台任务通知")) {
				if bytes.Count(body, []byte("[后台任务通知")) != 1 {
					t.Error("repeated in-turn notification")
				}
				cliSSE(w, cx, modelName, id(n), "", "task-done")
				return
			}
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
			if cx {
				switch wire {
				case "read", "write", "edit", "glob", "grep", "bash", "todo_write", "skill_list", "read_skill", "read_img", "read_audio", "read_video", "request_user_input", "spawn_agent", "image_generation":
					t.Errorf("unexpected duplicate tool %q", wire)
				}
				continue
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
		case events.Approval, events.Ask, events.Tool, events.Task, events.Done:
			queue <- payload
		}
	})
	s.approver = newApprovalRequester(s.emitter, db)
	s.asker = newSessionAsker(s.emitter, db)
	fileInput := Attachment{Name: "sample.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("attachment-value"))}
	if err := s.Send(ctx, session.ID, "root-request", "", []Attachment{fileInput}); err != nil {
		t.Fatal(err)
	}
	// A fast command may complete before the native turn closes. Only a
	// genuine handoff should create a second turn.
	wantTurns, notices := 2, 0
	for finished := 0; finished < wantTurns; {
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
			if (!cx && v.CallID == id(7)) || (cx && v.CallID == id(0)) {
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
		case events.Task:
			notices++
			if cx && v.InTurnSeq != 0 {
				wantTurns = 1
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
		if (!cx && n == 7) || (cx && n == 0) {
			want = events.ToolStatusCancelled
		}
		if status[id(n)] != want {
			t.Errorf("%s: %s, want %s", call.name, status[id(n)], want)
		}
	}
	if _, err = os.Stat(filepath.Join(work, "denied.txt")); !os.IsNotExist(err) {
		t.Fatal("denied write reached filesystem")
	}
	if !cx {
		if b, err := os.ReadFile(filepath.Join(work, "probe.txt")); err != nil || strings.TrimSpace(string(b)) != "two" {
			t.Fatal("edit not applied")
		}
		if todos, err := s.SessionTodos(ctx, session.ID); err != nil || len(todos) != 1 {
			t.Fatal("missing todo", err)
		}
	}
	minAudits := 4
	if cx {
		minAudits = 1
	}
	if audits, err := s.ListApprovals(ctx, session.ID, 20); err != nil || len(audits) < minAudits {
		t.Fatal("missing approval log", err)
	}
	rows, err := s.ListMessages(ctx, session.ID)
	if err != nil || notices != 1 || len(rows) < 3 || !strings.HasSuffix(rows[len(rows)-1].Content, "task-done") {
		t.Fatal("wrong task history", err)
	}
	if wantTurns == 1 {
		if rows[len(rows)-2].Role != store.RoleTaskResult {
			t.Fatal("missing in-turn result")
		}
	} else if rows[len(rows)-2].Role != store.RoleTask || rows[len(rows)-3].Content != "root-done" {
		t.Fatal("missing task handoff")
	}
	// Run the control center via a synthetic local config rather than an
	// explicit key. The mock server checks both URL and credentials again.
	dir := t.TempDir()
	file := "settings.json"
	body := `{"env":{"ANTHROPIC_API_KEY":"synthetic-local","ANTHROPIC_BASE_URL":"` + url + `"}}`
	if cx {
		t.Setenv("CODEX_HOME", dir)
		file = "config.toml"
		body = "model_provider=\"test\"\n[model_providers.test]\nbase_url=\"" + url + "\"\napi_key=\"synthetic-local\"\n"
	} else {
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
		t.Fatal(err)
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
	response := cliJSON{"id": "resp_" + id, "object": "response", "created_at": time.Now().Unix(), "model": model, "status": "in_progress", "output": []any{}}
	emit("response.created", cliJSON{"response": response})
	item := cliJSON{"type": "message", "role": "assistant", "content": []any{}, "id": "msg_" + id, "status": "in_progress"}
	if name != "" {
		item = cliJSON{"type": "function_call", "name": name, "call_id": id, "arguments": "", "id": "fc_" + id, "status": "in_progress"}
		if name == "clock.sleep" {
			item["name"], item["namespace"] = "sleep", "clock"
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
