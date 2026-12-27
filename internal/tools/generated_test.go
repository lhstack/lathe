package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/generation"
)

func TestGenerationWorkspace(t *testing.T) {
	dir := t.TempDir()
	b := NewBrowser(dir)
	ctx := t.Context()
	if err := b.CheckGenerationOutput("image"); err != nil {
		t.Fatal(err)
	}
	f := generation.File{Ext: "png", Data: []byte("test fixture")}
	paths, err := b.SaveGenerated(ctx, []generation.File{f, f})
	if err != nil || len(paths) != 2 || paths[0] == paths[1] {
		t.Fatalf("%v %v", paths, err)
	}
	if !strings.HasPrefix(paths[0], ".lathe/generated/images/") || !strings.HasPrefix(paths[1], ".lathe/generated/images/") {
		t.Fatal("unexpected image paths", paths)
	}
	if _, err := os.Stat(filepath.Join(dir, "generated")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected root-level generated directory", err)
	}
	data, err := b.ReadGenerationInput(paths[1])
	if err != nil || string(data) != "test fixture" {
		t.Fatal(err)
	}
	if _, err = b.SaveGenerated(ctx, []generation.File{f, {Ext: "../escape", Data: []byte("bad")}}); err == nil {
		t.Fatal("accepted bad extension")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = b.SaveGenerated(cancelled, []generation.File{f}); err == nil {
		t.Fatal("cancelled write")
	}
	entries, err := os.ReadDir(filepath.Join(dir, ".lathe", "generated", "images"))
	if err != nil || len(entries) != 2 {
		t.Fatal("rollback affected other files", err)
	}
	outside := t.TempDir()
	other := t.TempDir()
	if err = os.Symlink(outside, filepath.Join(other, ".lathe")); err != nil {
		t.Skip(err)
	}
	if _, err = NewBrowser(other).SaveGenerated(ctx, []generation.File{f}); err == nil {
		t.Fatal("followed directory symlink")
	}
	if err = os.WriteFile(filepath.Join(outside, "out"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".lathe/out", "../out", filepath.Join(outside, "out")} {
		if _, err = NewBrowser(other).ReadGenerationInput(path); err == nil {
			t.Fatal("external read", path)
		}
	}
}

func TestGenerationStaticSVG(t *testing.T) {
	b := NewBrowser(t.TempDir())
	svg := generation.File{Ext: "svg", Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0"/></svg>`)}
	paths, err := b.SaveGenerated(t.Context(), []generation.File{svg})
	if err != nil || len(paths) != 1 || !strings.HasPrefix(paths[0], ".lathe/generated/images/") || filepath.Ext(paths[0]) != ".svg" {
		t.Fatal(paths, err)
	}
	preview, err := b.ReadBinary(paths[0])
	if err != nil || preview.MimeType != "image/svg+xml" || preview.Truncated {
		t.Fatal("preview", err)
	}
	svg.Data = []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`)
	if _, err = b.SaveGenerated(t.Context(), []generation.File{svg}); err == nil {
		t.Fatal("active SVG accepted")
	}
}

func TestGenerationMediaDirectories(t *testing.T) {
	dir := t.TempDir()
	b := NewBrowser(dir)
	for _, kind := range []string{"image", "audio", "video"} {
		if err := b.CheckGenerationOutput(kind); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.CheckGenerationOutput("../escape"); err == nil {
		t.Fatal("accepted unknown output kind")
	}
	for _, category := range []string{"images", "audio", "videos"} {
		entries, err := os.ReadDir(filepath.Join(dir, ".lathe", "generated", category))
		if err != nil || len(entries) != 0 {
			t.Fatal("preflight did not leave a clean destination", category, err)
		}
	}
	legacy := "generated/old.png"
	if err := os.Mkdir(filepath.Join(dir, "generated"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, legacy), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	files := []generation.File{{Ext: "jpeg", Data: []byte("jpeg")}, {Ext: "webp", Data: []byte("webp")},
		{Ext: "mp3", Data: []byte("mp3")}, {Ext: "wav", Data: []byte("wav")}, {Ext: "mp4", Data: []byte("mp4")}}
	paths, err := b.SaveGenerated(t.Context(), files)
	if err != nil || len(paths) != len(files) {
		t.Fatal(paths, err)
	}
	for i, category := range []string{"images", "images", "audio", "audio", "videos"} {
		if !strings.HasPrefix(paths[i], ".lathe/generated/"+category+"/") || filepath.Ext(paths[i]) != "."+files[i].Ext {
			t.Fatal(paths[i])
		}
		if content, err := b.ReadGenerationInput(paths[i]); err != nil || string(content) != files[i].Ext {
			t.Fatal("read back", paths[i], err)
		}
	}
	if _, err := b.SaveGenerated(t.Context(), append(files, generation.File{Ext: "bad", Data: []byte("x")})); err == nil {
		t.Fatal("invalid batch succeeded")
	}
	for category, count := range map[string]int{"images": 2, "audio": 2, "videos": 1} {
		entries, err := os.ReadDir(filepath.Join(dir, ".lathe", "generated", category))
		if err != nil || len(entries) != count {
			t.Fatal("rollback failed", category, err)
		}
	}
	if content, err := b.ReadGenerationInput(legacy); err != nil || string(content) != "old" {
		t.Fatal("legacy file changed", err)
	}
}

func TestGenerationRejectsLinkedParents(t *testing.T) {
	for _, link := range []string{".lathe", ".lathe/generated", ".lathe/generated/images"} {
		t.Run(link, func(t *testing.T) {
			dir := t.TempDir()
			name := filepath.Join(dir, link)
			if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(filepath.Dir(name), "redirect")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, name); err != nil {
				t.Skip(err)
			}
			b := NewBrowser(dir)
			if err := b.CheckGenerationOutput("image"); err == nil {
				t.Fatal("preflight accepted a symlink")
			}
			if _, err := b.SaveGenerated(t.Context(), []generation.File{{Ext: "png", Data: []byte("x")}}); err == nil {
				t.Fatal("write accepted a symlink")
			}
			if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
				t.Fatal("touched symlink target", err)
			}
		})
	}
}
