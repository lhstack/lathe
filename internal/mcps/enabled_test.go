package mcps

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestJSONSwitchPersistsWithoutLosingFields(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "mcp.json")
	if err := os.WriteFile(path, []byte(`{"extra":{"keep":true},"mcpServers":{"remote":{"url":"https://example.test/mcp","headers":{"Authorization":"secret"},"extension":42}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetEnabled(dataDir, "", ScopeGlobal, "remote", false); err != nil {
		t.Fatal(err)
	}
	checkDisabled := func() {
		t.Helper()
		configured, errs := LoadConfigured(dataDir, "")
		if len(errs) != 0 || len(configured) != 1 || configured[0].IsEnabled() ||
			configured[0].Headers["Authorization"] != "secret" || len(Active(configured)) != 0 {
			t.Fatalf("unexpected disabled configuration: %d entries, errors %v", len(configured), errs)
		}
	}
	checkDisabled()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Extra      map[string]bool
		MCPServers map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &doc); err != nil || !doc.Extra["keep"] || string(doc.MCPServers["remote"]["extension"]) != "42" {
		t.Fatal("toggling JSON discarded unknown config fields")
	}
	if err := SaveServer(dataDir, "", ScopeGlobal, ServerConfig{Name: "remote", URL: "https://example.test/new", Transport: TransportHTTP}); err != nil {
		t.Fatal(err)
	}
	checkDisabled()
	if _, err := ImportJSON(dataDir, "", ScopeGlobal, `{"remote":{"url":"https://example.test/latest"}}`); err != nil {
		t.Fatal(err)
	}
	checkDisabled()
	if err := SetEnabled(dataDir, "", ScopeGlobal, "remote", true); err != nil {
		t.Fatal(err)
	}
	if got, errs := Load(dataDir, ""); len(errs) != 0 || len(got) != 1 || got[0].URL != "https://example.test/latest" {
		t.Fatalf("expected enabled server with the updated URL; got %d entries, errors %v", len(got), errs)
	}
}

func TestTOMLSwitchPreservesSourceInBothScopes(t *testing.T) {
	dataDir, workDir := t.TempDir(), t.TempDir()
	global := GlobalPaths(dataDir)[1]
	project := ProjectPaths(workDir)[1]
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte("# Keep this comment\n[mcp_servers.shared]\ncommand = 'fixture'\nenabled = true\n")
	for _, path := range []string{global, project} {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...Scope) {
		t.Helper()
		items, errs := LoadConfigured(dataDir, workDir)
		active := Active(items)
		if len(errs) != 0 || len(items) != 2 || len(active) != len(want) {
			t.Fatalf("configured=%d active=%d errors=%v, want active scopes %v", len(items), len(active), errs, want)
		}
		for i, scope := range want {
			if active[i].Scope != scope {
				t.Fatalf("active scope=%s, want %s", active[i].Scope, scope)
			}
		}
	}
	set := func(scope Scope, enabled bool) {
		t.Helper()
		if err := SetEnabled(dataDir, workDir, scope, "shared", enabled); err != nil {
			t.Fatal(err)
		}
	}
	check(ScopeProject)
	set(ScopeProject, false)
	check()
	set(ScopeProject, true)
	check(ScopeProject)
	set(ScopeGlobal, false)
	check(ScopeProject)
	set(ScopeProject, false)
	check()
	for _, path := range []string{global, project} {
		if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, original) {
			t.Fatalf("TOML source was changed: %s, %v", path, err)
		}
	}
}
