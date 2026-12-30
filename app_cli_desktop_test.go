//go:build !web

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
)

func TestCLIModelDiscoveryDoesNotImportOrCheckClient(t *testing.T) {
	a, db := newTestApp(t)
	t.Setenv("PATH", t.TempDir())
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("unexpected request or auth source")
		}
		fmt.Fprint(w, `{"data":[{"id":"first"},{"id":"second"}]}`)
	}))
	defer s.Close()
	p, err := a.CreateProviderWithOptions("fixture", s.URL+"/v1", "fixture-key", "", config.ProtocolCodexCLI, config.ResponsesOptions{CLIAuth: config.CLIAuthKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.TestProvider(p.ID); err == nil || requests.Load() != 0 {
		t.Fatal("missing client or unexpected HTTP probe during client check")
	}
	ids, err := a.ListCLIModels(p.ID)
	if err != nil || !slices.Equal(ids, []string{"first", "second"}) || requests.Load() != 1 {
		t.Fatal(ids, err)
	}
	if rows, err := db.ListModels(a.ctx, p.ID); err != nil || len(rows) != 0 {
		t.Fatal("discovery wrote models", err)
	}
	rows, err := a.SyncModels(p.ID, ids[1:])
	if err != nil || len(rows) != 1 || rows[0].Name != "second" || requests.Load() != 1 {
		t.Fatal("import did not use confirmed selection", rows, err)
	}
}

func TestCLICodexManualAudioOptions(t *testing.T) {
	a, db := newTestApp(t)
	t.Setenv("PATH", t.TempDir())
	p, err := a.CreateProvider("codex-audio", "", "", "", config.ProtocolCodexCLI)
	if err != nil {
		t.Fatal(err)
	}
	const name = "gpt-6.3-astra"
	for _, names := range [][]string{{name}, {name, "gpt-6.2-astra"}, {"unknown"}, {}} {
		ok, err := a.CodexAudioSupported(p.ID, names)
		if err != nil || ok != (len(names) == 1 && names[0] == name) {
			t.Fatal(names, ok, err)
		}
	}
	m, err := a.CreateModel(p.ID, name, "", 64000, 0, []string{"text", "audio"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateModel(m.ID, name, 64000, 0, "persistent", []string{"text", "audio"}); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateModel(m.ID, name, 64000, 0, "ultra", []string{"text"}); err == nil {
		t.Fatal("accepted ultra")
	}
	if err := a.UpdateModel(m.ID, name, 64000, 0, "max", []string{"text", "web_search", "video"}); err == nil {
		t.Fatal("search bypassed the CLI modality check")
	}
	models, err := db.ListModels(a.ctx, p.ID)
	if err != nil || len(models) != 1 || models[0].Reasoning != "persistent" || models[0].Capabilities != "text,audio" {
		t.Fatal(models, err)
	}
	if err := a.UpdateModel(m.ID, name, 64000, 0, "persistent", []string{"text", "audio", "web_search"}); err != nil {
		t.Fatal(err)
	}
	providers, err := a.ListProviders()
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range providers {
		if current.ID == p.ID && len(current.Models) == 1 && current.Models[0].CodexAudio && slices.Equal(current.Models[0].ReasoningLevels, []string{"low", "medium", "high", "xhigh", "max", "persistent"}) {
			if current.Models[0].SupportedNativeTools != config.NativeSearch || !config.HasCapability(current.Models[0].Capabilities, config.CapabilityWebSearch) {
				t.Fatal("explicit Codex search declaration not exposed")
			}
			return
		}
	}
	t.Fatal("missing Codex options")
}
