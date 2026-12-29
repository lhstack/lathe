package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

type fields = map[string]any

// One process, one ephemeral isolated thread. The client keeps the agent loop;
// send no user text until the server has acknowledged the actual policy.
func (t *turn) codex(o Options, exe executable, dir string, req request) error {
	p, provider, err := codexProcess(t.ctx, o, exe, dir)
	if err != nil {
		return err
	}
	defer p.close()
	if err := codexInit(t.ctx, p, o.Source == config.CLIAuthOfficial); err != nil {
		return err
	}
	tools := make([]fields, 0, len(t.catalog.specs))
	for _, spec := range t.catalog.specs {
		tools = append(tools, fields{"type": "function", "name": spec.Name, "description": spec.Description, "inputSchema": spec.Input, "deferLoading": false})
	}
	params := fields{"cwd": dir, "model": o.Model, "modelProvider": provider, "allowProviderModelFallback": false, "approvalPolicy": "never", "sandbox": "read-only", "ephemeral": true, "isolatedDynamicTools": true, "environments": []any{}, "baseInstructions": req.system, "developerInstructions": t.catalog.instructions(""), "dynamicTools": tools}
	r, err := p.exchange(t.ctx, 3, "thread/start", params)
	if err != nil {
		return err
	}
	thread := r.Get("thread.id").String()
	if thread == "" || !r.Get("isolatedDynamicTools").Bool() || r.Get("modelProvider").String() != provider || r.Get("model").String() != o.Model || r.Get("approvalPolicy").String() != "never" || r.Get("sandbox.type").String() != "readOnly" || !r.Get("instructionSources").IsArray() || len(r.Get("instructionSources").Array()) != 0 {
		return errIsolation
	}
	input := []fields{{"type": "text", "text": req.text, "text_elements": []any{}}}
	for _, img := range req.images {
		input = append(input, fields{"type": "image", "url": img.url()})
	}
	startArgs := fields{"threadId": thread, "input": input}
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
	official := o.Source == config.CLIAuthOfficial
	env := clientEnv(o.Protocol, official, dir)
	args := codexArgs(official)
	provider := "openai"
	if !official {
		provider = "lathe"
		// Only the variable name, never its value, is written to this private file.
		url, err := json.Marshal(strings.TrimRight(o.BaseURL, "/"))
		if err != nil {
			return nil, "", errSource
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
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
			return nil, "", fmt.Errorf("创建临时 Codex 配置失败：%w", err)
		}
		env = append(env, "LATHE_MODEL_API_KEY="+o.APIKey)
	}
	p, err := start(ctx, exe.command(dir, env, args...))
	return p, provider, err
}

func codexArgs(official bool) []string {
	args := []string{"app-server", "--listen", "stdio://", "--disable", "hooks", "-c", "check_for_update_on_startup=false", "-c", "analytics.enabled=false", "-c", `web_search="disabled"`}
	if official {
		// A forced login policy can sign out users with a different login method.
		// Inspect account/read instead. Never replace a custom model endpoint.
		args = append(args, "-c", `model_provider="openai"`, "-c", "notify=[]", "-c", `chatgpt_base_url="https://chatgpt.com/backend-api/"`)
	}
	return args
}

func codexInit(ctx context.Context, p *process, official bool) error {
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
		r, err := p.exchange(ctx, 2, "account/read", fields{"refreshToken": false})
		if err != nil {
			return err
		}
		if r.Get("account.type").String() != "chatgpt" || r.Get("requiresOpenaiAuth").Type != gjson.True {
			return errors.New("未确认 ChatGPT 登录，请在本机运行 codex login；不会自动切到 API Key")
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
			case "error":
				return gjson.Result{}, errProcess
			}
			continue
		}
		if msg.Get("method").Exists() || msg.Get("id").Int() != int64(id) {
			return gjson.Result{}, errProtocol
		}
		if msg.Get("error").Exists() || !msg.Get("result").IsObject() {
			return gjson.Result{}, fmt.Errorf("Codex %s 失败，请检查模型、客户端版本和隔离支持", method)
		}
		return msg.Get("result"), nil
	}
}

func (t *turn) codexEvents(p *process, thread, id string) error {
	var usage *schema.TokenUsage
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
				case "commandExecution", "fileChange", "mcpToolCall", "collabToolCall", "webSearch", "imageView", "imageGeneration":
					return errIsolation
				}
			case "item/agentMessage/delta", "item/reasoning/summaryTextDelta":
				t.emitText(v.Get("delta").String(), method != "item/agentMessage/delta")
			case "thread/tokenUsage/updated":
				if u := v.Get("tokenUsage.total"); u.IsObject() {
					usage = reportedUsage(u.Get("inputTokens"), u.Get("outputTokens"), u.Get("totalTokens"))
				}
			case "error":
				if !v.Get("willRetry").Bool() {
					return errors.New("Codex 请求失败，请检查模型权限、网络、地址或剩余额度")
				}
			case "turn/completed":
				if len(pending) != 0 || v.Get("turn.id").String() != id || v.Get("turn.status").String() != "completed" {
					return errors.New("Codex 未正常结束本轮请求")
				}
				t.finish(usage)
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
func (t *turn) finish(usage *schema.TokenUsage) {
	t.usage = usage
}
func reportedUsage(in, out, total gjson.Result) *schema.TokenUsage {
	if in.Type != gjson.Number || out.Type != gjson.Number {
		return nil
	}
	u := &schema.TokenUsage{PromptTokens: int(in.Int()), CompletionTokens: int(out.Int())}
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
	if total.Type == gjson.Number {
		u.TotalTokens = int(total.Int())
	}
	return u
}
