package store

import (
	"errors"
	"slices"
	"strings"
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
	const wantPresets = 39
	if err != nil || len(presets) != wantPresets {
		t.Fatalf("catalog length = %d, err = %v", len(presets), err)
	}
	for _, p := range presets {
		if p.ContextWindow != 252000 || p.MaxOutputTokens != 32768 || p.Label == "" {
			t.Fatalf("unexpected initial preset: %+v", p)
		}
	}
	// 模拟上一版生成的 Astra 默认预设；重启应补齐持久化档位，不改写本地编辑。
	const astra = "gpt-6.3-astra"
	if !slices.ContainsFunc(presets, func(p ModelCapabilityPreset) bool {
		return p.ModelID == astra && strings.HasSuffix(p.ReasoningLevels, ",persistent")
	}) {
		t.Fatal("Astra default preset is missing persistent reasoning")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE model_capability_catalog SET reasoning_levels = 'low,medium,high,xhigh,max' WHERE model_id = ?`, astra); err != nil {
		t.Fatal(err)
	}
	edited := presets[0]
	edited.Label, edited.ContextWindow, edited.Aliases = "本地预设", 123000, "local-alias"
	if err := s.UpdateModelCapabilityPreset(ctx, edited); err != nil {
		t.Fatal(err)
	}
	reopen()
	presets, err = s.ListModelCapabilityPresets(ctx)
	if err != nil || len(presets) != wantPresets || presets[0] != edited {
		t.Fatalf("catalog did not preserve edit: %+v, %v", presets, err)
	}
	if !slices.ContainsFunc(presets, func(p ModelCapabilityPreset) bool {
		return p.ModelID == astra && strings.HasSuffix(p.ReasoningLevels, ",persistent")
	}) {
		t.Fatal("Astra default preset was not refreshed on reopen")
	}
	if model, err := s.GetModel(ctx, original.ID); err != nil || model != original {
		t.Fatalf("existing model changed: %+v, %v", model, err)
	}
}

func TestClaude56PresetsMatchClaude55Capabilities(t *testing.T) {
	presets, err := newTestStore(t).ListModelCapabilityPresets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]ModelCapabilityPreset, len(presets))
	for _, p := range presets {
		byID[p.ModelID] = p
	}
	for _, family := range []string{"opus", "sonnet"} {
		prefix := "claude-" + family + "-"
		want, ok := byID[prefix+"5-5"]
		if !ok {
			t.Fatalf("missing reference preset %s5-5", prefix)
		}
		want.ModelID = prefix + "5-6"
		want.Label = strings.Replace(want.Label, "5.5", "5.6", 1)
		if got := byID[want.ModelID]; got != want {
			t.Errorf("%s: got %+v, want %+v", want.ModelID, got, want)
		}
	}
}

func TestLegacyCatalogAddsNativeToolsBeforeRefreshingPresets(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `UPDATE model_capability_catalog SET edited=1,label='保留本地修改',web_search_protocol='anthropic' WHERE model_id='deepseek-v4-pro'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE model_capability_catalog DROP COLUMN native_tools`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	presets, err := upgraded.ListModelCapabilityPresets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(presets, func(p ModelCapabilityPreset) bool {
		return p.ModelID == "deepseek-v4-pro" && p.Label == "保留本地修改" && p.NativeTools == "" && p.WebSearchProtocol == "anthropic"
	}) {
		t.Fatal("edited legacy preset changed")
	}
	if !slices.ContainsFunc(presets, func(p ModelCapabilityPreset) bool {
		return p.ModelID == "deepseek-flash" && p.NativeTools == `{"deepseek-responses":["web_search","read_url"]}` && p.WebSearchProtocol == "deepseek-responses"
	}) {
		t.Fatal("unedited preset not refreshed")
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

func TestModelCapabilityPresetCreateImportAndReopen(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	custom := ModelCapabilityPreset{ModelID: "Local/Custom", Label: "第一次", ContextWindow: 64000, Capabilities: "text"}
	if err := s.CreateModelCapabilityPreset(ctx, custom); err != nil {
		t.Fatal(err)
	}
	updated := custom
	updated.ModelID, updated.Label = "LOCAL/CUSTOM", "已更新"
	if err := s.CreateModelCapabilityPreset(ctx, updated); !errors.Is(err, ErrModelCapabilityPresetExists) {
		t.Fatalf("expected duplicate, got %v", err)
	}
	check := func(want ModelCapabilityPreset) {
		t.Helper()
		got, err := s.ListModelCapabilityPresets(ctx)
		if err != nil || !slices.Contains(got, want) {
			t.Fatalf("preset %+v not present: %v", want, err)
		}
	}
	check(custom)
	if err := s.DeleteModelCapabilityPresets(ctx, []string{"glm-5.3"}); err != nil {
		t.Fatal(err)
	}
	restored := ModelCapabilityPreset{ModelID: "glm-5.3", Label: "恢复预设", ContextWindow: 48000, Capabilities: "text"}
	result, err := s.ImportModelCapabilityPresets(ctx, []ModelCapabilityPreset{updated, restored})
	if err != nil || result != (ModelCapabilityImportResult{Added: 1, Updated: 1}) {
		t.Fatalf("import = %+v, %v", result, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	updated.ModelID = custom.ModelID
	check(updated)
	check(restored)
	if err := s.DeleteModelCapabilityPresets(ctx, []string{custom.ModelID}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateModelCapabilityPreset(ctx, custom); err != nil {
		t.Fatalf("recreate deleted preset: %v", err)
	}
	check(custom)
}

func TestModelCapabilityPresetImportRollsBackOnWriteFailure(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := t.Context()
	before, err := s.ListModelCapabilityPresets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_preset BEFORE INSERT ON model_capability_catalog
		WHEN NEW.model_id = 'reject-me' BEGIN SELECT RAISE(ABORT, 'test write failure'); END;`); err != nil {
		t.Fatal(err)
	}
	edit := before[0]
	edit.Label = "未提交"
	if result, err := s.ImportModelCapabilityPresets(ctx, []ModelCapabilityPreset{edit, {ModelID: "reject-me"}}); err == nil || result != (ModelCapabilityImportResult{}) {
		t.Fatalf("expected import failure, got %+v, %v", result, err)
	}
	if got, err := s.ListModelCapabilityPresets(ctx); err != nil || !slices.Equal(got, before) {
		t.Fatalf("failed import modified catalog: %+v, %v", got, err)
	}
}

func TestSyncModelCapabilityPresetsRestoresDefaultsOnly(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defaults, err := s.ListModelCapabilityPresets(ctx)
	if err != nil || len(defaults) < 3 {
		t.Fatalf("defaults: %d, %v", len(defaults), err)
	}
	custom := ModelCapabilityPreset{ModelID: "my-model", Label: "保留", Aliases: defaults[0].ModelID, ContextWindow: 60000, Capabilities: "text"}
	model, err := s.CreateModel(ctx, Model{ID: "m", ProviderID: "p", Name: defaults[0].ModelID, Label: "保持不变", ContextWindow: 86000})
	if err != nil {
		t.Fatal(err)
	}
	edit := defaults[0]
	edit.ModelID = strings.ToUpper(edit.ModelID)
	edit.Label, edit.Aliases, edit.ContextWindow, edit.MaxOutputTokens, edit.NativeTools = "自定义", "route", 1234, 1, "{}"
	if _, err := s.ImportModelCapabilityPresets(ctx, []ModelCapabilityPreset{edit, custom}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteModelCapabilityPresets(ctx, []string{defaults[1].ModelID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM model_capability_catalog WHERE model_id = ?`, defaults[2].ModelID); err != nil {
		t.Fatal(err)
	}
	before, err := s.ListModelCapabilityPresets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_sync BEFORE UPDATE ON model_capability_catalog
		WHEN NEW.model_id = 'mimo-v2.6-flash' BEGIN SELECT RAISE(ABORT, 'fail sync'); END;`); err != nil {
		t.Fatal(err)
	}
	if res, err := s.SyncModelCapabilityPresets(ctx); err == nil || res != (ModelCapabilityImportResult{}) {
		t.Fatalf("expected atomic failure: %+v, %v", res, err)
	}
	if got, err := s.ListModelCapabilityPresets(ctx); err != nil || !slices.Equal(got, before) {
		t.Fatalf("partial sync: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_sync`); err != nil {
		t.Fatal(err)
	}
	for _, added := range []int{2, 0} {
		result, err := s.SyncModelCapabilityPresets(ctx)
		if err != nil || result.Added != added || result.Updated != len(defaults)-added {
			t.Fatalf("sync: %+v, %v", result, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.ListModelCapabilityPresets(ctx)
	if err != nil || !slices.Contains(got, custom) || !slices.Equal(slices.DeleteFunc(got, func(p ModelCapabilityPreset) bool { return p.ModelID == custom.ModelID }), defaults) {
		t.Fatalf("defaults or custom preset mismatch: %v", err)
	}
	if saved, err := reopened.GetModel(ctx, model.ID); err != nil || saved != model {
		t.Fatalf("supplier model changed: %+v, %v", saved, err)
	}
}
