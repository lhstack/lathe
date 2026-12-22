//go:build !web

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lathe/internal/chat"
	"lathe/internal/store"
	"lathe/internal/tools"
)

func TestDesktopModelCapabilityCSVPickerAndImport(t *testing.T) {
	app, _ := newTestApp(t)
	dir := t.TempDir()
	saved, err := app.SaveModelCapabilityTemplateDownload(dir)
	if err != nil {
		t.Fatal(err)
	}
	csvPath, textPath := filepath.Join(dir, "models.CSV"), filepath.Join(dir, "notes.txt")
	if err := os.Rename(saved.Path, csvPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(textPath, []byte("not a CSV"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "子目录.csv")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	listing, err := app.BrowseModelCapabilityCSV(dir)
	if err != nil || listing.Path != dir || !slices.Equal(listing.Dirs, []tools.DirNode{{Name: "子目录.csv", Path: sub}}) ||
		!slices.Equal(listing.Files, []tools.DirNode{{Name: "models.CSV", Path: csvPath}}) {
		t.Fatalf("picker listing = %+v, %v", listing, err)
	}
	before, err := app.ListModelCapabilityPresets()
	if err != nil {
		t.Fatal(err)
	}
	tooLarge := filepath.Join(dir, "large.csv")
	if err := os.WriteFile(tooLarge, make([]byte, chat.ModelCapabilityCSVMaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"relative.csv", textPath, sub, filepath.Join(dir, "missing.csv"), tooLarge} {
		if _, err := app.ImportModelCapabilityPresetFile(invalid); err == nil {
			t.Fatalf("accepted invalid CSV path: %s", invalid)
		}
	}
	if after, err := app.ListModelCapabilityPresets(); err != nil || !slices.Equal(before, after) {
		t.Fatalf("browsing or failed import modified catalog, %v", err)
	}
	if result, err := app.ImportModelCapabilityPresetFile(csvPath); err != nil || result != (store.ModelCapabilityImportResult{Added: 1}) {
		t.Fatalf("desktop import: %+v, %v", result, err)
	}
	if after, err := app.ListModelCapabilityPresets(); err != nil || !slices.ContainsFunc(after, func(p store.ModelCapabilityPreset) bool {
		return p.ModelID == "example-provider/example-model" && strings.Contains(p.ReasoningLevels, "persistent") && p.WebSearchProtocol == "openai-responses"
	}) {
		t.Fatalf("desktop import missing example preset, %v", err)
	}
}
