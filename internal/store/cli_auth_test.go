package store

import (
	"testing"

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
	if _, err = st.db.Exec(`ALTER TABLE providers DROP COLUMN cli_auth; PRAGMA user_version=19;`); err != nil {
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
	if err = current.db.QueryRow(`SELECT count(*),sum(name='cli_auth' AND type='TEXT' AND "notnull"=1 AND dflt_value='''''') FROM pragma_table_info('providers')`).Scan(&after, &count); err != nil || after != before+1 || count != 1 {
		t.Fatal("missing incremental cli_auth column", err)
	}
	if saved, err := current.GetProvider(t.Context(), p.ID); err != nil || saved != p {
		t.Fatal("legacy HTTP options changed", err)
	}
	if ses, err := current.GetSession(t.Context(), "session"); err != nil || ses.ProviderID != p.ID || ses.ModelID != "m" {
		t.Fatal("session detached", err)
	}
}
