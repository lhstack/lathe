package store

import (
	"errors"
	"slices"
	"testing"
)

func TestModelCapabilityCatalogInitializesExistingDatabaseAndKeepsEdits(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := t.Context()
	// Replicate opening an existing database that predates the catalog.
	if _, err := s.db.ExecContext(ctx, `DROP TABLE model_capability_catalog`); err != nil {
		t.Fatal(err)
	}
	original, err := s.CreateModel(ctx, Model{ID: "existing", ProviderID: "p", Name: "gpt-6.3-astra", ContextWindow: 96000})
	if err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		t.Helper()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = Open(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	presets, err := s.ListModelCapabilityPresets(ctx)
	if err != nil || len(presets) != 37 {
		t.Fatalf("catalog length = %d, err = %v", len(presets), err)
	}
	for _, p := range presets {
		if p.ContextWindow != 252000 || p.MaxOutputTokens != 32768 || p.Label == "" {
			t.Fatalf("unexpected initial preset: %+v", p)
		}
	}
	edited := presets[0]
	edited.Label, edited.ContextWindow, edited.Aliases = "本地预设", 123000, "local-alias"
	if err := s.UpdateModelCapabilityPreset(ctx, edited); err != nil {
		t.Fatal(err)
	}
	reopen()
	presets, err = s.ListModelCapabilityPresets(ctx)
	if err != nil || len(presets) != 37 || presets[0] != edited {
		t.Fatalf("catalog did not preserve edit: %+v, %v", presets, err)
	}
	if model, err := s.GetModel(ctx, original.ID); err != nil || model != original {
		t.Fatalf("existing model changed: %+v, %v", model, err)
	}
}

func TestDeleteModelCapabilityPresetsAtomicAndPersistent(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	s := open()
	presets, err := s.ListModelCapabilityPresets(ctx)
	if err != nil || len(presets) < 3 {
		t.Fatalf("initial presets: %d, %v", len(presets), err)
	}
	presets[0].Label = "本地修改"
	if err := s.UpdateModelCapabilityPreset(ctx, presets[0]); err != nil {
		t.Fatal(err)
	}
	// 模拟已有用户编辑、但没有删除标记的旧库。
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE model_capability_catalog DROP COLUMN deleted`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if err := s.DeleteModelCapabilityPresets(ctx, []string{presets[0].ModelID, "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing selection should roll back: %v", err)
	}
	if got, err := s.ListModelCapabilityPresets(ctx); err != nil || !slices.Equal(got, presets) {
		t.Fatalf("legacy presets changed on failed delete: %v, %v", got, err)
	}
	if err := s.DeleteModelCapabilityPresets(ctx, []string{presets[0].ModelID, presets[1].ModelID}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateModelCapabilityPreset(ctx, presets[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale edit accepted: %v", err)
	}
	if err := s.DeleteModelCapabilityPresets(ctx, []string{presets[2].ModelID, presets[1].ModelID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale selection should roll back: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if got, err := s.ListModelCapabilityPresets(ctx); err != nil || !slices.Equal(got, presets[2:]) {
		t.Fatalf("unexpected presets after restart: %v, %v", got, err)
	}
}
