package chat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

func TestCodexRebuildMissingRollout(t *testing.T) {
	for _, fork := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork=%v", fork), func(t *testing.T) {
			f := newCodexFixture(t)
			f.run("main", "anchor")
			if fork {
				f.run("main", "redo")
			}
			f.check(os.WriteFile(filepath.Join(f.work, "missing-rollout"), nil, 0600))
			if fork {
				old, err := f.db.CodexInput(f.ctx, "main")
				f.check(err)
				f.check(f.s.RegenerateWithOptions(f.ctx, "main", TurnOptions{ExpectedUserID: old.ID}))
				f.wait("main", "rebuilt")
			} else {
				f.run("main", "rebuilt")
			}
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			if len(rows) != 4 || rows[1].Content != "ok-anchor" || rows[3].Content != "ok-rebuilt" {
				t.Fatalf("lost history or duplicate input: %+v", rows)
			}
			b, err := f.db.CodexCheckpoint(f.ctx, rows[2], false)
			f.check(err)
			if b.ThreadID != "fresh-0" || b.FirstTurnID != "rebuilt" || b.Before.Input != 0 || b.Total.Input != 20 || b.ForkBefore != "" || b.ForkThrough != "" {
				t.Fatalf("did not bind new thread with fresh metering: %+v", b)
			}
		})
	}
}

func TestCodexRetryLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		max, starts, retries int
		failure              string
	}{
		{"reject-before-start", 2, 2, 1, ""},
		{"ambiguous-start", 2, 1, 0, "HTTP 502"},
		{"early-output", 2, 1, 0, "HTTP 502"},
		{"temporary-429", 2, 2, 1, ""},
		{"temporary-503", 2, 2, 1, ""},
		{"network", 2, 2, 1, ""},
		{"resume-history", 2, 2, 1, ""},
		{"early-reconnect", 2, 1, 1, ""},
		{"cli-exhausted", 2, 1, 1, "HTTP 503"},
		{"exhausted", 2, 3, 2, "HTTP 503"},
		{"disabled", 0, 1, 0, "HTTP 503"},
		{"unconfirmed", 2, 1, 0, "HTTP 503"},
		{"quota", 2, 1, 0, "额度"},
		{"cli-auth", 2, 1, 0, "鉴权失败"},
		{"cli-forbidden", 2, 1, 0, "拒绝访问"},
		{"placeholder", 2, 1, 0, ""},
		{"unexpected-search", 2, 1, 0, "webSearch"},
		{"stop", 2, 1, 1, ""},
		{"partial", 2, 1, 0, "HTTP 503"},
		{"command", 2, 1, 0, "HTTP 503"},
		{"dynamic", 2, 1, 0, "HTTP 503"},
		{"approval", 2, 1, 0, "HTTP 503"},
		{"native-question", 2, 1, 0, ""},
		{"isolation", 2, 1, 0, "自带 MCP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexFixture(t)
			settings, err := f.db.LoadSettings(f.ctx)
			f.check(err)
			settings.RetryMax, settings.RetryDelayMs = tc.max, 20
			if tc.name == "stop" {
				settings.RetryDelayMs = 30000
			}
			f.check(f.db.SaveSettings(f.ctx, settings))
			if tc.name == "resume-history" {
				f.run("main", "anchor")
			}
			input := "test-retry-" + tc.name
			f.check(f.s.Send(f.ctx, "main", input, "", nil))
			var retries, recovered, prompts, warnings int
			var stoppedAt time.Time
			var done events.Done
		wait:
			for {
				select {
				case <-f.ctx.Done():
					f.check(f.ctx.Err())
				case v := <-f.queue:
					switch e := v.(type) {
					case events.Retry:
						retries++
						if e.Attempt != retries || e.MaxAttempts != tc.max || strings.Contains(e.Error, "private") || tc.name == "stop" && len(f.s.SessionRetries("main")) != 1 {
							t.Fatalf("bad retry: %+v", e)
						}
						if tc.name == "stop" {
							stoppedAt = time.Now()
							f.check(f.s.Stop("main"))
						}
					case events.RetryOK:
						recovered++
					case events.Ask:
						prompts++
						f.check(f.s.ResolveAsk(f.ctx, e.RequestID, "once"))
					case events.Approval:
						prompts++
						f.check(f.s.ResolveApproval(f.ctx, e.RequestID, false, false, "not granted"))
					case events.Error:
						warnings++
						if tc.name != "native-question" || !strings.Contains(e.Message, "ask_user") {
							t.Fatalf("unexpected error: %s", e.Message)
						}
					case events.Done:
						done = e
						break wait
					}
				}
			}
			waitIdleSession(t, f.s, "main")
			if tc.name == "stop" && (stoppedAt.IsZero() || time.Since(stoppedAt) > 3*time.Second) {
				t.Fatal("stop did not interrupt the retry delay")
			}
			if done.Stopped != (tc.name == "stop") || (done.Error != "") != (tc.failure != "") || !strings.Contains(done.Error, tc.failure) || strings.Contains(done.Error, "private") {
				f.check(fmt.Errorf("unexpected terminal event: %+v", done))
			}
			if tc.name == "partial" && done.Content != "partial" || tc.name == "native-question" && warnings != 1 {
				t.Fatalf("incomplete stream: %+v warnings=%d", done, warnings)
			}
			if prompts > 1 || (prompts == 1) != (tc.name == "dynamic" || tc.name == "approval") {
				t.Fatalf("unexpected prompts: %d", prompts)
			}
			wantRecovered := 0
			if !done.Stopped && done.Error == "" && tc.retries > 0 {
				wantRecovered = 1
			}
			if retries != tc.retries || recovered != wantRecovered || (done.Error == "" && len(f.s.SessionRetries("main")) != 0) {
				t.Fatalf("retry lifecycle: retries=%d recovered=%d done=%+v", retries, recovered, done)
			}
			trace, err := os.ReadFile(filepath.Join(f.work, "test-attempts"))
			f.check(err)
			if strings.Count(string(trace), "\n") != tc.starts {
				t.Fatalf("rollout attempts: %s", trace)
			}
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			if tc.failure == "" && !done.Stopped {
				if len(rows) < 2 || rows[len(rows)-2].Content != input || rows[len(rows)-1].Content != "ok" {
					t.Fatalf("duplicated or missing reply: %+v", rows)
				}
				b, err := f.db.CodexCheckpoint(f.ctx, rows[len(rows)-2], false)
				f.check(err)
				if b.TurnID != fmt.Sprintf("attempt-%d", tc.starts) || tc.starts > 1 && b.ThreadID != "fresh-1" {
					t.Fatalf("stale binding: %+v", b)
				}
			}
			if tc.name == "command" && (len(rows[0].NativeItems) != 1 || rows[0].NativeItems[0].Status != events.ToolStatusOK) {
				t.Fatalf("lost completed command: %+v", rows)
			}
		})
	}
}

// Record only attempts in this fixture's private workspace. A new process for
// any unsafe case is observable even if it never manages to finish its reply.
func serveCodexRetryFixture(work, input, args, method, thread string, turn gjson.Result, trace []byte, send func(frame), read func(string) gjson.Result, check func(bool, string)) {
	name := strings.TrimPrefix(input, "test-retry-")
	n := strings.Count(string(trace), "\n") + 1
	id := fmt.Sprintf("attempt-%d", n)
	check(os.WriteFile(filepath.Join(work, "test-attempts"), fmt.Appendf(trace, "%s %s %s\n", method, thread, id), 0600) == nil, "trace")
	limit := 3 - n
	if name == "disabled" {
		limit = 0
	}
	check(strings.Contains(args, fmt.Sprintf("request_max_retries=0,stream_max_retries=%d", limit)) && strings.Contains(args, "features.unbounded_connection_retries=false"), "wrong CLI retry budget")
	check((method == "thread/resume") == (name == "resume-history" && n == 1), "wrong retry history")
	params := func(v frame) frame { v["threadId"], v["turnId"] = thread, id; return v }
	notify := func(method string, v frame) { send(frame{"method": method, "params": params(v)}) }
	start := func() { send(frame{"id": turn.Get("id").Value(), "result": frame{"turn": frame{"id": id}}}) }
	failure := frame{"message": "HTTP 503 private-host", "codexErrorInfo": frame{"httpConnectionFailed": frame{"httpStatusCode": 503}}}
	if name == "ambiguous-start" {
		send(frame{"id": turn.Get("id").Value(), "error": frame{"message": "HTTP 502 private-host"}, "result": frame{"turn": frame{"id": id}}})
		return
	}
	if name == "early-output" {
		notify("item/started", frame{"item": frame{"type": "commandExecution", "id": "pre"}})
		send(frame{"id": turn.Get("id").Value(), "error": frame{"code": -32000, "message": "HTTP 502 private-host"}})
		return
	}
	if n == 1 && name == "reject-before-start" {
		send(frame{"id": turn.Get("id").Value(), "error": frame{"code": -32000, "message": "HTTP 502 private-host"}})
		return
	}
	if name == "early-reconnect" || name == "cli-exhausted" {
		notify("error", frame{"willRetry": true, "error": frame{"message": "Reconnecting... 1/2", "additionalDetails": "private"}})
	}
	if name == "temporary-429" && n == 1 {
		failure = frame{"message": "exceeded retry limit, last status: 429 Too Many Requests", "codexErrorInfo": frame{"responseTooManyFailedAttempts": frame{"httpStatusCode": 429}}}
		start()
		notify("turn/started", frame{"turn": frame{"id": id, "status": "inProgress", "items": []frame{}}})
		notify("item/completed", frame{"item": frame{"id": "u", "type": "userMessage"}})
		notify("error", frame{"willRetry": false, "error": failure})
		notify("thread/readState/changed", frame{})
		notify("turn/completed", frame{"turn": frame{"id": id, "status": "failed", "error": failure, "items": []frame{}}})
		return
	}
	start()
	if name == "cli-auth" || name == "cli-forbidden" {
		status := 401
		if name == "cli-forbidden" {
			status = 403
		}
		notify("error", frame{"willRetry": true, "error": frame{"message": "Reconnecting... 1/2", "codexErrorInfo": frame{"responseStreamDisconnected": frame{"httpStatusCode": status}}}})
		return
	}
	if name == "placeholder" || name == "unexpected-search" {
		notify("item/agentMessage/delta", frame{"itemId": "text", "delta": "o"})
		notify("item/started", frame{"item": frame{"type": "webSearch", "id": "s1", "query": "", "action": frame{"type": "other"}, "results": nil, "startedAtMs": 1, "completedAtMs": nil}})
		if name == "unexpected-search" {
			notify("item/completed", frame{"item": frame{"type": "webSearch", "id": "s1", "query": "private", "action": frame{"type": "search", "query": "private"}, "results": nil}})
			return
		}
	}
	if name == "native-question" || name == "isolation" || name == "partial" {
		text := "partial"
		if name == "native-question" {
			text = "o"
		}
		notify("item/agentMessage/delta", frame{"itemId": "text", "delta": text})
	}
	if name == "native-question" {
		send(frame{"id": "prompt", "method": "item/tool/requestUserInput", "params": params(frame{"itemId": "q", "questions": []frame{{"id": "a"}}})})
		answer := read("")
		check(answer.Get("id").Str == "prompt" && answer.Get("error.code").Int() == -32601 &&
			strings.Contains(answer.Get("error.message").Str, "lathe_ui.ask_user") && !answer.Get("result").Exists(), "wrong native prompt rejection")
	}
	if name == "early-reconnect" || name == "native-question" || name == "placeholder" || n == 2 && name != "exhausted" {
		notify("item/completed", frame{"item": frame{"type": "agentMessage", "id": "text", "text": "ok"}})
		notify("turn/completed", frame{"turn": frame{"id": id, "status": "completed"}})
		return
	}
	switch name {
	case "network":
		failure = frame{"message": "private", "codexErrorInfo": frame{"responseStreamDisconnected": frame{"httpStatusCode": nil}}}
	case "quota":
		failure = frame{"message": "HTTP 429 private", "codexErrorInfo": "usageLimitExceeded"}
	case "isolation":
		notify("item/started", frame{"item": frame{"id": "other", "type": "mcpToolCall", "server": "private"}})
		return
	case "command":
		notify("item/completed", frame{"item": frame{"id": "cmd", "type": "commandExecution", "command": "fixture", "status": "completed", "exitCode": 0}})
	case "dynamic":
		send(frame{"id": 77, "method": "item/tool/call", "params": params(frame{"callId": "ask_once", "namespace": "lathe_ui", "tool": "ask_user", "arguments": frame{"question": "confirm?"}})})
		check(read("").Get("result.success").Bool(), "missing tool reply")
	case "approval":
		send(frame{"id": 77, "method": "item/commandExecution/requestApproval", "params": params(frame{"itemId": "cmd", "command": "fixture"})})
		check(read("").Get("result.decision").Str == "decline", "missing decline")
	}
	if name != "command" && name != "dynamic" && name != "approval" && name != "partial" {
		notify("error", frame{"willRetry": false, "error": failure})
		if name == "unconfirmed" || name == "quota" || name == "disabled" || name == "cli-exhausted" || n == 3 {
			return
		}
	}
	notify("turn/completed", frame{"turn": frame{"id": id, "status": "failed", "error": failure}})
}
