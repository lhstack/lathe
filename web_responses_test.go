//go:build web

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"lathe/internal/config"
)

func responsesWebCaller(t *testing.T) func(string, ...any) []byte {
	t.Helper()
	app, _ := newTestApp(t)
	t.Cleanup(app.service.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(app))
	return func(method string, args ...any) []byte {
		t.Helper()
		if args == nil {
			args = []any{}
		}
		body, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/call/"+method, strings.NewReader(string(body))))
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "fixture-never-return-key") {
			t.Fatalf("%s: invalid response HTTP %d", method, rec.Code)
		}
		return rec.Body.Bytes()
	}
}

func TestWebResponsesOptionsRoundTrip(t *testing.T) {
	for _, protocol := range config.Protocols() {
		t.Run(protocol, func(t *testing.T) {
			call := responsesWebCaller(t)
			opts := config.ResponsesOptions{Transport: "sse", InstructionMode: config.InstructionCompat}
			if protocol == config.ProtocolOpenAIResponses {
				opts.Transport, opts.CacheTTL, opts.Diagnostics = "ws", "30m", true
			}
			var endpoint string
			if config.IsCLI(protocol) {
				opts.CLIAuth = config.CLIAuthKey
				endpoint = "http://127.0.0.1:1/v1"
			}
			var p ProviderView
			if err := json.Unmarshal(call("CreateProviderWithOptions", "provider", endpoint, "fixture-never-return-key", "", protocol, opts), &p); err != nil || p.Responses != opts {
				t.Fatalf("create: %+v %v", p, err)
			}
			modes := []string{config.InstructionNative, config.InstructionCompat}
			if config.SupportsDeveloperInstructions(protocol) {
				modes = append(modes, config.InstructionDeveloper)
			}
			for _, mode := range modes {
				opts.Transport, opts.InstructionMode = "sse", mode
				call("UpdateProviderWithOptions", p.ID, p.Name, p.BaseURL, "", p.Protocol, opts)
				var views []ProviderView
				if err := json.Unmarshal(call("ListProviders"), &views); err != nil || len(views) != 1 || views[0].Responses != opts || !views[0].HasAPIKey {
					t.Fatalf("update %s: %+v %v", mode, views, err)
				}
			}
		})
	}
}

func TestWebCLIOutputBudgetRoundTrip(t *testing.T) {
	call := responsesWebCaller(t)
	const url, key = "https://example.test/v1", "fixture-never-return-key"
	var p ProviderView
	if err := json.Unmarshal(call("CreateProviderWithOptions", "fixture", url, key, "", config.ProtocolOpenAIResponses, config.ResponsesOptions{}), &p); err != nil {
		t.Fatal(err)
	}
	var model ProviderModelView
	if err := json.Unmarshal(call("CreateModel", p.ID, "gpt-5.4", "original", 64000, 32768, []string{"text"}), &model); err != nil {
		t.Fatal(err)
	}
	check := func(label, want string) {
		t.Helper()
		var views []struct {
			Models []struct {
				Label           string
				MaxOutputTokens json.RawMessage `json:"maxOutputTokens"`
			}
		}
		if err := json.Unmarshal(call("ListProviders"), &views); err != nil || len(views) != 1 || len(views[0].Models) != 1 {
			t.Fatalf("expected one model: %v", err)
		}
		if got := views[0].Models[0]; got.Label != label || string(got.MaxOutputTokens) != want {
			t.Fatalf("model label=%q budget=%s, want %q/%s", got.Label, got.MaxOutputTokens, label, want)
		}
	}
	check("original", "32768")

	const protocol = config.ProtocolCodexCLI
	call("UpdateProviderWithOptions", p.ID, p.Name, "", "", protocol, config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial})
	call("UpdateModel", model.ID, protocol, 96000, 0, "", []string{"text"})
	check(protocol, "0")
	call("UpdateProviderWithOptions", p.ID, p.Name, url, key, config.ProtocolOpenAIResponses, config.ResponsesOptions{})
	check(protocol, "32768")
}

func TestWebCodexSandboxRoundTrip(t *testing.T) {
	call := responsesWebCaller(t)
	var p ProviderView
	opts := config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial}
	if err := json.Unmarshal(call("CreateProviderWithOptions", "sandbox", "", "", "", config.ProtocolCodexCLI, opts), &p); err != nil {
		t.Fatal(err)
	}
	var model ProviderModelView
	if err := json.Unmarshal(call("CreateModel", p.ID, "gpt-5.4", "fixture", 64000, 0, []string{"text"}), &model); err != nil {
		t.Fatal(err)
	}
	var session struct{ ID string }
	if err := json.Unmarshal(call("CreateSession", "沙箱测试", ""), &session); err != nil {
		t.Fatal(err)
	}
	call("SetSessionModel", session.ID, p.ID, model.ID, "")
	assertState := func(expected bool) {
		t.Helper()
		var info struct {
			CodexSandbox *struct {
				ProviderID string `json:"providerId"`
				Enabled    *bool  `json:"enabled"`
			} `json:"codexSandbox"`
		}
		if err := json.Unmarshal(call("RuntimeInfo", session.ID), &info); err != nil {
			t.Fatal(err)
		}
		if s := info.CodexSandbox; s == nil || s.ProviderID != p.ID || s.Enabled == nil || *s.Enabled != expected {
			t.Fatalf("expected sandbox enabled=%v, got %+v", expected, s)
		}
	}
	assertState(true)
	call("SetCodexSandbox", session.ID, p.ID, false)
	call("SetSessionApproval", session.ID, config.ApprovalFullAuto)
	assertState(false)
	call("SetCodexSandbox", session.ID, p.ID, true)
	assertState(true)
	call("UpdateProviderWithOptions", p.ID, p.Name, "https://example.org", "fixture-never-return-key", config.ProtocolAnthropic, config.ResponsesOptions{})
	if strings.Contains(string(call("RuntimeInfo", session.ID)), "codexSandbox") {
		t.Fatal("sandbox switch exposed to Anthropic API")
	}
}

func TestWebNativeToolsRoundTrip(t *testing.T) {
	call := responsesWebCaller(t)
	const protocol, model = config.ProtocolDeepSeekResponses, config.DeepSeekFlash
	// 用浏览器端的对象和名称数组校验，不依赖 Go 自定义 JSON 类型往返自洽。
	type rule struct {
		Protocol      string
		Models, Tools []string
	}
	var rules []rule
	if err := json.Unmarshal(call("NativeToolRules"), &rules); err != nil || !slices.ContainsFunc(rules, func(r rule) bool {
		return r.Protocol == protocol && slices.Contains(r.Models, model) && slices.Equal(r.Tools, []string{"web_search", "read_url"})
	}) {
		t.Fatalf("native tool rules: %+v, %v", rules, err)
	}
	call("UpdateModelCapabilityPreset", map[string]any{
		"modelId": model, "label": "Flash", "contextWindow": 64000,
		"nativeTools": map[string][]string{protocol: {"read_url"}},
	})
	type preset struct {
		ModelID     string
		NativeTools map[string][]string
	}
	var presets []preset
	if err := json.Unmarshal(call("ListModelCapabilityPresets"), &presets); err != nil || !slices.ContainsFunc(presets, func(p preset) bool {
		return p.ModelID == model && slices.Equal(p.NativeTools[protocol], []string{"read_url"})
	}) {
		t.Fatalf("native tool preset did not round-trip: %v", err)
	}
	var provider ProviderView
	if err := json.Unmarshal(call("CreateProvider", "DeepSeek", "", "fixture-never-return-key", "", protocol), &provider); err != nil {
		t.Fatal(err)
	}
	call("SyncModels", provider.ID, []string{model})
	var session struct {
		ID                 string
		EnabledNativeTools []string
		WebSearch          bool
	}
	if err := json.Unmarshal(call("CreateSession", "测试", ""), &session); err != nil || session.EnabledNativeTools == nil || len(session.EnabledNativeTools) != 0 {
		t.Fatalf("new session: %+v, %v", session, err)
	}
	for _, want := range [][]string{{"read_url"}, {}} {
		call("SetSessionNativeTools", session.ID, want)
		session.EnabledNativeTools = nil
		if err := json.Unmarshal(call("GetSession", session.ID), &session); err != nil || session.WebSearch || session.EnabledNativeTools == nil || !slices.Equal(session.EnabledNativeTools, want) {
			t.Fatalf("want %v, got %+v, %v", want, session, err)
		}
	}
}

func TestWebProjectSkillOverridesRoundTrip(t *testing.T) {
	call := responsesWebCaller(t)
	a, b := t.TempDir(), t.TempDir()
	call("SaveSkill", "", "global", "review", "Review", "Review changes")
	check := func(dir, mode string, enabled bool) {
		t.Helper()
		var status struct {
			Skills []struct {
				Name, Scope, Mode       string
				Enabled, DefaultEnabled bool
			}
		}
		if err := json.Unmarshal(call("SkillStatus", dir), &status); err != nil || len(status.Skills) != 1 {
			t.Fatalf("SkillStatus(%q): %+v, %v", dir, status, err)
		}
		skill := status.Skills[0]
		if skill.Name != "review" || skill.Scope != "global" || skill.Mode != mode || skill.Enabled != enabled || !skill.DefaultEnabled {
			t.Fatalf("unexpected skill state in %q: %+v", dir, skill)
		}
	}
	change := map[string]any{
		"scope": "project", "source": "global", "kind": "skill", "names": []string{"review"}, "mode": "off",
	}
	call("SetExtensionPreference", a, change)
	check(a, "off", false)
	check(b, "inherit", true)
	check("", "inherit", true)
	call("SetExtensionPreference", b, change)
	call("ResetProjectOverrides", a, "skills")
	check(a, "inherit", true)
	check(b, "off", false)
	check("", "inherit", true)
}

func TestWebSkillDirectoryEditorRoundTrip(t *testing.T) {
	call := responsesWebCaller(t)
	workDir := t.TempDir()
	const folder = "review-pack"
	const entry = "---\nname: code-review\ndescription: Review code\nextra: preserve\n---\n\n# Review\n"
	call("CreateSkillPackage", workDir, "project", folder, entry)
	var status struct {
		Skills []struct{ Name, Directory string }
	}
	if err := json.Unmarshal(call("SkillStatus", workDir), &status); err != nil || len(status.Skills) != 1 ||
		status.Skills[0].Name != "code-review" || status.Skills[0].Directory != folder {
		t.Fatalf("unexpected skill status: %+v, %v", status, err)
	}
	call("CreateSkillEntry", workDir, "project", folder, "references", true)
	call("CreateSkillEntry", workDir, "project", folder, "references/checks.md", false)
	var files []struct{ Path, Kind string }
	if err := json.Unmarshal(call("ListSkillFiles", workDir, "project", folder), &files); err != nil || len(files) != 3 ||
		files[2].Path != "references/checks.md" || files[2].Kind != "text" {
		t.Fatalf("unexpected file tree: %+v, %v", files, err)
	}
	read := func(path string) (file struct{ Content, Revision string }) {
		t.Helper()
		if err := json.Unmarshal(call("ReadSkillFile", workDir, "project", folder, path), &file); err != nil || file.Revision == "" {
			t.Fatalf("read file %q: %v", path, err)
		}
		return file
	}
	asset := read("references/checks.md")
	call("SaveSkillFile", workDir, "project", folder, "references/checks.md", "# Checks\n", asset.Revision)
	if got := read("references/checks.md").Content; got != "# Checks\n" {
		t.Fatalf("asset content = %q", got)
	}
	if got := read("SKILL.md").Content; got != entry {
		t.Fatalf("asset edit changed entry: %q", got)
	}
	call("DeleteSkillEntry", workDir, "project", folder, "references/checks.md")
	call("DeleteSkillEntry", workDir, "project", folder, "references")
	files = nil
	if err := json.Unmarshal(call("ListSkillFiles", workDir, "project", folder), &files); err != nil || len(files) != 1 || files[0].Path != "SKILL.md" {
		t.Fatalf("unexpected file tree after deletion: %+v, %v", files, err)
	}
}
