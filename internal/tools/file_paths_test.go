package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkspaceFilePaths(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		".gitignore": "*.log\n", "test.log": "", "src/main.go": "",
		"src/.gitignore": "ignored.txt\n", "src/ignored.txt": "",
		"src/文 件.txt": "", "node_modules/pkg/index.js": "", ".git/config": "",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	browser := NewBrowser(root)
	list, err := browser.FilePaths(t.Context())
	want := []string{".gitignore", "src/.gitignore", "src/main.go", "src/文 件.txt"}
	if err != nil || list.Truncated || !slices.Equal(list.Paths, want) {
		t.Fatalf("paths = %+v, err = %v", list, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := browser.FilePaths(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := NewBrowser(filepath.Join(root, "missing")).FilePaths(t.Context()); err == nil {
		t.Fatal("不存在的工作目录不应返回空清单")
	}
}

func TestWorkspaceFilePathsSkipsLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "outside.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{outside, filepath.Join(outside, "outside.txt")} {
		if err := os.Symlink(target, filepath.Join(root, filepath.Base(target))); err != nil {
			t.Skipf("无法创建符号链接: %v", err)
		}
	}
	if list, err := NewBrowser(root).FilePaths(t.Context()); err != nil || len(list.Paths) != 0 {
		t.Fatalf("links: %+v, err = %v", list, err)
	}
}
