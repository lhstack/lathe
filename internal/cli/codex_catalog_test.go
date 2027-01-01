package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCodexModelIndex(t *testing.T) {
	rows := gjson.Parse(`[{"slug":"a"},{"slug":"alpha"},{"slug":"alpha-v2"},{"slug":"custom/alpha"}]`).Array()
	for _, tc := range []struct {
		name string
		want int
	}{
		{"alpha", 1}, {"alpha-v2-2027", 2}, {"custom/alpha-v2", 3},
		{"vendor_1/alpha-v2", 2}, {"vendor.example/alpha-v2", -1},
		{"nested/vendor/alpha", -1}, {"different-alias", -1}, {"ALPHA", -1},
	} {
		if got, err := codexModelIndex(rows, tc.name); err != nil || got != tc.want {
			t.Errorf("lookup %q = %d, %v, want %d", tc.name, got, err, tc.want)
		}
	}
	if _, err := codexModelIndex(gjson.Parse(`[{"slug":false}]`).Array(), "alpha"); err == nil {
		t.Fatal("invalid catalog entry accepted")
	}
}

func TestCodexCatalogPrivateCache(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	const name = "models_cache.json"
	src, dst := filepath.Join(home, name), filepath.Join(dir, name)
	if err := copyCodexCache(home, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invented cold-start cache")
	}
	for _, file := range []string{name, "config.toml", "auth.json"} {
		if err := os.WriteFile(filepath.Join(home, file), []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyCodexCache(home, dir); err != nil {
		t.Fatal(err)
	}
	items, err := os.ReadDir(dir)
	if err != nil || len(items) != 1 || items[0].Name() != name {
		t.Fatal("copied unrelated profile files", err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "original" {
		t.Fatal("missing cache snapshot", err)
	}
	if err := os.WriteFile(dst, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(src); err != nil || string(data) != "original" {
		t.Fatal("modified persistent cache", err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "auth.json"), src); err == nil && copyCodexCache(home, dir) == nil {
		t.Fatal("followed symlink in place of cache")
	}
}

func TestCodexCatalogRejectsUnrelatedHeader(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{other, home} {
		path := filepath.Join(dir, "fixture.jsonl")
		if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"different","base_instructions":{"text":"do not use"}}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readCodexHeader(home, path, "expected"); err == nil {
			t.Fatal("accepted unrelated metadata")
		}
	}
}

func TestCodexCatalogCanceledBeforeDiscovery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	if path, err := codexModelCatalog(ctx, executable{}, dir, Options{}, nil); !errors.Is(err, context.Canceled) || path != "" {
		t.Fatal(path, err)
	}
}
