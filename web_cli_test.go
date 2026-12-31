//go:build web && !windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/store"
)

func TestWebCLIServerAccount(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("ZDOTDIR", dir)
	t.Setenv("PATH", bin)
	t.Setenv("LATHE_WEB_TOKEN", "fixture-private")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Seed today's cache so even an after-06:00 startup stays offline.
	write(filepath.Join(dir, "cli-versions.json"), `{"date":"`+time.Now().Format(time.DateOnly)+`","latest":{"npm":"10.0.0"}}`)
	write(filepath.Join(bin, "npm"), `#!/bin/sh
[ -z "$LATHE_WEB_TOKEN" ] || exit 2
case "$*" in
  --version) echo '10.0.0' ;;
  'install -g bun@latest') printf '#!/bin/sh\necho 1.2.3\n' > "$PATH/bun" && /bin/chmod 700 "$PATH/bun" ;;
  'install -g @openai/codex@latest') printf '#!/bin/sh\necho codex-cli 0.9.0\n' > "$PATH/codex" && /bin/chmod 700 "$PATH/codex" ;;
  *) exit 1 ;;
esac
`)
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(&config.Config{DataDir: dir, WorkDir: dir}, db)
	defer app.shutdown(t.Context())
	handler, err := webHandler(app, "fixture-private")
	if err != nil {
		t.Fatal(err)
	}
	app.startup(t.Context())
	settings, err := db.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.CommandShell = "sh"
	if err := db.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	const origin = "https://lathe.test"
	const bearer = "Bearer fixture-private"
	call := func(from, auth, method, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+"/api/call/"+method, strings.NewReader(body))
		r.Header.Set("Origin", from)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		text := w.Body.String()
		if w.Code != want || strings.Contains(text, dir) || strings.Contains(text, bin) || strings.Contains(text, "fixture-private") || strings.Contains(text, "synthetic-cli-key") {
			t.Fatalf("%s: unexpected or unsafe response (%d, want %d)", method, w.Code, want)
		}
		return text
	}
	for _, method := range []string{"CLIStatus", "InstallCLI", "InstallCLIManager", "StartCLIInstall", "CLIInstallStatus", "CancelCLIInstall", "ListCodexModels", "ListCodexAccounts", "CheckCodexAccount", "StartCodexLogin", "CodexLoginStatus", "CancelCodexLogin"} {
		call(origin, "", method, `[]`, http.StatusUnauthorized)
		call("https://elsewhere.test", bearer, method, `[]`, http.StatusForbidden)
	}
	if got := call(origin, bearer, "ListCodexAccounts", `[]`, 200); got != "[]" {
		t.Fatal("expected empty authorization list")
	}
	call(origin, bearer, "StartCodexLogin", `["../profile",true]`, 400)
	call(origin, bearer, "StartCodexLogin", `["",false,"injected"]`, 400)
	call(origin, bearer, "StartCodexLogin", `["",false]`+strings.Repeat(" ", 1024), 413)
	call(origin, bearer, "CheckCodexAccount", `["unknown"]`, 400)
	call(origin, bearer, "CancelCodexLogin", `["unknown"]`, 400)
	call(origin, bearer, "CodexLoginStatus", `["unknown"]`, 400)
	call(origin, bearer, "CreateProviderWithOptions", `["invalid","","","","codex-cli",{"cliAuth":"official","codexAccountId":"unknown"}]`, 400)
	call(origin, bearer, "InstallCLIManager", `["bun","npm","install","unexpected"]`, 400)
	call(origin, bearer, "InstallCLIManager", `["bun","sh","install"]`, 400)
	call(origin, bearer, "InstallCLI", `["other","npm","install"]`, 400)
	call(origin, bearer, "StartCLIInstall", `["codex-cli","sh","install",false]`, 400)
	call(origin, bearer, "StartCLIInstall", `["bun","npm","install",true]`, 400)
	call(origin, bearer, "CancelCLIInstall", `["stale"]`, 400)
	call(origin, bearer, "ListCodexModels", `["id","extra"]`, 400)
	call(origin, bearer, "CLIInstallStatus", `[]`, 200)
	call(origin, bearer, "ListCodexModels", `["id"]`+strings.Repeat(" ", 1024), 413)
	call(origin, bearer, "CLIStatus", `[false]`+strings.Repeat(" ", 1024), 413)
	protocols := call(origin, bearer, "Protocols", `[]`, 200)
	if !strings.Contains(protocols, config.ProtocolCodexCLI) || !strings.Contains(protocols, config.ProtocolAnthropic) || strings.Contains(protocols, "claude-cli") {
		t.Fatal("unexpected Web protocol list", protocols)
	}
	call(origin, bearer, "CreateProviderWithOptions", `["legacy","","","","claude-cli",{"cliAuth":"official"}]`, 400)
	call(origin, bearer, "InstallCLI", `["claude-cli","npm","install"]`, 400)
	call(origin, bearer, "StartCLIInstall", `["claude-cli","npm","install",false]`, 400)
	status := func(method, body string) cli.Snapshot {
		var snap cli.Snapshot
		if err := json.Unmarshal([]byte(call(origin, bearer, method, body, http.StatusOK)), &snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	s := status("CLIStatus", `[false]`)
	if !strings.Contains(s.Shell, "sh") || len(s.Clients) != 1 || s.Clients[0].Protocol != config.ProtocolCodexCLI || len(s.Managers) != 3 || !s.Clients[0].Missing || s.Managers[0].Installed != "10.0.0" || !s.Managers[2].Missing {
		t.Fatal(s)
	}
	s = status("InstallCLIManager", `["bun","npm","install"]`)
	if s.Managers[2].Installed != "1.2.3" || !s.Clients[0].Missing {
		t.Fatal(s)
	}
	s = status("InstallCLI", `["codex-cli","npm","install"]`)
	if s.Clients[0].Installed != "0.9.0" {
		t.Fatal(s)
	}
	var job cli.InstallState
	if err := json.Unmarshal([]byte(call(origin, bearer, "StartCLIInstall", `["pnpm","npm","install",false]`, 200)), &job); err != nil || job.ID == "" || job.Phase != "running" {
		t.Fatal("missing install job", err)
	}
	call(origin, bearer, "CancelCLIInstall", `["`+job.ID+`"]`, 200)
	if err := json.Unmarshal([]byte(call(origin, bearer, "CLIInstallStatus", `[]`, 200)), &job); err != nil || (job.Phase != "cancelled" && job.Phase != "failed") {
		t.Fatal("missing terminal state", err, job)
	}
	created := call(origin, bearer, "CreateProviderWithOptions", `["fixture","http://127.0.0.1:1/v1","synthetic-cli-key","","codex-cli",{"cliAuth":"key"}]`, 200)
	var p ProviderView
	if err := json.Unmarshal([]byte(created), &p); err != nil || p.ID == "" || !p.HasAPIKey || p.APIKeyPreview != "" {
		t.Fatal("unexpected CLI provider view", err)
	}
	if got := call(origin, bearer, "TestProvider", `["`+p.ID+`"]`, 200); got != "[]" {
		t.Fatal("CLI check should not request model IDs")
	}
	call(origin, bearer, "CreateModel", `["`+p.ID+`","fixture-model","",64000,0,[]]`, 200)
	if !strings.Contains(call(origin, bearer, "ListProviders", `[]`, 200), "fixture-model") {
		t.Fatal("missing Web CLI model")
	}
}
