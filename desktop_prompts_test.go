//go:build !web

package main

import (
	"testing"

	"lathe/internal/store"
)

func TestDesktopPromptJSONImportExport(t *testing.T) {
	app, _ := newTestApp(t)
	dir := t.TempDir()
	p, err := app.SavePrompt(store.Prompt{Name: "review", Content: "text"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{p.ID}
	saved, err := app.SavePromptDownload(ids, dir)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := app.BrowsePromptJSON(dir)
	if err != nil || len(listing.Files) != 1 || listing.Files[0].Path != saved.Path {
		t.Fatal(listing, err)
	}
	if err := app.DeletePrompts(ids); err != nil {
		t.Fatal(err)
	}
	if n, err := app.ImportPromptFile(saved.Path); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if page, err := app.ListPrompts("review", 1, 10); err != nil || page.Total != 1 || page.Items[0].Content != "text" {
		t.Fatal(page, err)
	}
}
