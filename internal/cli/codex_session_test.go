package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestCodexMCPInventory(t *testing.T) {
	const disabled = `{"runtimeStatus":"disabled","tools":{},"resources":[],"resourceTemplates":[]}`
	const next = `{"data":[` + disabled + `],"nextCursor":"p2"}`
	for _, tc := range []struct {
		name  string
		ok    bool
		pages []string
	}{
		{"empty", true, []string{`{"data":[]}`}},
		{"disabled", true, []string{next, `{"data":[` + disabled + `]}`}},
		{"unknown", false, []string{`{"data":[{"tools":{},"runtimeStatus":null}]}`}},
		{"connected", false, []string{`{"data":[{"tools":{},"runtimeStatus":"connected"}]}`}},
		{"starting", false, []string{`{"data":[{"tools":{},"runtimeStatus":"starting"}]}`}},
		{"tool on second page", false, []string{next, `{"data":[{"runtimeStatus":"disabled","tools":{"echo":{}}}]}`}},
		{"resource", false, []string{`{"data":[{"runtimeStatus":"disabled","tools":{},"resources":[{}]}]}`}},
		{"template", false, []string{`{"data":[{"runtimeStatus":"disabled","tools":{},"resourceTemplates":[{}]}]}`}},
		{"cycle", false, []string{next, next}},
		{"malformed", false, []string{`{}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			p := &process{in: struct {
				io.Writer
				io.Closer
			}{&sent, nil}, frames: make(chan []byte, len(tc.pages))}
			for i, page := range tc.pages {
				p.frames <- fmt.Appendf(nil, `{"id":%d,"result":%s}`, 9+i, page)
			}
			close(p.frames)
			if err := verifyCodexMCP(t.Context(), p, "thread"); (err == nil) != tc.ok {
				t.Fatalf("inventory err=%v, want success=%t", err, tc.ok)
			}
			requests := strings.Split(strings.TrimSpace(sent.String()), "\n")
			if len(requests) != len(tc.pages) {
				t.Fatal("unexpected number of requests", sent.String())
			}
			for i, request := range requests {
				m := gjson.Parse(request)
				if m.Get("method").String() != "mcpServerStatus/list" || m.Get("params.threadId").String() != "thread" || (i > 0 && m.Get("params.cursor").String() != "p2") {
					t.Fatal(request)
				}
			}
		})
	}
}

func TestCodexNativePolicy(t *testing.T) {
	work, outside := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ mode, policy, sandbox, kind string }{
		{config.ApprovalSuggest, "untrusted", "read-only", "readOnly"},
		{config.ApprovalAutoEdit, "untrusted", "workspace-write", "workspaceWrite"},
		{config.ApprovalFullAuto, "never", "workspace-write", "workspaceWrite"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s := &CodexSession{WorkDir: work, Approval: tc.mode}
			overrides := fields{}
			params, policy, sandbox := s.params(Options{Model: "model"}, "provider", "instruction", overrides)
			if policy != tc.policy || sandbox != tc.kind || params["sandbox"] != tc.sandbox || overrides["projects"].(fields)[work].(fields)["trust_level"] != "untrusted" {
				t.Fatal(params)
			}
			verify := func(response fields) error {
				v, err := json.Marshal(response)
				if err != nil {
					t.Fatal(err)
				}
				return s.verifyThread(gjson.ParseBytes(v), "thread/start", "provider", "model", policy, sandbox)
			}
			base := fields{"cwd": work, "thread": fields{"id": "t", "ephemeral": false}, "model": "model", "modelProvider": "provider", "approvalsReviewer": "user", "approvalPolicy": policy, "sandbox": fields{"type": sandbox, "networkAccess": false, "writableRoots": []string{}}, "instructionSources": []string{}}
			if err := verify(base); err != nil {
				t.Fatal(err)
			}
			for name, bad := range map[string]any{"cwd": outside, "thread": fields{"id": "t", "ephemeral": true}, "approvalPolicy": "on-request", "approvalsReviewer": "autoReview", "model": "other", "modelProvider": "other", "instructionSources": []string{"outside"}, "isolatedDynamicTools": true} {
				valid := base[name]
				base[name] = bad
				if verify(base) == nil {
					t.Fatalf("accepted %s mismatch", name)
				}
				base[name] = valid
			}
			for _, bad := range []fields{{"type": "dangerFullAccess", "networkAccess": false}, {"type": sandbox, "networkAccess": true}, {"type": sandbox}, {"type": sandbox, "networkAccess": false, "writableRoots": []string{outside}}} {
				base["sandbox"] = bad
				if verify(base) == nil {
					t.Fatal("accepted unsafe sandbox", bad)
				}
			}
			s.DisableSandbox = true
			params, policy, sandbox = s.params(Options{Model: "model"}, "provider", "", fields{})
			if params["sandbox"] != "danger-full-access" || sandbox != "dangerFullAccess" || policy != tc.policy || params["approvalPolicy"] != tc.policy {
				t.Fatalf("sandbox opt-out changed approval: %v", params)
			}
			base["sandbox"] = fields{"type": "dangerFullAccess"}
			if err := verify(base); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []fields{{"type": tc.kind, "networkAccess": false}, {"type": sandbox, "networkAccess": false}, {"type": sandbox, "writableRoots": []string{outside}}} {
				base["sandbox"] = bad
				if verify(base) == nil {
					t.Fatal("accepted mismatched full-access response", bad)
				}
			}
			s.manual = true
			_, _, scoped := s.params(Options{}, "provider", "", fields{})
			if scoped != tc.kind {
				t.Fatal("manual compaction inherited full access")
			}
		})
	}
}

func TestCodexAskRequiresExactRoute(t *testing.T) {
	native := &CodexSession{}
	cat := catalog{names: map[string]string{"ask_user": "ask_user", "read_audio": "read_audio", "lathe_x": "mcp__fixture__tool"}}
	for _, tc := range []struct {
		session *CodexSession
		params  string
		want    string
	}{
		{native, `{"namespace":"lathe_ui","tool":"ask_user"}`, "ask_user"},
		{native, `{"namespace":"lathe_media","tool":"read_audio"}`, "read_audio"},
		{native, `{"namespace":"lathe_ui","tool":"read_audio"}`, ""},
		{native, `{"tool":"read_audio"}`, ""},
		{nil, `{"namespace":"lathe_media","tool":"read_audio"}`, ""},
		{nil, `{"tool":"read_audio"}`, "read_audio"},
		{native, `{"tool":"ask_user"}`, ""},
		{native, `{"namespace":"unknown","tool":"ask_user"}`, ""},
		{native, `{"namespace":"lathe_ui","tool":"lathe_x"}`, ""},
		{native, `{"namespace":"lathe_ui","tool":"unknown"}`, ""},
		{native, `{"namespace":null,"tool":"lathe_x"}`, "mcp__fixture__tool"},
		{nil, `{"namespace":"lathe_ui","tool":"ask_user"}`, ""},
		{nil, `{"tool":"ask_user"}`, "ask_user"},
	} {
		run := turn{native: tc.session, catalog: cat}
		if got := run.codexToolName(gjson.Parse(tc.params)); got != tc.want {
			t.Errorf("native=%v %s: got %q, want %q", tc.session != nil, tc.params, got, tc.want)
		}
	}
}

func TestCodexAskKeepsCodeModePolicy(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		overrides := fields{}
		if err := addCodexDirectOverrides(overrides, gjson.Parse(fmt.Sprint(enabled)), codexAskNamespace, codexMediaNamespace); err != nil || overrides["features.code_mode.enabled"] != enabled {
			t.Fatalf("changed enabled=%v: %v %v", enabled, overrides, err)
		}
	}
	overrides := fields{}
	mode := gjson.Parse(`{"direct_only_tool_namespaces":["existing","lathe_ui"]}`)
	if err := addCodexDirectOverrides(overrides, mode, codexAskNamespace, codexMediaNamespace); err != nil || fmt.Sprint(overrides["features.code_mode.direct_only_tool_namespaces"]) != "[existing lathe_ui lathe_media]" {
		t.Fatalf("changed configured namespaces: %v %v", overrides, err)
	}
	if err := addCodexDirectOverrides(fields{}, gjson.Parse(`{"direct_only_tool_namespaces":"other"}`), codexAskNamespace); err == nil {
		t.Fatal("invalid namespace list overridden")
	}
}

func TestCodexAskReplacesFlatCatalogOnce(t *testing.T) {
	s := CodexSession{WorkDir: t.TempDir(), ProviderID: "p", ThreadID: "old", ForkThrough: "before"}
	o := Options{Model: "model", Source: config.CLIAuthKey, BaseURL: "http://127.0.0.1:1/v1"}
	cat := catalog{specs: []function{{Name: "ask_user", Input: json.RawMessage(`{"type":"object"}`)}}, names: map[string]string{"ask_user": "ask_user"}}
	// The flat catalog used the same Go tool name and input schema.
	old, err := json.Marshal([]any{s.WorkDir, s.ProviderID, o.Source, o.BaseURL, o.Model, cat.specs, cat.names})
	if err != nil {
		t.Fatal(err)
	}
	s.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(old))
	params := fields{}
	method, fp, err := s.attachCatalog(params, cat, o)
	if err != nil || method != "thread/start" || fp == s.Fingerprint || params["threadId"] != nil || params["lastTurnId"] != nil {
		t.Fatalf("old tools reused: %s %v", method, err)
	}
	if !strings.Contains(params["developerInstructions"].(string), "lathe_ui.ask_user") {
		t.Fatal("missing direct question instruction")
	}
	s.ThreadID, s.ForkThrough, s.Fingerprint = "fresh", "", fp
	if method, _, err = s.attachCatalog(fields{}, cat, o); err != nil || method != "thread/resume" {
		t.Fatalf("new tools not reused: %s %v", method, err)
	}
}

func TestCodexCatalogFingerprint(t *testing.T) {
	s := CodexSession{WorkDir: t.TempDir(), ProviderID: "p"}
	o := Options{Model: "model", Source: config.CLIAuthKey, BaseURL: "http://127.0.0.1:1/v1"}
	catalogFor := func(input, original string) catalog {
		return catalog{specs: []function{{Name: "lathe_x", Input: json.RawMessage(input)}}, names: map[string]string{"lathe_x": original}}
	}
	const empty = `{"type":"object"}`
	cat := catalogFor(empty, "mcp__fixture__tool")
	method, fp, err := s.attachCatalog(fields{}, cat, o)
	if err != nil || method != "thread/start" || fp == "" {
		t.Fatal(method, err)
	}
	s.ThreadID, s.Fingerprint = "existing", fp
	if method, _, err = s.attachCatalog(fields{}, cat, o); err != nil || method != "thread/resume" {
		t.Fatal(method, err)
	}
	s.ForkThrough = "a"
	other := s
	other.WorkDir = t.TempDir()
	model := o
	model.Model = "different"
	for _, tc := range []struct {
		session CodexSession
		cat     catalog
		opts    Options
	}{
		{other, cat, o}, {s, cat, model}, {s, catalogFor(`{"type":"object","properties":{"query":{"type":"string"}}}`, "mcp__fixture__tool"), o}, {s, catalogFor(empty, "mcp__other__tool"), o},
	} {
		params := fields{}
		method, next, err := tc.session.attachCatalog(params, tc.cat, tc.opts)
		if err != nil || method != "thread/start" || next == fp || params["threadId"] != nil || params["dynamicTools"] == nil {
			t.Fatal(method, params, err)
		}
	}
}
