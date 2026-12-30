package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

const codexSearchModel = "gpt-6.3-astra"

func TestCLICodexSearchPreflight(t *testing.T) {
	for _, tc := range []struct{ test, want string }{
		{"live", ""}, {"disabled", ""}, {"notIsolated", "隔离"},
		{"managed", ""}, {"hostHook", "本地钩子"}, {"threadHook", "本地钩子"}, {"unknownHook", "钩子状态"},
		{"environment", "空执行环境"}, {"network", "网络隔离"}, {"exec", "shell_tool"}, {"file", "view_image"},
		{"roots", "工作区根目录"}, {"cwd", "临时工作目录"}, {"notReadOnly", "隔离"}, {"unknownMode", "普通线程"},
		{"missing", "未确认关闭"}, {"moreFeatures", "清单不完整"}, {"mcp", "MCP"}, {"moreMCP", "MCP"},
		{"unsupported", "供应商"}, {"cached", "实时搜索"},
	} {
		t.Run(tc.test, func(t *testing.T) {
			dir := t.TempDir()
			search := tc.test != "disabled" && tc.test != "notIsolated"
			o := Options{Protocol: config.ProtocolCodexCLI, Model: codexSearchModel, WebSearch: search}
			var replies []string
			reply := func(id int, result fields) {
				raw, err := json.Marshal(fields{"id": id, "result": result})
				if err != nil {
					t.Fatal(err)
				}
				replies = append(replies, string(raw))
			}
			hooks := func(id int) {
				h := fields{"cwd": dir, "hooks": []fields{}, "warnings": []string{}, "errors": []string{}}
				if tc.test == "managed" {
					var active []fields
					for _, name := range []string{"preToolUse", "postToolUse", "userPromptSubmit"} {
						active = append(active, fields{"source": "system", "trustStatus": "managed", "isManaged": true, "enabled": true, "eventName": name})
					}
					h["hooks"] = active
				}
				if id == 6 && tc.test == "hostHook" {
					h["hooks"] = []fields{{"source": "user", "trustStatus": "trusted", "isManaged": false, "enabled": true, "eventName": "userPromptSubmit"}}
				}
				if id == 7 && tc.test == "threadHook" {
					h["hooks"] = []fields{{"enabled": true}}
				}
				if tc.test == "unknownHook" {
					delete(h, "errors")
				}
				reply(id, fields{"data": []fields{h}})
			}
			if search {
				hooks(6)
			}
			thread := fields{"id": "th", "cwd": dir, "ephemeral": true, "environments": []fields{}}
			if tc.test == "environment" {
				thread["environments"] = []fields{{"id": "local"}}
			}
			sandbox := fields{"type": "readOnly", "networkAccess": tc.test == "network"}
			started := fields{"thread": thread, "cwd": dir, "runtimeWorkspaceRoots": []string{}, "model": o.Model, "modelProvider": "lathe", "approvalPolicy": "never", "sandbox": sandbox, "instructionSources": []string{}, "isolatedDynamicTools": tc.test == "disabled"}
			switch tc.test {
			case "managed", "notIsolated":
				delete(started, "isolatedDynamicTools")
			case "unknownMode":
				started["isolatedDynamicTools"] = nil
			case "roots":
				started["runtimeWorkspaceRoots"] = []string{dir}
			case "cwd":
				thread["cwd"] = "other"
			case "notReadOnly":
				sandbox["type"] = "workspaceWrite"
			}
			reply(3, started)
			if search {
				hooks(7)
				features := []fields{}
				for _, name := range codexLocalFeatures {
					if tc.test == "missing" && name == "shell_tool" {
						continue
					}
					enabled := (tc.test == "exec" && name == "shell_tool") || (tc.test == "file" && name == "view_image")
					features = append(features, fields{"name": name, "enabled": enabled})
				}
				if tc.test == "managed" {
					features = append(features, fields{"name": "unified_exec", "enabled": true}, fields{"name": "hooks", "enabled": true})
				}
				flags := fields{"data": features, "nextCursor": nil}
				if tc.test == "moreFeatures" {
					flags["nextCursor"] = "more"
				}
				reply(8, flags)
				servers := fields{"data": []fields{}, "nextCursor": nil}
				if tc.test == "mcp" {
					servers["data"] = []fields{{"name": "builtin"}}
				}
				if tc.test == "moreMCP" {
					servers["nextCursor"] = "more"
				}
				reply(9, servers)
				reply(10, fields{"webSearch": tc.test != "unsupported"})
				mode := "live"
				if tc.test == "cached" {
					mode = "cached"
				}
				reply(11, fields{"config": fields{"web_search": mode}})
			}
			reply(4, fields{"turn": fields{"id": "t"}})
			replies = append(replies, `{"method":"turn/completed","params":{"turn":{"id":"t","status":"completed"}}}`)
			p, sent := catalogProcess(t, replies...)
			live := &turn{ctx: t.Context(), catalog: catalog{specs: []function{{Name: "read", Input: json.RawMessage(`{}`)}}}}
			id, err := live.codexThread(p, o, "lathe", dir, "fixture-system", false)
			if err == nil {
				err = live.sendCodexTurn(p, id, request{text: "fixture-private"}, "")
			}
			wire := sent()
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(wire, "fixture-private") || strings.Contains(wire, "turn/start") {
					t.Fatalf("expected rejection before input (%s): %v", tc.want, err)
				}
				if tc.test == "hostHook" && strings.Contains(wire, "thread/start") {
					t.Fatal("created thread before checking host hooks")
				}
				return
			}
			if err != nil || strings.Count(wire, "fixture-private") != 1 {
				t.Fatal("turn was not sent exactly once", err)
			}
			args := strings.Join(codexArgs(false, search), " ")
			if strings.Contains(args, `web_search="live"`) != search || strings.Contains(args, `web_search="disabled"`) == search {
				t.Fatal("wrong search mode")
			}
			if strings.Contains(args, "--disable hooks") == search {
				t.Fatal("wrong hook startup policy")
			}
			gjson.ForEachLine(wire, func(m gjson.Result) bool {
				if m.Get("method").Str == "experimentalFeature/list" {
					for _, name := range m.Get("params.names").Array() {
						if name.Str == "hooks" || name.Str == "unified_exec" {
							t.Fatal("infrastructure flag treated as a tool permission")
						}
					}
				}
				if m.Get("method").Str == "thread/start" {
					v := m.Get("params")
					if search && (v.Get("config.features.hooks").Exists() || v.Get("config.features.unified_exec").Exists() || !emptyArray(v.Get("runtimeWorkspaceRoots")) || !emptyArray(v.Get("environments"))) {
						t.Fatal("search changed host policy or enabled local access")
					}
					if v.Get("isolatedDynamicTools").Bool() == search || v.Get("allowProviderModelFallback").Type != gjson.False || v.Get("dynamicTools.#").Int() != 1 || v.Get("dynamicTools.0.name").Str != "read" || search && v.Get("config.features.shell_tool").Type != gjson.False {
						t.Fatal("changed client tools, isolation or model fallback")
					}
				}
				return true
			})
		})
	}
}

func TestCLICodexSearchHookTrust(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"source", "project"}, {"source", "plugin"}, {"isManaged", false}, {"isManaged", nil},
		{"trustStatus", "trusted"}, {"enabled", nil}, {"enabled", "true"}, {"pluginId", "local"},
		{"environmentId", "other"}, {"eventName", "sessionStart"}, {"eventName", "unknown"},
	} {
		valid := fields{"enabled": true, "source": "system", "isManaged": true, "trustStatus": "managed", "eventName": "userPromptSubmit"}
		other := fields{}
		for k, v := range valid {
			other[k] = v
		}
		if tc.value == nil {
			delete(other, tc.field)
		} else {
			other[tc.field] = tc.value
		}
		entry := fields{"cwd": dir, "hooks": []fields{valid, other}, "warnings": []string{}, "errors": []string{}}
		check := func() error {
			raw, err := json.Marshal(fields{"data": []fields{entry}})
			if err != nil {
				t.Fatal(err)
			}
			return checkCodexHooks(gjson.ParseBytes(raw), dir)
		}
		if check() == nil {
			t.Fatalf("accepted conflicting or missing %s=%v", tc.field, tc.value)
		}
		other["enabled"] = false
		if err := check(); err != nil {
			t.Fatalf("disabled hook rejected: %v", err)
		}
	}
}

func TestCLICodexSearchPromptDecision(t *testing.T) {
	const started = `{"id":4,"result":{"turn":{"id":"t"}}}`
	const done = `{"method":"turn/completed","params":{"threadId":"th","turn":{"id":"t","status":"completed"}}}`
	const delta = `{"method":"item/agentMessage/delta","params":{"threadId":"th","turnId":"t","delta":"fixture-answer"}}`
	for _, status := range []string{"completed", "failed", "blocked", "stopped"} {
		for _, early := range []bool{true, false} {
			decision := `{"method":"hook/completed","params":{"threadId":"th","turnId":"t","run":{"eventName":"userPromptSubmit","status":"` + status + `","statusMessage":"fixture-private"}}}`
			frames := []string{started, decision, delta, done}
			if early {
				frames[0], frames[1] = frames[1], frames[0]
			}
			p, sent := catalogProcess(t, frames...)
			live := &turn{ctx: t.Context(), events: make(chan event, 4)}
			err := live.sendCodexTurn(p, "th", request{text: "fixture"}, "")
			allowed := status == "completed" || status == "failed"
			if (err == nil) != allowed || strings.Count(sent(), `"turn/start"`) != 1 {
				t.Fatalf("prompt status=%s early=%t: %v", status, early, err)
			}
			if allowed {
				if len(live.events) != 1 || (<-live.events).chunk.Content != "fixture-answer" {
					t.Fatal("expected only the model reply after the hook")
				}
			} else if len(live.events) != 0 {
				t.Fatal("processed model output after a prompt refusal")
			}
			if err != nil && (!strings.Contains(err.Error(), "提示词钩子") || strings.Contains(err.Error(), "fixture-private")) {
				t.Fatal("unexpected prompt error", err)
			}
		}
	}
}

func TestCLICodexSearchAfterFailedHook(t *testing.T) {
	const hook = `{"method":"hook/completed","params":{"threadId":"th","turnId":"t","run":{"eventName":"userPromptSubmit","status":"failed","entries":[{"kind":"error","text":"fixture-private"}]}}}`
	const start = `{"id":4,"result":{"turn":{"id":"t"}}}`
	const failure = `{"message":"fixture-private","codexErrorInfo":"usageLimitExceeded"}`
	for _, tc := range []struct {
		name   string
		frames []string
		event  string
		want   error
	}{
		{"rpc", []string{hook, `{"id":4,"error":` + failure + `}`}, "turn/start", nil},
		{"notification", []string{start, hook, `{"method":"error","params":{"threadId":"th","turnId":"t","willRetry":false,"error":` + failure + `}}`}, "error", nil},
		{"turn", []string{hook, start, `{"method":"turn/completed","params":{"threadId":"th","turn":{"id":"t","status":"failed","error":` + failure + `}}}`}, "turn/completed", nil},
		{"earlyThread", []string{strings.Replace(hook, `"th"`, `"other"`, 1), start}, "", errPair},
		{"foreignTurn", []string{start, strings.Replace(hook, `"t"`, `"other"`, 1)}, "", errPair},
		{"unknown", []string{start, hook, strings.Replace(hook, `"failed"`, `"unknown"`, 1)}, "", errProtocol},
		{"noCompletion", []string{start, hook}, "", errProcess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, sent := catalogProcess(t, tc.frames...)
			live := &turn{ctx: t.Context(), events: make(chan event, 4)}
			err := live.sendCodexTurn(p, "th", request{text: "fixture"}, "")
			if err == nil || strings.Contains(err.Error(), "fixture-private") || strings.Count(sent(), `"turn/start"`) != 1 || len(live.events) != 0 {
				t.Fatal("lost failure, exposed private output, or replayed turn")
			}
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
				return
			}
			var failure *CodexError
			if !errors.As(err, &failure) || failure.Event != tc.event || failure.Type != "usageLimitExceeded" {
				t.Fatalf("expected the original Codex failure, got %v", err)
			}
		})
	}
}

func TestCLICodexSearchPairing(t *testing.T) {
	const begin = `{"method":"item/started","params":{"threadId":"th","turnId":"t","item":{"type":"webSearch","id":"s","query":"term"}}}`
	const end = `{"method":"item/completed","params":{"threadId":"th","turnId":"t","item":{"type":"webSearch","id":"s","action":{"type":"search","queries":["one","two"]},"results":[{"title":"opaque"}]}}}`
	const done = `{"method":"turn/completed","params":{"turn":{"id":"t","status":"completed"}}}`
	for _, tc := range []struct {
		frames   []string
		disabled bool
		want     error
	}{
		{[]string{begin, end, done}, false, nil}, {[]string{begin}, true, errIsolation}, {[]string{end}, false, errPair},
		{[]string{begin, done}, false, errPair}, {[]string{begin, begin}, false, errPair}, {[]string{begin, end, end}, false, errPair},
		{[]string{begin, strings.Replace(end, `"id":"s"`, `"id":"other"`, 1)}, false, errPair},
		{[]string{strings.Replace(begin, `"turnId":"t"`, `"turnId":"other"`, 1)}, false, errPair},
		{[]string{strings.Replace(begin, "webSearch", "commandExecution", 1)}, false, errIsolation},
	} {
		p, _ := catalogProcess(t, tc.frames...)
		var updates []CodexSearch
		live := &turn{ctx: t.Context(), events: make(chan event, 8)}
		if !tc.disabled {
			live.onSearch = func(e CodexSearch) { updates = append(updates, e) }
		}
		err := live.codexEvents(p, "th", "t")
		if !errors.Is(err, tc.want) {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
		if err != nil {
			continue
		}
		live.emit(event{final: true})
		r, w := schema.Pipe[*schema.Message](1)
		pending, err := live.step(t.Context(), nil, catalog{}, w, nil)
		w.Close()
		r.Close()
		if pending || err != nil || len(updates) != 2 || updates[0].Completed || !updates[1].Completed || updates[0].ID != updates[1].ID || strings.Join(updates[0].Queries, ",") != "term" || strings.Join(updates[1].Queries, ",") != "one,two" {
			t.Fatal("bad native search pair", updates, err)
		}
	}
}

// Opt-in, no turn/start, no user home, no API calls or browser login.
func TestCLICodexLocalPreflight(t *testing.T) {
	if os.Getenv("LATHE_TEST_CODEX_PREFLIGHT") != "1" {
		t.Skip("requires local Codex")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: "http://127.0.0.1:1/v1", APIKey: "synthetic", Model: codexSearchModel, WebSearch: true}
	client, err := locate(program(o.Protocol))
	if err != nil {
		t.Fatal(err)
	}
	p, provider, err := codexProcess(ctx, o, client, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if err = codexInit(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	thread, err := (&turn{ctx: ctx}).codexThread(p, o, provider, dir, "", false)
	if err != nil || thread == "" {
		t.Fatal("local search preflight did not authorize the empty thread", err)
	}
	t.Log("local Codex search preflight passed; turn/start not called")
}
