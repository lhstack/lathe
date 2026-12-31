package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestCodexRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		body, hint string
		transient  bool
	}{
		{`{"codexErrorInfo":"rateLimitExceeded"}`, "暂时限流", true},
		{`{"codexErrorInfo":"serverOverloaded"}`, "繁忙", true},
		{`{"code":-32001,"message":"Server overloaded"}`, "繁忙", true},
		{`{"codexErrorInfo":"internalServerError"}`, "服务繁忙", true},
		{`{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":429}}}`, "HTTP 429", true},
		{`{"codexErrorInfo":{"responseStreamConnectionFailed":{"httpStatusCode":502}}}`, "HTTP 502", true},
		{`{"codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}}}`, "连接", true},
		{`{"message":"HTTP 504 private"}`, "超时", true},
		{`{"message":"HTTP 429 private","code":"insufficient_quota"}`, "额度", false},
		{`{"message":"HTTP 429 private","codexErrorInfo":"usageLimitExceeded","data":{"type":"rate_limit_error"}}`, "额度", false},
		{`{"codexErrorInfo":"apiKeySpendLimitExceeded"}`, "消费上限", false},
		{`{"codexErrorInfo":"sessionBudgetExceeded"}`, "会话预算", false},
		{`{"codexErrorInfo":"contextWindowExceeded"}`, "上下文", false},
		{`{"codexErrorInfo":"unauthorized"}`, "鉴权", false},
		{`{"codexErrorInfo":"modelNotFound"}`, "模型 ID", false},
		{`{"codexErrorInfo":"badRequest","message":"The selected model does not support uploaded audio. private"}`, "不支持上传的音频", false},
		{`{"codexErrorInfo":"sandboxError"}`, "沙箱", false},
		{`{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":401}}}`, "鉴权", false},
		{`{"codexErrorInfo":{"responseStreamConnectionFailed":{"httpStatusCode":403}}}`, "权限", false},
		{`{"codexErrorInfo":{"responseTooManyFailedAttempts":{"httpStatusCode":503}}}`, "重试次数", false},
		{`{"codexErrorInfo":{"responseTooManyFailedAttempts":{"httpStatusCode":429}}}`, "暂时限流", true},
		{`{"message":"unknown configuration field private"}`, "启动选项", false},
		{`{"message":"private-503-ID"}`, "请求日志", false},
	} {
		err := codexFailure("回合执行", tc.body)
		if err.transient != tc.transient || !strings.Contains(err.Error(), tc.hint) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %s, retry=%v", tc.body, err, err.transient)
		}
	}
}

func TestCodexReplayFence(t *testing.T) {
	failure := codexFailure("回合执行", `{"codexErrorInfo":"internalServerError"}`)
	base := codexRetries{policy: CodexRetryPolicy{Max: 3}, started: true, confirmed: true}
	if !base.canRetry(failure, true) || base.canRetry(failure, false) || base.canRetry(context.Canceled, true) || base.canRetry(errProcess, true) {
		t.Fatal("incorrect initial eligibility")
	}
	for _, method := range []string{"item/tool/call", "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval", "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "turn/plan/updated", "turn/diff/updated", "thread/tokenUsage/updated", "turn/steer", "unknown"} {
		r := base
		r.observe(method, gjson.Parse(`{}`), false)
		if r.canRetry(failure, true) {
			t.Errorf("replayed after %s", method)
		}
	}
	for _, kind := range []string{"mcpToolCall", "dynamicToolCall", "fileChange", "commandExecution", "webSearch", "reasoning", "agentMessage", "contextCompaction", "unknown"} {
		for _, phase := range []string{"item/started", "item/completed"} {
			r := base
			r.observe(phase, gjson.Parse(fmt.Sprintf(`{"item":{"type":%q}}`, kind)), false)
			if r.canRetry(failure, true) {
				t.Errorf("replayed after %s %s", phase, kind)
			}
		}
	}
	r := base
	r.observe("turn/completed", gjson.Parse(`{"turn":{"items":[{"type":"commandExecution"}]}}`), false)
	if r.canRetry(failure, true) {
		t.Fatal("replayed nonempty turn summary")
	}
	r = base
	r.started, r.confirmed = false, false
	rejection := codexFailure("turn/start", `{"message":"HTTP 503"}`)
	if r.canRetry(rejection, true) {
		t.Fatal("unsolicited failure treated as RPC rejection")
	}
	rejection.rejected = true
	if !r.canRetry(rejection, true) || r.canRetry(rejection, false) {
		t.Fatal("unsafe RPC retry decision")
	}
}

func TestCodexRebuildScopeAndMedia(t *testing.T) {
	for _, tc := range []struct {
		method, message string
		missing         bool
	}{
		{"thread/resume", "no rollout found for thread id abc", true},
		{"thread/fork", "no rollout found for conversation id abc", true},
		{"thread/resume", "thread not found: abc", true},
		{"thread/start", "thread not found: abc", false},
		{"thread/resume", "thread not found: other", false},
		{"thread/resume", "HTTP 403: thread not found: abc", false},
		{"thread/resume", "HTTP 404: model not found", false},
		{"thread/resume", "failed to read rollout", false},
	} {
		e := codexFailure(tc.method, fmt.Sprintf(`{"message":%q}`, tc.message))
		if missingCodexThread(e, tc.method, "abc") {
			t.Fatal("unconfirmed thread failure")
		}
		e.rejected = true
		if missingCodexThread(e, tc.method, "abc") != tc.missing {
			t.Errorf("%s: %s", tc.method, tc.message)
		}
	}
	cat := catalog{specs: []function{{Name: "echo", Input: json.RawMessage(`{"type":"object"}`)}}, names: map[string]string{"echo": "mcp__one__echo"}}
	o := Options{Protocol: config.ProtocolCodexCLI, Model: "fixture"}
	s := &CodexSession{ThreadID: "abc", ForkThrough: "prior"}
	_, fp, err := s.attachCatalog(fields{}, cat, o)
	if err != nil {
		t.Fatal(err)
	}
	s.Fingerprint = fp
	data := "YQ=="
	current := schema.UserMessage("current")
	current.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL, Audio: &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{MIMEType: "audio/wav", Base64Data: &data}}}}
	MarkCodexInput(current)
	req, err := prepareRequest([]*schema.Message{schema.SystemMessage("fixed"), schema.ToolMessage("previous", "call"), current}, s, cat, o)
	if err != nil || req.threadMethod != "thread/fork" || len(req.codexInput) != 2 || req.codexInput[0]["text"] != "current" {
		t.Fatal("normal fork repeated history", err)
	}
	data = "changed"
	req.newThread(cat)
	req.newThread(cat)
	text := req.codexInput[0]["text"].(string)
	if req.threadMethod != "thread/start" || req.threadParams["lastTurnId"] != nil || req.threadParams["threadId"] != nil || len(req.threadParams["dynamicTools"].([]fields)) != 1 || req.fingerprint != fp || req.system != "fixed" || len(req.codexInput) != 2 || req.codexInput[1]["url"] != "data:audio/wav;base64,YQ==" || strings.Count(text, "previous") != 1 || strings.Count(text, "current") != 1 || !strings.Contains(text, "不要重新执行") {
		t.Fatal("wrong rebuilt request")
	}
}

func TestCodexIsolationDiagnostics(t *testing.T) {
	for _, kind := range []string{"mcpToolCall", "imageGeneration", "collabAgentToolCall", "subAgentActivity"} {
		items := newCodexItems(&turn{native: &CodexSession{}})
		err := items.observe("item/started", gjson.Parse(fmt.Sprintf(`{"item":{"id":"item","type":%q,"arguments":"private"}}`, kind)))
		if !errors.Is(err, errIsolation) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestCodexDisabledSearchPlaceholder(t *testing.T) {
	const empty = `{"item":{"id":"s","type":"webSearch","query":"","action":{"type":"other"},"results":null}}`
	items := newCodexItems(&turn{native: &CodexSession{}})
	if err := items.observe("item/started", gjson.Parse(empty)); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		strings.Replace(empty, `"query":""`, `"query":"real"`, 1),
		strings.Replace(empty, `"other"`, `"search"`, 1),
		strings.Replace(empty, `"other"`, `"other","url":"private"`, 1),
		strings.Replace(empty, `null`, `[]`, 1),
		strings.Replace(empty, `null`, `null,"url":"private"`, 1),
	} {
		if !errors.Is(items.observe("item/started", gjson.Parse(body)), errIsolation) {
			t.Errorf("accepted %s", body)
		}
	}
	if !errors.Is(items.observe("item/completed", gjson.Parse(empty)), errIsolation) {
		t.Fatal("accepted disabled search completion")
	}
}
