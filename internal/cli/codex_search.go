package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tidwall/gjson"
)

// Request and verify the actual tool gates. unified_exec controls command
// resumption, not access to shell_tool. Check hook policy via hooks/list.
var codexLocalFeatures = []string{
	"shell_tool", "view_image", "code_mode", "code_mode_host", "js_repl",
	"multi_agent", "multi_agent_v2", "multi_environment_mcp", "request_permissions_tool",
	"apps", "plugins", "image_generation", "goals", "memories", "sleep_tool",
	"browser_use", "browser_use_external", "in_app_browser", "computer_use", "remote_control",
	"remote_plugin", "tool_suggest", "default_mode_request_user_input",
}

func configureCodexSearch(params, cfg fields) {
	params["useSearchMcp"] = false
	params["runtimeWorkspaceRoots"] = []string{}
	features := fields{}
	for _, name := range codexLocalFeatures {
		features[name] = false
	}
	cfg["features"] = features
	cfg["agents"] = fields{"enabled": false}
}

func emptyArray(v gjson.Result) bool { return v.IsArray() && len(v.Array()) == 0 }

func searchBlocked(reason string) error {
	return fmt.Errorf("Codex 原生联网搜索：%s。未发送本轮消息，请关闭会话联网搜索后重试", reason)
}

func (p *process) checkCodexSearch(ctx context.Context, started gjson.Result, dir string) error {
	thread := started.Get("thread.id").Str
	// Codex omits this optional acknowledgement for ordinary threads. It
	// is not proof of isolation: verify effective access independently below.
	if isolated := started.Get("isolatedDynamicTools"); isolated.Exists() && isolated.Type != gjson.False {
		return searchBlocked("客户端未确认原生搜索所需的普通线程")
	}
	if thread == "" || started.Get("thread.ephemeral").Type != gjson.True || !emptyArray(started.Get("thread.environments")) || started.Get("sandbox.networkAccess").Type != gjson.False {
		return searchBlocked("未确认临时线程、空执行环境或本地网络隔离")
	}
	if filepath.Clean(started.Get("cwd").Str) != filepath.Clean(dir) || filepath.Clean(started.Get("thread.cwd").Str) != filepath.Clean(dir) || !emptyArray(started.Get("runtimeWorkspaceRoots")) {
		return searchBlocked("未确认临时工作目录或工作区根目录为空")
	}
	if err := p.checkSearchHooks(ctx, dir, thread); err != nil {
		return err
	}
	features, err := p.exchange(ctx, 8, "experimentalFeature/list", fields{"threadId": thread, "names": codexLocalFeatures, "limit": len(codexLocalFeatures)})
	if err != nil {
		return searchCheckError(ctx, "线程工具状态", err)
	}
	if err := checkCodexFeatures(features); err != nil {
		return err
	}
	servers, err := p.exchange(ctx, 9, "mcpServerStatus/list", fields{"threadId": thread, "limit": 1})
	if err != nil {
		return searchCheckError(ctx, "内置 MCP 清单", err)
	}
	if !emptyArray(servers.Get("data")) || servers.Get("nextCursor").Raw != "null" {
		return searchBlocked("无法确认 Codex 内置 MCP 清单为空")
	}
	caps, err := p.exchange(ctx, 10, "modelProvider/capabilities/read", fields{})
	if err != nil {
		return searchCheckError(ctx, "供应商能力", err)
	}
	if caps.Get("webSearch").Type != gjson.True {
		return searchBlocked("当前供应商未确认支持原生搜索")
	}
	cfg, err := p.exchange(ctx, 11, "config/read", fields{"cwd": dir, "includeLayers": false})
	if err != nil {
		return searchCheckError(ctx, "实时搜索模式", err)
	}
	if cfg.Get("config.web_search").Str != "live" {
		return searchBlocked("客户端未确认实时搜索模式")
	}
	return nil
}

func searchCheckError(ctx context.Context, field string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w：%w", searchBlocked("无法核验"+field), err)
}

// Query the working directory before startup and then the loaded thread.
// An empty environment selection cannot clear a managed host hook.
func (p *process) checkSearchHooks(ctx context.Context, dir, thread string) error {
	id, args := 6, fields{"cwds": []string{dir}}
	if thread != "" {
		id, args = 7, fields{"threadId": thread}
	}
	result, err := p.exchange(ctx, id, "hooks/list", args)
	if err != nil {
		return searchCheckError(ctx, "钩子清单", err)
	}
	return checkCodexHooks(result, dir)
}

func checkCodexHooks(v gjson.Result, dir string) error {
	rows := v.Get("data")
	if !rows.IsArray() || len(rows.Array()) != 1 {
		return searchBlocked("钩子清单不完整")
	}
	entry := rows.Array()[0]
	if filepath.Clean(entry.Get("cwd").Str) != filepath.Clean(dir) || !emptyArray(entry.Get("errors")) || !emptyArray(entry.Get("warnings")) || !entry.Get("hooks").IsArray() {
		return searchBlocked("工作目录的钩子状态不明确")
	}
	for _, h := range entry.Get("hooks").Array() {
		if h.Get("enabled").Type == gjson.False {
			continue
		}
		if h.Get("enabled").Type != gjson.True || h.Get("source").Str != "system" || h.Get("isManaged").Type != gjson.True || h.Get("trustStatus").Str != "managed" {
			return searchBlocked("存在非系统托管或状态未知的本地钩子")
		}
		if h.Get("pluginId").Type != gjson.Null || h.Get("environmentId").Type != gjson.Null {
			return searchBlocked("本地钩子关联了插件或执行环境")
		}
		switch h.Get("eventName").Str {
		case "userPromptSubmit", "preToolUse", "postToolUse":
			// Codex owns these policy decisions; Lathe never invokes a hook.
		default:
			return searchBlocked("存在未经确认的系统钩子事件")
		}
	}
	return nil
}

// A prompt refusal can precede the turn/start reply. Never echo a hook's
// free-form output. Tool-level decisions stay scoped to that tool in Codex.
func codexPromptHookError(run gjson.Result) error {
	if run.Get("eventName").Str != "userPromptSubmit" {
		return nil
	}
	switch run.Get("status").Str {
	case "completed", "failed":
		// Codex applies the hook's failure policy before notifying us. A
		// blocking failure is already "blocked"; otherwise await the turn.
		return nil
	case "blocked", "stopped":
		return errors.New("Codex 的提示词钩子已阻止本轮提交，请检查本机策略")
	default:
		return errProtocol
	}
}

func checkCodexFeatures(v gjson.Result) error {
	if !v.Get("data").IsArray() || v.Get("nextCursor").Raw != "null" {
		return searchBlocked("本地工具状态清单不完整")
	}
	states := map[string]gjson.Type{}
	for _, feature := range v.Get("data").Array() {
		name := feature.Get("name").Str
		if _, exists := states[name]; exists || name == "" {
			return searchBlocked("本地工具状态不唯一")
		}
		states[name] = feature.Get("enabled").Type
	}
	for _, name := range codexLocalFeatures {
		if states[name] == gjson.True {
			return searchBlocked("客户端仍启用了 " + name)
		}
	}
	for _, name := range codexLocalFeatures {
		if states[name] != gjson.False {
			return searchBlocked("客户端未确认关闭 " + name)
		}
	}
	return nil
}

// Only pass typed search metadata to the host. No raw results, model text,
// inferred citations or billing counters are derived from these notifications.
type CodexSearch struct {
	ID, Action, URL, Pattern string
	Queries                  []string
	Completed                bool
}

type searchObserverKey struct{}

func WithCodexSearchObserver(ctx context.Context, observe func(CodexSearch)) context.Context {
	return context.WithValue(ctx, searchObserverKey{}, observe)
}

func codexSearchItem(seen map[string]bool, item gjson.Result, completed bool) (*CodexSearch, error) {
	id := item.Get("id").Str
	running, known := seen[id]
	if strings.TrimSpace(id) == "" || len(id) > 512 || (completed && !running) || (!completed && known) {
		return nil, errPair
	}
	seen[id] = !completed
	a := item.Get("action")
	e := &CodexSearch{ID: id, Completed: completed, Action: a.Get("type").Str}
	switch e.Action {
	case "openPage", "findInPage":
		e.URL, e.Pattern = a.Get("url").Str, a.Get("pattern").Str
	case "search", "other", "":
		for _, q := range a.Get("queries").Array() {
			if len(e.Queries) >= 64 {
				break
			}
			if q.Str != "" {
				e.Queries = append(e.Queries, q.Str)
			}
		}
		if q := a.Get("query").Str; q != "" {
			e.Queries = append(e.Queries, q)
		}
		if len(e.Queries) == 0 && item.Get("query").Str != "" {
			e.Queries = []string{item.Get("query").Str}
		}
	default:
		return nil, errors.New("Codex 返回了未知的联网搜索操作")
	}
	return e, nil
}
