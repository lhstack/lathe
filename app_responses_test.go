package main

import (
	"encoding/json"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestResponsesProviderOptions(t *testing.T) {
	app, st := newTestApp(t)
	const key = "test-never-return-this-key"
	const protocol = config.ProtocolOpenAIResponses
	p, err := app.CreateProvider("test", "", key, "", protocol)
	if err != nil || p.Responses.Transport != "sse" || p.Responses.InstructionMode != config.InstructionDeveloper || p.Responses.Diagnostics || p.Responses.CacheTTL != "" {
		t.Fatalf("default: %+v %v", p, err)
	}
	opts := config.ResponsesOptions{Transport: "ws", CacheTTL: "12h", Diagnostics: true}
	if err := app.UpdateProviderWithOptions(p.ID, p.Name, p.BaseURL, "", protocol, opts); err != nil {
		t.Fatal(err)
	}
	views, err := app.ListProviders()
	if err != nil || len(views) != 1 || views[0].Responses != opts {
		t.Fatalf("roundtrip: %+v %v", views, err)
	}
	if raw, _ := json.Marshal(views); strings.Contains(string(raw), key) {
		t.Fatal("plain key returned")
	}
	row, err := st.GetProvider(t.Context(), p.ID)
	if err != nil || row.APIKey != key || provider.FromStore(row, store.Model{}, "").Responses != opts {
		t.Fatal("credentials not preserved")
	}
	if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "rotated", protocol); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []config.ResponsesOptions{{Transport: "udp"}, {CacheTTL: "1h"}} {
		if err := app.UpdateProviderWithOptions(p.ID, p.Name, p.BaseURL, "", protocol, invalid); err == nil {
			t.Errorf("accepted %+v", invalid)
		}
	}
	row, err = st.GetProvider(t.Context(), p.ID)
	if err != nil || row.APIKey != "rotated" || row.Responses != opts {
		t.Fatal("key rotation lost options")
	}
	if err := app.UpdateProviderWithOptions(p.ID, p.Name, p.BaseURL, "", config.ProtocolOpenAIChat, opts); err != nil {
		t.Fatal(err)
	}
	row, err = st.GetProvider(t.Context(), p.ID)
	if err != nil || row.Responses != (config.ResponsesOptions{Transport: config.TransportSSE}) {
		t.Fatal("Responses options leaked to chat")
	}
	for _, protocol := range config.Protocols() {
		wantPersistent := protocol == config.ProtocolOpenAIResponses || protocol == config.ProtocolCodexCLI
		if got := config.IsValidReasoningFor(protocol, config.ReasoningPersistent); got != wantPersistent {
			t.Errorf("persistent: %s got %t, want %t", protocol, got, wantPersistent)
		}
	}
}

func TestResponsesInstructionDefaultsAndOverrides(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolDeepSeekResponses} {
		t.Run(protocol, func(t *testing.T) {
			app, db := newTestApp(t)
			for _, choice := range []string{"", config.InstructionNative, config.InstructionCompat, config.InstructionDeveloper} {
				p, err := app.CreateProviderWithOptions("test-"+choice, "", "fixture", "", protocol, config.ResponsesOptions{InstructionMode: choice})
				if err != nil {
					t.Fatal(err)
				}
				want := choice
				if want == "" {
					want = config.InstructionDeveloper
				}
				if p.Responses.InstructionMode != want {
					t.Fatalf("create %q: got %q, want %q", choice, p.Responses.InstructionMode, want)
				}
				if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "", protocol); err != nil {
					t.Fatal(err)
				}
				row, err := db.GetProvider(t.Context(), p.ID)
				if err != nil || row.Responses.InstructionMode != want {
					t.Fatalf("saved choice: %q, want %q, err=%v", row.Responses.InstructionMode, want, err)
				}
				if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "", config.ProtocolOpenAIChat); err != nil {
					t.Fatal(err)
				}
				row, err = db.GetProvider(t.Context(), p.ID)
				if err != nil || row.Responses.InstructionMode != want {
					t.Fatalf("switch to chat: got %q, want %q, err=%v", row.Responses.InstructionMode, want, err)
				}
				if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "", config.ProtocolGemini); err != nil {
					t.Fatal(err)
				}
				if want == config.InstructionDeveloper {
					want = config.InstructionNative
				}
				row, err = db.GetProvider(t.Context(), p.ID)
				if err != nil || row.Responses.InstructionMode != want {
					t.Fatalf("switch to Gemini: got %q, want %q, err=%v", row.Responses.InstructionMode, want, err)
				}
			}
		})
	}
}

func TestLegacyChatInstructionMode(t *testing.T) {
	app, db := newTestApp(t)
	p, err := app.CreateProvider("gateway", "", "fixture", "", "")
	if err != nil || p.Protocol != config.ProtocolOpenAIChat || p.Responses.InstructionMode != config.InstructionDeveloper {
		t.Fatalf("new default protocol: %+v, %v", p.Responses, err)
	}
	// 模拟历史库中没有选择过指令模式的记录，再用旧绑定改名。
	if err := app.UpdateProviderWithOptions(p.ID, p.Name, p.BaseURL, "", p.Protocol, config.ResponsesOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProvider(p.ID, "renamed", p.BaseURL, "", p.Protocol); err != nil {
		t.Fatal(err)
	}
	row, err := db.GetProvider(t.Context(), p.ID)
	if err != nil || row.Responses.InstructionMode != "" || row.Name != "renamed" {
		t.Fatalf("old empty mode changed: %+v, %v", row.Responses, err)
	}
}

func TestResponsesPersistentCatalogDoesNotSetDefault(t *testing.T) {
	app, _ := newTestApp(t)
	p, err := app.CreateProvider("catalog", "", "fixture", "", config.ProtocolOpenAIResponses)
	if err != nil {
		t.Fatal(err)
	}
	preset := store.ModelCapabilityPreset{
		ModelID: "gpt-6.3-astra", Label: "本地预设", ContextWindow: 123000,
		Capabilities: "text", ReasoningLevels: "high, Persistent，persistent",
	}
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	preset.ReasoningLevels = "persistent,unknown"
	if err := app.UpdateModelCapabilityPreset(preset); err == nil {
		t.Fatal("accepted unknown reasoning level")
	}
	presets, err := app.ListModelCapabilityPresets()
	if err != nil {
		t.Fatal(err)
	}
	var levels string
	for _, item := range presets {
		if item.ModelID == preset.ModelID {
			levels = item.ReasoningLevels
		}
	}
	if levels != "high,persistent" {
		t.Fatalf("stored levels: %q", levels)
	}
	models, err := app.SyncModels(p.ID, []string{preset.ModelID})
	if err != nil || len(models) != 1 || models[0].ContextWindow != preset.ContextWindow || models[0].Reasoning != "" {
		t.Fatalf("unexpected model defaults: %+v, %v", models, err)
	}
}
