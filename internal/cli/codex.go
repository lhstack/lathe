package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

type fields = map[string]any

// One ephemeral thread per turn. Native search needs a regular thread;
// never send turn input until the server's effective policy is verified.
func (t *turn) codex(o Options, exe executable, dir string, req request) error {
	if o.WebSearch && t.onSearch == nil {
		return errors.New("Codex 联网搜索缺少本轮观察通道，已停止发送")
	}
	p, provider, err := codexProcess(t.ctx, o, exe, dir)
	if err != nil {
		return err
	}
	defer p.close()
	if err := codexInit(t.ctx, p, o.Source == config.CLIAuthOfficial); err != nil {
		return err
	}
	advanced := o.Effort == config.ReasoningMax || o.Effort == config.ReasoningPersistent
	if advanced || t.catalog.audio {
		list, err := codexDirectory(t.ctx, p)
		if err != nil {
			return fmt.Errorf("无法确认 Codex 模型能力：%w", err)
		}
		caps := list.codex[o.Model]
		if advanced && !slices.Contains(caps.Efforts, o.Effort) {
			return fmt.Errorf("当前 Codex 客户端未声明该模型支持 %s，请刷新模型列表或重新选择推理级别", o.Effort)
		}
		if t.catalog.audio && !slices.Contains(caps.Inputs, config.CapabilityAudio) {
			return errors.New("当前 Codex 客户端未声明该模型支持音频输入，请刷新模型列表或取消模型的音频声明")
		}
	}
	thread, err := t.codexThread(p, o, provider, dir, req.system, advanced)
	if err != nil {
		return err
	}
	return t.sendCodexTurn(p, thread, req, o.Effort)
}

// Preflight cannot access the turn input, conversation history or media.
func (t *turn) codexThread(p *process, o Options, provider, dir, system string, advanced bool) (string, error) {
	if o.WebSearch {
		if err := p.checkSearchHooks(t.ctx, dir, ""); err != nil {
			return "", err
		}
	}
	deadline, err := t.beginBudget()
	if err != nil {
		return "", err
	}
	tools := make([]fields, 0, len(t.catalog.specs))
	for _, spec := range t.catalog.specs {
		tools = append(tools, fields{"type": "function", "name": spec.Name, "description": spec.Description, "inputSchema": spec.Input, "deferLoading": false})
	}
	params := fields{
		"cwd": dir, "model": o.Model, "modelProvider": provider, "allowProviderModelFallback": false,
		"approvalPolicy": "never", "sandbox": "read-only", "ephemeral": true, "environments": []any{},
		"isolatedDynamicTools": !o.WebSearch, "dynamicTools": tools,
		"baseInstructions": system, "developerInstructions": t.catalog.instructions("") + deadline,
	}
	cfg := fields{}
	if advanced {
		cfg["model_reasoning_effort"] = o.Effort
	}
	if o.WebSearch {
		configureCodexSearch(params, cfg)
	}
	if len(cfg) > 0 {
		params["config"] = cfg
	}
	r, err := p.exchange(t.ctx, 3, "thread/start", params)
	if err != nil {
		return "", err
	}
	thread := r.Get("thread.id").String()
	if thread == "" || r.Get("modelProvider").Str != provider || r.Get("model").Str != o.Model || r.Get("approvalPolicy").Str != "never" || r.Get("sandbox.type").Str != "readOnly" || !emptyArray(r.Get("instructionSources")) {
		return "", errIsolation
	}
	if advanced && r.Get("reasoningEffort").Str != o.Effort {
		return "", fmt.Errorf("Codex 未确认 %s 推理级别，已停止发送，请检查模型与客户端版本", o.Effort)
	}
	if o.WebSearch {
		if err := p.checkCodexSearch(t.ctx, r, dir); err != nil {
			return "", err
		}
	} else if r.Get("isolatedDynamicTools").Type != gjson.True {
		return "", errIsolation
	}
	return thread, nil
}

func (t *turn) sendCodexTurn(p *process, thread string, req request, effort string) error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	input := []fields{{"type": "text", "text": req.text, "text_elements": []any{}}}
	for _, img := range req.images {
		input = append(input, fields{"type": "image", "url": img.url()})
	}
	startArgs := fields{"threadId": thread, "input": input}
	if effort != "" {
		startArgs["effort"] = effort
	}
	r, err := p.exchange(t.ctx, 4, "turn/start", startArgs)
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
	official := o.Source == config.CLIAuthOfficial
	env := clientEnv(o.Protocol, official, dir)
	args := codexArgs(official, o.WebSearch)
	provider := "openai"
	if !official {
		provider = "lathe"
		if err := writeCodexConfig(dir, o); err != nil {
			return nil, "", err
		}
		env = append(env, "OPENAI_API_KEY="+o.APIKey)
	}
	p, err := start(ctx, exe.command(dir, env, args...))
	return p, provider, err
}

// Only the variable name, never its value, is written to this private file.
func writeCodexConfig(dir string, o Options) error {
	if err := ValidateModel(o.Model, 0); err != nil {
		return err
	}
	url, err := json.Marshal(strings.TrimRight(o.BaseURL, "/"))
	if err != nil {
		return errSource
	}
	cfg := fmt.Sprintf(`model_provider = "lathe"
model = %q

[model_providers.lathe]
name = "OpenAI"
base_url = %s
wire_api = "responses"
env_key = "OPENAI_API_KEY"
requires_openai_auth = false
supports_websockets = false
request_max_retries = 0
stream_max_retries = 0
`, o.Model, url)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		return fmt.Errorf("创建临时 Codex 配置失败：%w", err)
	}
	return nil
}

func codexArgs(official, search bool) []string {
	mode := `web_search="disabled"`
	if search {
		mode = `web_search="live"`
	}
	args := []string{"app-server", "--listen", "stdio://", "-c", "check_for_update_on_startup=false", "-c", "analytics.enabled=false", "-c", mode}
	if !search {
		args = append(args, "--disable", "hooks")
	}
	if official {
		// A forced login policy can sign out users with a different login method.
		// Inspect account/read instead. Never replace a custom model endpoint.
		args = append(args, "-c", `model_provider="openai"`, "-c", "notify=[]", "-c", `chatgpt_base_url="https://chatgpt.com/backend-api/"`)
	}
	return args
}

func codexInit(ctx context.Context, p *process, official bool) error {
	if err := codexHandshake(ctx, p, official); err != nil {
		return err
	}
	if !official {
		return nil
	}
	r, err := p.exchange(ctx, 2, "account/read", fields{"refreshToken": false})
	if err != nil {
		return err
	}
	if r.Get("account.type").String() != "chatgpt" || r.Get("requiresOpenaiAuth").Type != gjson.True {
		return errors.New("未确认 ChatGPT 登录，请在供应商的官方登录中授权，或运行 codex login；不会自动切到 API Key")
	}
	return nil
}

// Browser login needs the same endpoint checks, but not an existing account.
func codexHandshake(ctx context.Context, p *process, official bool) error {
	_, err := p.exchange(ctx, 1, "initialize", fields{"clientInfo": fields{"name": "lathe", "title": "Lathe", "version": "0.1.0"}, "capabilities": fields{"experimentalApi": true, "requestAttestation": false}})
	if err != nil {
		return err
	}
	if err = p.send(fields{"method": "initialized", "params": fields{}}); err != nil {
		return err
	}
	if official {
		providers, err := p.exchange(ctx, 5, "modelProvider/list", fields{})
		if err != nil {
			return err
		}
		if !officialCodexProvider(providers) {
			return errors.New("Codex 当前端点不是内置 OpenAI 默认端点，请检查自定义地址或显式选择 API 配置")
		}
	}
	return nil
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
	if err := p.send(fields{"id": id, "method": method, "params": params}); err != nil {
		return gjson.Result{}, err
	}
	deadline := time.Now().Add(35 * time.Second)
	for {
		data, err := p.next(ctx, time.Until(deadline))
		if err != nil {
			return gjson.Result{}, err
		}
		msg := gjson.ParseBytes(data)
		if !msg.Get("id").Exists() {
			switch msg.Get("method").String() {
			case "account/updated":
				return gjson.Result{}, errSource
			case "hook/completed":
				if method == "turn/start" {
					if msg.Get("params.threadId").Str != params["threadId"] {
						return gjson.Result{}, errPair
					}
					if err := codexPromptHookError(msg.Get("params.run")); err != nil {
						return gjson.Result{}, err
					}
				}
			case "error":
				return gjson.Result{}, codexFailure(method, msg.Get("params.error"))
			}
			continue
		}
		if msg.Get("method").Exists() || msg.Get("id").Int() != int64(id) {
			return gjson.Result{}, errProtocol
		}
		if failure := msg.Get("error"); failure.Exists() {
			return gjson.Result{}, codexFailure(method, failure)
		}
		if !msg.Get("result").IsObject() {
			return gjson.Result{}, fmt.Errorf("Codex %s 失败，请检查模型、客户端版本和隔离支持", method)
		}
		return msg.Get("result"), nil
	}
}

func (t *turn) codexEvents(p *process, thread, id string) error {
	searches := make(map[string]bool)
	pending := map[string]bool{}
	answers := make(chan codexReply)
	frames := p.frames
	wait, cancel := context.WithCancel(t.ctx)
	defer cancel()
	for {
		select {
		case <-t.ctx.Done():
			return t.ctx.Err()
		case reply := <-answers:
			delete(pending, reply.call)
			if err := p.send(fields{"id": reply.rpc, "result": reply.result.codex()}); err != nil {
				return err
			}
		case line, ok := <-frames:
			if err := t.ctx.Err(); err != nil {
				return err
			}
			if !ok {
				return errProcess
			}
			if !json.Valid(line) {
				return errProtocol
			}
			msg := gjson.ParseBytes(line)
			method := msg.Get("method").String()
			v := msg.Get("params")
			if msg.Get("id").Exists() && method != "item/tool/call" {
				return errIsolation
			}
			if v.Get("threadId").Exists() && v.Get("threadId").String() != thread {
				return errPair
			}
			if v.Get("turnId").Exists() && v.Get("turnId").String() != id {
				return errPair
			}
			switch method {
			case "account/updated":
				return errSource
			case "hook/completed":
				if v.Get("threadId").Str != thread {
					return errPair
				}
				if err := codexPromptHookError(v.Get("run")); err != nil {
					return err
				}
			case "item/tool/call":
				rpc := json.RawMessage(msg.Get("id").Raw)
				call := v.Get("callId").String()
				name := t.catalog.names[v.Get("tool").String()]
				if (msg.Get("id").Type != gjson.Number && msg.Get("id").Type != gjson.String) || name == "" || pending[call] || v.Get("namespace").String() != "" || v.Get("threadId").String() != thread || v.Get("turnId").String() != id {
					return errPair
				}
				c := &invocation{id: call, name: name, args: json.RawMessage(v.Get("arguments").Raw), answer: make(chan result, 1)}
				pending[call] = true
				if !t.emit(event{call: c}) {
					return t.ctx.Err()
				}
				go c.waitCodex(wait, rpc, answers)
			case "item/started", "item/completed":
				switch v.Get("item.type").String() {
				case "webSearch":
					if t.onSearch == nil {
						return errIsolation
					}
					if v.Get("threadId").Str != thread || v.Get("turnId").Str != id {
						return errPair
					}
					update, err := codexSearchItem(searches, v.Get("item"), method == "item/completed")
					if err != nil {
						return err
					}
					t.emit(event{search: update})
				case "commandExecution", "fileChange", "mcpToolCall", "collabToolCall", "collabAgentToolCall", "imageView", "imageGeneration":
					return errIsolation
				}
			case "item/agentMessage/delta", "item/reasoning/summaryTextDelta":
				t.emitText(v.Get("delta").String(), method != "item/agentMessage/delta")
			case "thread/tokenUsage/updated":
				if u := codexUsage(v.Get("tokenUsage")); u != nil {
					t.emit(event{usage: u})
				}
			case "error":
				failure := codexFailure(method, v.Get("error"))
				if v.Get("willRetry").Type != gjson.True {
					return failure
				}
				if !t.emit(event{retry: failure}) {
					return t.ctx.Err()
				}
			case "turn/completed":
				if v.Get("turn.id").Str != id {
					return errPair
				}
				if v.Get("turn.status").Str == "failed" {
					return codexFailure(method, v.Get("turn.error"))
				}
				for _, running := range searches {
					if running {
						return errPair
					}
				}
				if len(pending) != 0 || v.Get("turn.status").Str != "completed" {
					return errors.New("Codex 未正常结束本轮请求")
				}
				return nil
			}
		}
	}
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
func (img image) url() string { return "data:" + img.mime + ";base64," + img.data }
func (r result) codex() fields {
	items := []fields{{"type": "inputText", "text": r.text}}
	for _, img := range r.images {
		items = append(items, fields{"type": "inputImage", "imageUrl": img.url()})
	}
	if r.audio != "" {
		items = append(items, fields{"type": "inputAudio", "audioUrl": r.audio})
	}
	return fields{"success": !r.failed, "contentItems": items}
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
	t.emit(event{chunk: m})
}
