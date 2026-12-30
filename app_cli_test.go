package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestCLIProviderBoundary(t *testing.T) {
	a, db := newTestApp(t)
	for _, method := range []string{"InstallCLI", "CLIStatus", "CLIToolchain", "InstallCLITool", "ListCLIModels", "CodexAudioSupported", "RefreshCLILocal"} {
		if _, ok := reflect.TypeOf(a).MethodByName(method); ok != config.DesktopCLI {
			t.Fatalf("unexpected RPC surface: %s", method)
		}
	}
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		p, err := a.CreateProvider(protocol, "", "", "", protocol)
		if !config.DesktopCLI {
			if err == nil {
				t.Fatal("created a CLI provider in Web")
			}
			if _, err = db.CreateProvider(a.ctx, store.Provider{ID: protocol, Name: "test", Protocol: protocol}); err != nil {
				t.Fatal(err)
			}
			if list, err := a.ListProviders(); err != nil || len(list) != 0 {
				t.Fatal("CLI visible on Web")
			}
			if _, err := a.TestProvider(protocol); err == nil {
				t.Fatal("CLI test available on Web")
			}
			if _, err := a.SyncModels(protocol, []string{"fixture"}); err == nil {
				t.Fatal("CLI import available on Web")
			}
			stored, err := db.GetProvider(a.ctx, protocol)
			if err != nil {
				t.Fatal(err)
			}
			creds := provider.FromStore(stored, store.Model{Name: "fixture"}, "")
			if _, err := provider.NewChatModel(a.ctx, creds); err == nil || !strings.Contains(err.Error(), "桌面端") {
				t.Fatalf("stored CLI provider not blocked at Web model boundary: %v", err)
			}
			continue
		}
		if err != nil || p.BaseURL != "" || p.HasAPIKey || p.Responses.CLIAuth != "official" || len(p.Models) != 0 {
			t.Fatal("official defaults", err)
		}
		if _, err = a.CreateModel(p.ID, "id", "", 64000, 0, []string{"audio"}); err == nil {
			t.Fatal("audio enabled")
		}
		if _, err = a.CreateModel(p.ID, "id", "", 64000, 42, nil); err == nil {
			t.Fatal("output cap enabled")
		}
		if _, err = a.CreateModel(p.ID, "id", "", 64000, 0, []string{"image"}); err != nil {
			t.Fatal(err)
		}
		opts := config.ResponsesOptions{CLIAuth: config.CLIAuthKey}
		if err = a.UpdateProviderWithOptions(p.ID, p.Name, "https://example.org", "", protocol, opts); err == nil {
			t.Fatal("missing key accepted")
		}
		if err = a.UpdateProviderWithOptions(p.ID, p.Name, "https://example.org", "synthetic-explicit-key", protocol, opts); err != nil {
			t.Fatal(err)
		}
		if err = a.UpdateProviderWithOptions(p.ID, p.Name, "https://example.com", "", protocol, opts); err == nil {
			t.Fatal("reused key after URL change")
		}
		if err = a.UpdateProviderWithOptions(p.ID, p.Name, "https://example.org", "", protocol, opts); err != nil {
			t.Fatal(err)
		}
		list, err := a.ListProviders()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(list)
		if strings.Contains(string(data), "synthetic") {
			t.Fatal("key leaked")
		}
		for _, v := range list {
			if v.ID == p.ID && (!v.HasAPIKey || v.APIKeyPreview != "" || len(v.Models) != 1) {
				t.Fatal("bad CLI view")
			}
		}
		if err = a.UpdateProviderWithOptions(p.ID, p.Name, "", "", protocol, config.ResponsesOptions{CLIAuth: config.CLIAuthLocal}); err != nil {
			t.Fatal(err)
		}
		if stored, err := db.GetProvider(a.ctx, p.ID); err != nil || stored.APIKey != "" || stored.BaseURL != "" || stored.Responses.CLIAuth != "local" {
			t.Fatal("local mode retained credentials", err)
		}
	}
}

func TestCLIImportUsesRestrictedPresets(t *testing.T) {
	if !config.DesktopCLI {
		t.Skip("desktop import only")
	}
	a, db := newTestApp(t)
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		p, err := a.CreateProvider(protocol, "", "", "", protocol)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.SyncModels(p.ID, []string{"ok", "bad id"}); err == nil {
			t.Fatal("invalid model accepted")
		}
		if rows, err := db.ListModels(a.ctx, p.ID); err != nil || len(rows) != 0 {
			t.Fatal("partial import", err)
		}
		const id = "GW/GPT-6.3-ASTRA-20261221"
		if _, err := a.CreateModel(p.ID, "existing", "keep", 90000, 0, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.SyncModels(p.ID, []string{id, "other", id, "existing"}); err != nil {
			t.Fatal(err)
		}
		rows, err := db.ListModels(a.ctx, p.ID)
		if err != nil || len(rows) != 3 {
			t.Fatal(rows, err)
		}
		for _, m := range rows {
			if m.Name == "existing" {
				if m.Label != "keep" || m.ContextWindow != 90000 {
					t.Fatal("overwrote existing model")
				}
				continue
			}
			want := map[string]string{id: "text,image", "other": "text"}
			if protocol == config.ProtocolCodexCLI {
				want[id] = "text,image,audio"
			}
			if m.Capabilities != want[m.Name] || m.MaxOutputTokens != 0 || m.NativeTools != "" {
				t.Fatalf("unexpected CLI model: %+v", m)
			}
		}
	}
}
