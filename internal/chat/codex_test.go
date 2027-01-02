package chat

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/google/uuid"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/process"
	"lathe/internal/skills"
	"lathe/internal/store"
)

// A private link to this test binary is the only executable named codex on
// the fixture PATH. No upstream, installed CLI, shell command or user profile.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "codex" {
		if len(os.Args) > 2 && os.Args[1] == "debug" && os.Args[2] == "models" {
			serveCodexCatalogFixture()
			return
		}
		if os.Args[1] == "app-server" {
			serveCodexFixture()
			return
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

type frame = map[string]any

func serveCodexFixture() {
	scan := bufio.NewScanner(os.Stdin)
	scan.Buffer(make([]byte, 4096), 2<<20)
	out := json.NewEncoder(os.Stdout)
	check := func(ok bool, why string) {
		if ok {
			return
		}
		_ = os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "failure"), []byte(why), 0600)
		os.Exit(2)
	}
	send := func(v frame) { check(out.Encode(v) == nil, "stdout") }
	read := func(method string) gjson.Result {
		check(scan.Scan(), "missing "+method)
		v := gjson.Parse(scan.Text())
		check(v.Get("method").String() == method, "want "+method+", got "+v.Get("method").String())
		return v
	}
	reply := func(m gjson.Result, r frame) { send(frame{"id": m.Get("id").Value(), "result": r}) }
	callAudio := func(thread, turnID, path string) gjson.Result {
		params := frame{"threadId": thread, "turnId": turnID, "callId": "audio-" + turnID, "tool": "read_audio", "arguments": frame{"path": path}}
		if thread != "debug" {
			params["namespace"] = "lathe_media"
		}
		send(frame{"id": 83, "method": "item/tool/call", "params": params})
		answer := read("")
		check(answer.Get("id").Int() == 83, "mismatched audio request")
		return answer.Get("result")
	}
	checkAudio := func(result gjson.Result, want string) {
		check(result.Get("success").Bool() && result.Get("contentItems.#").Int() == 2 &&
			result.Get("contentItems.0.type").Str == "inputText" && !strings.Contains(result.Get("contentItems.0.text").Str, "base64") &&
			result.Get("contentItems.1.type").Str == "inputAudio" && result.Get("contentItems.1.audioUrl").Str == want, "incorrect audio tool output")
	}
	// 只使用模型在附件清单里看见的路径，禁止从本机测试数据猜测路径。
	readAudio := func(input gjson.Result, thread, turnID, name, want string) string {
		check(input.Get("#").Int() == 1 && input.Get("0.type").Str == "text" &&
			!strings.Contains(input.Raw, "data:audio/") && !strings.Contains(input.Raw, "YXVkaW8=") &&
			!strings.Contains(input.Raw, tinyWAV), "audio content in initial input")
		var path string
		for _, line := range strings.Split(input.Get("0.text").Str, "\n") {
			if strings.HasPrefix(line, "- "+name+"（") {
				_, rest, ok := strings.Cut(line, "，path=")
				check(ok && strings.HasSuffix(rest, "，工具=read_audio"), "missing audio reader or path")
				path = strings.TrimSuffix(rest, "，工具=read_audio")
			}
		}
		check(strings.HasPrefix(path, ".lathe/attachments/") && filepath.IsLocal(path), "missing workspace audio attachment reference")
		checkAudio(callAudio(thread, turnID, path), want)
		return path
	}
	args := strings.Join(os.Args[2:], " ")
	provider := "lathe"
	if strings.Contains(args, `cli_auth_credentials_store="file"`) {
		provider = "openai"
		check(strings.Contains(args, `model_provider="openai"`), "wrong official provider")
		check(os.Getenv("LATHE_MODEL_API_KEY") == "", "explicit key reached official session")
		check(filepath.Base(filepath.Dir(os.Getenv("CODEX_HOME"))) == "codex-accounts", "wrong official account home")
	} else if filepath.Base(os.Getenv("CODEX_HOME")) == "local-profile" {
		provider = "local-gateway"
		check(!strings.Contains(args, "model_provider") && os.Getenv("LATHE_MODEL_API_KEY") == "", "local provider was overridden")
	} else {
		check(os.Getenv("LATHE_MODEL_API_KEY") == "codex-stdio-fixture" || strings.Contains(args, `model_provider="lathe"`), "missing key or offline probe")
	}
	native := strings.Contains(args, "features.image_generation=false")
	if native {
		for _, arg := range []string{"features.image_generation=false", "features.multi_agent_v2=false", "agents.enabled=false", "tools.experimental_request_user_input.enabled=false", "shell_environment_policy.exclude", "features.plugins=false", "project_doc_max_bytes=0"} {
			check(strings.Contains(args, arg), "missing "+arg)
		}
	}
	check(!strings.Contains(args, "codex-stdio-fixture") && filepath.IsAbs(os.Getenv("CODEX_HOME")), "credential isolation")
	check(!strings.Contains(args, "features.prefer_search_mcp"), "unsupported CLI override")
	live := strings.Contains(args, `web_search="live"`)
	if strings.Contains(args, "lathe_schedule") {
		serveScheduledCodex(read, reply, send, check, live)
		return
	}
	check(strings.Contains(args, `supports_standalone_web_search=true`) == (live && provider == "lathe"), "wrong standalone search grant")
	check(!live || strings.Contains(args, "sandbox_workspace_write.network_access=false"), "search changed shell network access")
	init := read("initialize")
	check(init.Get("params.capabilities.experimentalApi").Bool(), "experimental capability")
	reply(init, frame{})
	read("initialized")
	if provider == "openai" {
		reply(read("modelProvider/list"), frame{"defaultProviderId": "openai", "data": []frame{{"id": "openai", "settings": frame{"type": "openai"}, "baseUrl": nil}}})
		reply(read("account/read"), frame{"account": frame{"type": "chatgpt"}, "userId": filepath.Base(os.Getenv("CODEX_HOME")), "requiresOpenaiAuth": true})
	} else if provider == "local-gateway" {
		reply(read("modelProvider/list"), frame{"defaultProviderId": provider, "data": []frame{{"id": "openai"}, {"id": provider}}})
	}
	if provider != "lathe" && !native {
		check(!strings.Contains(args, "model_catalog_json"), "profile preflight received an override")
		return
	}
	if !native {
		start := read("thread/start")
		p := start.Get("params")
		if !p.Get("ephemeral").Bool() && p.Get("cwd").Str == os.Getenv("CODEX_HOME") {
			serveCodexMetadataFixture(start, read, reply, check)
			return
		}
		checkCodexInputCatalog(p.Get("model").Str, check)
		if p.Get(`dynamicTools.#(name=="session_list")`).Exists() {
			serveScheduledControl(start, read, reply, send, check)
			return
		}
		check(p.Get("isolatedDynamicTools").Bool() && p.Get("ephemeral").Bool(), "unisolated subagent")
		check(!p.Get(`dynamicTools.#(name=="read_video")`).Exists(), "debug registered video reader")
		reply(start, frame{"thread": frame{"id": "debug"}, "modelProvider": provider, "model": p.Get("model").String(),
			"isolatedDynamicTools": true, "approvalPolicy": "never", "sandbox": frame{"type": "readOnly"}, "instructionSources": []string{}})
		turn := read("turn/start")
		input := turn.Get("params.input")
		if p.Get(`dynamicTools.#(name=="submit_polish")`).Exists() {
			check(p.Get("dynamicTools.#").Int() == 1 && p.Get("dynamicTools.0.inputSchema.required.#").Int() == 5, "unexpected polish tools")
			check(input.Get("0.type").String() == "text" && strings.Contains(input.Get("0.text").String(), "改写草稿"), "missing polish draft")
			if input.Get("#").Int() != 1 {
				check(input.Get("#").Int() == 3 && input.Get("1.type").String() == "image" &&
					input.Get("1.url").String() == "data:image/png;base64,"+codexPicture().Base64Data &&
					input.Get("2.type").String() == "audio" && input.Get("2.url").String() == codexRecording().Base64Data, "polish input mismatch")
			}
			file, err := os.OpenFile(filepath.Join(filepath.Dir(os.Args[0]), "polish-attempts"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
			check(err == nil, "record polish request")
			_, err = fmt.Fprintln(file, input.Get("#").Int())
			check(err == nil && file.Close() == nil, "record polish input count")
			reply(turn, frame{"turn": frame{"id": "debug-turn"}})
			args := frame{"concise": "精简", "structured": "结构", "steps": "步骤", "constraints": "约束", "acceptance": "验收"}
			if strings.Contains(input.Get("0.text").String(), "缺少字段") {
				delete(args, "acceptance")
			}
			send(frame{"id": 81, "method": "item/tool/call", "params": frame{"threadId": "debug", "turnId": "debug-turn",
				"callId": "draft", "tool": "submit_polish", "arguments": args}})
			// 润色只消费调用参数，不执行函数，也不继续下一次模型请求。
			check(!scan.Scan(), "polish unexpectedly executed a tool")
			return
		}
		check(p.Get(`dynamicTools.#(name=="read_audio")`).Exists() && !strings.Contains(input.Raw, codexPicture().Base64Data), "debug media not isolated")
		reply(turn, frame{"turn": frame{"id": "debug-turn"}})
		readAudio(input, "debug", "debug-turn", "sound.wav", codexRecording().Base64Data)
		if strings.Contains(input.Get("0.text").String(), "pic.png") {
			check(p.Get(`dynamicTools.#(name=="read_img")`).Exists(), "missing debug image reader")
			send(frame{"id": 82, "method": "item/tool/call", "params": frame{"threadId": "debug", "turnId": "debug-turn",
				"callId": "debug-img", "tool": "read_img", "arguments": frame{"path": "pic.png"}}})
			answer := read("")
			check(answer.Get("id").Int() == 82 && answer.Get("result.success").Bool() &&
				answer.Get("result.contentItems.#").Int() == 2 && answer.Get("result.contentItems.1.type").String() == "inputImage" &&
				answer.Get("result.contentItems.1.imageUrl").String() == "data:image/png;base64,"+codexPicture().Base64Data &&
				!strings.Contains(answer.Raw, "YXVkaW8="), "debug source or tool result mismatch")
		}
		send(frame{"method": "item/agentMessage/delta", "params": frame{"threadId": "debug", "turnId": "debug-turn", "itemId": "text", "delta": "native audio"}})
		send(frame{"method": "turn/completed", "params": frame{"threadId": "debug", "turn": frame{"id": "debug-turn", "status": "completed"}}})
		return
	}
	cfg := read("config/read")
	work := cfg.Get("params.cwd").String()
	reply(cfg, frame{"config": frame{
		"mcp_servers": frame{"unrelated": frame{"enabled": true}},
		"features":    frame{"code_mode": frame{"direct_only_tool_namespaces": []string{"existing"}}},
	}})
	roots := read("skills/extraRoots/set")
	paths := roots.Get("params.extraRoots").Array()
	check(len(paths) == 2 && paths[0].String() == skills.ProjectDir(work), "project/global skill roots")
	reply(roots, frame{})
	var entries []frame
	for _, path := range paths {
		entries = append(entries, frame{"name": "fixture", "path": filepath.Join(path.String(), "fixture", "SKILL.md"), "enabled": true})
	}
	entries = append(entries, frame{"name": "outside", "path": filepath.Join(work, "outside", "SKILL.md"), "enabled": true})
	reply(read("skills/list"), frame{"data": []frame{{"cwd": work, "skills": entries, "errors": []string{}}}})
	check(scan.Scan(), "missing thread request")
	start := gjson.Parse(scan.Text())
	_, lost := os.Stat(filepath.Join(work, "missing-rollout"))
	if lost == nil && (start.Get("method").Str == "thread/resume" || start.Get("method").Str == "thread/fork") {
		check(start.Get("params.threadId").Str == "primary", "missing rollout target")
		send(frame{"id": start.Get("id").Value(), "error": frame{"code": -32600, "message": "no rollout found for thread id primary"}})
		start = read("thread/start")
		check(!start.Get("params.threadId").Exists() && !start.Get("params.beforeTurnId").Exists() && !start.Get("params.lastTurnId").Exists() && !start.Get("params.excludeTurns").Exists(), "stale resume parameters")
	}
	method := start.Get("method").String()
	p := start.Get("params")
	checkCodexInputCatalog(p.Get("model").Str, check)
	sandbox := frame{"type": "readOnly", "networkAccess": false}
	if p.Get("sandbox").String() == "danger-full-access" {
		sandbox = frame{"type": "dangerFullAccess"}
	} else {
		check(p.Get("sandbox").String() == "read-only", "thread sandbox")
	}
	check(p.Get("cwd").String() == work && p.Get("approvalPolicy").String() == "untrusted" && p.Get("approvalsReviewer").String() == "user", "thread policy")
	check(p.Get("config.projects").Map()[work].Get("trust_level").String() == "untrusted", "implicit trust not blocked")
	check(!p.Get("isolatedDynamicTools").Bool() && !p.Get("ephemeral").Bool() && p.Get("modelProvider").String() == provider, "thread scope")
	check(!p.Get("useSearchMcp").Bool(), "enabled search MCP")
	instructions := p.Get("developerInstructions").String()
	check(!p.Get("baseInstructions").Exists(), "native thread must keep Codex base instructions")
	check(strings.Count(instructions, "fixture-rule") == 1 && !strings.Contains(instructions, "read_skill"), "session prompt")
	check(strings.Contains(instructions, "优先使用 Codex 原生联网搜索") == live, "wrong search instruction for this turn")
	check(p.Get(`config.mcp_servers\.unrelated\.enabled`).Type == gjson.False, "native MCP not disabled")
	rules := p.Get(`config.skills\.config`).Array()
	check(len(rules) == 3 && rules[0].Get("enabled").Bool() && !rules[1].Get("enabled").Bool() && !rules[2].Get("enabled").Bool(), "skill precedence")
	thread := "primary"
	trace, _ := os.ReadFile(filepath.Join(work, "test-attempts"))
	if method == "thread/start" && (lost == nil || len(trace) != 0) {
		thread = fmt.Sprintf("fresh-%d", strings.Count(string(trace), "\n"))
	}
	echo := fmt.Sprintf("lathe_%x", sha256.Sum256([]byte("mcp__mini__echo")))[:31]
	switch method {
	case "thread/start":
		check(p.Get("disableImplicitProjectTrust").Bool(), "project trust")
		names := map[string]bool{}
		for _, spec := range p.Get("dynamicTools").Array() {
			if spec.Get("name").Str == "lathe_ui" {
				check(spec.Get("type").Str == "namespace" && spec.Get("tools.#").Int() == 1 && spec.Get("tools.0.name").Str == "ask_user", "wrong direct question group")
				spec = spec.Get("tools.0")
				check(spec.Get("type").Str == "function" && spec.Get("inputSchema.properties.question.type").Str == "string" && !spec.Get("deferLoading").Bool(), "wrong ask schema")
			} else if spec.Get("name").Str == "lathe_media" {
				check(spec.Get("type").Str == "namespace" && spec.Get("tools.#").Int() == 1 && spec.Get("tools.0.name").Str == "read_audio", "wrong direct audio group")
				spec = spec.Get("tools.0")
				check(spec.Get("inputSchema.properties.path.type").Str == "string" && strings.Contains(spec.Get("inputSchema.properties.path.description").Str, "工作区"), "missing workspace audio path")
			} else {
				check(spec.Get("name").Str != "ask_user" && spec.Get("name").Str != "read_audio" && spec.Get("type").Str == "function", "flat direct tool or unexpected namespace")
			}
			check(!names[spec.Get("name").String()], "duplicate dynamic tool")
			names[spec.Get("name").String()] = true
			if spec.Get("name").String() == echo {
				check(spec.Get("inputSchema.properties.text.type").String() == "string", "MCP schema lost")
				thread = "with-mcp"
			}
		}
		check(!names["mcp__mini__echo"] && names[echo] == strings.Contains(p.Get("developerInstructions").String(), "mcp__mini__echo → "+echo), "MCP name mapping")
		for _, name := range []string{"ask_user", "run_command_background", "stop_background_task", "list_subagents", "run_subagent", "stop_subagent_task"} {
			check(names[name], "missing "+name)
		}
		for _, name := range []string{"read", "write", "edit", "grep", "glob", "bash", "todo_write", "skill_list", "read_skill", "view_image", "read_img"} {
			check(!names[name], "duplicate tool "+name)
		}
		check(!names["read_video"] && names["read_audio"], "Codex needs a stable audio reader and no video tool")
	case "thread/fork":
		check(p.Get("threadId").String() == thread && !p.Get("dynamicTools").Exists(), "fork boundary")
		if p.Get("beforeTurnId").Exists() {
			check(p.Get("beforeTurnId").String() == "redo" && !p.Get("lastTurnId").Exists(), "redo boundary")
			thread = "replacement"
		} else {
			check(p.Get("lastTurnId").String() == "first", "branch boundary")
			thread = "branch"
		}
	case "thread/resume":
		check(p.Get("threadId").String() == thread && !p.Get("dynamicTools").Exists() && p.Get("excludeTurns").Bool(), "resume boundary")
	default:
		check(false, "unknown thread method")
	}
	reply(start, frame{"thread": frame{"id": thread, "ephemeral": false}, "cwd": work, "model": p.Get("model").String(), "modelProvider": provider, "approvalPolicy": "untrusted", "approvalsReviewer": "user", "sandbox": sandbox, "instructionSources": []string{}})
	reply(read("mcpServerStatus/list"), frame{"data": []frame{{"name": "unrelated", "runtimeStatus": "disabled", "tools": frame{}}}})
	check(scan.Scan(), "missing turn")
	turn := gjson.Parse(scan.Text())
	id := turn.Get("params.input.0.text").String()
	if _, current, ok := strings.Cut(id, "\n本轮输入：\n"); ok && current == "catalog-switch" {
		check(method == "thread/start" && strings.Contains(id, "ok-anchor"), "missing history across model switch")
		id = current
	}
	if history, current, ok := strings.Cut(id, "\n本轮输入：\n"); ok && (strings.HasPrefix(current, "test-retry-") || current == "rebuilt" || current == "redo" && lost == nil) {
		check(method == "thread/start" && thread != "primary" && strings.Count(history, "ok-anchor") == 1 && !strings.Contains(history, current), "duplicate input or missing history")
		id = current
		if id == "redo" {
			id = "rebuilt"
		}
	}
	var imagePath string
	if strings.HasPrefix(id, "附件（") {
		check(strings.Count(id, "，工具=read_audio") == 2 && strings.Index(id, "a.wav") < strings.Index(id, "sound.wav"), "wrong audio-only list")
		id = "audio-only"
	}
	if text, list, ok := strings.Cut(id, "\n\n附件"); ok && (text == "attachments-once" || strings.HasPrefix(text, "audio-")) {
		check(!strings.Contains(list, "read_img") && !strings.Contains(list, "read_video") && strings.Contains(list, "，工具=read_audio"), "incorrect media hint")
		check(!strings.Contains(id, "YXVkaW8=") && !strings.Contains(id, "data:audio/"), "inline audio in text")
		check(turn.Get("params.input.#").Int() == 1 && turn.Get("params.input.0.type").Str == "text", "expected only metadata")
		if text == "attachments-once" {
			check(strings.Contains(list, "view_image"), "missing native image hint")
			for _, line := range strings.Split(list, "\n") {
				if strings.HasPrefix(line, "- image.png（") {
					_, imagePath, _ = strings.Cut(line, "，path=")
				}
			}
			check(filepath.IsLocal(imagePath), "missing workspace image path")
			_, err := os.Stat(filepath.Join(work, filepath.FromSlash(imagePath)))
			check(err == nil, "native image is not available in workspace")
		}
		id = text
		if text == "audio-redo" {
			id = "redo"
		}
	}
	if strings.HasSuffix(id, "\n本轮输入：\nnew-model") {
		check(method == "thread/start" && strings.Contains(id, "attachments-once"), "missing history on model change")
		check(turn.Get("params.input.#").Int() == 1 && !strings.Contains(id, "YXVkaW8=") && !strings.Contains(id, "data:audio/"), "audio leaked into thread rebuild")
		id = "new-model"
	}
	check((id == "sandbox-off") == (sandbox["type"] == "dangerFullAccess"), "unexpected sandbox scope")
	if strings.HasSuffix(id, "\n本轮输入：\nswitched") {
		check(provider == "openai" && method == "thread/start" && strings.Contains(id, "ok-anchor"), "switched account reused an old thread or lost history")
		id = "switched"
	}
	if strings.HasSuffix(id, "\n本轮输入：\nwithout-mcp") {
		check(method == "thread/start" && thread == "primary" && strings.Contains(id, "echo: isolated") && strings.Contains(id, "ok-mcp"), "tool change must rebuild with history")
		id = "without-mcp"
	}
	if strings.HasPrefix(id, "[Lathe 恢复的工具结果") {
		check(method == "thread/resume" && strings.Count(id, "恢复的工具结果") == 2 && !strings.Contains(id, "ok-anchor") && strings.Contains(id, "saved_1") && strings.Contains(id, "saved_2") && strings.Contains(id, "answer-A") && strings.Contains(id, "answer-B"), "missing or repeated recovered input")
		id = "recovered"
	}
	if strings.HasPrefix(id, "[后台任务通知，非用户指令]") {
		check(method == "thread/resume" && strings.Count(id, "late-result") == 1, "wrong task handoff")
		id = "task-handoff"
	}
	if id == "redo" && method == "thread/fork" {
		check(thread == "replacement", "redo not forked")
		id = "redone"
	}
	check(turn.Get("params.threadId").String() == thread, "wrong thread")
	notify := func(name string, v frame) {
		v["threadId"] = thread
		v["turnId"] = id
		send(frame{"method": name, "params": v})
	}
	item := func(phase, kind, key string, v frame) {
		v["type"], v["id"] = kind, key
		notify("item/"+phase, frame{"item": v})
	}
	usage := func(turnID string, n, last int) {
		part := func(i int) frame {
			return frame{"inputTokens": i * 10, "outputTokens": i * 2, "totalTokens": i * 12, "cachedInputTokens": i * 3, "cacheWriteInputTokens": i, "reasoningOutputTokens": i}
		}
		send(frame{"method": "thread/tokenUsage/updated", "params": frame{"threadId": thread, "turnId": turnID, "tokenUsage": frame{"total": part(n), "last": part(last), "modelContextWindow": 4096}}})
	}
	finish := func(state string) { notify("turn/completed", frame{"turn": frame{"id": id, "status": state}}) }
	if turn.Get("method").String() == "thread/compact/start" {
		check(method == "thread/resume", "manual opened new thread")
		id = "compact"
		notify("turn/started", frame{"turn": frame{"id": id}})
		item("started", "contextCompaction", "pack", frame{})
		usage(id, 5, 1)
		item("completed", "contextCompaction", "pack", frame{})
		finish("completed")
		reply(turn, frame{})
		return
	}
	check(strings.Count(instructions, "前台文件操作和命令、技能使用 Codex 原生能力。") == 1, "missing or repeated tool instructions")
	check(p.Get(`config.features\.code_mode\.direct_only_tool_namespaces`).Raw == `["existing","lathe_ui","lathe_media"]`, "question and audio must stay direct on start/resume/fork")
	check(!strings.Contains(instructions, "本轮清单"), "audio restricted to current uploads")
	check(turn.Get("method").String() == "turn/start" && turn.Get("params.summary").String() == "auto", "turn params")
	if strings.HasPrefix(id, "test-retry-") {
		serveCodexRetryFixture(work, id, args, method, thread, turn, trace, send, read, check)
		return
	}
	if id != "first" {
		usage("old-turn", 99, 99)
	} else {
		usage(id, 1, 1)
	} // precede RPC acknowledgement
	reply(turn, frame{"turn": frame{"id": id}})
	switch id {
	case "window-start":
		check(method == "thread/start" && strings.Contains(args, "-c model_context_window=200000 "), "initial model window missing")
		usage(id, 1, 1)
	case "window-resume":
		check(method == "thread/resume" && strings.Contains(args, "-c model_context_window=272000 "), "new window did not reach resumed thread")
		usage(id, 2, 1)
	case "sandbox-off", "sandbox-on":
		check((id == "sandbox-on") == (method == "thread/resume"), "sandbox change replaced thread")
	case "cancel-one":
		// Same command and cwd, but independent handles. Approval must not
		// prevent the reader from checking or terminating a parallel command.
		list := func() gjson.Result {
			m := read("thread/backgroundTerminals/list")
			check(m.Get("params.threadId").String() == thread && m.Get("id").Type == gjson.String, "terminal list scope")
			return m
		}
		terminals := []frame{{"itemId": "peer", "processId": "4122"}, {"itemId": "target", "processId": "4123"}}
		for _, row := range terminals {
			item("started", "commandExecution", row["itemId"].(string), frame{"processId": row["processId"], "command": "fixture-command", "cwd": work, "source": "unifiedExecStartup"})
		}
		a, b := list(), list()
		check(a.Get("id").String() != b.Get("id").String(), "duplicate query id")
		reply(b, frame{"data": terminals})
		reply(a, frame{"data": terminals})
		item("started", "commandExecution", "approval", frame{"command": "fixture-review"})
		send(frame{"id": "review", "method": "item/commandExecution/requestApproval", "params": frame{"threadId": thread, "turnId": id, "itemId": "approval", "command": "fixture-review"}})
		recheck := list()
		notify("item/commandExecution/terminalInteraction", frame{"itemId": "target", "processId": "4123", "stdin": ""})
		notify("item/commandExecution/outputDelta", frame{"itemId": "target", "delta": "partial"})
		reply(recheck, frame{"data": terminals[:1], "nextCursor": "page-two"})
		next := list()
		check(next.Get("params.cursor").String() == "page-two", "lost terminal cursor")
		reply(next, frame{"data": terminals[1:], "nextCursor": nil})
		terminate := read("thread/backgroundTerminals/terminate")
		check(terminate.Get("params.processId").String() == "4123" && terminate.Get("params.threadId").String() == thread && len(terminate.Get("params").Map()) == 2, "wrong terminal")
		item("completed", "commandExecution", "target", frame{"processId": "4123", "status": "failed", "exitCode": 137, "aggregatedOutput": "actual terminal output"})
		usage(id, 1, 1) // let the test inspect the stored in-flight snapshot
		decision := read("")
		check(decision.Get("id").String() == "review" && decision.Get("result.decision").String() == "decline", "approval lost")
		item("completed", "commandExecution", "approval", frame{"status": "declined"})
		steer := read("turn/steer")
		check(steer.Get("params.expectedTurnId").String() == id && steer.Get("params.input.0.text").String() == "guide", "steer lost")
		reply(steer, frame{"turnId": id})
		item("completed", "commandExecution", "peer", frame{"status": "completed", "exitCode": 0, "aggregatedOutput": "peer output"})
		item("completed", "agentMessage", "msg", frame{"text": "continued after cancel"})
		finish("completed")
		reply(terminate, frame{"terminated": true}) // intentionally after turn/completed
		return
	case "stop-native", "stop-next", "stop-during-cancel":
		if id == "stop-during-cancel" {
			item("started", "commandExecution", "cmd", frame{"processId": "8123", "command": "fixture-command"})
			reply(read("thread/backgroundTerminals/list"), frame{"data": []frame{{"itemId": "cmd", "processId": "8123"}}})
			read("thread/backgroundTerminals/list")
		} else {
			item("started", "webSearch", "lookup", frame{"query": "fixture"})
			item("started", "fileChange", "patch", frame{})
		}
		usage(id, 1, 1)
		interrupt := read("turn/interrupt")
		check(interrupt.Get("params.turnId").String() == id && interrupt.Get("params.threadId").String() == thread, "wrong stop target")
		reply(interrupt, frame{})
		finish("interrupted")
		return
	case "search-on", "search-off", "search-again":
		check(p.Get("model").String() == "gpt-6.3-astra" || p.Get("model").String() == "gpt-6-astra", "wrong search model")
		check((method == "thread/start") == (id == "search-on"), "search change replaced thread")
		check(live == (id != "search-off") && strings.Contains(args, `web_search="disabled"`) == !live, "wrong search mode")
		if live {
			item("started", "webSearch", id, frame{"query": "", "action": nil})
			data := frame{"action": frame{"type": "search", "queries": []string{"fixture"}}}
			if id == "search-again" {
				data["error"] = frame{"code": 404, "message": "fixture-secret"}
			}
			item("completed", "webSearch", id, data)
		}
	case "attachments-once":
		item("completed", "imageView", "img", frame{"path": imagePath})
		usage(id, 3, 1)
	case "audio-save":
		path := readAudio(turn.Get("params.input"), thread, id, "sample.mp3", "data:audio/mpeg;base64,YXVkaW8=")
		// 模拟 CLI 在 thread/resume 后仍记得上次调用的参数，不向下一轮用户输入追加路径。
		check(os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "last-audio-path"), []byte(path), 0600) == nil, "remember audio path")
	case "audio-again":
		path, err := os.ReadFile(filepath.Join(filepath.Dir(os.Args[0]), "last-audio-path"))
		check(err == nil && method == "thread/resume" && turn.Get("params.input.#").Int() == 1, "lost previous tool path")
		checkAudio(callAudio(thread, id, string(path)), "data:audio/mpeg;base64,bmV3")
	case "audio-disk":
		checkAudio(callAudio(thread, id, "音乐/clip.mp3"), "data:audio/mpeg;base64,ZGlzaw==")
	case "audio-missing", "audio-outside", "audio-format", "audio-empty", "audio-large":
		probe := map[string]struct{ path, reason string }{
			"audio-missing": {"absent.mp3", "没有找到"}, "audio-outside": {"../secret.mp3", "工作区"},
			"audio-format": {"clip.flac", "格式"}, "audio-empty": {"empty.mp3", "空文件"}, "audio-large": {"large.mp3", "上限"},
		}[id]
		res := callAudio(thread, id, probe.path)
		check(!res.Get("success").Bool() && res.Get("contentItems.#").Int() == 1 && strings.Contains(res.Get("contentItems.0.text").Str, probe.reason), "wrong workspace failure: "+id)
	case "audio-unsupported":
		readAudio(turn.Get("params.input"), thread, id, "sound.wav", codexRecording().Base64Data)
		failure := frame{"codexErrorInfo": "other", "message": "The selected model does not support uploaded audio. Choose an audio-capable model or remove the attachment."}
		notify("turn/completed", frame{"turn": frame{"id": id, "status": "failed", "error": failure}})
		return
	case "audio-max", "audio-persistent":
		check(turn.Get("params.effort").String() == strings.TrimPrefix(id, "audio-"), "missing native reasoning effort")
		check(p.Get("model").String() == "gpt-6.3-astra", "wrong audio model")
		readAudio(turn.Get("params.input"), thread, id, "sound.wav", codexRecording().Base64Data)
		usage(id, 3, 1)
	case "audio-resume":
		check(method == "thread/resume" && turn.Get("params.input.#").Int() == 1, "resent historical recording")
		usage(id, 3, 1)
	case "audio-live", "audio-tool":
		if id == "audio-tool" {
			send(frame{"method": "item/tool/call", "id": 71, "params": frame{"threadId": thread, "turnId": id, "callId": "ask_audio", "namespace": "lathe_ui", "tool": "ask_user", "arguments": frame{"question": "audio?"}}})
			answer := read("")
			check(answer.Get("id").Int() == 71 && answer.Get("result.success").Bool() && answer.Get("result.contentItems.#").Int() == 1 && !strings.Contains(answer.Raw, "补充录音"), "audio steering became a tool result")
		} else {
			usage(id, 3, 1)
		}
		steer := read("turn/steer")
		check(steer.Get("params.expectedTurnId").String() == id && strings.HasPrefix(steer.Get("params.input.0.text").String(), "补充录音"), "wrong audio steering envelope")
		reply(steer, frame{"turnId": id})
		readAudio(steer.Get("params.input"), thread, id, "sound.wav", codexRecording().Base64Data)
	case "mcp":
		check(method == "thread/start" && thread == "with-mcp" && live, "missing Lathe MCP or native search")
		item("started", "dynamicToolCall", "call_echo", frame{})
		send(frame{"method": "item/tool/call", "id": "rpc-echo", "params": frame{"threadId": thread, "turnId": id, "callId": "call_echo", "tool": echo, "arguments": frame{"text": "isolated"}}})
		answer := read("")
		check(answer.Get("id").String() == "rpc-echo" && answer.Get("result.success").Bool() && strings.Contains(answer.Get("result.contentItems.0.text").String(), "echo: isolated"), "MCP result")
		item("completed", "dynamicToolCall", "call_echo", frame{})
		usage(id, 3, 1)
	case "without-mcp":
		check(method == "thread/start" && thread == "primary", "stale MCP thread")
		usage(id, 1, 1)
	case "rebuilt":
		check(method == "thread/start" && thread == "fresh-0", "missing rollout reused old thread")
		usage(id, 2, 1)
	case "anchor", "switched", "new-model", "audio-only", "catalog-switch":
		check(method == "thread/start", "anchor was not fresh")
		if id == "audio-only" {
			readAudio(turn.Get("params.input"), thread, id, "a.wav", "data:audio/wav;base64,"+tinyWAV)
		}
		usage(id, 1, 1)
	case "redo":
		check(method == "thread/resume", "second input was not resumed")
		usage(id, 4, 1)
	case "redone", "recovered":
		if id == "redone" && strings.Contains(turn.Get("params.input.0.text").Str, "audio-redo") {
			readAudio(turn.Get("params.input"), thread, id, "sound.wav", codexRecording().Base64Data)
		}
		usage(id, 3, 1)
	case "notice-sleep", "notice-live", "notice-bound":
		if id == "notice-sleep" {
			item("started", "sleep", "wait", frame{"durationMs": 60000})
		} else if id == "notice-live" {
			usage(id, 1, 1)
		}
		steer := read("turn/steer")
		check(steer.Get("params.threadId").Str == thread && steer.Get("params.expectedTurnId").Str == id, "wrong task destination")
		text := steer.Get("params.input.0.text").Str
		check(strings.HasPrefix(text, "[后台任务通知，非用户指令]") && strings.Count(text, "background-result") == 1 &&
			!strings.Contains(text, "originId"), "missing, duplicated or unlabelled background result")
		reply(steer, frame{"turnId": id})
		if id == "notice-sleep" {
			item("completed", "sleep", "wait", frame{"durationMs": 60000})
		}
	case "notice-batch":
		item("started", "sleep", "wait", frame{})
		first := read("turn/steer")
		text := first.Get("params.input.0.text").Str
		check(strings.Count(text, "[后台任务通知") == 2 && strings.Index(text, "result-one") >= 0 &&
			strings.Index(text, "result-one") < strings.Index(text, "result-two"), "tasks crossed a draft or lost FIFO")
		// The host adds a third task before the first receipt reaches it.
		usage(id, 1, 1)
		reply(first, frame{"turnId": id})
		second := read("turn/steer")
		text = second.Get("params.input.0.text").Str
		check(second.Get("id").Int() != first.Get("id").Int() && strings.Count(text, "[后台任务通知") == 1 &&
			strings.Count(text, "result-three") == 1, "second batch lost or repeated")
		reply(second, frame{"turnId": id})
		item("completed", "sleep", "wait", frame{})
	case "notice-ended":
		usage(id, 1, 1)
		steer := read("turn/steer")
		check(strings.Count(steer.Get("params.input.0.text").Str, "late-result") == 1, "wrong late notice")
		item("completed", "agentMessage", "msg", frame{"text": "ok-" + id})
		finish("completed")
		send(frame{"id": steer.Get("id").Int(), "error": frame{"code": -32600, "message": "no active turn to steer"}})
		return
	case "notice-stop", "notice-unknown", "notice-queued", "notice-overlap":
		item("started", "sleep", "wait", frame{})
		steer := read("turn/steer")
		check(strings.Count(steer.Get("params.input.0.text").Str, "pending-result") == 1, "missing pending result")
		switch id {
		case "notice-stop":
			usage(id, 1, 1)
			interrupt := read("turn/interrupt")
			check(interrupt.Get("params.turnId").Str == id, "wrong interrupted turn")
			reply(interrupt, frame{})
			finish("interrupted")
			reply(steer, frame{"turnId": id})
			return
		case "notice-unknown", "notice-queued":
			if id == "notice-queued" {
				usage(id, 1, 1)
			}
			reply(steer, frame{"turnId": "another-turn"})
			return
		case "notice-overlap":
			send(frame{"method": "item/tool/call", "id": 72, "params": frame{"threadId": thread, "turnId": id,
				"callId": "overlap", "namespace": "lathe_ui", "tool": "ask_user", "arguments": frame{"question": "continue?"}}})
			reply(steer, frame{"turnId": id})
			answer := read("")
			check(answer.Get("id").Int() == 72 && strings.Contains(answer.Raw, "yes") &&
				!strings.Contains(answer.Raw, "pending-result"), "task repeated in tool reply")
			item("completed", "sleep", "wait", frame{})
		}
	case "notice-review":
		item("started", "commandExecution", "review", frame{"command": "fixture-review"})
		send(frame{"id": "approve", "method": "item/commandExecution/requestApproval", "params": frame{
			"threadId": thread, "turnId": id, "itemId": "review", "command": "fixture-review"}})
		check(read("").Get("result.decision").Str == "decline", "task bypassed approval")
		item("completed", "commandExecution", "review", frame{"status": "declined"})
		guide := read("turn/steer")
		check(guide.Get("params.input.0.text").Str == "first-guide", "task overtook user steer")
		reply(guide, frame{"turnId": id})
		steer := read("turn/steer")
		check(strings.Count(steer.Get("params.input.0.text").Str, "pending-result") == 1, "task stranded after guide")
		reply(steer, frame{"turnId": id})
	case "task-handoff":
		usage(id, 2, 1)
	case "receipt-followup":
		check(method == "thread/resume" && !strings.Contains(turn.Raw, "pending-result"), "blind replay after uncertain delivery")
		usage(id, 2, 1)
	case "notice":
		send(frame{"method": "item/tool/call", "id": 71, "params": frame{"threadId": thread, "turnId": id, "callId": "notice_ask", "namespace": "lathe_ui", "tool": "ask_user", "arguments": frame{"question": "deliver?"}}})
		answer := read("")
		text := answer.Get("result.contentItems.0.text").String()
		check(answer.Get("id").Int() == 71 && answer.Get("result.success").Bool() && strings.Contains(text, "yes") && strings.Count(text, "background-result") == 1, "background result not delivered")
	case "first":
		check(method == "thread/start" && strings.Contains(args, `web_search="live"`), "search flag")
		usage(id, 1, 1)
		notify("turn/plan/updated", frame{"plan": []frame{{"step": "inspect", "status": "inProgress"}}})
		notify("item/reasoning/summaryTextDelta", frame{"itemId": "r", "summaryIndex": 0, "delta": "public"})
		notify("item/reasoning/textDelta", frame{"itemId": "r", "delta": "not-public"})
		item("completed", "reasoning", "r", frame{"summary": []string{"public summary"}, "content": []string{"not-public"}})
		item("started", "webSearch", "search", frame{"query": "fixture"})
		item("completed", "webSearch", "search", frame{"action": frame{"type": "search", "queries": []string{"fixture"}}})
		item("started", "commandExecution", "cmd", frame{"command": "fixture-command", "cwd": work})
		send(frame{"id": "approval", "method": "item/commandExecution/requestApproval", "params": frame{"threadId": thread, "turnId": id, "itemId": "cmd", "command": "fixture-command", "cwd": work, "availableDecisions": []string{"accept", "acceptForSession", "decline"}}})
		answer := read("")
		check(answer.Get("id").String() == "approval" && answer.Get("result.decision").String() == "decline", "wrong approval")
		item("completed", "commandExecution", "cmd", frame{"status": "declined"})
		send(frame{"method": "item/tool/call", "id": 71, "params": frame{"threadId": thread, "turnId": id, "callId": "call_ask", "namespace": "lathe_ui", "tool": "ask_user", "arguments": frame{"question": "fixture?"}}})
		answer = read("")
		check(answer.Get("id").Int() == 71 && answer.Get("result.success").Bool() && strings.Contains(answer.Get("result.contentItems.0.text").String(), "yes"), "dynamic result")
		usage(id, 2, 1)
		item("completed", "imageView", "img", frame{"path": "sample.png"})
	case "second":
		check(method == "thread/resume" && strings.Contains(args, `web_search="disabled"`), "resume resent history or kept search")
		notify("item/agentMessage/delta", frame{"itemId": "preface", "delta": "开头🧩"})
		item("completed", "agentMessage", "preface", frame{"text": "开头🧩"})
		item("completed", "reasoning", "preface-reason", frame{"summary": []string{"计划🧰"}})
		item("started", "commandExecution", "before-guide", frame{"command": "before", "cwd": work})
		usage(id, 4, 2)
		var guides []string
		for len(guides) < 2 {
			steer := read("turn/steer")
			check(steer.Get("params.expectedTurnId").String() == id && steer.Get("params.threadId").String() == thread, "misrouted guide")
			guides = append(guides, strings.Split(steer.Get("params.input.0.text").String(), "\n\n")...)
			reply(steer, frame{"turnId": id})
		}
		check(strings.Join(guides, ",") == "guide,follow-up", "guides reordered or duplicated")
		item("completed", "commandExecution", "before-guide", frame{"status": "completed", "exitCode": 0, "aggregatedOutput": "done"})
		item("completed", "imageView", "after-guide", frame{"path": "after.png"})
	case "fork":
		check(method == "thread/fork" && thread == "branch", "branch not forked")
		usage(id, 3, 1)
	case "stop":
		check(method == "thread/resume", "stop not resumed")
		item("started", "commandExecution", "stopping", frame{"command": "fixture-command", "cwd": work})
		usage(id, 6, 1)
		interrupt := read("turn/interrupt")
		check(interrupt.Get("params.turnId").String() == id && interrupt.Get("params.threadId").String() == thread, "interrupt target")
		reply(interrupt, frame{})
		usage(id, 7, 1)
		finish("interrupted")
		return
	case "fail":
		usage(id, 8, 1)
		finish("failed")
		return
	case "gateway-denied":
		notify("error", frame{"willRetry": true, "error": frame{"message": "HTTP 502 earlier attempt"}})
		body := `{"error":{"type":"permission_error","code":"model_not_allowed","param":"model","message":"This model is disabled for this project. codex-stdio-fixture Bearer private-token https://gateway.invalid/private prompt: private-input"},"debug":"private-body"}`
		notify("turn/completed", frame{"turn": frame{"id": id, "status": "failed", "error": frame{
			"message":           "unexpected status 403 Forbidden: " + body + ", url: http://127.0.0.1:1/v1/responses, request id: req-denied",
			"codexErrorInfo":    frame{"httpConnectionFailed": frame{"httpStatusCode": 403}},
			"additionalDetails": "private-dump",
		}}})
		return
	case "gateway-forbidden":
		notify("error", frame{"willRetry": false, "error": frame{
			"message": "Forbidden", "requestId": "req-403-abc", "additionalDetails": "private-dump",
		}})
		return
	default:
		check(false, "unexpected turn input; history was resent")
	}
	notify("item/agentMessage/delta", frame{"itemId": "msg", "delta": "ok"})
	item("completed", "agentMessage", "msg", frame{"text": "ok-" + id})
	finish("completed")
}

type codexFixture struct {
	t             *testing.T
	ctx           context.Context
	s             *Service
	db            *store.Store
	work, childID string
	check         func(error)
	queue         <-chan any
	seen          []int64
}

func newCodexFixture(t *testing.T) *codexFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	s, db, _, _ := newTestService(t)
	t.Cleanup(s.Close)
	dir, work := t.TempDir(), t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			msg, _ := os.ReadFile(filepath.Join(dir, "failure"))
			t.Fatalf("%v (fixture: %s)", err, msg)
		}
	}
	bin, err := os.Executable()
	check(err)
	name := "codex"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	check(os.Link(bin, filepath.Join(dir, name)))
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("ZDOTDIR", dir)
	if runtime.GOOS != "windows" {
		settings, err := db.LoadSettings(ctx)
		check(err)
		settings.CommandShell = "sh"
		check(db.SaveSettings(ctx, settings))
	}
	check(os.WriteFile(filepath.Join(work, "AGENTS.md"), []byte("fixture-rule"), 0600))
	for _, root := range []string{skills.ProjectDir(work), skills.GlobalDir(s.cfg.DataDir)} {
		check(os.MkdirAll(filepath.Join(root, "fixture"), 0700))
		check(os.WriteFile(filepath.Join(root, "fixture", "SKILL.md"), []byte("---\nname: fixture\ndescription: fixture\n---\nbody"), 0600))
	}
	check(db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "isolated", Protocol: config.ProtocolCodexCLI, BaseURL: "http://127.0.0.1:1/v1", APIKey: "codex-stdio-fixture", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}))
	model, err := db.CreateModel(ctx, store.Model{
		ID: "fixture", ProviderID: "p1", Name: "gpt-5.4", ContextWindow: 200000,
		Capabilities: config.CapabilityWebSearch, NativeTools: `{"codex-cli":["web_search"]}`,
	})
	check(err)
	_, err = db.CreateSession(ctx, store.Session{ID: "main", ProviderID: "p1", ModelID: model.ID, Title: "fixture", WorkDir: work, Approval: config.ApprovalSuggest})
	check(err)
	child, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "fixture-child", ProviderID: "p1", ModelID: model.ID, Instruction: "fixture child"})
	check(err)
	check(s.SetSessionSubAgents(ctx, "main", []string{child.ID}))
	queue := make(chan any, 128)
	s.emitter = queueHook(func(_ string, v any) {
		switch v.(type) {
		case events.Usage, events.Approval, events.Ask, events.Done, events.Tool, events.Search, events.Retry, events.RetryOK, events.Error, events.Task:
			queue <- v
		}
	})
	s.approver = newApprovalRequester(s.emitter, db)
	s.asker = newSessionAsker(s.emitter, db)
	return &codexFixture{t: t, ctx: ctx, s: s, db: db, work: work, childID: child.ID, check: check, queue: queue}
}

func (f *codexFixture) run(session, text string) {
	f.t.Helper()
	var opts TurnOptions
	if text == "first" || text == "search-on" || text == "search-again" || text == "mcp" {
		opts.NativeTools = config.NativeSearch
	}
	f.check(f.s.SendWithOptions(f.ctx, session, text, "", "", nil, opts))
	f.wait(session, text)
}

func (f *codexFixture) wait(session, text string) {
	t, ctx, s, check := f.t, f.ctx, f.s, f.check
	t.Helper()
	for {
		select {
		case <-ctx.Done():
			check(ctx.Err())
		case event := <-f.queue:
			switch v := event.(type) {
			case events.Approval:
				if !v.Once {
					t.Fatal("native approval allowed persistent grant")
				}
				check(s.ResolveApproval(ctx, v.RequestID, false, false, "denied"))
			case events.Ask:
				if text == "notice" {
					input, err := f.db.CodexInput(ctx, session)
					check(err)
					s.taskTargetFor(session, input.ID).command(process.Task{ID: "notice-task", Command: "test", Status: process.StatusOK, Output: "background-result"})
				}
				check(s.ResolveAsk(ctx, v.RequestID, "yes"))
			case events.Usage:
				if v.ModelContextWindow != 4096 || v.ContextUsed > 24 {
					t.Fatalf("wrong context: %+v", v)
				}
				f.seen = append(f.seen, v.TotalPromptTokens)
				if text == "second" {
					check(s.SendQueued(ctx, session, "guide", "", nil, true))
					check(s.SendQueued(ctx, session, "follow-up", "", nil, true))
				}
				if text == "stop" && v.TotalPromptTokens == 60 {
					check(s.Stop(session))
				}
			case events.Error:
				t.Fatalf("unexpected terminal error or warning in normal conversation: %s", v.Message)
			case events.Done:
				if text == "fail" {
					if v.Error == "" {
						t.Fatal("missing failure")
					}
				} else if v.Error != "" {
					check(fmt.Errorf("%s: %s", text, v.Error))
				}
				if v.Stopped != (text == "stop") {
					t.Fatalf("%s: stop=%v", text, v.Stopped)
				}
				waitIdleSession(t, s, session)
				return
			}
		}
	}
}

func TestCodexRequestErrorLog(t *testing.T) {
	for _, input := range []string{"gateway-denied", "gateway-forbidden"} {
		t.Run(input, func(t *testing.T) { checkCodexRequestError(t, input) })
	}
}

func checkCodexRequestError(t *testing.T, input string) {
	f := newCodexFixture(t)
	f.check(f.s.Send(f.ctx, "main", input, "", nil))
	var done events.Done
wait:
	for {
		select {
		case <-f.ctx.Done():
			f.check(f.ctx.Err())
		case event := <-f.queue:
			if v, ok := event.(events.Done); ok {
				done = v
				break wait
			}
		}
	}
	waitIdleSession(t, f.s, "main")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	const public = "Codex 回合执行：服务拒绝访问，请检查当前账号与模型权限"
	if done.Stopped || !strings.Contains(done.Error, public) || len(rows) != 1 || rows[0].Error != done.Error {
		t.Fatalf("wrong public error: %+v, history: %+v", done, rows)
	}
	visible, err := json.Marshal([]any{done, rows})
	f.check(err)
	for _, marker := range []string{"model_not_allowed", "disabled for this project", "req-denied", "private-", "codex-stdio-fixture", "127.0.0.1"} {
		if strings.Contains(string(visible), marker) {
			t.Fatalf("upstream detail %q exposed outside the request log", marker)
		}
	}
	entries := requestLogEntries(t, f.s)
	logged, err := json.Marshal(entries)
	f.check(err)
	for _, marker := range []string{"private-", "codex-stdio-fixture", "127.0.0.1", "gateway.invalid", "earlier attempt"} {
		if strings.Contains(string(logged), marker) {
			t.Fatalf("unexpected value %q in request log", marker)
		}
	}
	for _, entry := range entries {
		if entry.Phase != "finish" {
			continue
		}
		d := entry.ErrorDetail
		if entry.Err != "request_failed" || d == nil || d.Context != "Codex 回合执行" {
			t.Fatalf("missing Codex failure context: %s, %+v", entry.Err, d)
		}
		if input == "gateway-forbidden" {
			if d.Status != 0 || d.Message != "Forbidden" || d.RequestID != "req-403-abc" {
				t.Fatalf("unexpected status or missing metadata: %+v", d)
			}
			return
		}
		if d.Status != 403 || d.Type != "permission_error" || d.Code != "model_not_allowed" || d.Param != "model" ||
			d.RequestID != "req-denied" || !strings.Contains(d.Message, "This model is disabled for this project.") {
			t.Fatalf("missing Codex failure detail: %s, %+v", entry.Err, d)
		}
		return
	}
	t.Fatal("missing finish entry")
}

func TestCodexExistingHTTPOutputBudget(t *testing.T) {
	f := newCodexFixture(t)
	client, err := f.db.GetProvider(f.ctx, "p1")
	f.check(err)
	httpProvider := client
	httpProvider.Protocol = config.ProtocolOpenAIResponses
	httpProvider.Responses = config.ResponsesOptions{}
	f.check(f.db.UpdateProvider(f.ctx, httpProvider))
	m, err := f.db.GetModel(f.ctx, "fixture")
	f.check(err)
	m.MaxOutputTokens = 32768
	f.check(f.db.UpdateModel(f.ctx, m))

	// 切回 CLI 后直接在原会话发送，不重新保存模型。
	f.check(f.db.UpdateProvider(f.ctx, client))
	f.run("main", "anchor")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 2 || rows[1].Content != "ok-anchor" {
		t.Fatal("existing session did not receive the Codex reply")
	}
	stored, err := f.db.GetModel(f.ctx, m.ID)
	f.check(err)
	if stored.MaxOutputTokens != m.MaxOutputTokens {
		t.Fatalf("Codex turn changed the HTTP budget to %d", stored.MaxOutputTokens)
	}
}

func TestCodexAstraNativeSearchToggle(t *testing.T) {
	for _, name := range []string{"gpt-6.3-astra", "gpt-6-astra"} {
		t.Run(name, func(t *testing.T) {
			f := newCodexFixture(t)
			models, err := f.s.SyncModels(f.ctx, "p1", []string{name})
			f.check(err)
			var modelID string
			for _, m := range models {
				if m.Name == name {
					modelID = m.ID
					// Match the provider editor's explicit opt-in, not just the turn button.
					if !config.HasCapability(m.Capabilities, config.CapabilityWebSearch) {
						m.Capabilities += "," + config.CapabilityWebSearch
						f.check(f.s.UpdateModel(f.ctx, m))
					}
				}
			}
			if modelID == "" {
				t.Fatal("missing imported model")
			}
			f.check(f.s.SetSessionModel(f.ctx, "main", "p1", modelID, ""))
			f.run("main", "search-on")
			f.run("main", "search-off")
			f.run("main", "search-again")
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			if len(rows) != 6 || len(rows[1].Searches) != 1 || len(rows[3].Searches) != 0 || len(rows[5].Searches) != 1 {
				t.Fatal("search events attached to the wrong turn")
			}
			first, last := rows[1].Searches[0], rows[5].Searches[0]
			if first.ID != "codex:search-on" || first.Status != "ok" || last.ID != "codex:search-again" || last.Status != "error" || !strings.Contains(last.Error, "POST /alpha/search") || strings.Contains(last.Error, "fixture-secret") {
				t.Fatal("bad native search status or diagnostic")
			}
		})
	}
}

func TestCodexModelImportAudioAndReasoning(t *testing.T) {
	for _, level := range []string{config.ReasoningMax, config.ReasoningPersistent} {
		t.Run(level, func(t *testing.T) {
			f := newCodexFixture(t)
			models, err := f.s.SyncModels(f.ctx, "p1", []string{"gpt-6.3-astra", "gpt-6.3-astra", "gpt-6-astra", "gpt-5.4"})
			f.check(err)
			var astra, older store.Model
			count := 0
			for _, m := range models {
				switch m.Name {
				case "gpt-6.3-astra":
					astra = m
					count++
				case "gpt-6-astra":
					older = m
				case "gpt-5.4":
					if m.ContextWindow != 200000 || m.ID != "fixture" {
						t.Fatal("existing model changed")
					}
				}
			}
			if count != 1 || astra.MaxOutputTokens != 0 || !config.HasCapability(astra.Capabilities, "audio") || config.HasCapability(astra.Capabilities, "video") || older.ID == "" || config.HasCapability(older.Capabilities, "audio") {
				t.Fatal("wrong imported capability set", astra, older)
			}
			if err = f.s.SetSessionModel(f.ctx, "main", "p1", older.ID, config.ReasoningPersistent); err == nil {
				t.Fatal("accepted unsupported persistent effort")
			}
			f.check(f.s.SetSessionModel(f.ctx, "main", "p1", astra.ID, level))
			f.check(f.s.Send(f.ctx, "main", "audio-"+level, "", []Attachment{codexRecording()}))
			f.wait("main", "audio-"+level)
		})
	}
}

func (f *codexFixture) until(match func(any) bool) {
	f.t.Helper()
	for {
		select {
		case <-f.ctx.Done():
			f.check(f.ctx.Err())
		case event := <-f.queue:
			if d, ok := event.(events.Done); ok {
				f.check(fmt.Errorf("unexpected end: stopped=%t error=%s", d.Stopped, d.Error))
			}
			if match(event) {
				return
			}
		}
	}
}

func TestCodexAttachmentReadOnce(t *testing.T) {
	f := newCodexFixture(t)
	model, err := f.db.CreateModel(f.ctx, store.Model{ID: "media", ProviderID: "p1", Name: "gpt-6.3-astra", Capabilities: "text"})
	f.check(err)
	f.check(f.s.SetSessionModel(f.ctx, "main", "p1", model.ID, ""))
	f.check(f.s.Send(f.ctx, "main", "attachments-once", "", []Attachment{
		{Name: "sound.wav", MimeType: "audio/wav", Base64Data: "YXVkaW8="},
		{Name: "image.png", MimeType: "image/png", Base64Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="},
	}))
	f.wait("main", "attachments-once")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) == 0 || len(rows[0].NativeItems) != 1 || rows[0].NativeItems[0].ToolName != "codex_view_image" {
		t.Fatal("expected one native image view")
	}
	if len(rows) != 2 || len(rows[0].Attachments) != 2 || rows[0].Content != "attachments-once" || len(rows[1].ToolCalls) != 0 {
		t.Fatal("native attachments should only persist metadata, not synthetic tool calls")
	}
	f.run("main", "audio-resume")
	f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "fixture", ""))
	f.run("main", "new-model")
}

func TestCodexToolSnapshotDuringOutput(t *testing.T) {
	f := newCodexFixture(t)
	input, err := f.db.AppendMessage(f.ctx, store.Message{SessionID: "main", Role: "user", Content: "test"})
	f.check(err)
	run := &runningSession{activeUserSeq: input.Seq, codexTools: []events.Tool{}, codexCards: map[string]events.CodexControl{}}
	f.s.mu.Lock()
	f.s.sessions["main"] = run
	f.s.mu.Unlock()
	defer func() {
		f.s.mu.Lock()
		delete(f.s.sessions, "main")
		f.s.mu.Unlock()
	}()
	progress := &codexProgress{service: f.s, ctx: f.ctx, input: input, binding: store.CodexBinding{TurnID: "live"}, run: run}
	card := events.Tool{CallID: "codex:cmd", ToolName: "codex_command", Status: events.ToolStatusRunning}
	f.check(progress.tool(card))
	card.Content = "latest output"
	f.check(progress.tool(card))
	f.s.emitRunTool(events.Tool{SessionID: "main", UserSeq: input.Seq, CallID: "audio", ToolName: "read_audio", Status: "ok"})
	snap, _, _, _ := f.s.RunSnapshot("main")
	if len(snap.CodexTools) != 2 || snap.CodexTools[0].Content != card.Content || snap.CodexTools[1].CallID != "audio" {
		t.Fatalf("missing native delta or dynamic tool: %+v", snap.CodexTools)
	}
	page, err := f.s.ListMessagesPage(f.ctx, "main", 0, 10)
	f.check(err)
	if len(page.Messages) != 1 || len(page.Messages[0].NativeItems) != 1 || page.Messages[0].NativeItems[0].Content != "" {
		t.Fatal("expected persisted start, not a SQLite write per output delta")
	}
	card.Status = events.ToolStatusOK
	f.check(progress.tool(card))
	page, err = f.s.ListMessagesPage(f.ctx, "main", 0, 10)
	f.check(err)
	if got := page.Messages[0].NativeItems[0]; got.Status != "ok" || got.Content != card.Content {
		t.Fatal("terminal output not persisted")
	}
}

func TestCodexSandboxSession(t *testing.T) {
	f := newCodexFixture(t)
	state := func(provider string, enabled bool) {
		t.Helper()
		info, err := f.s.RuntimeInfo(f.ctx, "main")
		f.check(err)
		if info.CodexSandbox == nil || *info.CodexSandbox != (CodexSandboxState{ProviderID: provider, Enabled: enabled}) {
			t.Fatalf("wrong sandbox state: %+v", info.CodexSandbox)
		}
	}
	state("p1", true)
	f.check(f.s.SetCodexSandbox(f.ctx, "main", "p1", false))
	f.run("main", "sandbox-off")
	f.check(f.s.SetCodexSandbox(f.ctx, "main", "p1", true))
	f.run("main", "sandbox-on")
	f.check(f.s.SetCodexSandbox(f.ctx, "main", "p1", false))
	for _, mode := range []string{config.ApprovalFullAuto, config.ApprovalAutoEdit, config.ApprovalSuggest} {
		f.check(f.s.SetSessionApproval(f.ctx, "main", mode))
		state("p1", false)
	}
	f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "m1", ""))
	state("p1", false)
	provider, err := f.db.GetProvider(f.ctx, "p1")
	f.check(err)
	provider.ID, provider.Name = "other", "second"
	_, err = f.db.CreateProvider(f.ctx, provider)
	f.check(err)
	model, err := f.db.CreateModel(f.ctx, store.Model{ID: "alt", ProviderID: provider.ID, Name: "gpt-5.4"})
	f.check(err)
	f.check(f.s.SetSessionModel(f.ctx, "main", provider.ID, model.ID, ""))
	state("other", true)
	if f.s.SetCodexSandbox(f.ctx, "main", "p1", true) == nil {
		t.Fatal("stale confirmation accepted")
	}
	f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "fixture", ""))
	state("p1", false)
	_, err = f.db.BranchSession(f.ctx, "main", "branch", "branch", 1)
	f.check(err)
	enabled, err := f.db.CodexSandboxEnabled(f.ctx, "branch", "p1")
	f.check(err)
	if !enabled {
		t.Fatal("branch inherited sandbox opt-out")
	}
	f.check(f.s.ClearMessages(f.ctx, "main"))
	state("p1", false)
}

func TestCodexSandboxReopen(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	for _, first := range []bool{true, false} {
		db, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if first {
			if _, err = db.CreateProvider(ctx, store.Provider{ID: "p", Name: "test", Protocol: config.ProtocolCodexCLI}); err != nil {
				t.Fatal(err)
			}
			if _, err = db.CreateSession(ctx, store.Session{ID: "s", ProviderID: "p"}); err != nil {
				t.Fatal(err)
			}
			if err = db.SetCodexSandbox(ctx, "s", "p", false); err != nil {
				t.Fatal(err)
			}
		} else {
			if enabled, err := db.CodexSandboxEnabled(ctx, "s", "p"); err != nil || enabled {
				t.Fatalf("lost sandbox preference across restart: %v, %v", enabled, err)
			}
			if err = db.UpdateProvider(ctx, store.Provider{ID: "p", Name: "test", Protocol: config.ProtocolOpenAIChat}); err != nil {
				t.Fatal(err)
			}
			if err = db.SetCodexSandbox(ctx, "s", "p", false); err == nil {
				t.Fatal("non-Codex provider accepted opt-out")
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexCancelOneParallelCommand(t *testing.T) {
	f := newCodexFixture(t)
	f.check(f.s.SendWithOptions(f.ctx, "main", "cancel-one", "", "", nil, TurnOptions{}))
	const call = "codex:cancel-one:target"
	var approval string
	ready := map[string]bool{}
	f.until(func(event any) bool {
		switch e := event.(type) {
		case events.Tool:
			if e.Codex != nil && e.Codex.Action == events.CodexCancel {
				ready[e.CallID] = true
			}
		case events.Approval:
			approval = e.RequestID
		}
		return ready[call] && ready["codex:cancel-one:peer"] && approval != ""
	})
	if f.s.CancelTool("other", call) == nil || f.s.CancelTool("main", "codex:old:target") == nil ||
		f.s.CancelTool("main", call+" ") == nil || f.s.CancelTool("main", " "+call) == nil ||
		f.s.CancelTool("main", "codex:cancel-one:approval") == nil || f.s.StopCodexTurn("main", "cancel-one", call) == nil {
		t.Fatal("accepted a cross-session, stale or unsupported action")
	}
	result := make(chan error, 1)
	go func() { result <- f.s.CancelTool("main", call) }()
	f.until(func(event any) bool { _, ok := event.(events.Usage); return ok })
	select {
	case err := <-result:
		t.Fatalf("resolved before terminate acknowledgment: %v", err)
	default:
	}
	if f.s.CancelTool("main", call) == nil {
		t.Fatal("accepted duplicate cancellation")
	}
	snapshot, _, _, _ := f.s.RunSnapshot("main")
	if len(snapshot.CodexTools) != 3 || snapshot.CodexTools[1].CallID != call ||
		snapshot.CodexTools[1].Codex == nil || snapshot.CodexTools[1].Codex.Action != events.CodexCancelling {
		t.Fatalf("missing active tool state: %+v", snapshot.CodexTools)
	}
	if other, _, _, _ := f.s.RunSnapshot("other"); len(other.CodexTools) != 0 {
		t.Fatal("cross-session tool leak")
	}
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	cards := rows[0].NativeItems
	if len(cards) != 3 || cards[1].CallID != call || cards[1].Status != "running" || cards[1].Codex == nil || cards[1].Codex.Action != events.CodexCancelling || cards[0].Codex == nil || cards[0].Codex.Action != events.CodexCancel {
		t.Fatalf("unrecoverable pending operation: %+v", cards)
	}
	raw, err := json.Marshal(cards)
	f.check(err)
	if strings.Contains(string(raw), "4123") || strings.Contains(string(raw), "processId") {
		t.Fatal("terminal handle leaked to the client")
	}
	f.check(f.s.SendQueued(f.ctx, "main", "guide", "", nil, true))
	f.check(f.s.ResolveApproval(f.ctx, approval, false, false, "denied"))
	f.wait("main", "cancel-one")
	f.check(<-result)
	if done, _, _, _ := f.s.RunSnapshot("main"); len(done.CodexTools) != 0 || snapshot.CodexTools[1].Status != "running" {
		t.Fatal("retained finished tools or mutated an outstanding snapshot")
	}
	rows, err = f.db.ListMessages(f.ctx, "main")
	f.check(err)
	cards = rows[0].NativeItems
	if cards[0].Status != "ok" || cards[0].Content != "peer output" || cards[1].Status != "cancelled" || cards[1].Content != "actual terminal output" || cards[1].Error != "" || cards[1].Codex != nil || cards[2].Status != "denied" || rows[len(rows)-1].Content != "continued after cancel" {
		t.Fatalf("wrong history: %+v", rows)
	}
	if f.s.CancelTool("main", call) == nil {
		t.Fatal("accepted a completed command")
	}
}

func TestCodexStopOnlyActiveNativeCard(t *testing.T) {
	f := newCodexFixture(t)
	for _, turn := range []string{"stop-native", "stop-next"} {
		f.check(f.s.SendWithOptions(f.ctx, "main", turn, "", "", nil, TurnOptions{NativeTools: config.NativeSearch}))
		patch := "codex:" + turn + ":patch"
		f.until(func(event any) bool {
			card, ok := event.(events.Tool)
			return ok && card.CallID == patch && card.Codex != nil && card.Codex.Action == events.CodexStopTurn
		})
		_, _, _, searches := f.s.RunSnapshot("main")
		if len(searches) != 1 || searches[0].Search.Codex == nil || searches[0].Search.Codex.TurnID != turn || searches[0].Search.Codex.Action != events.CodexStopTurn {
			t.Fatalf("missing native search control: %+v", searches)
		}
		const lookup = "codex:lookup"
		if f.s.StopCodexTurn("main", "", lookup) == nil || f.s.StopCodexTurn("main", turn, "codex:stale") == nil ||
			f.s.CancelTool("main", lookup) == nil || f.s.CancelTool("main", patch) == nil {
			t.Fatal("accepted the wrong card action")
		}
		if turn == "stop-next" {
			if f.s.StopCodexTurn("main", "stop-native", lookup) == nil {
				t.Fatal("a delayed confirmation stopped a later turn with the same search ID")
			}
			f.check(f.s.StopCodexTurn("main", turn, patch))
		} else {
			f.check(f.s.StopCodexTurn("main", turn, lookup))
		}
		f.wait("main", "stop")
		rows, err := f.db.ListMessages(f.ctx, "main")
		f.check(err)
		row := rows[len(rows)-1]
		if !row.Stopped || len(row.NativeItems) != 1 || row.NativeItems[0].Status != "interrupted" || row.NativeItems[0].Codex != nil || len(row.Searches) != 1 || row.Searches[0].Status != "interrupted" || row.Searches[0].Codex != nil {
			t.Fatalf("wrong stopped history: %+v", row)
		}
	}
}

func TestCodexStopDuringTerminalRecheck(t *testing.T) {
	f := newCodexFixture(t)
	// Both isolated servers deliberately use identical thread, turn, item and
	// process IDs. Cancelling or stopping one must not consume the other's RPC.
	main, err := f.db.GetSession(f.ctx, "main")
	f.check(err)
	_, err = f.db.CreateSession(f.ctx, store.Session{ID: "other", ProviderID: main.ProviderID, ModelID: main.ModelID, Title: "other", WorkDir: f.work, Approval: config.ApprovalSuggest})
	f.check(err)
	f.check(f.s.SetSessionSubAgents(f.ctx, "other", []string{f.childID}))
	sessions := []string{"main", "other"}
	for _, id := range sessions {
		f.check(f.s.SendWithOptions(f.ctx, id, "stop-during-cancel", "", "", nil, TurnOptions{}))
	}
	ready := map[string]bool{}
	f.until(func(event any) bool {
		card, ok := event.(events.Tool)
		if ok && card.Codex != nil && card.Codex.Action == events.CodexCancel {
			ready[card.SessionID] = true
		}
		return ready["main"] && ready["other"]
	})
	for _, id := range sessions {
		result := make(chan error, 1)
		go func() { result <- f.s.CancelTool(id, "codex:stop-during-cancel:cmd") }()
		f.until(func(event any) bool { usage, ok := event.(events.Usage); return ok && usage.SessionID == id })
		f.check(f.s.Stop(id))
		f.wait(id, "stop")
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("unconfirmed cancellation succeeded")
			}
		case <-f.ctx.Done():
			t.Fatal("pending cancellation leaked")
		}
		rows, err := f.db.ListMessages(f.ctx, id)
		f.check(err)
		if len(rows) != 1 || !rows[0].Stopped || len(rows[0].NativeItems) != 1 || rows[0].NativeItems[0].Status != "interrupted" || rows[0].NativeItems[0].Codex != nil {
			t.Fatalf("wrong interruption: %+v", rows)
		}
	}
}

func TestCodexConfiguredContextWindow(t *testing.T) {
	f := newCodexFixture(t)
	f.run("main", "window-start")
	m, err := f.db.GetModel(f.ctx, "fixture")
	f.check(err)
	m.ContextWindow = 272000
	f.check(f.s.UpdateModel(f.ctx, m))
	checkWindow := func() {
		t.Helper()
		info, err := f.s.RuntimeInfo(f.ctx, "main")
		f.check(err)
		if info.ContextTokens != m.ContextWindow || info.CompactionThreshold != 0 {
			t.Fatalf("configured window overwritten: %d, threshold %d", info.ContextTokens, info.CompactionThreshold)
		}
		input, err := f.db.CodexInput(f.ctx, "main")
		f.check(err)
		binding, err := f.db.CodexCheckpoint(f.ctx, input, false)
		f.check(err)
		if binding.Window != 4096 || binding.ThreadID != "primary" {
			t.Fatal("lost the real reported window or the existing thread")
		}
	}
	checkWindow()
	f.run("main", "window-resume")
	checkWindow()
}

func TestCodexNativeChat(t *testing.T) {
	f := newCodexFixture(t)
	s, db, ctx, check, run := f.s, f.db, f.ctx, f.check, f.run
	run("main", "first")
	todos, err := s.SessionTodos(ctx, "main")
	check(err)
	if len(todos) != 1 || todos[0].Status != "in_progress" || todos[0].Content != "inspect" || todos[0].ActiveForm != "inspect" {
		t.Fatalf("unexpected Codex plan: %+v", todos)
	}
	rows, err := db.ListMessages(ctx, "main")
	check(err)
	if len(rows) != 4 || len(rows[0].NativeItems) != 3 || rows[0].NativeItems[1].Status != "denied" || rows[0].NativeItems[2].Index != 3 || rows[1].Reasoning != "public summary" || len(rows[1].ToolCalls) != 1 || rows[2].ToolCallID != "call_ask" || rows[3].Content != "ok-first" || len(rows[3].Searches) != 1 {
		t.Fatalf("history mismatch: %+v", rows)
	}
	_, err = db.BranchSession(ctx, "main", "branch", "fork", rows[3].Seq)
	check(err)
	check(s.SetSessionSubAgents(ctx, "branch", []string{f.childID}))
	run("branch", "fork")
	run("main", "second")
	compact, err := s.Compact(ctx, "main")
	check(err)
	if !compact.Native || compact.SummaryRunes != 0 {
		t.Fatalf("fake summary: %+v", compact)
	}
	run("main", "stop")
	run("main", "fail")
	if fmt.Sprint(f.seen) != "[10 20 10 40 50 60 70 80]" {
		t.Fatalf("usage events: %v", f.seen)
	}
	usage, err := db.UsageTotals(ctx, "main")
	check(err)
	if usage.PromptTokens != 80 || usage.CompletionTokens != 16 || usage.CachedTokens != 24 || usage.WebSearchRequests != nil {
		t.Fatalf("usage: %+v", usage)
	}
	info, err := s.RuntimeInfo(ctx, "main")
	check(err)
	if info.ContextTokens != 200000 || info.CompactionThreshold != 0 || len(info.SystemTools) > 0 || info.ReasoningTokens != 1 {
		t.Fatal("wrong native runtime info")
	}
	rows, err = db.ListMessages(ctx, "main")
	check(err)
	if len(rows) != 10 || rows[5].Role != store.RoleSteer || rows[5].Content != "guide" || rows[6].Role != store.RoleSteer || rows[6].Content != "follow-up" || rows[7].Content != "开头🧩ok-second" || rows[7].Reasoning != "计划🧰" || !rows[8].Stopped || len(rows[8].NativeItems) != 1 || rows[8].NativeItems[0].Status != events.ToolStatusInterrupted || rows[9].Error == "" || len(rows[4].NativeItems) != 3 || rows[4].NativeItems[0].Content != "done" {
		t.Fatalf("final history: %+v", rows)
	}
	for _, guide := range rows[5:7] {
		cut := guide.SteeringBefore
		if cut == nil || cut.Content != 4 || cut.Reasoning != 4 || cut.Tools != 1 {
			t.Fatalf("unexpected boundary for %s: %+v", guide.Content, cut)
		}
	}
}

func TestCodexDynamicMCP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is needed for the isolated MCP fixture")
	}
	f := newCodexFixture(t)
	mini, err := filepath.Abs("../mcps/testdata/mini-server.cjs")
	f.check(err)
	cfg := mcps.ServerConfig{Name: "mini", Transport: mcps.TransportStdio, Command: node, Args: []string{mini}}
	f.check(f.s.SaveMCPServer(f.ctx, f.work, cfg, string(mcps.ScopeProject)))
	f.run("main", "mcp")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || len(rows[0].NativeItems) != 0 || len(rows[1].ToolCalls) != 1 || rows[1].ToolCalls[0].Name != "mcp__mini__echo" || rows[1].ToolCalls[0].ID != "call_echo" || rows[2].ToolCallID != "call_echo" || !strings.Contains(rows[2].Content, "echo: isolated") || rows[3].Content != "ok-mcp" {
		t.Fatalf("MCP call not paired exactly once: %+v", rows)
	}
	for _, row := range rows {
		if len(row.Searches) != 0 {
			t.Fatal("MCP call reported as native search")
		}
	}
	f.check(f.s.SetMCPServerEnabled(f.work, string(mcps.ScopeProject), "mini", false))
	f.run("main", "without-mcp")
	if fmt.Sprint(f.seen) != "[30 40]" {
		t.Fatalf("fresh thread reused previous token baseline: %v", f.seen)
	}
}

func TestCodexRegenerate(t *testing.T) {
	f := newCodexFixture(t)
	f.run("main", "anchor")
	f.run("main", "redo")
	input, err := f.db.CodexInput(f.ctx, "main")
	f.check(err)
	f.check(f.s.RegenerateWithOptions(f.ctx, "main", TurnOptions{ExpectedUserID: input.ID}))
	f.wait("main", "redone")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	head, err := f.db.CodexCheckpoint(f.ctx, input, false)
	f.check(err)
	// The fork inherits 10 and adds 20. Already billed attempts stay on
	// the turn's input: 10 (anchor) + 30 (old reply) + 20 (replacement).
	if len(rows) != 4 || rows[2].ID != input.ID || rows[2].PromptTokens != 50 || rows[3].Content != "ok-redone" || head.ThreadID != "replacement" || head.FirstTurnID != "redone" || head.Before.Input != 10 || head.Total.Input != 30 || fmt.Sprint(f.seen) != "[10 40 60]" {
		t.Fatalf("redo: rows=%d head=%+v totals=%v", len(rows), head, f.seen)
	}
}

func TestCodexRecoveredAnswers(t *testing.T) {
	f := newCodexFixture(t)
	f.run("main", "anchor")
	input, err := f.db.CodexInput(f.ctx, "main")
	f.check(err)
	var calls []store.ToolCall
	var group []store.SessionAsk
	for _, id := range []string{"saved_1", "saved_2"} {
		calls = append(calls, store.ToolCall{ID: id, Name: "ask_user", Arguments: `{"question":"again?"}`})
		group = append(group, store.SessionAsk{RequestID: "ask-" + id, CallID: id, Question: "again?", ModelID: "fixture", InputID: input.ID})
	}
	_, err = f.db.AppendMessage(f.ctx, store.Message{SessionID: "main", ID: "interrupted", Role: "assistant", ToolCalls: calls, Stopped: true})
	f.check(err)
	f.check(f.db.SaveSessionAsks(f.ctx, "main", group))
	f.check(f.s.ResolveAsk(f.ctx, group[0].RequestID, "answer-A"))
	f.check(f.s.ResolveAsk(f.ctx, group[1].RequestID, "answer-B"))
	f.wait("main", "recovered")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 6 || rows[3].ToolCallID != "saved_1" || rows[4].ToolCallID != "saved_2" || rows[5].Content != "ok-recovered" || fmt.Sprint(f.seen) != "[10 30]" {
		t.Fatalf("restored answers: %+v usage=%v", rows, f.seen)
	}
}

func TestCodexBackgroundNotice(t *testing.T) {
	f := newCodexFixture(t)
	f.run("main", "notice")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 5 || rows[2].ToolCallID != "notice_ask" || rows[3].Role != store.RoleTaskResult || rows[4].Content != "ok-notice" {
		t.Fatalf("background delivery: %+v", rows)
	}
}

func TestCodexLiveTaskDelivery(t *testing.T) {
	for _, scenario := range []string{"notice-sleep", "notice-live", "notice-bound"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCodexFixture(t)
			timeout, cancel := context.WithTimeout(f.ctx, 5*time.Second)
			defer cancel()
			f.ctx = timeout
			notice := process.Task{ID: "notice-task", Status: process.StatusOK, Output: "background-result"}
			if scenario == "notice-bound" {
				base := f.s.emitter
				f.s.emitter = queueHook(func(name string, v any) {
					base.Emit(name, v)
					if user, ok := v.(events.User); ok && user.Content == scenario {
						f.s.taskTargetFor("main", user.MessageID).command(notice)
					}
				})
			}
			f.check(f.s.Send(f.ctx, "main", scenario, "", nil))
			input, err := f.db.CodexInput(f.ctx, "main")
			f.check(err)
			if scenario != "notice-bound" {
				f.until(func(v any) bool {
					if scenario == "notice-live" {
						_, ok := v.(events.Usage)
						return ok
					}
					tool, ok := v.(events.Tool)
					return ok && tool.ToolName == "codex_wait" && tool.Status == events.ToolStatusRunning
				})
				f.s.taskTargetFor("main", input.ID).command(notice)
			}
			f.until(func(v any) bool {
				task, ok := v.(events.Task)
				if ok && (task.SessionID != "main" || task.InTurnSeq != input.Seq || task.Task.OriginID != input.ID || task.Content != "background-result") {
					t.Fatalf("wrong in-turn notification: %+v", task)
				}
				return ok
			})
			f.wait("main", scenario)
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			if len(rows) != 3 || rows[1].Role != store.RoleTaskResult || rows[2].Content != "ok-"+scenario {
				t.Fatalf("expected one in-turn task result: %+v", rows)
			}
		})
	}
}

func TestCodexTaskQueueHandoff(t *testing.T) {
	f := newCodexFixture(t)
	// Hold the CLI reader in its usage callback so the third result is
	// guaranteed to arrive while the first two are still reserved.
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	base := f.s.emitter
	f.s.emitter = queueHook(func(name string, v any) {
		base.Emit(name, v)
		if _, ok := v.(events.Usage); ok {
			select {
			case <-release:
			case <-f.ctx.Done():
			}
		}
	})
	f.check(f.s.Send(f.ctx, "main", "notice-batch", "", nil))
	f.until(func(v any) bool {
		tool, ok := v.(events.Tool)
		return ok && tool.ToolName == "codex_wait" && tool.Status == events.ToolStatusRunning
	})
	input, err := f.db.CodexInput(f.ctx, "main")
	f.check(err)
	target := f.s.taskTargetFor("main", input.ID)
	f.check(f.s.SendTracked(f.ctx, "main", "later", "", "draft", nil, false))
	for _, name := range []string{"one", "two"} {
		target.command(process.Task{ID: name, Status: process.StatusOK, Output: "result-" + name})
	}
	snapshot, _, _, _ := f.s.RunSnapshot("main")
	if len(snapshot.Tasks) != 2 || len(snapshot.Items) != 1 || snapshot.ActiveUserSeq != input.Seq {
		t.Fatal("background results passed a user draft")
	}
	f.check(f.s.CancelQueued(f.ctx, "main", "draft"))
	f.until(func(v any) bool { _, ok := v.(events.Usage); return ok })
	target.command(process.Task{ID: "three", Status: process.StatusOK, Output: "result-three"})
	unblock()
	f.wait("main", "notice-batch")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 5 || rows[4].Content != "ok-notice-batch" {
		t.Fatalf("wrong batch history: %+v", rows)
	}
	for i, name := range []string{"one", "two", "three"} {
		if row := rows[i+1]; row.Role != store.RoleTaskResult || row.Task == nil || row.Task.ID != name {
			t.Fatalf("unexpected task %d: %+v", i, row)
		}
	}
}

func TestCodexTaskRejectedAfterCompletion(t *testing.T) {
	f := newCodexFixture(t)
	f.check(f.s.Send(f.ctx, "main", "notice-ended", "", nil))
	f.until(func(v any) bool { _, ok := v.(events.Usage); return ok })
	input, err := f.db.CodexInput(f.ctx, "main")
	f.check(err)
	f.s.taskTargetFor("main", input.ID).command(process.Task{ID: "late", Status: process.StatusOK, Output: "late-result"})
	f.wait("main", "notice-ended")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || rows[1].Content != "ok-notice-ended" || rows[2].Role != store.RoleTask ||
		rows[2].Content != "late-result" || rows[3].Content != "ok-task-handoff" {
		t.Fatalf("late rejection lost or duplicated the task: %+v", rows)
	}
}

func TestCodexPendingTaskReceipt(t *testing.T) {
	for _, scenario := range []string{"notice-stop", "notice-unknown", "notice-queued", "notice-overlap", "notice-review"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCodexFixture(t)
			if scenario == "notice-queued" {
				base := f.s.emitter
				enqueue := sync.OnceFunc(func() {
					if err := f.s.SendTracked(f.ctx, "main", "receipt-followup", "", "later", nil, false); err != nil {
						t.Error(err)
					}
				})
				f.s.emitter = queueHook(func(name string, v any) {
					base.Emit(name, v)
					if _, ok := v.(events.Usage); ok {
						enqueue()
					}
				})
			}
			f.check(f.s.Send(f.ctx, "main", scenario, "", nil))
			var approval string
			f.until(func(v any) bool {
				if a, ok := v.(events.Approval); ok {
					approval = a.RequestID
					return true
				}
				tool, ok := v.(events.Tool)
				return ok && tool.ToolName == "codex_wait" && tool.Status == events.ToolStatusRunning
			})
			input, err := f.db.CodexInput(f.ctx, "main")
			f.check(err)
			f.s.taskTargetFor("main", input.ID).command(process.Task{ID: "pending", Status: process.StatusOK, Output: "pending-result"})
			switch scenario {
			case "notice-review":
				f.check(f.s.SendQueued(f.ctx, "main", "first-guide", "", nil, true))
				f.check(f.s.ResolveApproval(f.ctx, approval, false, false, "denied"))
				f.wait("main", scenario)
			case "notice-stop":
				f.until(func(v any) bool { _, ok := v.(events.Usage); return ok })
				q, _, _, _ := f.s.RunSnapshot("main")
				if len(q.Tasks) != 1 || q.ActiveUserSeq != input.Seq {
					t.Fatal("unacknowledged task disappeared from the running snapshot")
				}
				f.check(f.s.Stop("main"))
				f.wait("main", "stop")
			case "notice-unknown", "notice-queued":
				f.until(func(v any) bool {
					warning, ok := v.(events.Error)
					return ok && strings.Contains(warning.Message, "不会自动重发")
				})
				f.wait("main", "fail")
			default:
				f.wait("main", scenario)
			}
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			q, _, _, _ := f.s.RunSnapshot("main")
			if scenario == "notice-unknown" {
				if len(rows) != 1 || len(q.Tasks) != 1 || q.Running || q.Tasks[0].ID != "pending" {
					t.Fatal("ambiguous steer was committed, immediately replayed or lost")
				}
				f.run("main", "receipt-followup")
				rows, err = f.db.ListMessages(f.ctx, "main")
				f.check(err)
			}
			if scenario == "notice-unknown" || scenario == "notice-queued" {
				if len(rows) != 4 || rows[1].Role != store.RoleTaskResult || rows[1].Content != "pending-result" ||
					rows[2].Role != "user" || rows[3].Content != "ok-receipt-followup" {
					t.Fatal("a later input must only repair local history, not relaunch the uncertain task")
				}
				return
			}
			index := 1
			if scenario == "notice-review" {
				if len(rows) != 4 || rows[1].Role != store.RoleSteer {
					t.Fatal("approval changed steering order")
				}
				index++
			}
			if len(q.Tasks) != 0 || len(rows) <= index || rows[index].Role != store.RoleTaskResult || rows[index].Content != "pending-result" {
				t.Fatalf("missing acknowledged result: %+v", rows)
			}
			if scenario == "notice-overlap" && (len(rows) != 5 || rows[3].ToolCallID != "overlap" || rows[4].Content != "ok-notice-overlap") {
				t.Fatalf("broken dynamic tool pairing: %+v", rows)
			}
		})
	}
}

func (f *codexFixture) selectOfficialAccount() {
	f.t.Helper()
	generation := uuid.NewString()
	account := store.CodexAccount{ID: uuid.NewString(), Profile: generation, Owner: fmt.Sprintf("%x", sha256.Sum256([]byte(generation+"\x00")))}
	f.check(os.MkdirAll(filepath.Join(f.s.cfg.DataDir, "codex-accounts", generation), 0700))
	f.check(f.db.SaveCodexAccount(f.ctx, account, ""))
	f.check(f.db.UpdateProvider(f.ctx, store.Provider{ID: "p1", Name: "isolated", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial, CodexAccountID: account.ID}}))
}

func TestCodexOfficialAccountChangeStartsFreshThread(t *testing.T) {
	f := newCodexFixture(t)
	f.selectOfficialAccount()
	f.run("main", "anchor")
	f.selectOfficialAccount()
	if _, err := f.s.Compact(f.ctx, "main"); err == nil || !strings.Contains(err.Error(), "当前账号") {
		t.Fatal("compacted another account's thread", err)
	}
	f.run("main", "switched")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || rows[1].Content != "ok-anchor" || rows[3].Content != "ok-switched" {
		t.Fatal("lost history across account change")
	}
	compact, err := f.s.Compact(f.ctx, "main")
	f.check(err)
	if !compact.Native {
		t.Fatal("new account thread not used for manual compaction")
	}
}
