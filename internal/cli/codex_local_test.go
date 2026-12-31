package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/shell"
)

// Exercise the installed app-server without a listener, real account or
// turn/start. Only Codex knows how to load the offline model catalog.
func TestLiveCodexLocalProfile(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI; set LATHE_TEST_CLI=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "ZDOTDIR", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	dir := filepath.Join(home, ".codex")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(dir, "models.json")
	fixtureFile(t, models, `{"models":[{
		"slug":"fixture-local","display_name":"Fixture","description":"Offline catalog",
		"supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list",
		"supported_in_api":true,"priority":1,"base_instructions":"fixture",
		"supports_reasoning_summaries":false,"support_verbosity":false,
		"truncation_policy":{"mode":"tokens","limit":10000},"context_window":128000,
		"supports_parallel_tool_calls":false,"experimental_supported_tools":[],
		"input_modalities":["text"],"supports_search_tool":false
	}]}`)
	body := fmt.Sprintf(`model_provider = "example-gateway"
model = "fixture-local"
model_catalog_json = %q
cli_auth_credentials_store = "file"
[model_providers.example-gateway]
name = "Example"
base_url = "http://127.0.0.1:1/v1"
wire_api = "responses"
requires_openai_auth = false
experimental_bearer_token = "fixture-not-a-credential"
http_headers = { "X-Demo" = "fixture" }
`, models)
	path := filepath.Join(dir, "config.toml")
	fixtureFile(t, path, body)
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal, CommandShell: shell.IDSh, Model: "fixture-local"}
	if runtime.GOOS == "windows" {
		o.CommandShell = shell.IDCmd
	}
	t.Setenv("CODEX_HOME", "")
	if ids, err := ListCodexModels(ctx, o); err != nil || !slices.Equal(ids, []string{o.Model}) {
		t.Fatalf("native catalog from ~/.codex: %v, %v", ids, err)
	}
	t.Setenv("CODEX_HOME", dir)
	if err := Check(ctx, o); err != nil {
		t.Error("profile check:", err)
	}
	resolved, exe, err := prepare(ctx, o)
	if err != nil || resolved.localProvider != "example-gateway" || resolved.APIKey != "" || resolved.BaseURL != "" {
		t.Fatal("native profile preflight", err)
	}
	s := &CodexSession{WorkDir: t.TempDir(), Home: filepath.Join(home, "unused"), ProviderID: "fixture", Approval: config.ApprovalSuggest}
	p, err := startCodex(ctx, resolved, exe, t.TempDir(), s, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	provider, err := codexInit(ctx, p, resolved)
	if err != nil {
		t.Fatal(err)
	}
	overrides, err := s.extensionOverrides(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	req := request{system: "fixture", threadParams: fields{}}
	req.threadMethod, req.fingerprint, err = s.attachCatalog(req.threadParams, catalog{}, resolved)
	if err != nil {
		t.Fatal(err)
	}
	turn := &turn{ctx: ctx, native: s}
	if thread, err := turn.openThread(p, resolved, provider, overrides, &req); err != nil || thread == "" {
		t.Fatal("native thread", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != body {
		t.Fatal("local config was modified", err)
	}

	t.Run("native file login", func(t *testing.T) {
		profile := t.TempDir()
		t.Setenv("CODEX_HOME", profile)
		fixtureFile(t, filepath.Join(profile, "config.toml"), fmt.Sprintf(`model_provider = "file-login"
model_catalog_json = %q
cli_auth_credentials_store = "file"
[model_providers.file-login]
name = "File login"
base_url = "http://127.0.0.1:1/v1"
wire_api = "responses"
requires_openai_auth = true
`, models))
		fixtureFile(t, filepath.Join(profile, "auth.json"), `{"OPENAI_API_KEY":"fixture-only"}`)
		client, err := resolveClient(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		p, provider, err := codexProcess(ctx, o, client, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		account, err := p.exchange(ctx, 2, "account/read", fields{"refreshToken": false})
		if err != nil || provider != "file-login" || account.Get("account.type").Str != "apiKey" {
			t.Fatal("Codex did not use the selected profile login", err)
		}
		if ids, err := codexPages(ctx, provider, p.exchange); err != nil || !slices.Equal(ids, []string{o.Model}) {
			t.Fatal("profile login catalog", err)
		}
	})

	t.Run("explicit key isolation", func(t *testing.T) {
		key := o
		key.Source, key.BaseURL, key.APIKey = config.CLIAuthKey, "http://127.0.0.1:1/v1", "fixture-explicit-key"
		work := t.TempDir()
		p, _, err := codexProcess(ctx, key, exe, work)
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		providers, err := p.exchange(ctx, 5, "modelProvider/list", fields{})
		if err != nil || providers.Get("defaultProviderId").Str != "lathe" {
			t.Fatal("explicit key used the local profile", err)
		}
		data, err := os.ReadFile(filepath.Join(work, "config.toml"))
		if err != nil || !strings.Contains(string(data), "LATHE_MODEL_API_KEY") || strings.Contains(string(data), key.APIKey) {
			t.Fatal("explicit key was not kept in the process environment", err)
		}
	})
}
