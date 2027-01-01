package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

type fields = map[string]any

func (t *turn) runCodex(o Options, exe executable, dir string, req request) error {
	if o.InputModalities != "" {
		path, err := codexModelCatalog(t.ctx, exe, dir, o, t.native)
		if err != nil {
			return err
		}
		o.modelCatalog = path
	}
	if t.native != nil {
		return t.nativeCodex(o, exe, dir, req)
	}
	return t.codex(o, exe, dir, req)
}

// One process, one ephemeral thread. The client keeps the agent loop;
// send no user text until the server has acknowledged the actual policy.
func (t *turn) codex(o Options, exe executable, dir string, req request) error {
	p, provider, err := codexProcess(t.ctx, o, exe, dir)
	if err != nil {
		return err
	}
	defer p.close()
	tools := make([]fields, 0, len(t.catalog.specs))
	for _, spec := range t.catalog.specs {
		tools = append(tools, fields{"type": "function", "name": spec.Name, "description": spec.Description, "inputSchema": spec.Input, "deferLoading": false})
	}
	params := fields{
		"cwd": dir, "model": o.Model, "modelProvider": provider, "allowProviderModelFallback": false,
		"approvalPolicy": "never", "sandbox": "read-only", "ephemeral": true, "environments": []any{},
		"baseInstructions": req.system, "dynamicTools": tools, "isolatedDynamicTools": o.ephemeralSearch == nil,
	}
	if o.scheduled {
		if err := t.configureScheduled(p, dir, params, tools, o.ephemeralSearch != nil); err != nil {
			return err
		}
	} else if o.ephemeralSearch != nil {
		if err := t.configureControlSearch(p, dir, params, tools); err != nil {
			return err
		}
	} else {
		params["developerInstructions"] = t.catalog.instructions("")
	}
	r, err := p.exchange(t.ctx, 3, "thread/start", params)
	if err != nil {
		return err
	}
	thread := r.Get("thread.id").String()
	if o.scheduled {
		if err := verifyScheduledThread(r, dir, provider, o.Model, o.ephemeralSearch != nil); err != nil {
			return err
		}
		t.scheduled = true
	} else if o.ephemeralSearch != nil {
		if err := verifyControlSearchThread(r, dir, provider, o.Model); err != nil {
			return err
		}
	} else if thread == "" || !r.Get("isolatedDynamicTools").Bool() || r.Get("modelProvider").String() != provider || r.Get("model").String() != o.Model || r.Get("approvalPolicy").String() != "never" || r.Get("sandbox.type").String() != "readOnly" || !r.Get("instructionSources").IsArray() || len(r.Get("instructionSources").Array()) != 0 {
		return errIsolation
	}
	t.ephemeralSearch = o.ephemeralSearch
	startArgs := fields{"threadId": thread, "input": req.codexInput}
	if o.Effort != "" {
		startArgs["effort"] = o.Effort
	}
	r, err = p.exchange(t.ctx, 4, "turn/start", startArgs)
	if err != nil {
		return err
	}
	id := r.Get("turn.id").String()
	if id == "" {
		return errProtocol
	}
	return t.codexEvents(p, thread, id)
}

func codexProcess(ctx context.Context, o Options, exe executable, dir string) (*process, string, error) {
	p, err := startCodex(ctx, o, exe, dir, nil, 0)
	if err != nil {
		return nil, "", err
	}
	provider, err := codexInit(ctx, p, o)
	if err != nil {
		p.close()
		return nil, "", err
	}
	return p, provider, nil
}

func startCodex(ctx context.Context, o Options, exe executable, dir string, native *CodexSession, retries int) (*process, error) {
	env, err := codexEnv(exe, dir, o)
	if err != nil {
		return nil, err
	}
	args := codexArgs(o)
	if o.modelCatalog != "" {
		path, err := json.Marshal(o.modelCatalog)
		if err != nil {
			return nil, fmt.Errorf("编码 Codex 模型目录路径失败：%w", err)
		}
		args = append(args, "-c", "model_catalog_json="+string(path))
	}
	if native != nil {
		args = native.args(args)
	}
	if o.Source == config.CLIAuthKey {
		// Only the variable name, never its value, is written to this private file.
		url, err := json.Marshal(strings.TrimRight(o.BaseURL, "/"))
		if err != nil {
			return nil, errSource
		}
		cfg := `model_provider = "lathe"
[model_providers.lathe]
name = "Lathe"
base_url = ` + string(url) + `
wire_api = "responses"
env_key = "LATHE_MODEL_API_KEY"
requires_openai_auth = false
supports_websockets = false
request_max_retries = 0
stream_max_retries = 0
`
		if native == nil {
			if o.ephemeralSearch != nil {
				cfg += "supports_standalone_web_search = true\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
				return nil, fmt.Errorf("创建临时 Codex 配置失败：%w", err)
			}
		} else {
			// Only the rollout store survives. Never rewrite a user's config.toml.
			if err := os.MkdirAll(native.Home, 0700); err != nil {
				return nil, fmt.Errorf("创建 Codex 线程目录失败：%w", err)
			}
			env = append(env, "CODEX_HOME="+native.Home)
			args = codexProviderArgs(args, string(url), retries, native.searchEnabled())
		}
	}
	p, err := start(ctx, exe.command(dir, env, args...))
	if err == nil {
		p.expectedOwner = o.CodexProfile.owner
	}
	return p, err
}

// Discovery and app-server must use the same account and provider. Only an
// explicit API key uses the turn directory as its private client profile.
func codexEnv(exe executable, dir string, o Options) ([]string, error) {
	env := exe.clientEnv(o.Source != config.CLIAuthKey, dir)
	if o.Source == config.CLIAuthOfficial && o.CodexProfile.home != "" {
		if !privateProfileDir(o.CodexProfile.home) {
			return nil, errProfileMissing
		}
		env = append(env, "CODEX_HOME="+o.CodexProfile.home)
	}
	if o.Source == config.CLIAuthKey {
		env = append(env, "LATHE_MODEL_API_KEY="+o.APIKey)
	}
	return env, nil
}

func codexProviderArgs(args []string, url string, retries int, searchEnabled bool) []string {
	// Responses Lite needs the standalone web.run endpoint in addition to web_search="live".
	search := ""
	if searchEnabled {
		search = ",supports_standalone_web_search=true"
	}
	// Only the sampling loop can safely reconnect after a tool result.
	// Keep HTTP retries off so the two budgets cannot multiply.
	limits := fmt.Sprintf(",request_max_retries=0,stream_max_retries=%d", retries)
	return append(args, "-c", `model_provider="lathe"`, "-c", `model_providers.lathe={name="Lathe",base_url=`+url+`,wire_api="responses",env_key="LATHE_MODEL_API_KEY",requires_openai_auth=false,supports_websockets=false`+limits+search+`}`)
}

func codexArgs(o Options) []string {
	args := codexClientArgs(o, "app-server", "--listen", "stdio://", "--disable", "hooks")
	if o.scheduled {
		args = scheduledArgs(args, o.ephemeralSearch != nil)
	} else if o.ephemeralSearch != nil {
		args = ephemeralToolArgs(args, controlNamespace, "live")
	} else {
		args = append(args, "-c", `web_search="disabled"`)
	}
	// Pass the configured total only. Codex applies the model cap and reserves its own headroom.
	if o.ContextWindow > 0 {
		args = append(args, "-c", fmt.Sprintf("model_context_window=%d", o.ContextWindow))
	}
	return args
}

func codexClientArgs(o Options, args ...string) []string {
	args = append(args, "-c", "check_for_update_on_startup=false", "-c", "analytics.enabled=false")
	if o.Source == config.CLIAuthOfficial {
		// A forced login policy can sign out users with a different login method.
		// Inspect account/read instead. Never replace a custom model endpoint.
		args = append(args, "-c", `model_provider="openai"`, "-c", "notify=[]", "-c", `chatgpt_base_url="https://chatgpt.com/backend-api/"`)
		if o.CodexProfile.home != "" {
			args = append(args, "-c", `cli_auth_credentials_store="file"`)
		}
	} else if o.Source == config.CLIAuthLocal {
		args = append(args, "-c", "notify=[]")
	}
	return args
}

func codexInit(ctx context.Context, p *process, o Options) (string, error) {
	provider, err := codexHandshake(ctx, p, o.Source)
	if err != nil {
		return "", err
	}
	if o.Source == config.CLIAuthOfficial {
		_, err = readCodexAccount(ctx, p)
	}
	if o.Source == config.CLIAuthLocal && o.localProvider != "" && o.localProvider != provider {
		return "", errors.New("本地 Codex 默认提供商已变更，未发送输入，请重新发起请求")
	}
	return provider, err
}

func codexHandshake(ctx context.Context, p *process, source string) (string, error) {
	_, err := p.exchange(ctx, 1, "initialize", fields{"clientInfo": fields{"name": "lathe", "title": "Lathe", "version": "0.1.0"}, "capabilities": fields{"experimentalApi": true, "requestAttestation": false}})
	if err != nil {
		return "", err
	}
	if err = p.send(fields{"method": "initialized", "params": fields{}}); err != nil {
		return "", err
	}
	if source == config.CLIAuthKey {
		return "lathe", nil
	}
	providers, err := p.exchange(ctx, 5, "modelProvider/list", fields{})
	if err != nil {
		return "", err
	}
	switch source {
	case config.CLIAuthOfficial:
		if !officialCodexProvider(providers) {
			return "", errors.New("Codex 当前端点不是内置 OpenAI 默认端点，请检查自定义地址或显式选择 API 配置")
		}
		return "openai", nil
	case config.CLIAuthLocal:
		return localCodexProvider(providers)
	}
	return "", errSource
}

// Trust Codex's resolved default, not the first entry or a locally parsed TOML
// field. Retain only its ID, not the provider settings in the response frame.
func localCodexProvider(providers gjson.Result) (string, error) {
	id := providers.Get("defaultProviderId").Str
	data := providers.Get("data")
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsAny(id, "\x00\r\n") || !data.IsArray() {
		return "", errors.New("Codex 未返回有效的本地默认提供商，请检查本地配置和 CLI 版本")
	}
	for _, entry := range data.Array() {
		if entry.Get("id").Str == id {
			return strings.Clone(id), nil
		}
	}
	return "", errors.New("Codex 的本地默认提供商不在可用列表中，请检查本地配置")
}

func officialCodexProvider(providers gjson.Result) bool {
	if providers.Get("defaultProviderId").String() != "openai" {
		return false
	}
	for _, p := range providers.Get("data").Array() {
		if p.Get("id").String() == "openai" {
			return p.Get("settings.type").String() == "openai" && p.Get("baseUrl").Raw == "null"
		}
	}
	return false
}

func (p *process) exchange(ctx context.Context, id int, method string, params fields) (gjson.Result, error) {
	if err := ctx.Err(); err != nil {
		return gjson.Result{}, err
	}
	if err := p.send(fields{"id": id, "method": method, "params": params}); err != nil {
		return gjson.Result{}, p.codexExit(method, err)
	}
	deadline := time.Now().Add(35 * time.Second)
	for {
		data, err := p.next(ctx, time.Until(deadline))
		if err != nil {
			return gjson.Result{}, p.codexExit(method, err)
		}
		msg := gjson.ParseBytes(data)
		if method == "turn/start" && msg.Get("method").Exists() {
			notice := msg.Get("method").String()
			if strings.HasPrefix(notice, "item/") || strings.HasPrefix(notice, "turn/") || notice == "thread/tokenUsage/updated" || notice == "error" {
				if len(p.early) >= 128 {
					return gjson.Result{}, errProtocol
				}
				p.early = append(p.early, data)
				continue
			}
		}
		if p.loginFlow && method == "account/login/start" && msg.Get("method").String() == "account/login/completed" {
			if len(p.early) >= 8 {
				return gjson.Result{}, errProtocol
			}
			p.early = append(p.early, data)
			continue
		}
		if !msg.Get("id").Exists() {
			switch msg.Get("method").String() {
			case "account/updated":
				if p.loginFlow || msg.Get("params.reason").String() == "workspaceRoutingReady" {
					continue
				}
				return gjson.Result{}, errSource
			case "error":
				return gjson.Result{}, codexFailure(method, msg.Get("params.error").Raw)
			}
			continue
		}
		if msg.Get("method").Exists() || msg.Get("id").Int() != int64(id) {
			return gjson.Result{}, errProtocol
		}
		if body := msg.Get("error"); body.Exists() {
			err := codexFailure(method, body.Raw)
			// A malformed or ambiguous response can carry useful diagnostics,
			// but must never authorize resubmitting the request.
			err.rejected = msg.Get("id").Raw == strconv.Itoa(id) && !msg.Get("result").Exists() &&
				body.Get("code").Type == gjson.Number && body.Get("message").Type == gjson.String
			return gjson.Result{}, err
		}
		if !msg.Get("result").IsObject() {
			return gjson.Result{}, errProtocol
		}
		return msg.Get("result"), nil
	}
}

func (t *turn) codexEvents(p *process, thread, id string) (err error) {
	pending := map[string]bool{}
	answers := make(chan codexReply)
	var approvals sync.WaitGroup
	approvalReplies := make(chan *codexApprovalReply)
	approving := map[string]*codexApprovalReply{}
	wait, cancel := context.WithCancel(t.ctx)
	defer approvals.Wait()
	defer cancel()
	items := newCodexItems(t)
	manual := t.native != nil && t.native.manual
	var cancels CodexCancels
	var turnEnded bool
	if !manual && t.native != nil && t.native.Cancels != nil {
		cancels = t.native.Cancels
		items.terminals = &codexTerminals{items: items, p: p, thread: thread, turn: id, commands: make(map[string]*codexCommand)}
		defer func() {
			if closeErr := items.terminals.close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}()
	}
	var steer *codexSteerRequest
	var steerDeadline <-chan time.Time
	var manualFinished bool
	steerID := 100
	var manualAck bool
	var pendingFailure *CodexError
	var failureDeadline <-chan time.Time
	early := codexEarlyFrames(p.early)
	p.early = nil
	for {
		if turnEnded && !items.terminals.waitingForAck() {
			return nil
		}
		var ready <-chan struct{}
		if t.native != nil && !manual && !turnEnded && pendingFailure == nil && len(early) == 0 &&
			len(pending) == 0 && len(approving) == 0 && steer == nil {
			ready = t.native.SteerReady
		}
		var frames <-chan []byte = p.frames
		if len(early) > 0 {
			frames = early
		}
		select {
		case <-steerDeadline:
			return errors.New("等待 Codex 确认后台任务通知超时")
		case <-failureDeadline:
			// No failed-turn acknowledgement: the outcome is unknown, never replay.
			return pendingFailure
		case <-t.ctx.Done():
			if turnEnded {
				return nil
			}
			if t.native != nil && id != "" {
				return t.interruptCodex(p, thread, id, early, steer)
			}
			return t.ctx.Err()
		case req := <-cancels:
			if err := items.terminals.cancel(req); err != nil {
				return err
			}
		case <-items.terminals.wake():
			if err := items.terminals.tick(); err != nil {
				return err
			}
		case reply := <-approvalReplies:
			if approving[reply.rpc] != reply {
				continue // the original item ended while waiting for review
			}
			delete(approving, reply.rpc)
			if t.ctx.Err() != nil {
				return t.interruptCodex(p, thread, id, early, steer)
			}
			if reply.err != nil {
				return reply.err
			}
			if items.finished[reply.item] || !bytes.Equal(items.patches[reply.item], reply.patch) {
				return errors.New("Codex 审批目标已变化，未发送审批结果")
			}
			if err := p.send(fields{"id": json.RawMessage(reply.rpc), "result": reply.result}); err != nil {
				return err
			}
		case <-ready:
			steerID++
			steer, err = t.sendCodexSteer(p, thread, id, steerID)
			if t.ctx.Err() != nil {
				return t.interruptCodex(p, thread, id, early, steer)
			}
			if err != nil {
				return err
			}
			if steer != nil && steer.resolveTask != nil {
				steerDeadline = time.After(35 * time.Second)
			}
		case reply := <-answers:
			delete(pending, reply.call)
			if err := p.send(fields{"id": reply.rpc, "result": reply.result.codex()}); err != nil {
				return err
			}
		case line, ok := <-frames:
			if !ok {
				if turnEnded {
					return nil
				}
				if pendingFailure != nil {
					return pendingFailure
				}
				return p.codexExit("回合执行", errProcess)
			}
			if !json.Valid(line) {
				return errProtocol
			}
			msg := gjson.ParseBytes(line)
			method := msg.Get("method").String()
			v := msg.Get("params")
			if items.terminals != nil && method == "" && msg.Get("id").Type == gjson.String && strings.HasPrefix(msg.Get("id").String(), terminalRPCPrefix) {
				if err := items.terminals.response(msg); err != nil {
					return err
				}
				continue
			}
			if turnEnded {
				continue
			}
			if t.native != nil && !manual {
				select {
				case t.events <- event{}:
				default:
				}
			}
			if t.native != nil && method == "" && msg.Get("id").Type == gjson.Number {
				if manual && !manualAck && msg.Get("id").Int() == 4 && msg.Get("result").IsObject() {
					manualAck = true
					if manualFinished {
						return nil
					}
					continue
				}
				if steer.matches(msg) {
					if err := steer.resolve(msg, id); err != nil {
						return err
					}
					early = codexEarlyFrames(steer.held)
					steer, steerDeadline = nil, nil
					continue
				}
				return errors.New("Codex 未确认压缩或引导请求")
			}
			// A new tool batch cannot overtake a task receipt in the ADK history.
			// Completion can also precede a late rejection. Drain in wire order
			// after the receipt, without blocking cancellation or terminal replies.
			if steer != nil && steer.resolveTask != nil && (len(steer.held) != 0 || method == "item/tool/call" || method == "turn/completed") {
				if len(steer.held) >= 128 {
					return errProtocol
				}
				steer.held = append(steer.held, line)
				continue
			}
			if v.Get("threadId").Exists() && v.Get("threadId").String() != thread {
				return errPair
			}
			if manual && id == "" {
				switch {
				case method == "turn/started":
					id = v.Get("turn.id").String()
				case method == "item/started" && v.Get("item.type").String() == "contextCompaction":
					id = v.Get("turnId").String()
				}
				if id != "" {
					if v.Get("threadId").String() != thread {
						return errPair
					}
					if err := t.native.Bind(thread, id, t.native.Fingerprint, false); err != nil {
						return err
					}
				}
			}
			if t.native != nil && method == "thread/tokenUsage/updated" && v.Get("turnId").String() != id {
				continue
			} // replay on resume
			if (t.native != nil || t.scheduled) && (method == "turn/started" || method == "turn/completed") && (v.Get("threadId").String() != thread || v.Get("turn.id").String() != id || id == "") {
				return errPair
			}
			if v.Get("turnId").Exists() && v.Get("turnId").String() != id {
				return errPair
			}
			if t.native != nil {
				t.retry.observe(method, v, msg.Get("id").Exists())
			}
			if msg.Get("id").Exists() && method != "item/tool/call" {
				if t.native == nil || id == "" || v.Get("turnId").String() != id || v.Get("threadId").String() != thread || (msg.Get("id").Type != gjson.Number && msg.Get("id").Type != gjson.String) {
					return codexIsolation("服务端请求没有可核验的线程、回合或授权范围")
				}
				rpc, item := msg.Get("id").Raw, v.Get("itemId").String()
				if approving[rpc] != nil || items.finished[item] {
					return errPair
				}
				// This is a distinct, optional App Server prompt, not approval
				// or a Lathe tool. Reject it without inventing an answer or grant.
				if method == "item/tool/requestUserInput" && !manual && v.Get("itemId").Str != "" && v.Get("questions").IsArray() {
					if err := p.send(fields{"id": json.RawMessage(msg.Get("id").Raw), "error": fields{"code": -32601, "message": "Native questions are disabled; use " + codexAskPath}}); err != nil {
						return err
					}
					if t.native.Warning != nil {
						t.native.Warning(errors.New("已拒绝 Codex 原生提问，请使用 Lathe 的 ask_user 工具"))
					}
					continue
				}
				// A parallel tool may still be running while the user reviews an
				// approval. Snapshot the proposal; only this loop may write replies.
				ctx, stop := context.WithCancel(wait)
				reply := &codexApprovalReply{rpc: rpc, item: item, patch: items.patches[item], stop: stop}
				approving[rpc] = reply
				approvals.Go(func() {
					defer stop()
					snapshot := codexItems{t: t, patches: map[string]json.RawMessage{item: reply.patch}}
					reply.result, reply.err = snapshot.approval(ctx, method, v)
					select {
					case approvalReplies <- reply:
					case <-ctx.Done():
					}
				})
				continue
			}
			if (t.native != nil || t.scheduled) && (strings.HasPrefix(method, "item/") || method == "turn/plan/updated" || method == "turn/diff/updated" || method == "thread/tokenUsage/updated") && (id == "" || v.Get("threadId").String() != thread || v.Get("turnId").String() != id) {
				return errPair
			}
			if t.scheduled && !scheduledEventAllowed(method, v) {
				return codexIsolation("定时任务收到未授权的原生工具事件")
			}
			if t.native != nil && method != "item/tool/call" && (strings.HasPrefix(method, "item/") || method == "turn/plan/updated" || method == "turn/diff/updated") {
				if err := items.observe(method, v); err != nil {
					if err == errIsolation {
						return codexIsolation("本轮未开启原生联网搜索，却收到 webSearch 事件")
					}
					return err
				}
				if method == "item/agentMessage/delta" && v.Get("delta").Str != "" {
					t.retry.recovered()
				}
				if method == "item/completed" && v.Get("item.type").String() == "commandExecution" {
					// Terminating a command can also retire a pending request (e.g.
					// network access). Never forward a late approval to a reused RPC ID.
					for rpc, request := range approving {
						if request.item == v.Get("item.id").String() {
							delete(approving, rpc)
							request.stop()
						}
					}
				}
				continue
			}
			switch method {
			case "account/updated":
				if v.Get("reason").String() == "workspaceRoutingReady" {
					continue
				}
				return errSource
			case "item/tool/call":
				rpc := json.RawMessage(msg.Get("id").Raw)
				call := v.Get("callId").String()
				name := t.codexToolName(v)
				if (msg.Get("id").Type != gjson.Number && msg.Get("id").Type != gjson.String) || name == "" || pending[call] || v.Get("threadId").String() != thread || v.Get("turnId").String() != id {
					return errPair
				}
				c := &invocation{id: call, name: name, args: json.RawMessage(v.Get("arguments").Raw), answer: make(chan result, 1)}
				pending[call] = true
				if !t.emit(event{call: c}) {
					return t.ctx.Err()
				}
				if t.native != nil {
					t.native.emitted.Tools++
				}
				go c.waitCodex(wait, rpc, answers)
			case "item/started", "item/completed":
				switch v.Get("item.type").String() {
				case "webSearch":
					if err := items.observeControlSearch(method, v, thread, id); err != nil {
						return err
					}
				case "commandExecution", "fileChange", "mcpToolCall", "collabToolCall", "collabAgentToolCall", "subAgentActivity", "imageView", "imageGeneration":
					return codexIsolation("临时隔离线程返回了未授权的原生工具事件")
				}
			case "item/agentMessage/delta", "item/reasoning/summaryTextDelta":
				t.emitText(v.Get("delta").String(), method != "item/agentMessage/delta")
			case "thread/tokenUsage/updated":
				if t.native != nil {
					if err := t.native.account(v.Get("tokenUsage")); err != nil {
						return err
					}
					continue
				}
				if u := codexUsage(v.Get("tokenUsage")); u != nil {
					t.emit(event{usage: u})
				}
			case "error":
				if v.Get("willRetry").Type == gjson.True {
					if err := t.reconnecting(v.Get("error")); err != nil {
						return err
					}
					continue
				}
				pendingFailure = codexFailure("回合执行", v.Get("error").Raw)
				if t.native == nil || manual || !t.retry.awaitFailure(v, thread, id, pendingFailure) {
					return pendingFailure
				}
				// Codex follows the error with a failed turn summary. Wait for
				// that boundary and observe any intervening side effects first.
				if failureDeadline == nil {
					failureDeadline = time.After(2 * time.Second)
				}
			case "turn/completed":
				if manual && !items.compacted {
					return errors.New("Codex 尚未确认压缩完成")
				}
				if steer != nil {
					return errors.New("Codex 回合结束前未确认引导输入，请检查会话后重新发送")
				}
				if v.Get("turn.status").String() == "failed" {
					t.retry.confirmed = len(pending) == 0 && len(approving) == 0
					if !v.Get("turn.error").IsObject() && pendingFailure != nil {
						return pendingFailure
					}
					return codexFailure("回合执行", v.Get("turn.error").Raw)
				}
				if pendingFailure != nil {
					return pendingFailure
				}
				if len(pending) != 0 || len(approving) != 0 || v.Get("turn.id").String() != id || v.Get("turn.status").String() != "completed" {
					return errors.New("Codex 未正常结束本轮请求")
				}
				if manual && !manualAck {
					manualFinished = true
					continue
				}
				if items.terminals != nil {
					turnEnded, cancels = true, nil
					continue
				}
				return nil
			}
		}
	}
}

func codexEarlyFrames(frames [][]byte) <-chan []byte {
	if len(frames) == 0 {
		return nil
	}
	early := make(chan []byte, len(frames))
	for _, frame := range frames {
		early <- frame
	}
	return early
}

type codexSteerRequest struct {
	rpc         int
	resolveTask func(bool) error
	held        [][]byte
}

func (t *turn) sendCodexSteer(p *process, thread, turnID string, rpc int) (*codexSteerRequest, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	next, err := t.native.NextSteer(t.native.emitted)
	if err != nil || len(next.Messages) == 0 {
		return nil, err // a dynamic tool boundary may have consumed the whole queue
	}
	input, err := codexSteerInput(next.Messages)
	if err == nil {
		err = t.ctx.Err()
	}
	if err != nil {
		if next.ResolveTask != nil {
			err = errors.Join(err, next.ResolveTask(false))
		}
		return nil, err
	}
	t.retry.blocked = true
	req := &codexSteerRequest{rpc: rpc, resolveTask: next.ResolveTask}
	params := fields{"threadId": thread, "expectedTurnId": turnID, "input": input}
	return req, p.send(fields{"id": rpc, "method": "turn/steer", "params": params})
}

func (r *codexSteerRequest) matches(msg gjson.Result) bool {
	return r != nil && !msg.Get("method").Exists() && msg.Get("id").Raw == strconv.Itoa(r.rpc)
}

func (r *codexSteerRequest) resolve(msg gjson.Result, turnID string) error {
	if !msg.Get("error").Exists() && msg.Get("result.turnId").Str == turnID {
		if r.resolveTask != nil {
			return r.resolveTask(true)
		}
		return nil
	}
	// The server rejected the input before submission. Do not turn a normal
	// end-of-turn race into an error or submit to a different active turn.
	if r.resolveTask != nil && !msg.Get("result").Exists() && msg.Get("error.code").Raw == "-32600" &&
		msg.Get("error.message").Str == "no active turn to steer" {
		return r.resolveTask(false)
	}
	return errors.New("Codex 未确认当前回合的追加输入")
}

type codexApprovalReply struct {
	rpc, item string
	patch     json.RawMessage
	stop      context.CancelFunc
	result    fields
	err       error
}

type codexReply struct {
	rpc    json.RawMessage
	call   string
	result result
}

func (c *invocation) waitCodex(ctx context.Context, rpc json.RawMessage, out chan<- codexReply) {
	select {
	case <-ctx.Done():
		return
	case r := <-c.answer:
		select {
		case <-ctx.Done():
		case out <- codexReply{rpc, c.id, r}:
		}
	}
}
func (img image) url() string   { return "data:" + img.mime + ";base64," + img.data }
func (a audioPart) url() string { return "data:" + a.mime + ";base64," + a.data }
func (r result) codex() fields {
	items := []fields{{"type": "inputText", "text": r.text}}
	for _, img := range r.images {
		items = append(items, fields{"type": "inputImage", "imageUrl": img.url()})
	}
	for _, audio := range r.audio {
		items = append(items, fields{"type": "inputAudio", "audioUrl": audio.url()})
	}
	return fields{"success": !r.failed, "contentItems": items}
}

// Accept only the exact namespace registered for the active thread.
func (t *turn) codexToolName(params gjson.Result) string {
	wire := params.Get("tool").Str
	namespace := ""
	if t.scheduled && t.ephemeralSearch != nil {
		namespace = scheduleNamespace
	} else if t.ephemeralSearch != nil {
		namespace = controlNamespace
	} else if t.native != nil && wire == codexAskTool {
		namespace = codexAskNamespace
	} else if t.native != nil && wire == codexAudioTool {
		namespace = codexMediaNamespace
	}
	if params.Get("namespace").String() != namespace {
		return ""
	}
	return t.catalog.names[wire]
}

func (c catalog) instructions(prefix string) string {
	var b strings.Builder
	for _, tool := range c.specs {
		orig := c.names[tool.Name]
		if prefix+tool.Name != orig {
			fmt.Fprintf(&b, "\n%s → %s", orig, prefix+tool.Name)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "Lathe 工具名称映射（左侧为说明中的名称，调用时用右侧名称）：" + b.String()
}

func (t *turn) emitText(text string, reasoning bool) {
	if text == "" {
		return
	}
	m := schema.AssistantMessage("", nil)
	if reasoning {
		m.ReasoningContent = text
	} else {
		m.Content = text
	}
	if !t.emit(event{chunk: m}) || t.native == nil {
		return
	}
	// turn/steer 与这些输出在同一循环内有序。下游流有缓冲，不能用接收方预览猜分界。
	position := &t.native.emitted.Content
	if reasoning {
		position = &t.native.emitted.Reasoning
	}
	for _, r := range text {
		*position += utf16.RuneLen(r)
	}
}
