package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestCLIProviderBoundary(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := NewApp(&config.Config{DataDir: dir}, db)
	a.ctx = t.Context()
	for _, method := range []string{"InstallCLI", "CLIStatus", "InstallCLIManager"} {
		if _, ok := reflect.TypeOf(a).MethodByName(method); !ok {
			t.Fatalf("unexpected RPC surface: %s", method)
		}
	}

	const protocol = config.ProtocolCodexCLI
	p, err := a.CreateProvider(protocol, "", "", "", protocol)
	if err != nil || p.BaseURL != "" || p.HasAPIKey || p.Responses.CLIAuth != "official" || len(p.Models) != 0 {
		t.Fatal("official defaults", err)
	}
	if _, err = a.CreateModel(p.ID, "id", "", 64000, 0, []string{"video"}); err == nil {
		t.Fatal("video enabled")
	}
	if _, err = a.CreateModel(p.ID, "id", "", 64000, 42, nil); err == nil {
		t.Fatal("output cap enabled")
	}
	if _, err = a.CreateModel(p.ID, "gpt-6.3-astra", "", 64000, 0, []string{"image", "audio"}); err != nil {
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

func TestRetiredCLIProviderRejected(t *testing.T) {
	a, _ := newTestApp(t)
	t.Cleanup(a.service.Close)
	if config.IsCLI("claude-cli") || config.IsValidProtocol("claude-cli") || !config.IsValidProtocol(config.ProtocolAnthropic) {
		t.Fatal("unexpected provider protocols")
	}
	if _, err := a.CreateProvider("retired", "", "", "", "claude-cli"); err == nil {
		t.Fatal("retired CLI provider accepted")
	}
	p, err := a.CreateProvider("api", "https://example.org", "fixture", "", config.ProtocolAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateProviderWithOptions(p.ID, p.Name, "https://example.org", "", "claude-cli", config.ResponsesOptions{}); err == nil {
		t.Fatal("retired CLI protocol accepted on update")
	}
}

func TestCLIOutputBudgetRoundTrip(t *testing.T) {

	const protocol = config.ProtocolCodexCLI
	t.Run(protocol, func(t *testing.T) {
		a, db := newTestApp(t)
		t.Cleanup(a.service.Close)
		const url = "https://example.test/v1"
		p, err := a.CreateProvider("fixture", url, "http-fixture", "", config.ProtocolOpenAIResponses)
		if err != nil {
			t.Fatal(err)
		}
		m, err := a.CreateModel(p.ID, "gpt-5.4", "original", 64000, 32768, []string{"text"})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget := func(wantView, wantStored int) store.Model {
			t.Helper()
			list, err := a.ListProviders()
			if err != nil || len(list) != 1 || len(list[0].Models) != 1 || list[0].Models[0].ID != m.ID {
				t.Fatalf("expected the existing model in the provider list: %v", err)
			}
			stored, err := db.GetModel(a.ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if view := list[0].Models[0].MaxOutputTokens; view != wantView || stored.MaxOutputTokens != wantStored {
				t.Fatalf("view=%d stored=%d, want %d/%d", view, stored.MaxOutputTokens, wantView, wantStored)
			}
			return stored
		}
		original := checkBudget(32768, 32768)
		if err := a.UpdateProviderWithOptions(p.ID, p.Name, "", "", protocol, config.ResponsesOptions{}); err != nil {
			t.Fatal(err)
		}
		checkBudget(0, 32768)
		models, err := a.SyncModels(p.ID, []string{m.Name})
		if err != nil || len(models) != 1 || models[0].ID != m.ID || models[0].MaxOutputTokens != 0 {
			t.Fatalf("sync did not project the existing model: %v, %v", models, err)
		}
		if err := a.UpdateModel(m.ID, "invalid", 96000, 42, "", nil); err == nil || !strings.Contains(err.Error(), "回复预算由客户端管理") {
			t.Fatalf("expected CLI budget validation, got %v", err)
		}
		if checkBudget(0, 32768) != original {
			t.Fatal("protocol change, sync or rejected edit changed the stored model")
		}
		if err := a.UpdateModel(m.ID, "renamed", 96000, 0, config.ReasoningMedium, []string{"text", "image"}); err != nil {
			t.Fatal(err)
		}
		saved := checkBudget(0, 32768)
		if saved.Label != "renamed" || saved.ContextWindow != 96000 || saved.Reasoning != config.ReasoningMedium || !config.HasCapability(saved.Capabilities, "image") {
			t.Fatal("CLI edit did not save other fields")
		}
		if err := a.UpdateProviderWithOptions(p.ID, p.Name, url, "http-fixture", config.ProtocolOpenAIResponses, config.ResponsesOptions{}); err != nil {
			t.Fatal(err)
		}
		checkBudget(32768, 32768)
		for _, budget := range []int{8192, 0} {
			if err := a.UpdateModel(m.ID, "renamed", 96000, budget, "", []string{"text"}); err != nil {
				t.Fatal(err)
			}
			checkBudget(budget, budget)
		}
	})
}

func TestCLIImportUsesRestrictedPresets(t *testing.T) {
	a, db := newTestApp(t)
	t.Cleanup(a.service.Close)
	const protocol = config.ProtocolCodexCLI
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
		if m.MaxOutputTokens != 0 || config.HasCapability(m.Capabilities, config.CapabilityVideo) ||
			!config.HasCapability(m.Capabilities, config.CapabilityText) ||
			config.HasCapability(m.Capabilities, config.CapabilityAudio) != (m.Name == id) {
			t.Fatalf("unexpected CLI model: %+v", m)
		}
	}
}
