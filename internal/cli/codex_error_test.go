package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestCLICodexKeyConfig(t *testing.T) {
	dir := t.TempDir()
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, Model: "gpt-6.1-sol", APIKey: "synthetic-private-key", BaseURL: "https://example.org/v1/"}
	if err := validateEndpoint(o, false); err != nil {
		t.Fatal(err)
	}
	if err := writeCodexConfig(dir, o); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`model_provider = "lathe"`, `model = "gpt-6.1-sol"`, `[model_providers.lathe]`, `base_url = "https://example.org/v1"`, `env_key = "OPENAI_API_KEY"`, `wire_api = "responses"`, `requires_openai_auth = false`, `supports_websockets = false`} {
		if !strings.Contains(string(data), expected) {
			t.Fatalf("missing %s", expected)
		}
	}
	for _, forbidden := range []string{o.APIKey, "experimental_bearer_token", "LATHE_MODEL_API_KEY", "http_headers", "network_access", "model_catalog_url"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatal("unexpected credential or setting in temporary config")
		}
	}
	t.Setenv("OPENAI_API_KEY", "unrelated-parent-key")
	for _, item := range clientEnv(o.Protocol, false, dir) {
		if strings.HasPrefix(strings.ToUpper(item), "OPENAI_API_KEY=") {
			t.Fatal("inherited unrelated credential")
		}
	}
	for _, suffix := range []string{"responses", "RESPONSES/", "chat/completions", "%72esponses"} {
		bad := o
		bad.BaseURL += suffix
		if err := validateEndpoint(bad, false); err == nil || !strings.Contains(err.Error(), "Base URL") || strings.Contains(err.Error(), "example.org") {
			t.Errorf("invalid endpoint %s: %v", suffix, err)
		}
	}
}

func TestCLICodexErrorProjection(t *testing.T) {
	for _, tc := range []struct {
		raw, kind, code, param, requestID, hint string
		status                                  int
	}{
		{`{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":401}},"message":"unexpected status 401 Unauthorized: private, url: https://private.test/v1, request id: req_1234abcdef"}`, "httpConnectionFailed", "", "", "req_1234abcdef", "鉴权", 401},
		{`{"message":"unexpected status 403 Forbidden: Bearer private"}`, "other", "", "", "", "权限", 403},
		{`{"codexErrorInfo":"other","message":"{\"error\":{\"type\":\"invalid_request_error\",\"param\":\"reasoning.effort\",\"code\":\"unsupported_parameter\",\"message\":\"private\"}}"}`, "invalid_request_error", "unsupported_parameter", "reasoning.effort", "", "不支持", 0},
		{`{"message":"{\"error\":{\"message\":\"Unsupported parameter: 'reasoning.effort'. private\"}}"}`, "other", "unsupported_parameter", "reasoning.effort", "", "不支持", 0},
		{`{"message":"Model not found: private"}`, "other", "model_not_found", "", "", "模型不存在", 0},
		{`{"message":"Unsupported parameter: private.field"}`, "other", "", "", "", "未提供", 0},
		{`{"message":"private input: Unsupported parameter: reasoning.effort"}`, "other", "", "", "", "未提供", 0},
		{`{"message":"Connection timed out: private"}`, "other", "timeout", "", "", "超时", 0},
		{`{"codexErrorInfo":"internalServerError","message":"private"}`, "internalServerError", "", "", "", "上游服务", 0},
		{`{"codexErrorInfo":{"responseTooManyFailedAttempts":{"httpStatusCode":429}},"message":"exceeded retry limit, last status: 429 Too Many Requests, request id: req_abcdef. Try again later."}`, "responseTooManyFailedAttempts", "", "", "req_abcdef", "限流", 429},
		{`{"codexErrorInfo":"badRequest","additionalDetails":{"status":400,"error":{"code":"unsupported_parameter","param":"tools[0].type"}}}`, "badRequest", "unsupported_parameter", "tools[0].type", "", "不支持", 400},
		{`{"message":"stream disconnected before completion: stream closed before response.completed"}`, "other", "stream_disconnected", "", "", "断开", 0},
		{`{"codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}},"message":"Reconnecting... waiting for network","additionalDetails":"Connection failed: error sending request"}`, "responseStreamDisconnected", "connection_failed", "", "", "连接失败", 0},
		{`{"code":-32600,"message":"private Authorization: Bearer sk-private","data":{"requestId":"sk-private"}}`, "rpcError", "rpc_-32600", "", "", "客户端拒绝", 0},
		{`{"type":"private","code":"private","param":"input.private","httpStatusCode":1234,"codexErrorInfo":"private","message":"private input, request id: sk-private","additionalDetails":"data:audio/wav;base64,private"}`, "other", "", "", "", "未提供", 0},
	} {
		if !gjson.Valid(tc.raw) {
			t.Fatal("invalid test fixture")
		}
		e := codexFailure("error", gjson.Parse(tc.raw))
		if e.Type != tc.kind || e.Code != tc.code || e.Status != tc.status || e.Param != tc.param || e.RequestID != tc.requestID || !strings.Contains(e.Error(), tc.hint) {
			t.Errorf("%#v: %s", e, e)
		}
		if strings.Contains(fmt.Sprintf("%#v %s", e, e), "private") {
			t.Error("raw frame reached public error")
		}
	}
}

func TestCLICodexRetryAndTerminalEvents(t *testing.T) {
	for _, tc := range []struct{ terminal, event string }{
		{`{"method":"turn/completed","params":{"turn":{"id":"turn","status":"completed"}}}`, ""},
		{`{"method":"turn/completed","params":{"turn":{"id":"turn","status":"failed","error":{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":404}}}}}}`, "turn/completed"},
		{`{"method":"error","params":{"threadId":"thread","turnId":"turn","willRetry":false,"error":{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":404}}}}}`, "error"},
	} {
		p, _ := catalogProcess(t, `{"method":"error","params":{"threadId":"thread","turnId":"turn","willRetry":true,"error":{"codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}},"additionalDetails":"Connection failed: error sending request"}}}`, tc.terminal)
		live := &turn{ctx: t.Context(), events: make(chan event, 3)}
		err := live.codexEvents(p, "thread", "turn")
		if (err != nil) != (tc.event != "") {
			t.Fatal(err)
		}
		live.emit(event{err: err, final: err == nil})
		reader, writer := schema.Pipe[*schema.Message](1)
		var retries int
		pending, err := live.step(t.Context(), nil, catalog{}, writer, func(err error) {
			retries++
			if !strings.Contains(err.Error(), "连接失败") {
				t.Error(err)
			}
		})
		writer.Close()
		reader.Close()
		if retries != 1 || pending || (err != nil) != (tc.event != "") {
			t.Fatal(retries, pending, err)
		}
		if err != nil {
			var failure *CodexError
			if !errors.As(err, &failure) || failure.Event != tc.event || failure.Status != 404 {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p, _ := catalogProcess(t, `{"method":"error","params":{"willRetry":false,"error":{}}}`)
	if err := (&turn{ctx: ctx}).codexEvents(p, "thread", "turn"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCLICodexRPCFailure(t *testing.T) {
	p, _ := catalogProcess(t, `{"id":4,"error":{"code":-32602,"message":"private input","data":{"codexErrorInfo":"badRequest"}}}`)
	_, err := p.exchange(t.Context(), 4, "turn/start", fields{})
	var failure *CodexError
	if !errors.As(err, &failure) || failure.Code != "rpc_-32602" || failure.Event != "turn/start" || failure.Type != "badRequest" {
		t.Fatal(err)
	}
	data, _ := json.Marshal(failure)
	if strings.Contains(string(data)+err.Error(), "private") {
		t.Fatal("raw RPC error leaked")
	}
}
