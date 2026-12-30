package store

import (
	"testing"

	"github.com/google/uuid"

	"lathe/internal/config"
)

func TestCLIAuthRoundTripAndKeyIsolation(t *testing.T) {
	ctx, s := t.Context(), newTestStore(t)
	p, err := s.CreateProvider(ctx, Provider{ID: "cli", Name: "demo", BaseURL: "https://example.com/v1", APIKey: "explicit", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}})
	if err != nil {
		t.Fatal(err)
	}
	update := func(source, endpoint, key, want string) {
		t.Helper()
		p.Responses.CLIAuth, p.BaseURL, p.APIKey = source, endpoint, key
		if err := s.UpdateProvider(ctx, p); err != nil {
			t.Fatal(err)
		}
		saved, err := s.GetProvider(ctx, p.ID)
		if err != nil || saved.Responses.CLIAuth != source || saved.APIKey != want {
			t.Fatal("wrong credential source or key after change", err)
		}
		if config.IsCLI(p.Protocol) && source != config.CLIAuthKey {
			endpoint = ""
		}
		if saved.BaseURL != endpoint {
			t.Fatal("wrong endpoint after change")
		}
		all, err := s.ListProviders(ctx)
		if err != nil || len(all) != 1 || all[0] != saved {
			t.Fatal("list disagrees with lookup", err)
		}
	}
	update(config.CLIAuthKey, p.BaseURL, "", "explicit")
	update(config.CLIAuthKey, "https://example.org", "", "")
	update(config.CLIAuthKey, p.BaseURL, "new", "new")
	update(config.CLIAuthLocal, p.BaseURL, "", "")
	update(config.CLIAuthOfficial, "https://example.org", "discard", "")
	p.Protocol = config.ProtocolClaudeCLI
	update(config.CLIAuthKey, "https://example.net", "other", "other")
	p.Protocol = config.ProtocolAnthropic
	update("", p.BaseURL, "", "")
}

func TestCLIAuthLegacyProviderTable(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProvider(t.Context(), Provider{ID: "p", Name: "existing", Protocol: config.ProtocolOpenAIResponses, BaseURL: "https://example.org/v1", APIKey: "synthetic", Responses: config.ResponsesOptions{InstructionMode: config.InstructionCompat, Transport: config.TransportWS, CacheTTL: "12h", Diagnostics: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.CreateModel(t.Context(), Model{ID: "m", ProviderID: p.ID, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.CreateSession(t.Context(), Session{ID: "session", ProviderID: p.ID, ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.db.Exec(`ALTER TABLE providers DROP COLUMN cli_auth; ALTER TABLE providers DROP COLUMN codex_account_id; DROP TABLE codex_accounts; PRAGMA user_version=19;`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err = st.db.QueryRow(`SELECT count(*) FROM pragma_table_info('providers')`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	var after, count int
	if err = current.db.QueryRow(`SELECT count(*),sum(name IN ('cli_auth','codex_account_id') AND type='TEXT' AND "notnull"=1 AND dflt_value='''''') FROM pragma_table_info('providers')`).Scan(&after, &count); err != nil || after != before+2 || count != 2 {
		t.Fatal("missing incremental CLI auth columns", err)
	}
	if accounts, err := current.CodexAccounts(t.Context()); err != nil || len(accounts) != 0 {
		t.Fatal("legacy account table", err)
	}
	if saved, err := current.GetProvider(t.Context(), p.ID); err != nil || saved != p {
		t.Fatal("legacy HTTP options changed", err)
	}
	if ses, err := current.GetSession(t.Context(), "session"); err != nil || ses.ProviderID != p.ID || ses.ModelID != "m" {
		t.Fatal("session detached", err)
	}
}

func TestCodexPerProviderSelection(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := CodexAccount{ID: uuid.NewString(), Profile: uuid.NewString(), Owner: "test-a", Email: "a***@example.test"}
	b := CodexAccount{ID: uuid.NewString(), Profile: uuid.NewString(), Owner: "test-b", Email: "b***@example.test"}
	for _, account := range []CodexAccount{a, b} {
		if err := db.SaveCodexAccount(ctx, account, ""); err != nil {
			t.Fatal(err)
		}
	}
	p := Provider{ID: "first", Name: "One", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial, CodexAccountID: a.ID}}
	if _, err := db.CreateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.ID = "second"
	if _, err := db.CreateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Responses.CodexAccountID = uuid.NewString()
	if err := db.UpdateProvider(ctx, p); err == nil {
		t.Fatal("unregistered account")
	}
	p.Responses.CodexAccountID = b.ID
	if err := db.UpdateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	old := a.Profile
	a.Profile = uuid.NewString()
	if err := db.SaveCodexAccount(ctx, a, old); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveCodexAccount(ctx, a, old); err == nil {
		t.Fatal("stale renewal succeeded")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for id, want := range map[string]CodexAccount{"first": a, "second": b} {
		got, err := reopened.GetProvider(ctx, id)
		if err != nil || got.Responses.CodexAccountID != want.ID {
			t.Fatal(id, "wrong selection after restart", err)
		}
		account, err := reopened.CodexAccount(ctx, want.ID)
		if err != nil || account != want {
			t.Fatal(id, "wrong account after restart", err)
		}
	}
	for _, tc := range [][2]string{{config.ProtocolCodexCLI, config.CLIAuthKey}, {config.ProtocolCodexCLI, config.CLIAuthLocal}, {config.ProtocolClaudeCLI, config.CLIAuthOfficial}, {config.ProtocolOpenAIResponses, ""}} {
		p.Protocol, p.Responses.CLIAuth = tc[0], tc[1]
		if err := reopened.UpdateProvider(ctx, p); err != nil {
			t.Fatal(err)
		}
		if got, err := reopened.GetProvider(ctx, p.ID); err != nil || got.Responses.CodexAccountID != "" {
			t.Fatal("selection survived source change", err)
		}
	}
}
