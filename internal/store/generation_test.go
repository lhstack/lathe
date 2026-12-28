package store

import (
	"encoding/json"
	"lathe/internal/generation"
	"strings"
	"testing"
)

func TestGenerationUpgradeSelectionsAndSecrets(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := Open(dir)
	must(err)
	p, m := seedProvider(t, db)
	_, err = db.CreateSession(ctx, Session{ID: "s", ProviderID: p, ModelID: m})
	must(err)
	_, err = db.db.Exec(`DROP TABLE generation_providers; DROP TABLE generation_models; DROP TABLE generation_selection; DROP TABLE generation_preset_seeds;`)
	must(err)
	must(db.Close())
	db, err = Open(dir)
	must(err)
	provider := generation.Provider{Name: "gateway", BaseURL: "https://gateway.invalid/v1", Key: "fixture-secret"}
	must(db.SaveGenerationProvider(ctx, provider, false))
	state, err := db.GenerationState(ctx, "s", true)
	must(err)
	provider.ID = state.Providers[0].ID
	provider.Key = ""
	provider.Name = "edited"
	must(db.SaveGenerationProvider(ctx, provider, false))
	provider.BaseURL = "https://else.invalid"
	if db.SaveGenerationProvider(ctx, provider, false) == nil {
		t.Fatal("retained key moved to another endpoint")
	}
	model := generation.Presets()[0]
	model.ID = ""
	model.Name = "custom-test-image"
	model.Caps.GenerateExtra = `{"seed":9007199254740993}`
	model.Caps.EditExtra = `{"strength":0.5}`
	must(db.SaveGenerationModel(ctx, model))
	model.ProviderID = provider.ID
	must(db.SaveGenerationModel(ctx, model))
	if db.SaveGenerationModel(ctx, model) == nil {
		t.Fatal("duplicate accepted")
	}
	state, err = db.GenerationState(ctx, "s", true)
	must(err)
	if len(state.Models) != 2+len(generation.Presets()) || state.Providers[0].Key != "fixture-secret" {
		t.Fatal("missing preset/model or lost key")
	}
	b, err := json.Marshal(state)
	must(err)
	if strings.Contains(string(b), "fixture-secret") {
		t.Fatal("leaked credentials")
	}
	id := state.Models[0].ID
	must(db.SaveGenerationSelection(ctx, "", map[string]string{"image": id}))
	must(db.SaveGenerationSelection(ctx, "s", map[string]string{"audio": "", "image": id}))
	if db.SaveGenerationSelection(ctx, "s", map[string]string{"video": id}) == nil {
		t.Fatal("wrong kind accepted")
	}
	if db.SaveGenerationSelection(ctx, "s", map[string]string{"image": state.Models[1].ID}) == nil {
		t.Fatal("template used as model")
	}
	_, err = db.ClearMessages(ctx, "s")
	must(err)
	_, err = db.BranchSession(ctx, "s", "b", "copy", 0)
	must(err)
	must(db.DeleteSession(ctx, "s"))
	must(db.Close())
	db, err = Open(dir)
	must(err)
	defer db.Close()
	state, err = db.GenerationState(ctx, "b", false)
	must(err)
	if len(state.Models) != 1 || len(state.Local) != 2 || state.Local["image"] != id || state.Global["image"] != id {
		t.Fatalf("settings not inherited: %+v", state.Local)
	}
	if got := state.Models[0].Caps; got.GenerateExtra != model.Caps.GenerateExtra || got.EditExtra != model.Caps.EditExtra {
		t.Fatal("image defaults did not survive reopening the model")
	}
	state, err = db.GenerationState(ctx, "s", false)
	must(err)
	if len(state.Local) != 0 {
		t.Fatal("deleted session kept settings")
	}
	must(db.DeleteGenerationEntry(ctx, provider.ID, true))
	state, err = db.GenerationState(ctx, "b", false)
	must(err)
	if len(state.Models) != 0 || state.Local["image"] != id {
		t.Fatal("dangling model silently fell back")
	}
	if _, err = db.GetModel(ctx, m); err != nil {
		t.Fatal("chat models affected", err)
	}
}

func TestGenerationCatalogUpgradeAndIsolation(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := Open(dir)
	must(err)
	// Reproduce a previous 0.0.9 database with a user-defined same-name template.
	_, err = db.db.Exec(`DROP TABLE generation_preset_seeds; DELETE FROM generation_models; ALTER TABLE generation_models DROP COLUMN aliases`)
	must(err)
	first := generation.Presets()[0]
	raw, err := json.Marshal(first.Caps)
	must(err)
	_, err = db.db.Exec(`INSERT INTO generation_models(id,provider_id,name,label,protocol,kind,caps) VALUES('legacy','',?,'custom',?,'image',?)`, first.Name, first.Protocol, string(raw))
	must(err)
	must(db.Close())
	db, err = Open(dir)
	must(err)
	all := func() map[string]generation.Model {
		models, err := db.GenerationPresets(ctx)
		must(err)
		byID := map[string]generation.Model{}
		for _, m := range models {
			byID[m.ID] = m
		}
		return byID
	}
	if p := all(); p["legacy"].Label != "custom" || len(p) != len(generation.Presets()) {
		t.Fatal("upgrade overwrote custom preset")
	}
	other := generation.Presets()[1]
	other.Aliases = "test-alias"
	other.Label = "adjusted"
	must(db.SaveGenerationModel(ctx, other))
	p := generation.Provider{Name: "test", BaseURL: "http://localhost/v1"}
	must(db.SaveGenerationProvider(ctx, p, false))
	state, err := db.GenerationState(ctx, "", true)
	must(err)
	p = state.Providers[0]
	pick := generation.Pick{Name: "Vendor/TEST-alias:v1", PresetID: other.ID}
	importModels := func(picks ...generation.Pick) error {
		return db.ImportGenerationModels(ctx, p.ID, p.BaseURL, generation.OpenAIList, picks)
	}
	if importModels(pick, generation.Pick{Name: "unmatched", PresetID: other.ID}) == nil {
		t.Fatal("partial import")
	}
	must(importModels(pick))
	state, err = db.GenerationState(ctx, "", true)
	must(err)
	instance := state.Models[0]
	if instance.Name != pick.Name || instance.Label != "adjusted" || instance.Aliases != "" {
		t.Fatal("bad snapshot")
	}
	if db.DeleteGenerationPresets(ctx, []string{other.ID, instance.ID}) == nil || all()[other.ID].Aliases != "test-alias" {
		t.Fatal("non-atomic preset deletion")
	}
	must(db.DeleteGenerationPresets(ctx, []string{other.ID, "legacy"}))
	must(db.Close())
	db, err = Open(dir)
	must(err)
	defer db.Close()
	if len(all()) != len(generation.Presets())-2 || importModels(pick) == nil {
		t.Fatal("preset deletion lost on restart")
	}
	must(db.RestoreGenerationPresets(ctx))
	if restored := all(); len(restored) != len(generation.Presets()) || restored[other.ID].Aliases != "" {
		t.Fatal("restore failed")
	}
	state, err = db.GenerationState(ctx, "", true)
	must(err)
	if state.Models[0].ID != instance.ID || state.Models[0].Label != "adjusted" {
		t.Fatal("instance changed")
	}
}
