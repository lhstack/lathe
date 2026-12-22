package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestSyncModelsUsesCatalogWithoutChangingRemoteIDOrExistingModels(t *testing.T) {
	app, _ := newTestApp(t)
	view, err := app.CreateProvider("Gateway", "", "test-key", "", config.ProtocolOpenAIResponses)
	if err != nil {
		t.Fatal(err)
	}
	existing, err := app.CreateModel(view.ID, "gpt-5.6-terra", "custom", 123000, 32000, []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{" GW/GLM-5.3-FLASHX-20261221 ", "GLM-5.3", "DEEPSEEK-V4.1", "deepseek-v4-pro", "GPT-5.6", "GW/GPT-6.3-ASTRA-20261221", "gpt-6.3-astra-healthcare", "unknown", existing.Name, "GPT-5.6", " "}
	models, err := app.SyncModels(view.ID, ids)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"GW/GLM-5.3-FLASHX-20261221": "text,image", "GLM-5.3": "text",
		"DEEPSEEK-V4.1": "text,image", "deepseek-v4-pro": "text",
		"GPT-5.6": "text,image,web_search", "GW/GPT-6.3-ASTRA-20261221": "text,image,video,audio,web_search",
	}
	if len(models) != len(want)+3 {
		t.Fatalf("unexpected imports: %+v", models)
	}
	for _, model := range models {
		switch model.Name {
		case existing.Name:
			if model != existing {
				t.Fatalf("existing model changed: %+v", model)
			}
		case "unknown", "gpt-6.3-astra-healthcare":
			if model.ContextWindow != config.DefaultContextTokens || model.MaxOutputTokens != 0 || model.Capabilities != "text" {
				t.Fatalf("unmatched model did not use fallback: %+v", model)
			}
		default:
			if model.ContextWindow != 252000 || model.MaxOutputTokens != 32768 || model.Capabilities != want[model.Name] ||
				model.Name != model.Label || model.Reasoning != "" {
				t.Fatalf("preset did not apply correctly: %+v", model)
			}
		}
	}
	if _, err := app.SyncModels("missing", []string{"gpt-5.6"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected unknown provider to be rejected, got %v", err)
	}
}

func TestEditedCatalogPresetIsAppliedOnlyToNewImports(t *testing.T) {
	app, _ := newTestApp(t)
	anthropic, err := app.CreateProvider("Claude", "", "test-key", "", config.ProtocolAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := app.CreateProvider("Chat", "", "test-key", "", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatal(err)
	}
	before, err := app.SyncModels(anthropic.ID, []string{"claude-opus-5-5"})
	if err != nil || len(before) != 1 || before[0].Capabilities != "text,image,web_search" {
		t.Fatalf("initial import: %+v, %v", before, err)
	}
	preset := store.ModelCapabilityPreset{
		ModelID: "CLAUDE-OPUS-5-5", Label: "本地预设", ContextWindow: 200000, MaxOutputTokens: 16000,
		Aliases: " Opus-Special，opus-special ", Capabilities: "image", ReasoningLevels: "high,max", WebSearchProtocol: "anthropic",
	}
	invalid := preset
	invalid.MaxOutputTokens = invalid.ContextWindow + 1
	if err := app.UpdateModelCapabilityPreset(invalid); err == nil {
		t.Fatal("accepted output budget larger than context")
	}
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	models, err := app.SyncModels(chat.ID, []string{"Gateway/OPUS-SPECIAL-latest", "gpt-6.3-astra"})
	if err != nil || len(models) != 2 {
		t.Fatalf("import after edit: %+v, %v", models, err)
	}
	for _, model := range models {
		if model.Capabilities != "text,image" {
			t.Fatalf("wrong protocol enabled search or audio: %+v", model)
		}
		if model.Name == "Gateway/OPUS-SPECIAL-latest" && (model.ContextWindow != 200000 || model.MaxOutputTokens != 16000) {
			t.Fatalf("edited alias did not use updated preset: %+v", model)
		}
	}
	after, err := app.SyncModels(anthropic.ID, []string{"claude-opus-5-5"})
	if err != nil || len(after) != 1 || before[0] != after[0] {
		t.Fatalf("existing import changed: %+v, %v", after, err)
	}
}

func TestDeleteModelCapabilityPresetsOnlyAffectsNewImports(t *testing.T) {
	app, _ := newTestApp(t)
	p, err := app.CreateProvider("Gateway", "", "test-key", "", config.ProtocolOpenAIResponses)
	if err != nil {
		t.Fatal(err)
	}
	before, err := app.SyncModels(p.ID, []string{"deepseek-v4.1"})
	if err != nil || len(before) != 1 || before[0].Capabilities != "text,image" {
		t.Fatalf("expected alias to match: %+v, %v", before, err)
	}
	for _, ids := range [][]string{nil, {"deepseek-flash", " "}, {"deepseek-flash", " DEEPSEEK-FLASH "}, {"deepseek-v4.1"}} {
		if err := app.DeleteModelCapabilityPresets(ids); err == nil {
			t.Fatalf("accepted invalid preset IDs: %q", ids)
		}
	}
	if err := app.DeleteModelCapabilityPresets([]string{" DEEPSEEK-FLASH "}); err != nil {
		t.Fatal(err)
	}
	after, err := app.SyncModels(p.ID, []string{"deepseek-v4.1", "gw/deepseek-v4.1", "deepseek-flash"})
	if err != nil || len(after) != 3 {
		t.Fatalf("import after deletion: %+v, %v", after, err)
	}
	for _, model := range after {
		if model.Name == before[0].Name {
			if model != before[0] {
				t.Fatalf("existing model changed: %+v", model)
			}
		} else if model.Capabilities != config.DefaultCapabilities || model.ContextWindow != config.DefaultContextTokens || model.MaxOutputTokens != 0 {
			t.Fatalf("deleted preset still matched: %+v", model)
		}
	}
}

func TestProviderModelLevelsFollowCurrentCatalogWithoutReimport(t *testing.T) {
	app, st := newTestApp(t)
	const protocol = config.ProtocolOpenAIResponses
	p, err := app.CreateProvider("Gateway", "", "fixture", "GW/DEEPSEEK-V4.1-latest", protocol)
	if err != nil || len(p.Models) != 1 || !slices.Equal(p.Models[0].ReasoningLevels, []string{"none", "low", "high", "max"}) {
		t.Fatalf("model created through alias: %+v, %v", p, err)
	}
	manual, err := app.CreateModel(p.ID, "GW/GLM-5.3-FLASHX-latest", "gpt-6.3-astra", 123000, 0, []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	models, err := app.SyncModels(p.ID, []string{"mimo-v2.6-pro", "custom", "gpt-6.3-astra-healthcare"})
	if err != nil || len(models) != 5 {
		t.Fatalf("import was restricted: %+v, %v", models, err)
	}
	check := func(name string, want []string) {
		t.Helper()
		views, err := app.ListProviders()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range views[0].Models {
			if m.Name == name {
				if m.ReasoningLevels == nil || !slices.Equal(m.ReasoningLevels, want) || m.Reasoning != "" {
					t.Fatalf("%s: got %+v, want levels %v and no default", name, m, want)
				}
				return
			}
		}
		t.Fatalf("model %s missing", name)
	}
	check("mimo-v2.6-pro", []string{})
	check("custom", config.ReasoningLevelsFor(protocol))
	check("gpt-6.3-astra-healthcare", config.ReasoningLevelsFor(protocol))
	check(manual.Name, []string{"low", "high", "max"})
	preset := store.ModelCapabilityPreset{ModelID: "glm-5.3-flashx", Label: "编辑预设", ContextWindow: 64000,
		Capabilities: "text", ReasoningLevels: "Persistent， high, HIGH, minimal, no_think"}
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	check(manual.Name, []string{"minimal", "high", "persistent"})
	if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "", config.ProtocolAnthropic); err != nil {
		t.Fatal(err)
	}
	check(manual.Name, []string{"high"})
	preset.ReasoningLevels = "persistent"
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	check(manual.Name, []string{})
	if err := app.DeleteModelCapabilityPresets([]string{preset.ModelID}); err != nil {
		t.Fatal(err)
	}
	check(manual.Name, []string{"low", "high", "max"}) // 回到较短的 glm-5.3-flash 预设。
	if saved, err := st.GetModel(t.Context(), manual.ID); err != nil || saved != manual {
		t.Fatalf("catalog changed saved model: %+v, %v", saved, err)
	}
}

func TestInitialProviderModelDoesNotSelectUnsupportedNone(t *testing.T) {
	app, _ := newTestApp(t)
	for _, tc := range []struct{ model, want string }{
		{"glm-5.3", ""}, {"mimo-v2.6-pro", ""}, {"hy4", ""},
		{"gpt-5.6", config.ReasoningNone}, {"custom", config.ReasoningNone},
	} {
		view, err := app.CreateProvider(tc.model, "", "fixture", tc.model, config.ProtocolOpenAIChat)
		if err != nil || len(view.Models) != 1 || view.Models[0].Reasoning != tc.want {
			t.Fatalf("%s: initial model = %+v, want reasoning %q, err=%v", tc.model, view.Models, tc.want, err)
		}
	}
}

func TestReasoningSelectionChecksCatalogAtSaveTime(t *testing.T) {
	app, st := newTestApp(t)
	p, err := app.CreateProvider("Gateway", "", "fixture", "glm-5.3", config.ProtocolOpenAIResponses)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Models[0]
	session, err := app.CreateSession("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check := func(level string, allowed bool) {
		t.Helper()
		for action, err := range map[string]error{
			"model":   app.UpdateModel(m.ID, "custom", 64000, 0, level, []string{"text"}),
			"session": app.SetSessionModel(session.ID, p.ID, m.ID, level),
			"default": app.SaveDefaultSessionModel(store.DefaultSessionModel{ModelID: m.ID, Reasoning: level}),
		} {
			if (err == nil) != allowed || err != nil && !strings.Contains(err.Error(), "推理级别") {
				t.Fatalf("%s level=%q allowed=%v, err=%v", action, level, allowed, err)
			}
		}
	}
	check("high", true)
	check("medium", false)
	check("persistent", false)
	preset := store.ModelCapabilityPreset{ModelID: m.Name, Label: m.Label,
		ContextWindow: 64000, Capabilities: "text", ReasoningLevels: "persistent"}
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	check("high", false)
	if _, err := app.CreateSession("", t.TempDir()); err == nil || !strings.Contains(err.Error(), "设置") {
		t.Fatalf("stale session preference accepted: %v", err)
	}
	if got, err := app.GetSession(session.ID); err != nil || got.Reasoning != "high" {
		t.Fatalf("existing session was rewritten: %+v, %v", got, err)
	}
	if got, err := st.GetModel(t.Context(), m.ID); err != nil || got.Reasoning != "high" {
		t.Fatalf("existing default was rewritten: %+v, %v", got, err)
	}
	check("persistent", true)
	preset.ReasoningLevels = ""
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	check("persistent", false)
	check("", true)
	if created, err := app.CreateSession("", t.TempDir()); err != nil || created.ModelID != m.ID || created.Reasoning != "" {
		t.Fatalf("empty preset should allow following defaults: %+v, %v", created, err)
	}
}
