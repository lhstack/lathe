package chat

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/store"
)

func serveScheduledCodex(read func(string) gjson.Result, reply func(gjson.Result, frame), send func(frame), check func(bool, string), live bool) {
	mode := "disabled"
	if live {
		mode = "live"
	}
	args := strings.Join(os.Args, " ")
	check(strings.Contains(args, `web_search="`+mode+`"`) && strings.Contains(args, "features.shell_tool=false") && strings.Contains(args, "features.goals=false"), "schedule tool restrictions")
	reply(read("initialize"), frame{})
	read("initialized")
	r := read("config/read")
	work := r.Get("params.cwd").Str
	reply(r, frame{"config": frame{
		"web_search": mode, "mcp_servers": frame{"outside": frame{}}, "agents": frame{"enabled": false},
		"skills": frame{"bundled": frame{"enabled": false}, "include_instructions": false},
		"features": frame{"skip_host_skill_discovery": true, "goals": false, "hooks": false,
			"code_mode":      frame{"enabled": false, "direct_only_tool_namespaces": []string{"web", "lathe_schedule"}, "excluded_tool_namespaces": []string{"functions"}},
			"code_mode_only": false, "code_mode_only_strict_3p_tools": false,
			"shell_tool": false, "view_image": false, "apps": false, "multi_agent": false, "multi_agent_v2": false,
			"image_generation": false, "plugins": false, "memories": false, "request_permissions": false, "skill_mcp_dependency_install": false},
	}})
	roots := read("skills/extraRoots/set")
	check(roots.Get("params.extraRoots.#").Int() == 0, "CLI discovered Lathe skills")
	reply(roots, frame{})
	reply(read("skills/list"), frame{"data": []frame{{"cwd": work, "skills": []frame{{"path": filepath.Join(work, "outside", "SKILL.md")}}}}})
	start := read("thread/start")
	p := start.Get("params")
	check(p.Get("ephemeral").Bool() && p.Get("approvalPolicy").Str == "never" && p.Get("sandbox").Str == "danger-full-access" && p.Get("isolatedDynamicTools").Bool() != live && p.Get("cwd").Str == work, "wrong schedule policy")
	check(p.Get(`config.mcp_servers\.outside\.enabled`).Type == gjson.False && p.Get(`config.skills\.config.0.enabled`).Type == gjson.False && p.Get("environments.#").Int() == 0, "CLI extensions enabled")
	tools := p.Get("dynamicTools")
	if live {
		check(tools.Get("0.name").Str == "lathe_schedule" && tools.Get("#").Int() == 1, "wrong scheduled namespace")
		tools = tools.Get("0.tools")
	}
	if p.Get("baseInstructions").Str == "unsafe" {
		reply(start, frame{"thread": frame{"id": "bad", "ephemeral": false}})
		return
	}
	reply(start, frame{"thread": frame{"id": "tmp", "ephemeral": true}, "modelProvider": "lathe", "model": p.Get("model").Str, "cwd": work,
		"isolatedDynamicTools": !live, "approvalPolicy": "never", "approvalsReviewer": "user", "sandbox": frame{"type": "dangerFullAccess"}, "instructionSources": []string{}})
	turn := read("turn/start")
	reply(turn, frame{"turn": frame{"id": "one"}})
	if live {
		send(frame{"method": "item/completed", "params": frame{"threadId": "tmp", "turnId": "one", "item": frame{"type": "webSearch", "status": "completed", "id": "search"}}})
	}
	if strings.Contains(turn.Get("params.input.0.text").Str, "pure") {
		check(tools.Get("#").Int() == 0 && !live, "unexpected pure tools")
	} else {
		check(tools.Get("#").Int() == 1 && tools.Get("0.name").Str == "read_skill", "unexpected scheduled tools")
		params := frame{"threadId": "tmp", "turnId": "one", "callId": "skill", "tool": "read_skill", "arguments": frame{"name": "fixture"}}
		if live {
			params["namespace"] = "lathe_schedule"
		}
		send(frame{"id": 30, "method": "item/tool/call", "params": params})
		result := read("")
		check(result.Get("id").Int() == 30 && result.Get("result.success").Bool() && strings.Contains(result.Get("result.contentItems.0.text").Str, "body"), "lost selected skill result")
	}
	finishScheduledFixture(send)
}

func finishScheduledFixture(send func(frame)) {
	send(frame{"method": "item/agentMessage/delta", "params": frame{"threadId": "tmp", "turnId": "one", "itemId": "txt", "delta": "fixture-ok"}})
	send(frame{"method": "turn/completed", "params": frame{"threadId": "tmp", "turn": frame{"id": "one", "status": "completed"}}})
}

func TestScheduledCodexModel(t *testing.T) {
	f := newCodexFixture(t)
	task := store.ScheduledTask{Type: "llm", Config: store.ScheduleDefinition{ProviderID: "p1", ModelID: "fixture", Requirement: "pure", MaxIterations: 4}}
	for _, mode := range []string{"pure", "skill", "live"} {
		c := &task.Config
		c.Requirement = mode
		c.Agent, c.WebSearch = mode != "pure", mode == "live"
		if c.Agent {
			c.WorkDir = f.work
			c.Tools = []string{"skill:project:fixture"}
		}
		f.check(f.s.ValidateSchedule(f.ctx, task))
		out, err := f.s.ExecuteScheduleLLM(f.ctx, task, "test")
		f.check(err)
		if out.Text != "fixture-ok" || slices.Contains(out.Tools, "read_skill") != c.Agent || slices.Contains(out.Tools, "web_search") != c.WebSearch {
			t.Fatal(mode, out)
		}
	}
	task.Config = store.ScheduleDefinition{ProviderID: "p1", ModelID: "fixture", Requirement: "pure", Instruction: "unsafe"}
	if _, err := f.s.ExecuteScheduleLLM(f.ctx, task, "test"); err == nil || !strings.Contains(err.Error(), "隔离") {
		t.Fatal("unsafe receipt was not reported", err)
	}
}

func serveScheduledControl(start gjson.Result, read func(string) gjson.Result, reply func(gjson.Result, frame), send func(frame), check func(bool, string)) {
	p := start.Get("params")
	check(p.Get("ephemeral").Bool() && p.Get("isolatedDynamicTools").Bool() && p.Get("sandbox").Str == "read-only" && p.Get("approvalPolicy").Str == "never", "task permissions transferred to control")
	reply(start, frame{"thread": frame{"id": "tmp"}, "modelProvider": "lathe", "model": p.Get("model").Str, "isolatedDynamicTools": true, "approvalPolicy": "never", "sandbox": frame{"type": "readOnly"}, "instructionSources": []string{}})
	turn := read("turn/start")
	reply(turn, frame{"turn": frame{"id": "one"}})
	busy := strings.Contains(turn.Get("params.input.0.text").Str, "original-manual")
	check(p.Get(`dynamicTools.#(name=="bash")`).Exists() == busy, "wrong receiver bash authorization")
	if busy {
		dir := filepath.Dir(os.Args[0])
		check(os.WriteFile(filepath.Join(dir, "control-ready"), nil, 0600) == nil, "ready signal")
		until := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "control-continue")); err == nil {
				break
			}
			check(time.Now().Before(until), "missing delivery")
			time.Sleep(5 * time.Millisecond)
		}
	} else {
		check(strings.Contains(turn.Get("params.input.0.text").Str, "scheduled-input"), "idle control lost delivery")
	}
	send(frame{"id": 31, "method": "item/tool/call", "params": frame{"threadId": "tmp", "turnId": "one", "callId": "list", "tool": "session_list", "arguments": frame{}}})
	answer := read("")
	check(answer.Get("id").Int() == 31 && answer.Get("result.success").Bool() && strings.Contains(answer.Get("result.contentItems.0.text").Str, "scheduled-input") == busy, "control tool and append not paired")
	finishScheduledFixture(send)
}

func TestScheduledControlCodexReceivesWhileIdleOrBusy(t *testing.T) {
	for _, mode := range []string{"idle", "busy"} {
		t.Run(mode, func(t *testing.T) {
			f := newCodexFixture(t)
			settings, err := f.db.LoadSettings(f.ctx)
			f.check(err)
			settings.WorkDir = f.work
			f.check(f.db.SaveSettings(f.ctx, settings))
			task, d := scheduledInput(t, f.s, "control")
			task.Config.ControlModelID = "fixture"
			task.Config.Agent, task.Config.BashAuthorized, task.Config.Tools = true, true, []string{"bash"}
			dir := os.Getenv("HOME")
			finish := make(chan error, 1)
			if mode == "busy" {
				go func() {
					_, err := f.s.DesktopControl(f.ctx, ControlRequest{Personal: true, ModelID: "fixture", Text: "original-manual"})
					finish <- err
				}()
				for {
					if _, err := os.Stat(filepath.Join(dir, "control-ready")); err == nil {
						break
					}
					select {
					case err := <-finish:
						f.check(err)
						t.Fatal("ended before append")
					case <-f.ctx.Done():
						t.Fatal(f.ctx.Err())
					case <-time.After(5 * time.Millisecond):
					}
				}
				// The idle-only model must not be used during a busy turn.
				task.Config.ControlModelID = "missing"
			}
			status, err := f.s.DeliverSchedule(f.ctx, task, d)
			f.check(err)
			if status != "accepted" {
				t.Fatal(status)
			}
			if mode == "busy" {
				f.check(os.WriteFile(filepath.Join(dir, "control-continue"), nil, 0600))
				f.check(<-finish)
				checkScheduledReceipt(t, f.s, d, "appended")
			} else {
				f.s.mu.Lock()
				done := f.s.personalDone
				f.s.mu.Unlock()
				if done != nil {
					select {
					case <-done:
					case <-f.ctx.Done():
						t.Fatal(f.ctx.Err())
					}
				}
				checkScheduledReceipt(t, f.s, d, "started")
			}
			rows, err := f.s.ControlHistory(f.ctx, 0)
			f.check(err)
			if len(rows) != 1 || rows[0].Answer != "fixture-ok" || len(rows[0].ScheduleSources) != 1 || strings.Count(rows[0].Question, "scheduled-input") != 1 {
				t.Fatal(rows)
			}
		})
	}
}
