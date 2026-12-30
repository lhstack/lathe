package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

func TestCodexNativeSearchEvents(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"completion only", `,"results":null`, ""},
		{"results", `,"results":[],"error":null`, ""},
		{"authentication", `,"status":"failed","error":{"code":401,"message":"fixture-secret"}`, "鉴权失败"},
		{"permission", `,"error":{"message":"403 Forbidden fixture-secret"}`, "搜索权限"},
		{"no endpoint", `,"error":"HTTP 404 fixture-secret"`, "POST /alpha/search"},
		{"rate limit", `,"status":"error","error":{"status":429}`, "限额"},
		{"failed", `,"status":"failed"`, "原生搜索失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records []events.SearchRecord
			c := newCodexItems(&turn{native: &CodexSession{Search: true, SearchItem: func(r events.SearchRecord) { records = append(records, r) }}})
			const start = `{"item":{"id":"one","type":"webSearch","query":""}}`
			if err := c.observe("item/started", gjson.Parse(start)); err != nil {
				t.Fatal(err)
			}
			finished := gjson.Parse(`{"item":{"id":"one","type":"webSearch","action":{"type":"search","queries":["401 query","other"]}` + tc.extra + `}}`)
			for range 2 {
				if err := c.observe("item/completed", finished); err != nil {
					t.Fatal(err)
				}
			}
			if len(records) != 2 || records[0].Status != events.ToolStatusRunning || len(records[0].Steps) != 0 || records[1].ID != "codex:one" || records[1].Revision != 2 || len(records[1].Steps) != 2 {
				t.Fatal("search lifecycle or duplicate completion")
			}
			last := records[1]
			if tc.want == "" {
				if last.Status != events.ToolStatusOK || last.Error != "" {
					t.Fatal("inferred a failure from query text or missing results")
				}
			} else if last.Status != events.ToolStatusError || !strings.Contains(last.Error, tc.want) || strings.Contains(last.Error, "fixture-secret") {
				t.Fatal("wrong or unsafe search diagnosis")
			}
		})
	}
	for _, session := range []*CodexSession{{}, {Search: true, manual: true}} {
		c := newCodexItems(&turn{native: session})
		if err := c.observe("item/started", gjson.Parse(`{"item":{"id":"blocked","type":"webSearch"}}`)); err != errIsolation {
			t.Fatal("accepted native search outside a search turn")
		}
	}
	diagnostic := codexFailure("回合执行", "404 https://fixture-secret.invalid/v1/alpha/search").Error()
	if !strings.Contains(diagnostic, "POST /alpha/search") || strings.Contains(diagnostic, "fixture-secret") || strings.Contains(codexFailure("回合执行", "404 model_not_found").Error(), "搜索") {
		t.Fatal("wrong or unsafe turn diagnosis")
	}
}

func TestCodexSingleApproval(t *testing.T) {
	for _, tc := range []struct {
		name, choices string
		approve       bool
		want          string
		prompt        bool
	}{
		{"single", `["accept","acceptForSession","decline"]`, true, "accept", true},
		{"reject", `["accept","decline","cancel"]`, false, "decline", true},
		{"cancel only", `["accept","cancel"]`, false, "cancel", true},
		{"no single accept", `["acceptForSession",{"acceptWithExecpolicyAmendment":{}},"decline"]`, true, "decline", false},
		{"no single decision", `["acceptForSession"]`, true, "", false},
		{"no refusal", `["accept"]`, true, "", false},
		{"empty", `[]`, true, "", false},
		{"malformed", `{}`, true, "", false},
		{"implicit", `null`, true, "accept", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			c := newCodexItems(&turn{native: &CodexSession{Approve: func(_ context.Context, name, args string) (bool, error) {
				asked = true
				if name != "codex_command" || gjson.Get(args, "command").String() != "fixture" || !gjson.Get(args, "additionalPermissions.network.enabled").Bool() {
					t.Fatal("missing approval details")
				}
				return tc.approve, nil
			}}})
			v := gjson.Parse(`{"itemId":"q","command":"fixture","additionalPermissions":{"network":{"enabled":true}},"availableDecisions":` + tc.choices + `}`)
			r, err := c.approval(t.Context(), "item/commandExecution/requestApproval", v)
			if asked != tc.prompt || (err == nil) != (tc.want != "") || (err == nil && r["decision"] != tc.want) {
				t.Fatalf("prompt=%v, result=%v, err=%v", asked, r, err)
			}
		})
	}
}

func TestCodexApprovalRejectsPartialPatch(t *testing.T) {
	var args string
	c := newCodexItems(&turn{native: &CodexSession{Tool: func(events.Tool) error { return nil }, Approve: func(_ context.Context, _ string, input string) (bool, error) { args = input; return true, nil }}})
	const method = "item/fileChange/requestApproval"
	request := gjson.Parse(`{"itemId":"patch"}`)
	const changes = `[{"kind":{"type":"update","move_path":"new.txt"},"path":"old.txt","diff":"+value"}]`
	start := gjson.Parse(`{"item":{"id":"patch","type":"fileChange","changes":` + changes + `}}`)
	if err := c.observe("item/started", start); err != nil {
		t.Fatal(err)
	}
	if r, err := c.approval(t.Context(), method, request); err != nil || r["decision"] != "accept" || gjson.Get(args, "changes.0.kind.move_path").String() != "new.txt" {
		t.Fatalf("patch approval: %v %v %s", r, err, args)
	}
	args = ""
	if r, err := c.approval(t.Context(), method, gjson.Parse(`{"itemId":"patch","grantRoot":"/"}`)); err != nil || r["decision"] != "decline" || args != "" {
		t.Fatal("session grant accepted")
	}
	for _, update := range []string{`[]`, `null`, `[{}]`, strings.Replace(changes, "+value", strings.Repeat("字", maxCardBytes/3+1), 1)} {
		if err := c.observe("item/started", start); err != nil {
			t.Fatal(err)
		}
		if err := c.observe("item/fileChange/patchUpdated", gjson.Parse(`{"itemId":"patch","changes":`+update+`}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.approval(t.Context(), method, request); err == nil || args != "" {
			t.Fatal("incomplete snapshot was approvable")
		}
	}
}

func TestCodexPermissionScope(t *testing.T) {
	allow := false
	c := newCodexItems(&turn{native: &CodexSession{Approve: func(context.Context, string, string) (bool, error) { return allow, nil }}})
	v := gjson.Parse(`{"itemId":"p","permissions":{"network":{"enabled":true},"unknown":{"enabled":true}}}`)
	for _, allow = range []bool{false, true} {
		r, err := c.approval(t.Context(), "item/permissions/requestApproval", v)
		b, marshalErr := json.Marshal(r)
		if err != nil || marshalErr != nil || r["scope"] != "turn" || gjson.GetBytes(b, "permissions.network.enabled").Bool() != allow || gjson.GetBytes(b, "permissions.unknown").Exists() {
			t.Fatalf("%s %v %v", b, err, marshalErr)
		}
	}
	if _, err := c.approval(t.Context(), "item/commandExecution/requestApproval", gjson.Parse(`{"itemId":"q","reason":"no command"}`)); err == nil {
		t.Fatal("empty command was approved")
	}
}
