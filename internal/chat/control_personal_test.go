package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/generation"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestPersonalModelRecall(t *testing.T) {
	var requests atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := string(raw)
		if strings.Contains(body, "dangerous-test-secret") || !strings.Contains(body, "session_append") || !strings.Contains(body, "session_enqueue") {
			t.Error("invalid tools or leaked secret")
		}
		w.Header().Set("Content-Type", "application/json")
		switch requests.Add(1) {
		case 1:
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"l","type":"function","function":{"name":"session_list","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		case 2:
			if !strings.Contains(body, "测试") {
				t.Error("session list not returned")
			}
		case 3:
			if !strings.Contains(body, "偏好蓝色") || !strings.Contains(body, "历史执行回执") || !strings.Contains(body, "早期锚点") {
				t.Error("context lost across model")
			}
			if gjson.Get(body, `tools.#(function.name=="bash")`).Exists() {
				t.Error("desktop tool exposed in web")
			}
		case 4:
			if !strings.Contains(body, "我偏好蓝色") || strings.Contains(body, "早期锚点") || strings.Contains(body, "历史执行回执") {
				t.Error("new conversation must keep preferences, not old turns or receipts")
			}
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"收到"},"finish_reason":"stop"}]}`)
	})
	ctx := t.Context()
	for i := range 12 {
		id := fmt.Sprint(i)
		if _, err := s.store.BeginControl(ctx, id, "早期锚点"+id); err != nil {
			t.Fatal(err)
		}
		if err := s.store.FinishControl(ctx, id, "ok", "ok", "锚点"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DesktopControl(ctx, ControlRequest{Personal: true, ModelID: "m1", Text: "我偏好蓝色"}); err != nil {
		t.Fatal(err)
	}
	if items, err := s.ControlMemories(ctx); err != nil || len(items) != 1 || items[0].Content != "我偏好蓝色" {
		t.Fatal(items, err)
	}
	if _, err := s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: "m-sum", Text: "刚才做了什么"}); err != nil {
		t.Fatal(err)
	}
	records, err := s.ControlHistory(ctx, 0)
	if err != nil || len(records) != 14 || len(records[12].Receipts) != 1 || requests.Load() != 3 {
		t.Fatal(err, len(records), requests.Load())
	}
	if rows, e := s.ListMessages(ctx, id); e != nil || len(rows) != 0 {
		t.Fatal("project history changed", e)
	}
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DesktopControl(ctx, ControlRequest{Personal: true, ModelID: "m1", Text: "我的偏好是什么"}); err != nil || requests.Load() != 4 {
		t.Fatal(err, requests.Load())
	}
	if controlSafe("password=dangerous-test-secret") != "[已隐藏]" {
		t.Fatal("unsafe memory")
	}
}

func TestPersonalToolDispatch(t *testing.T) {
	s, st, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, st, model).ID
	ctx := t.Context()
	seq, err := st.BeginControl(ctx, "owner", "记住按模块测试")
	if err != nil {
		t.Fatal(err)
	}
	turn := controlDispatch{service: s, progress: &controlProgress{}, personal: &personalTurn{id: "owner", seq: seq, question: "记住按模块测试", manualTexts: []string{"记住按模块测试"}, mutations: map[string]bool{}}}
	if _, err = turn.setupTools(ctx, provider.Credentials{Protocol: config.ProtocolOpenAIChat}, "text"); err != nil {
		t.Fatal(err)
	}
	call := func(cid, name, raw string) string {
		t.Helper()
		out, err := turn.dispatch(ctx, []schema.ToolCall{menuTool(cid, name, raw)})
		if err != nil || len(out) != 1 {
			t.Fatal(err, out)
		}
		return out[0].Content
	}
	arg := `{"action":"save","topic":"验证","text":"按模块测试","scope":"personal","kind":"procedure"}`
	if v := call("1", "control_memory", arg); !strings.Contains(v, "按模块测试") {
		t.Fatal(v)
	}
	if v := call("2", "control_memory", arg); !strings.Contains(v, "未重复执行") {
		t.Fatal(v)
	}
	if v := call("3", "control_memory", `{"action":"search","query":"模块"}`); !strings.Contains(v, "验证") {
		t.Fatal(v)
	}
	if v := call("4", "session_list", `{"query":"测试","status":"idle"}`); !strings.Contains(v, id) {
		t.Fatal(v)
	}
	if v := call("5", "control_admin", `{"domain":"prompts","action":"create","data":"{\"name\":\"测试模板\",\"content\":\"中文\"}"}`); !strings.Contains(v, "测试模板") {
		t.Fatal(v)
	}
	if v := call("6", "control_admin", `{"domain":"providers","action":"list"}`); strings.Contains(v, "test-key") || !strings.Contains(v, "p1") {
		t.Fatal(v)
	}
	if v := call("7", "control_memory", `{"action":"save","topic":"推测","text":"其他会话的工具输出","scope":"personal","kind":"fact"}`); !strings.Contains(v, "原话") {
		t.Fatal(v)
	}
	if err := s.controlInteraction(ctx, "session_answer", controlArgs{SessionID: id, RequestID: "missing", Action: "answer", Text: "no"}); err == nil {
		t.Fatal("unknown ask accepted")
	}
}

func TestPersonalInteractionTargets(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	one := newSession(t, db, model).ID
	two, err := db.CreateSession(ctx, store.Session{ID: "s2", ProviderID: "p1", ModelID: model, Title: "另一会话"})
	if err != nil {
		t.Fatal(err)
	}
	d := controlDispatch{service: s}
	asks := []store.SessionAsk{{RequestID: "ask-a", Multiple: true}, {RequestID: "ask-b"}}
	if err := db.SaveSessionAsks(ctx, one, asks); err != nil {
		t.Fatal(err)
	}
	a := controlArgs{SessionID: two.ID, RequestID: "ask-a", Action: "answer", Text: `["A"]`}
	if _, err := d.executePersonal(ctx, "session_answer", a); err == nil {
		t.Fatal("accepted a question from a different session")
	}
	a.SessionID = one
	if _, err := d.executePersonal(ctx, "session_answer", a); err != nil {
		t.Fatal(err)
	}
	if _, err := d.executePersonal(ctx, "session_answer", a); err == nil {
		t.Fatal("answered twice")
	}
	if left := s.PendingInteractions(one).Asks; len(left) != 1 || left[0].RequestID != "ask-b" {
		t.Fatal("unrelated question changed")
	}

	result := make(chan error, 1)
	go func() {
		got, err := s.approver.request(ctx, two.ID, config.ApprovalSuggest, agent.ApprovalRequest{ToolName: "bash", Policy: agent.PolicyExec})
		if err == nil && !got.Approved {
			err = errors.New("approval was not delivered")
		}
		result <- err
	}()
	request := waitForApproval(t, s.approver)
	a = controlArgs{SessionID: one, RequestID: request, Action: "approve"}
	if _, err := d.executePersonal(ctx, "session_approve", a); err == nil {
		t.Fatal("approved a request from a different session")
	}
	a.SessionID = two.ID
	if _, err := d.executePersonal(ctx, "session_approve", a); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPersonalCancelTargetsOneCall(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	id := newSession(t, db, model).ID
	run, err := s.claimRunWithOptions(ctx, id, &TurnOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, ctx)
	active := s.sessions[id]
	var first, second bool
	defer active.cancels.Register("a", func() { first = true })()
	defer active.cancels.Register("b", func() { second = true })()
	d := controlDispatch{service: s}
	a := controlArgs{SessionID: id, Kind: "tool", RunID: active.target.RunID + 1, CallID: "a"}
	if _, err := d.executePersonal(ctx, "session_cancel", a); err == nil || first || second {
		t.Fatal("accepted stale call")
	}
	a.RunID = active.target.RunID
	if _, err := d.executePersonal(ctx, "session_cancel", a); err != nil || !first || second || run.Err() != nil {
		t.Fatal("wrong cancellation scope", err)
	}
}

func TestPersonalSendModesAndPause(t *testing.T) {
	ctx := t.Context()
	for _, name := range []string{"session_append", "session_enqueue"} {
		t.Run(name, func(t *testing.T) {
			s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
				writeContextAnswer(w, config.ProtocolOpenAIChat, "完成", 10)
			})
			d := controlDispatch{service: s}
			v, err := d.executePersonal(ctx, name, controlArgs{SessionID: id, Text: "开始"})
			if err != nil || v.(controlDelivery).Delivery != "started" {
				t.Fatal(v, err)
			}
			until := time.Now().Add(5 * time.Second)
			for s.IsRunning(id) && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			if s.IsRunning(id) {
				t.Fatal("not released")
			}
			if _, err := s.claimRunWithOptions(ctx, id, &TurnOptions{}, nil); err != nil {
				t.Fatal(err)
			}
			v, err = d.executePersonal(ctx, name, controlArgs{SessionID: id, Text: "后续"})
			if err != nil {
				t.Fatal(err)
			}
			r := v.(controlDelivery)
			if (r.Delivery == "appended") != (name == "session_append") || len(s.QueuedMessages(id)) != 1 {
				t.Fatal(r)
			}
			if _, err = s.stopWhole(ctx, id, 0); err != nil {
				t.Fatal(err)
			}
			s.finishRun(id, ctx)
			if s.IsRunning(id) || len(s.QueuedMessages(id)) != 1 {
				t.Fatal("unexpected handoff")
			}
			if _, err := s.claimRunWithOptions(ctx, id, &TurnOptions{}, nil); err == nil {
				t.Fatal("paused session accepted replay")
			}
			if _, err := s.claimRunWithOptions(ctx, id, nil, &events.Compacting{}); err == nil {
				t.Fatal("paused session accepted compact")
			}
			if _, err = d.executePersonal(ctx, name, controlArgs{SessionID: id, Text: "不应投递"}); err == nil {
				t.Fatal("resumed implicitly")
			}
			if err = s.resumeWhole(ctx, id); err != nil {
				t.Fatal(err)
			}
			until = time.Now().Add(5 * time.Second)
			for s.IsRunning(id) && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			rows, err := s.ListMessages(ctx, id)
			if err != nil || len(rows) != 4 || rows[2].Content != "后续" {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestPersonalSessionEvents(t *testing.T) {
	s, st, _, model := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	id := newSession(t, st, model).ID
	head, err := st.AppendMessage(ctx, store.Message{ID: "user-head", SessionID: id, Role: "user", Content: "问题"})
	if err != nil {
		t.Fatal(err)
	}
	s.emitter.Emit(events.NameAgentTool, events.Tool{SessionID: id, UserSeq: head.Seq, CallID: "tool-1", ToolName: "read", Status: "running", Arguments: "secret-value"})
	if err = st.SaveCodexCards(ctx, head, []events.Tool{{SessionID: id, UserSeq: head.Seq, ToolName: "codex_command", CallID: "codex:t1:native-1", Status: "ok", Content: "password=fixture-unsafe"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.AppendMessage(ctx, store.Message{ID: "call", SessionID: id, Role: "assistant", ToolCalls: []store.ToolCall{{ID: "tool-1", Name: "read", Arguments: `{"headers":{"Authorization":"Bearer fixture-unsafe"},"safe":"ok"}`}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.AppendMessage(ctx, store.Message{ID: "task-head", SessionID: id, Role: store.RoleTask, Content: "后台结果"}); err != nil {
		t.Fatal(err)
	}
	s.timeline.heads.Store(id, head.Seq+2)
	s.emitter.Emit(events.NameAgentCommand, events.Command{SessionID: id, OriginID: head.ID, ID: "cmd-origin", Status: "success", Output: "fixture-unsafe"})
	s.emitter.Emit(events.NameAgentSubagent, events.Subagent{SessionID: id, OriginID: head.ID, ID: "sub-origin", Status: "failed", Prompt: "fixture-unsafe"})
	s.emitter.Emit(events.NameAgentCommand, events.Command{SessionID: id, OriginID: "wrong", ID: "cmd-wrong", Status: "success"})
	lines, err := s.sessionJSONL(ctx, controlArgs{SessionID: id, Turns: 1})
	if err != nil || !strings.Contains(lines, "tool-1") || strings.Contains(lines, "secret-value") || !strings.Contains(lines, "后台结果") {
		t.Fatal(lines, err)
	}
	if strings.Contains(lines, "fixture-unsafe") || strings.Contains(lines, "cmd-wrong") || !strings.Contains(lines, "cmd-origin") || !strings.Contains(lines, "sub-origin") || !strings.Contains(lines, "native-1") {
		t.Fatal(lines)
	}
	for _, line := range strings.Split(strings.TrimSpace(lines), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatal(line)
		}
	}
	run, err := s.sessionJSONL(ctx, controlArgs{SessionID: id, Turns: 1, Mode: "execution"})
	if err != nil || strings.Contains(run, "tool-1") || strings.Contains(run, "-origin") || !strings.Contains(run, "unavailable") {
		t.Fatal(run, err)
	}
}

func TestPersonalProviderKey(t *testing.T) {
	for _, mode := range []string{"save", "skip", "stop", "generation", "generation-skip"} {
		t.Run(mode, func(t *testing.T) {
			s, _, _, _ := newTestService(t)
			defer s.Close()
			id := strings.Repeat("a", 32)
			progress, err := s.startControlProgress(ControlRequest{ProgressID: id, Personal: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			ctx, stop := context.WithCancelCause(ctx)
			defer stop(nil)
			progress.stop = stop
			dispatch := controlDispatch{service: s, progress: progress}
			generator := strings.HasPrefix(mode, "generation")
			save := mode == "save" || mode == "generation"
			ch := make(chan error, 1)
			go func() {
				if generator {
					_, err := dispatch.admin(ctx, controlArgs{Domain: "generation_providers", Action: "create", Data: `{"name":"生成测试","baseURL":"https://gateway.invalid/v1"}`})
					ch <- err
					return
				}
				key, e := progress.requestProviderKey(ctx, store.Provider{Name: "local", BaseURL: "http://127.0.0.1:1"})
				if mode == "save" && key != "private-fixture" {
					e = errors.New("key missing")
				}
				if mode != "save" && key != "" {
					e = errors.New("unexpected key")
				}
				ch <- e
			}()
			var req string
			for req == "" && ctx.Err() == nil {
				if p := s.ControlProgress(id, 0); p != nil && p.ProviderInput != nil {
					if generator && (p.ProviderInput.Name != "生成测试" || p.ProviderInput.BaseURL != "https://gateway.invalid/v1") {
						t.Fatal("wrong generation provider target")
					}
					req = p.ProviderInput.RequestID
					break
				}
				time.Sleep(time.Millisecond)
			}
			if req == "" {
				t.Fatal("no credential input")
			}
			if s.SubmitControlProviderKey(id, "wrong", "wrong") == nil {
				t.Fatal("wrong target accepted")
			}
			if mode == "stop" {
				if err = s.StopControlReasoning(id); err != nil {
					t.Fatal(err)
				}
			} else {
				key := ""
				if save {
					key = "private-fixture"
				}
				if err = s.SubmitControlProviderKey(id, req, key); err != nil {
					t.Fatal(err)
				}
			}
			err = <-ch
			if save != (err == nil) || mode == "stop" && !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: %v", mode, err)
			}
			if s.SubmitControlProviderKey(id, req, "again") == nil {
				t.Fatal("input reused")
			}
			var out ControlReply
			s.finishControlProgress(id, progress, &out, nil)
			raw, err := json.Marshal(out)
			if err != nil || strings.Contains(string(raw), "private-fixture") || out.Progress.ProviderInput != nil {
				t.Fatal("credential leaked")
			}
			if !generator {
				return
			}
			view, err := s.GenerationSettings(ctx, "")
			if err != nil || !save && len(view.Providers) != 0 {
				t.Fatal("unexpected generation provider after cancellation", err)
			}
			if !save {
				return
			}
			if len(view.Providers) != 1 || !view.Providers[0].HasAPIKey {
				t.Fatal("generation provider missing credential")
			}
			update := controlArgs{Domain: "generation_providers", Action: "update", ID: view.Providers[0].ID, Data: `{"name":"新名称"}`}
			if _, err = dispatch.admin(ctx, update); err != nil {
				t.Fatal(err)
			}
			// 凭据窗口已关闭，换地址不能复用之前提交的密钥。
			update.Data = `{"baseURL":"https://other.invalid/v1"}`
			if _, err = dispatch.admin(ctx, update); err == nil {
				t.Fatal("reused a key for another endpoint")
			}
			view, err = s.GenerationSettings(ctx, "")
			if err != nil || len(view.Providers) != 1 || view.Providers[0].Name != "新名称" || !view.Providers[0].HasAPIKey || view.Providers[0].BaseURL != "https://gateway.invalid/v1" {
				t.Fatal("changed generation provider without key", err)
			}
			if raw, err = json.Marshal(view.Providers); err != nil || strings.Contains(string(raw), "private-fixture") {
				t.Fatal("credential leaked via generation list")
			}
		})
	}
}

func TestPersonalGlobalGenerationAndBackground(t *testing.T) {
	ctx := context.Background()
	s, st, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, st, model).ID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	prefs, err := s.Settings(ctx)
	must(err)
	prefs.WorkDir = t.TempDir()
	must(s.SaveSettings(ctx, prefs))
	must(s.SaveGenerationProvider(ctx, "", "fixture", "http://127.0.0.1:1", "", false))
	view, err := s.GenerationSettings(ctx, "")
	must(err)
	for _, preset := range view.Presets {
		if preset.Protocol == generation.OpenAI && preset.Kind == "image" {
			preset.ID = ""
			preset.ProviderID = view.Providers[0].ID
			must(s.SaveGenerationModel(ctx, preset))
			break
		}
	}
	view, err = s.GenerationSettings(ctx, "")
	must(err)
	if len(view.Models) == 0 {
		t.Fatal("missing image model")
	}
	must(s.SaveGenerationSelection(ctx, "", map[string]string{"image": view.Models[0].ID}))
	must(s.SaveGenerationSelection(ctx, id, map[string]string{"image": ""}))
	seq, err := st.BeginControl(ctx, "desktop", "命令")
	must(err)
	d := controlDispatch{service: s, timed: true, progress: &controlProgress{}, personal: &personalTurn{id: "desktop", seq: seq, desktop: true, mutations: map[string]bool{}}}
	_, err = d.setupTools(ctx, provider.Credentials{Protocol: config.ProtocolOpenAIResponses, Reasoning: config.ReasoningPersistent}, "text")
	must(err)
	if !d.registered["generate_image"] || !d.registered["bash"] || !d.registered["run_command_background"] {
		t.Fatal(d.registered)
	}
	out, err := d.dispatch(ctx, []schema.ToolCall{menuTool("b", "run_command_background", `{"command":"printf fixture"}`)})
	must(err)
	taskID := gjson.Get(out[0].Content, "taskId").String()
	task, err := s.personalProcs.Wait(ctx, taskID, 3*time.Second)
	must(err)
	if task.Output != "fixture" {
		t.Fatal(task.Status, task.Output)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	out, err = d.dispatch(waitCtx, []schema.ToolCall{menuTool("wait", provider.ClockSleepTool, `{"duration_ms":60000}`)})
	must(err)
	if len(out) != 1 || out[0].ToolCallID != "wait" || !strings.Contains(out[0].Content, taskID) || !strings.Contains(out[0].Content, "success") || strings.Contains(out[0].Content, "fixture") {
		t.Fatal("expected only task metadata on clock wake")
	}
	out, err = d.dispatch(waitCtx, []schema.ToolCall{menuTool("again", provider.ClockSleepTool, `{"duration_ms":1}`)})
	must(err)
	if len(out) != 1 || !strings.Contains(out[0].Content, "Sleep completed.") {
		t.Fatal("duplicate wake")
	}
	history, err := s.ControlHistory(ctx, 0)
	must(err)
	if len(history) != 1 || len(history[0].Receipts) != 4 {
		t.Fatal("expected command, completion and two waits", history)
	}
	receipts := history[0].Receipts
	var notifications, waits int
	for _, r := range receipts {
		if r.Target == taskID && r.Status == "success" {
			notifications++
		}
		if r.Name == provider.ClockSleepTool && r.Tool != nil && r.Tool.Status == "ok" {
			waits++
		}
	}
	if notifications != 1 || waits != 2 || strings.Contains(receiptText(receipts), provider.ClockSleepTool) {
		t.Fatal("unexpected completion or clock replay", receipts)
	}
}

func TestControlHistoryToolRedaction(t *testing.T) {
	live := ControlTool{Name: "bash", CallID: "control-2", Status: "ok", DurationMs: 18,
		Arguments: `{"command":"echo ok","env":{"X":"secret-value"},"nested":{"api_key":"secret-value"}}`,
		Content:   `{"output":"done","extra":"{\"authorization\":\"secret-value\"}"}`, Error: "password=secret-value"}
	saved := controlToolForHistory(live)
	if strings.Contains(saved.Arguments+saved.Content+saved.Error, "secret-value") || !strings.Contains(saved.Arguments, "echo ok") || !strings.Contains(saved.Content, "done") || saved.DurationMs != 18 || !strings.Contains(live.Arguments, "secret-value") {
		t.Fatal("redaction lost public fields or retained a credential")
	}
	for _, name := range []string{"control_admin", "control_memory", "ask_user"} {
		live.Name = name
		if detail := controlToolForHistory(live); detail.Arguments != "" || detail.Content != "" {
			t.Fatal(name)
		}
	}
}
