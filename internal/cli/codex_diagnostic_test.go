package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestCodexErrorDetail(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      CodexDetail
	}{
		{"rpc", `{"code":-32000,"message":"operation failed","data":{"error":{"message":"Account is not enabled for this model","type":"permission_error","code":"model_access_denied","param":"model"},"request_id":"req-abc","status":403}}`,
			CodexDetail{Status: 403, Type: "permission_error", Code: "model_access_denied", Param: "model", RequestID: "req-abc", Message: "Account is not enabled for this model"}},
		{"rpcCodeIsNotHTTP", `{"code":-32602,"message":"Invalid params","data":{"input":"private-prompt"}}`,
			CodexDetail{Code: "-32602", Message: "Invalid params"}},
		{"forbidden", `{"message":"Forbidden","requestId":"req-403-abc","additionalDetails":"private-dump"}`,
			CodexDetail{Message: "Forbidden", RequestID: "req-403-abc"}},
		{"stream", `{"message":"Connection refused","codexErrorInfo":{"responseStreamConnectionFailed":{"httpStatusCode":429}}}`,
			CodexDetail{Status: 429, Type: "responseStreamConnectionFailed", Message: "Connection refused"}},
		{"plain", `{"message":"unexpected status 403 Forbidden: Model unavailable in this region, url: https://private-gateway.invalid, request id: req-region"}`,
			CodexDetail{Status: 403, Message: "Model unavailable in this region", RequestID: "req-region"}},
		{"noBody", `{"message":"unexpected status 403 Forbidden, url: https://private-gateway.invalid, request id: req-meta"}`,
			CodexDetail{Status: 403, Message: "unexpected status 403 Forbidden", RequestID: "req-meta"}},
		{"extra", `{"message":"Forbidden","additionalDetails":"{\"error\":{\"code\":\"blocked\",\"message\":\"Project is disabled\"},\"request_id\":\"req-other\",\"headers\":\"private-dump\"}"}`,
			CodexDetail{Code: "blocked", Message: "Project is disabled", RequestID: "req-other"}},
		{"html", `{"message":"HTTP 502: <html>private-page</html>","type":"<private-type>","request_id":"https://private-host"}`,
			CodexDetail{Status: 502}},
		{"malformed", `{"message":"unexpected status 401 Unauthorized: {\"headers\":\"private-dump\""}`,
			CodexDetail{Status: 401}},
		{"overlong", `{"message":"` + strings.Repeat("private-body", 8000) + `"}`, CodexDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := codexFailure("turn/start", tc.raw)
			var failure *CodexError
			if !errors.As(fmt.Errorf("wrapped: %w", err), &failure) {
				t.Fatal("missing typed error")
			}
			want := tc.want
			want.Method = "turn/start"
			if want.Message == "" {
				want.Message = err.Error()
			}
			if got := failure.RequestDetail(); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			wire, marshalErr := json.Marshal(err)
			if marshalErr != nil || string(wire) != "{}" || fmt.Sprintf("%#v", err) != err.Error() ||
				!strings.HasPrefix(err.Error(), "Codex turn/start：") || strings.Contains(err.Error(), "private-") {
				t.Fatalf("public error leaked diagnostic data: %s, %s", err, wire)
			}
		})
	}
}

func TestCodexLocalDiagnostics(t *testing.T) {
	for _, tc := range []struct{ method, message, want string }{
		{"modelProvider/list", "failed to read providers: /private-fixture/config.toml:2:25: unclosed table", "无法加载 Codex 配置"},
		{"回合执行", "Missing environment variable: private-fixture", "env_key"},
	} {
		err := codexFailure(tc.method, fmt.Sprintf(`{"code":-32603,"message":%q}`, tc.message))
		if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal("misleading or unsafe native profile error", err)
		}
	}
}

func TestCodexLocalErrorCredentials(t *testing.T) {
	err := codexFailure("回合执行", `{"message":"Forbidden from custom-gateway.invalid: userDefinedKey","code":"userDefinedKey","request_id":"userDefinedKey"}`)
	redactCodexSource(fmt.Errorf("wrapped: %w", err), Options{Source: config.CLIAuthKey, APIKey: "userDefinedKey", BaseURL: "https://custom-gateway.invalid/v1"})
	d := err.RequestDetail()
	if d.Message != "Forbidden from [redacted]: [redacted]" || d.Code != "[redacted]" || d.RequestID != "[redacted]" {
		t.Fatalf("explicit key not redacted: %+v", d)
	}
	err = codexFailure("回合执行", `{"message":"unexpected status 403 Forbidden: userDefinedKey","code":"userDefinedKey","request_id":"userDefinedKey"}`)
	redactCodexSource(err, Options{Source: config.CLIAuthLocal})
	if d := err.RequestDetail(); d != (CodexDetail{Method: "回合执行", Status: 403, Message: err.Error()}) || strings.Contains(d.Message, "userDefinedKey") {
		t.Fatal("native provider leaked unredactable metadata")
	}
}
