package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// newDirTree 在临时目录建出「只含目录、混有文件」的结构。
func newDirTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"alpha", "beta", filepath.Join("beta", "nested")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	return root
}

func TestBrowseDirectoriesListsOnlyDirs(t *testing.T) {
	root := newDirTree(t)

	tree, err := BrowseDirectories(root)
	if err != nil {
		t.Fatalf("browse: %v", err)
	}
	if tree.Path != root {
		t.Fatalf("path = %q, want %q", tree.Path, root)
	}
	if tree.Parent == "" {
		t.Fatalf("parent empty, want parent of temp dir")
	}
	if len(tree.Dirs) != 2 {
		t.Fatalf("dirs = %d (%v), want 2", len(tree.Dirs), tree.Dirs)
	}
	// 文件不得出现在目录选择器里。
	for _, node := range tree.Dirs {
		if node.Name == "note.txt" {
			t.Fatalf("file leaked into dir list: %v", tree.Dirs)
		}
	}
	if tree.Dirs[0].Name != "alpha" || tree.Dirs[1].Name != "beta" {
		t.Fatalf("dirs not sorted: %v", tree.Dirs)
	}
	if tree.Truncated {
		t.Fatalf("truncated = true, want false")
	}
}

func TestBrowseDirectoriesNestedPath(t *testing.T) {
	root := newDirTree(t)
	nested := filepath.Join(root, "beta")

	tree, err := BrowseDirectories(nested)
	if err != nil {
		t.Fatalf("browse nested: %v", err)
	}
	if tree.Path != nested {
		t.Fatalf("path = %q, want %q", tree.Path, nested)
	}
	if tree.Parent != root {
		t.Fatalf("parent = %q, want %q", tree.Parent, root)
	}
	if len(tree.Dirs) != 1 || tree.Dirs[0].Name != "nested" {
		t.Fatalf("dirs = %v, want [nested]", tree.Dirs)
	}
}

func TestBrowseDirectoriesRejectsFile(t *testing.T) {
	root := newDirTree(t)

	if _, err := BrowseDirectories(filepath.Join(root, "note.txt")); err == nil {
		t.Fatalf("expected error for file path")
	}
}

func TestBrowseDirectoriesMissingPath(t *testing.T) {
	root := newDirTree(t)

	if _, err := BrowseDirectories(filepath.Join(root, "nope")); err == nil {
		t.Fatalf("expected error for missing dir")
	}
}

// 根目录必须把 parent 置空，否则「上一级」会在根上自循环。
func TestParentDirOfRoot(t *testing.T) {
	root := t.TempDir()
	volume := filepath.VolumeName(root)
	absRoot := volume + string(filepath.Separator)

	if got := parentDirOf(absRoot); got != "" {
		t.Fatalf("parentDirOf(root) = %q, want empty", got)
	}
}
