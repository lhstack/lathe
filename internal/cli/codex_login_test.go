package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/shell"
	"lathe/internal/store"
)

// Only the test binary linked as codex in a private fixture directory handles
// stdio. It never reads any real CLI state or opens a network connection.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "codex" {
		if os.Args[1] == "app-server" {
			serveLoginFixture()
			return
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func serveLoginFixture() {
	root := filepath.Dir(os.Args[0])
	home := os.Getenv("CODEX_HOME")
	if os.Getenv("LATHE_WEB_TOKEN") != "" || os.Getenv("LATHE_MODEL_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "" {
		os.Exit(2)
	}
	managed := filepath.Dir(home) == filepath.Join(root, "codex-accounts")
	if managed != strings.Contains(strings.Join(os.Args, " "), `cli_auth_credentials_store="file"`) || (!managed && home != filepath.Join(root, "system")) {
		os.Exit(3)
	}
	mode, err := os.ReadFile(filepath.Join(root, "scenario"))
	if err != nil {
		os.Exit(4)
	}
	local := string(mode) == "native-profile"
	if local {
		args := strings.Join(os.Args, " ")
		if managed || strings.Contains(args, "model_provider") || strings.Contains(args, "chatgpt_base_url") || strings.Contains(args, "synthetic-secret") {
			os.Exit(14)
		}
	}
	scan := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	send := func(v fields) {
		if out.Encode(v) != nil {
			os.Exit(5)
		}
	}
	var account string
	for scan.Scan() {
		m := gjson.Parse(scan.Text())
		reply := func(v fields) { send(fields{"id": m.Get("id").Int(), "result": v}) }
		switch m.Get("method").String() {
		case "initialize":
			reply(fields{})
		case "initialized":
			send(fields{"method": "account/updated", "params": fields{"reason": "workspaceRoutingReady"}})
		case "modelProvider/list":
			if local {
				reply(fields{"defaultProviderId": "my-provider", "data": []fields{{"id": "openai"}, {"id": "my-provider"}}})
				continue
			}
			reply(fields{"defaultProviderId": "openai", "data": []fields{{"id": "openai", "settings": fields{"type": "openai"}, "baseUrl": nil}}})
		case "account/read":
			if local || m.Get("params.refreshToken").Type != gjson.False {
				os.Exit(6)
			}
			name, err := os.ReadFile(filepath.Join(home, "fixture-user"))
			if os.IsNotExist(err) {
				reply(fields{"account": nil, "requiresOpenaiAuth": true})
				continue
			}
			if err != nil {
				os.Exit(7)
			}
			account = string(name)
			reply(fields{"account": fields{"type": "chatgpt", "email": string(name) + "@example.test", "workspaceName": "work", "planType": "plus"}, "userId": "private-user-" + string(name), "workspaceRouting": fields{"chatgptAccountId": "private-workspace"}, "requiresOpenaiAuth": true})
		case "model/list":
			if local && m.Get("params.modelProvider").Str == "my-provider" {
				reply(fields{"data": []fields{{"model": "fixture-local"}}, "nextCursor": nil})
				continue
			}
			if !managed || account == "" || m.Get("params.modelProvider").String() != "openai" {
				os.Exit(13)
			}
			reply(fields{"data": []fields{{"model": "fixture-" + account}}, "nextCursor": nil})
		case "thread/start", "thread/resume":
			params := m.Get("params")
			if !local || params.Get("modelProvider").Str != "my-provider" || params.Get("model").Str != "fixture-local" {
				os.Exit(15)
			}
			if params.Get("ephemeral").Bool() && params.Get("isolatedDynamicTools").Bool() {
				reply(fields{"thread": fields{"id": "fixture-ephemeral", "ephemeral": true}, "modelProvider": "my-provider", "model": "fixture-local",
					"approvalPolicy": "never", "isolatedDynamicTools": true, "instructionSources": []string{}, "sandbox": fields{"type": "readOnly"}})
				continue
			}
			reply(fields{"thread": fields{"id": "fixture-thread", "ephemeral": false}, "modelProvider": "my-provider", "model": "fixture-local",
				"cwd": params.Get("cwd").Str, "approvalPolicy": "untrusted", "approvalsReviewer": "user", "instructionSources": []string{},
				"sandbox": fields{"type": "readOnly", "networkAccess": false, "writableRoots": []string{}}})
		case "turn/start":
			if !local || m.Get("params.threadId").Str != "fixture-ephemeral" || !strings.HasSuffix(m.Get("params.input.0.text").Str, "fixture-request") {
				os.Exit(16)
			}
			reply(fields{"turn": fields{"id": "turn"}})
			send(fields{"method": "item/agentMessage/delta", "params": fields{"threadId": "fixture-ephemeral", "turnId": "turn", "itemId": "msg", "delta": "fixture-reply"}})
			send(fields{"method": "turn/completed", "params": fields{"threadId": "fixture-ephemeral", "turn": fields{"id": "turn", "status": "completed"}}})
		case "account/login/start":
			if !managed {
				os.Exit(8)
			}
			kind := m.Get("params.type").String()
			result := fields{"type": kind, "loginId": "official-id"}
			switch kind {
			case "chatgpt":
				result["authUrl"] = "https://auth.openai.com/oauth/authorize?state=fixture"
			case "chatgptDeviceCode":
				result["verificationUrl"] = "https://auth.openai.com/codex/device"
				result["userCode"] = "TEST-CODE"
			default:
				os.Exit(9)
			}
			if string(mode) == "wait" {
				reply(result)
				continue
			}
			if string(mode) != "failed" && string(mode) != "not-saved" {
				if err := os.WriteFile(filepath.Join(home, "fixture-user"), mode, 0600); err != nil {
					os.Exit(10)
				}
			}
			// Completion can race the start response. Unrelated login IDs and
			// a normal account change are not errors for the login process.
			send(fields{"method": "account/login/completed", "params": fields{"loginId": "other", "success": false}})
			send(fields{"method": "account/updated", "params": fields{"authMode": "chatgpt"}})
			send(fields{"method": "account/login/completed", "params": fields{"loginId": "official-id", "success": string(mode) != "failed", "error": "fixture-private"}})
			reply(result)
		case "account/login/cancel":
			if m.Get("params.loginId").String() != "official-id" || os.WriteFile(filepath.Join(root, "cancelled"), nil, 0600) != nil {
				os.Exit(11)
			}
			reply(fields{"status": "canceled"})
		default:
			os.Exit(12)
		}
	}
}

func loginFixture(t *testing.T, device bool) (*CodexAuthorizer, string) {
	t.Helper()
	dir := t.TempDir()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, shellID := "codex", shell.IDSh
	if runtime.GOOS == "windows" {
		program += ".exe"
		shellID = shell.IDCmd
	}
	if err := os.Link(bin, filepath.Join(dir, program)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("ZDOTDIR", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, "system"))
	t.Setenv("OPENAI_API_KEY", "test-only")
	t.Setenv("LATHE_WEB_TOKEN", "test-only")
	if err := os.Mkdir(filepath.Join(dir, "system"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := NewCodexAuthorizer(t.Context(), db, dir, func(context.Context) (string, error) { return shellID, nil }, device)
	t.Cleanup(m.Close)
	return m, dir
}

func loginOutcome(t *testing.T, m *CodexAuthorizer, ticket CodexLoginTicket, want string) CodexLoginResult {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		r, err := m.Status(ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.State != "pending" {
			if r.State != want {
				t.Fatalf("got %s want %s: %s", r.State, want, r.Problem)
			}
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("login did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCodexLocalProfile(t *testing.T) {
	ctx := t.Context()
	m, dir := loginFixture(t, false)
	fixtureFile(t, filepath.Join(dir, "scenario"), "native-profile")
	configPath := filepath.Join(dir, "system", "config.toml")
	const body = `model_provider = "my-provider"
[model_providers.my-provider]
name = "Fixture"
base_url = "https://fixture.invalid/v1"
experimental_bearer_token = "synthetic-secret"
http_headers = { "X-Test" = "native" }
`
	fixtureFile(t, configPath, body)
	shellID, err := m.shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal, CommandShell: shellID, Model: "fixture-local"}
	ids, err := ListCodexModels(ctx, o)
	if err != nil || len(ids) != 1 || ids[0] != o.Model {
		t.Fatal("local catalog did not use the native default", ids, err)
	}
	model, err := New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := model.Generate(ctx, []*schema.Message{schema.SystemMessage("fixture"), schema.UserMessage("fixture-request")})
	model.Close()
	if err != nil || reply == nil || reply.Content != "fixture-reply" {
		t.Fatal("local conversation did not use the selected provider", err)
	}
	resolved, exe, err := prepare(ctx, o)
	if err != nil || resolved.APIKey != "" || resolved.BaseURL != "" || resolved.localProvider != "my-provider" {
		t.Fatal("local preflight did not pin only the provider ID", err)
	}
	s := &CodexSession{WorkDir: t.TempDir(), Home: filepath.Join(dir, "key-only"), ProviderID: "fixture", Approval: config.ApprovalSuggest}
	turn := &turn{ctx: ctx, native: s}
	for _, want := range []string{"thread/start", "thread/resume"} {
		p, err := startCodex(ctx, resolved, exe, t.TempDir(), s, 0)
		if err != nil {
			t.Fatal(err)
		}
		provider, err := codexInit(ctx, p, resolved)
		if err != nil {
			p.close()
			t.Fatal(err)
		}
		req := request{threadParams: fields{}}
		req.threadMethod, req.fingerprint, err = s.attachCatalog(req.threadParams, catalog{}, resolved)
		if err != nil || req.threadMethod != want {
			p.close()
			t.Fatal("unexpected thread method", req.threadMethod, err)
		}
		s.ThreadID, err = turn.openThread(p, resolved, provider, fields{}, &req)
		p.close()
		if err != nil || s.ThreadID != "fixture-thread" {
			t.Fatal(want, err)
		}
		s.Fingerprint = req.fingerprint
	}
	resolved.localProvider = "another-provider"
	if method, _, err := s.attachCatalog(fields{}, catalog{}, resolved); err != nil || method != "thread/start" {
		t.Fatal("changed provider reused a thread", err)
	}
	if p, _, err := codexProcess(ctx, resolved, exe, t.TempDir()); err == nil {
		p.close()
		t.Fatal("accepted a provider change after preflight")
	}
	if data, err := os.ReadFile(configPath); err != nil || string(data) != body {
		t.Fatal("profile was modified", err)
	}
	if _, err := os.Stat(s.Home); !os.IsNotExist(err) {
		t.Fatal("local profile used the explicit key home", err)
	}
}

func TestCodexOfficialLoginLifecycle(t *testing.T) {
	m, dir := loginFixture(t, false)
	ctx := t.Context()
	scenario := filepath.Join(dir, "scenario")
	fixtureFile(t, scenario, "alice")
	if status, err := m.Check(""); err != nil || status.LoggedIn {
		t.Fatal("expected signed out", err)
	}
	start := func(id string, renew bool, mode, want string) CodexLoginResult {
		t.Helper()
		fixtureFile(t, scenario, mode)
		ticket, err := m.Begin(id, renew)
		if err != nil || ticket.ID == "official-id" || ticket.UserCode != "" || !strings.HasPrefix(ticket.URL, "https://auth.openai.com/") {
			t.Fatal("bad browser login", err)
		}
		return loginOutcome(t, m, ticket, want)
	}
	first := start("", false, "alice", "succeeded")
	if first.Account.Email != "a***@example.test" || first.Account.Workspace != "work" || first.Account.Plan != "plus" {
		t.Fatal("bad masked account")
	}
	id := first.Account.ID
	original, err := ResolveCodexProfile(ctx, m.db, dir, id)
	if err != nil {
		t.Fatal(err)
	}
	other := start("", false, "bob", "succeeded")
	if other.Account.ID == id {
		t.Fatal("account replaced on add")
	}
	for _, mode := range []string{"bob", "not-saved", "failed"} {
		failed := start(id, true, mode, "failed")
		if failed.Problem == "" || strings.Contains(failed.Problem, "fixture-private") {
			t.Fatal("unredacted failure")
		}
		if current, err := ResolveCodexProfile(ctx, m.db, dir, id); err != nil || current != original {
			t.Fatal("failed renewal switched profiles", err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "codex-accounts")); err != nil || len(entries) != 2 {
		t.Fatal("leaked staging directory", err)
	}
	newLogin := start(id, true, "alice", "succeeded")
	current, err := ResolveCodexProfile(ctx, m.db, dir, id)
	if err != nil || newLogin.Account.ID != id || original.Generation == current.Generation || original.owner != current.owner {
		t.Fatal("bad completed renewal", err)
	}
	if _, err := os.Stat(filepath.Join(original.home, "fixture-user")); err != nil {
		t.Fatal("in-flight profile overwritten", err)
	}
	status, err := m.Check(id)
	if err != nil || !status.LoggedIn || status.Account.Email != first.Account.Email {
		t.Fatal("invalid profile", err)
	}
	accounts, err := m.List()
	if err != nil || len(accounts) != 2 {
		t.Fatal("wrong account list", err)
	}
	data, err := json.Marshal([]any{accounts, status, first, newLogin})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"alice@", "private-", current.owner, original.Generation, dir, "fixture-private", "official-id"} {
		if strings.Contains(string(data), private) {
			t.Fatal("sensitive fields in result")
		}
	}
	shellID, err := m.shell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthOfficial, CommandShell: shellID, CodexProfile: current, CodexAccountID: id}
	if models, err := ListCodexModels(ctx, o); err != nil || len(models) != 1 || models[0] != "fixture-alice" {
		t.Fatal("catalog did not use the selected account", err)
	}
	// Exercise both the login preflight and the new process that would handle
	// a turn. The Go fixture's stderr is not a version-only CLI stream.
	resolved, exe, err := prepare(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	p, provider, err := codexProcess(ctx, resolved, exe, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.close()
	if provider != "openai" {
		t.Fatal("official process did not select OpenAI")
	}
	fixtureFile(t, filepath.Join(current.home, "fixture-user"), "bob")
	if _, err := ListCodexModels(ctx, o); !errors.Is(err, errDifferentOwner) {
		t.Fatal("catalog accepted a changed account", err)
	}
	if err := Check(ctx, o); !errors.Is(err, errDifferentOwner) {
		t.Fatal("unexpected user accepted", err)
	}
	o.CodexProfile = CodexProfile{}
	if _, err := ListCodexModels(ctx, o); !errors.Is(err, errSource) {
		t.Fatal("catalog silently fell back to system login", err)
	}
	if err := Check(ctx, o); !errors.Is(err, errSource) {
		t.Fatal("silent host fallback", err)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "system")); err != nil || len(entries) != 0 {
		t.Fatal("system login was touched")
	}
	fixtureFile(t, filepath.Join(dir, "system", "fixture-user"), "alice")
	system := start("", true, "alice", "succeeded")
	if system.Account.ID == "" || system.Account.ID == id {
		t.Fatal("system renewal did not create an isolated grant")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "system", "fixture-user")); err != nil || string(b) != "alice" {
		t.Fatal("system login changed")
	}
}

func TestCodexDeviceLoginCancellation(t *testing.T) {
	m, dir := loginFixture(t, true)
	fixtureFile(t, filepath.Join(dir, "scenario"), "wait")
	if _, err := m.Begin("../external", true); err == nil {
		t.Fatal("accepted path")
	}
	ticket, err := m.Begin("", false)
	if err != nil || ticket.UserCode != "TEST-CODE" || ticket.URL != "https://auth.openai.com/codex/device" {
		t.Fatal("invalid device flow", err)
	}
	if _, err := m.Begin("", false); err == nil {
		t.Fatal("concurrent login accepted")
	}
	if m.Cancel("unknown") == nil {
		t.Fatal("accepted unknown login")
	}
	if err := m.Cancel(ticket.ID); err != nil {
		t.Fatal(err)
	}
	if result, err := m.Status(ticket.ID); err != nil || result.State != "cancelled" {
		t.Fatal("cancel returned before the worker terminated", result.State, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cancelled")); err != nil {
		t.Fatal("cancellation did not reach Codex")
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "codex-accounts")); err != nil || len(entries) != 0 {
		t.Fatal("cancelled staging dir remains")
	}
	fixtureFile(t, filepath.Join(dir, "scenario"), "webuser")
	ticket, err = m.Begin("", false)
	if err != nil {
		t.Fatal(err)
	}
	grant := loginOutcome(t, m, ticket, "succeeded")
	before, err := m.db.CodexAccount(t.Context(), grant.Account.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(dir, "scenario"), "wait")
	// Exercise the real deadline path without waiting for the 15 minute limit.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	deadline := NewCodexAuthorizer(ctx, m.db, dir, m.shell, true)
	defer deadline.Close()
	renew, err := deadline.Begin(before.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	loginOutcome(t, deadline, renew, "expired")
	if after, err := m.db.CodexAccount(t.Context(), before.ID); err != nil || after != before {
		t.Fatal("timed out renewal changed the active grant", err)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "codex-accounts")); err != nil || len(entries) != 1 {
		t.Fatal("expired staging directory remains", err)
	}
	ticket, err = m.Begin("", false)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	loginOutcome(t, m, ticket, "cancelled")
	if _, err := m.Begin("", false); !errors.Is(err, context.Canceled) {
		t.Fatal("authorizer restarted after shutdown", err)
	}
}

func TestCodexLoginTicketValidation(t *testing.T) {
	for _, raw := range []string{
		`{"type":"chatgpt","loginId":"a","authUrl":"https://example.org/oauth/authorize?state=bad"}`,
		`{"type":"chatgpt","loginId":"a","authUrl":"https://user@auth.openai.com/oauth/authorize?state=bad"}`,
		`{"type":"chatgpt","authUrl":"https://auth.openai.com/oauth/authorize?state=bad"}`,
		`{"type":"chatgptDeviceCode","loginId":"a","verificationUrl":"https://example.test","userCode":"0000-0000"}`,
		`{"type":"chatgptDeviceCode","loginId":"a","verificationUrl":"https://auth.openai.com/codex/device","userCode":"bad\ncode"}`,
	} {
		for _, device := range []bool{true, false} {
			if _, err := loginTicket("test", gjson.Parse(raw), device); err == nil {
				t.Error("unsafe ticket accepted")
			}
		}
	}
}
