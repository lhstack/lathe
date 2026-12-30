package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

const mcpPrefix = "mcp__lathe__"

// Session-only settings. Even an empty profile can enable bundled plugins.
// Reject any remaining plugins in the actual init event instead of trusting flags.
const restrictedSettings = `{"disableAllHooks":true,"enabledPlugins":{"cc-plugin-agents-md@builtin":false,"cc-plugin-privacy@builtin":false,"cc-plugin-plugin-authoring@builtin":false,"cc-plugin-flag-gate@builtin":false,"cc-plugin-flag@builtin":false,"cc-plugin-verbs@builtin":false}}`

// The stock client speaks MCP to one private loopback server for this turn.
// The server never runs a tool: it hands a ToolCall to the normal Lathe loop.
func (t *turn) claude(o Options, exe executable, dir string, req request) error {
	mcp, err := t.openMCP(dir)
	if err != nil {
		return err
	}
	defer mcp.close()
	prompt := filepath.Join(dir, "system.txt")
	if err := os.WriteFile(prompt, []byte(req.system+"\n"+t.catalog.instructions(mcpPrefix)), 0600); err != nil {
		return errors.New("无法创建 Claude Code 临时指令")
	}
	p, err := t.claudeProcess(o, exe, dir, mcp.file, prompt)
	if err != nil {
		return err
	}
	defer p.close()
	if _, err := t.claudeInit(p, o.Source == config.CLIAuthOfficial); err != nil {
		return err
	}
	return t.claudeRequest(p, mcp, req)
}

func (t *turn) claudeProcess(o Options, exe executable, dir, mcpFile, prompt string) (*process, error) {
	official := o.Source == config.CLIAuthOfficial
	env := clientEnv(o.Protocol, official, dir)
	// The client has its own retry loop, independent of provider.WithRetry.
	// Never replay a turn with tool results or silently switch request modes.
	env = append(env, "CLAUDE_CODE_MAX_RETRIES=0", "CLAUDE_CODE_DISABLE_NONSTREAMING_FALLBACK=1",
		"CLAUDE_CODE_DISABLE_REPLAYED_THINKING_PROBE=1", "CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1",
		"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1")
	if !official {
		env = append(env, "ANTHROPIC_API_KEY="+o.APIKey, "ANTHROPIC_BASE_URL="+strings.TrimRight(o.BaseURL, "/"))
	}
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--include-partial-messages", "--verbose",
		"--restricted", "--settings", restrictedSettings, "--tools", "", "--permission-mode", "dontAsk",
		"--strict-mcp-config", "--mcp-config", mcpFile, "--disable-slash-commands", "--setting-sources", "", "--no-session-persistence"}
	if prompt != "" {
		args = append(args, "--system-prompt-file", prompt, "--model", o.Model)
	}
	if !official {
		args = append(args, "--bare")
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	if len(t.catalog.specs) > 0 {
		names := make([]string, 0, len(t.catalog.specs))
		for _, s := range t.catalog.specs {
			names = append(names, mcpPrefix+s.Name)
		}
		args = append(args, "--allowedTools", strings.Join(names, ","))
	}
	return start(t.ctx, exe.command(dir, env, args...))
}

func (t *turn) claudeRequest(p *process, mcp *mcpBridge, req request) error {
	content := []fields{{"type": "text", "text": req.text}}
	for _, img := range req.images {
		content = append(content, img.claude())
	}
	if err := p.send(fields{"type": "user", "session_id": "", "parent_tool_use_id": nil, "message": fields{"role": "user", "content": content}}); err != nil {
		return err
	}
	if err := p.in.Close(); err != nil {
		return errProcess
	}
	return t.claudeEvents(p, mcp)
}

// Check the live process as well as the separate auth status command. Do not
// send any user content until the CLI has acknowledged its actual auth source.
func (t *turn) claudeInit(p *process, official bool) (gjson.Result, error) {
	info, err := t.claudeControl(p, "initialize")
	if err != nil {
		return gjson.Result{}, err
	}
	if info.Get("current_permission_mode").String() != "dontAsk" {
		return gjson.Result{}, errIsolation
	}
	if err := checkClaudeAccount(info.Get("account"), official); err != nil {
		return gjson.Result{}, err
	}
	settings, err := t.claudeControl(p, "get_settings")
	if err != nil {
		return gjson.Result{}, err
	}
	if err := checkClaudeSettings(settings.Get("effective")); err != nil {
		return gjson.Result{}, err
	}
	return info.Get("models"), nil
}

func checkClaudeAccount(account gjson.Result, official bool) error {
	if account.Get("apiProvider").String() != "firstParty" {
		return errSource
	}
	key, token := account.Get("apiKeySource").String(), account.Get("tokenSource").String()
	if !official {
		if key != "ANTHROPIC_API_KEY" || (token != "" && token != "none") {
			return errSource
		}
		return nil
	}
	if key != "none" && key != "" {
		return errSource
	}
	// auth status already confirmed claude.ai. A reported credential source
	// takes precedence over plan metadata, which may outlive a login change.
	if token == "claude.ai" {
		return nil
	}
	plan := account.Get("subscriptionType")
	if token != "" || plan.Type != gjson.String || strings.TrimSpace(plan.String()) == "" || plan.String() == "none" {
		return errSource
	}
	return nil
}

func checkClaudeSettings(settings gjson.Result) error {
	// Restricted mode still honors managed policies. Fail closed when a policy
	// could add hooks, modify the selected backend or run a credential helper.
	if !settings.IsObject() || settings.Get("disableAllHooks").Type != gjson.True {
		return errIsolation
	}
	for _, field := range []string{"hooks", "env", "apiKeyHelper", "managedMcpServers", "awsAuthRefresh", "awsCredentialExport", "forceLoginMethod", "modelOverrides"} {
		if settings.Get(field).Exists() {
			return fmt.Errorf("受管理设置可能改变工具或请求来源：%w", errIsolation)
		}
	}
	for _, enabled := range settings.Get("enabledPlugins").Map() {
		if enabled.Type != gjson.False {
			return errIsolation
		}
	}
	return nil
}

func (t *turn) claudeControl(p *process, command string) (gjson.Result, error) {
	if err := p.send(fields{"type": "control_request", "request_id": command, "request": fields{"subtype": command}}); err != nil {
		return gjson.Result{}, err
	}
	deadline := time.Now().Add(25 * time.Second)
	for {
		frame, err := p.next(t.ctx, time.Until(deadline))
		if err != nil {
			return gjson.Result{}, err
		}
		m := gjson.ParseBytes(frame)
		if m.Get("type").String() == "system" && m.Get("subtype").String() != "init" {
			continue
		}
		res := m.Get("response")
		if m.Get("type").String() != "control_response" || res.Get("request_id").String() != command || res.Get("subtype").String() != "success" || !res.Get("response").IsObject() {
			return gjson.Result{}, errIsolation
		}
		return res.Get("response"), nil
	}
}

func (img image) claude() fields {
	return fields{"type": "image", "source": fields{"type": "base64", "media_type": img.mime, "data": img.data}}
}

func (c catalog) validateInit(m gjson.Result) error {
	if !m.Get("tools").IsArray() || !m.Get("mcp_servers").IsArray() || m.Get("permissionMode").String() != "dontAsk" || len(m.Get("skills").Array()) > 0 || len(m.Get("plugins").Array()) > 0 {
		return fmt.Errorf("Claude Code 初始化（权限模式或附加插件）：%w", errIsolation)
	}
	servers := m.Get("mcp_servers").Array()
	if len(c.specs) > 0 && (len(servers) != 1 || servers[0].Get("name").String() != "lathe" || servers[0].Get("status").String() != "connected") {
		return fmt.Errorf("Claude Code 的 Lathe MCP 未独立连接：%w", errIsolation)
	}
	if len(c.specs) == 0 && len(servers) > 0 {
		return errIsolation
	}
	seen := map[string]bool{}
	for _, item := range m.Get("tools").Array() {
		name, ok := strings.CutPrefix(item.String(), mcpPrefix)
		if !ok || c.names[name] == "" || seen[name] {
			return fmt.Errorf("Claude Code 返回了未声明或重复的工具：%w", errIsolation)
		}
		seen[name] = true
	}
	if len(seen) != len(c.specs) {
		return fmt.Errorf("Claude Code 只加载了 %d/%d 个工具：%w", len(seen), len(c.specs), errIsolation)
	}
	return nil
}

func (t *turn) claudeEvents(p *process, mcp *mcpBridge) error {
	ready, hasText := false, false
	pending := map[string]string{}
	var usage claudeUsage
	for {
		// Tool/approval waits are governed by the host context, not a network timer.
		frame, err := p.next(t.ctx, 24*time.Hour)
		if err != nil {
			return err
		}
		m := gjson.ParseBytes(frame)
		switch m.Get("type").String() {
		case "system":
			switch m.Get("subtype").String() {
			case "api_retry", "model_refusal_fallback":
				return errors.New("Claude Code 请求失败，已停止自动重试或切换模型")
			}
			if m.Get("subtype").String() != "init" {
				continue
			}
			if ready {
				return errProtocol
			}
			if err := t.catalog.validateInit(m); err != nil {
				return err
			}
			ready = true
			close(mcp.ready)
		case "stream_event":
			if !ready {
				return errIsolation
			}
			v := m.Get("event")
			if u := usage.stream(v); u != nil {
				t.emit(event{usage: u})
			}
			switch v.Get("type").String() {
			case "content_block_start":
				if v.Get("content_block.type").String() == "tool_use" {
					wire, ok := strings.CutPrefix(v.Get("content_block.name").String(), mcpPrefix)
					id := v.Get("content_block.id").String()
					if !ok || t.catalog.names[wire] == "" || id == "" || pending[id] != "" {
						return errIsolation
					}
					pending[id] = wire
				}
			case "content_block_delta":
				switch v.Get("delta.type").String() {
				case "text_delta":
					text := v.Get("delta.text").String()
					hasText = hasText || text != ""
					t.emitText(text, false)
				case "thinking_delta":
					t.emitText(v.Get("delta.thinking").String(), true)
				}
			}
		case "assistant":
			if m.Get("error").String() != "" {
				return errors.New("Claude Code 请求失败，请检查客户端授权、模型和服务地址")
			}
			for _, block := range m.Get("message.content").Array() {
				if block.Get("type").String() != "tool_use" {
					continue
				}
				wire, ok := strings.CutPrefix(block.Get("name").String(), mcpPrefix)
				id := block.Get("id").String()
				if !ready || !ok || t.catalog.names[wire] == "" || id == "" || pending[id] != wire {
					return errIsolation
				}
				if !mcp.expect(id, wire, block.Get("input").Raw) {
					return errPair
				}
			}
		case "user":
			for _, block := range m.Get("message.content").Array() {
				if block.Get("type").String() != "tool_result" {
					continue
				}
				id := block.Get("tool_use_id").String()
				if pending[id] == "" || !mcp.answered(id) {
					return errPair
				}
				delete(pending, id)
			}
		case "result":
			if u := usage.result(m.Get("usage")); ready && u != nil {
				t.emit(event{usage: u})
			}
			if m.Get("subtype").String() != "success" || m.Get("is_error").Bool() || len(m.Get("permission_denials").Array()) > 0 {
				return errors.New("Claude Code 请求失败或未获工具许可，请检查客户端授权、模型和 MCP 设置")
			}
			if !ready || len(pending) > 0 {
				return errPair
			}
			if !hasText {
				t.emitText(m.Get("result").String(), false)
			}
			return nil
		case "control_request":
			return errIsolation
		}
	}
}

// Keep the JSON object intact across the MCP round-trip; compare by value,
// since the CLI may reorder object keys between stream-json and tools/call.
func decodeObject(raw []byte) (map[string]any, error) {
	var out map[string]any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if !object(raw) || d.Decode(&out) != nil {
		return nil, errProtocol
	}
	return out, nil
}
