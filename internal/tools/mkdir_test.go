package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateDirectoryCreatesAndReturnsAbsPath(t *testing.T) {
	root := t.TempDir()

	created, err := CreateDirectory(root, "workspace")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if want := filepath.Join(root, "workspace"); created != want {
		t.Fatalf("path = %q, want %q", created, want)
	}
	info, err := os.Stat(created)
	if err != nil {
		t.Fatalf("stat created: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("created path is not a directory")
	}
}

func TestCreateDirectoryRejectsExistingDir(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "taken"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if _, err := CreateDirectory(root, "taken"); err == nil {
		t.Fatal("want error for existing directory")
	} else if !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("err = %v, want 已存在", err)
	}
}

func TestCreateDirectoryRejectsInvalidNames(t *testing.T) {
	root := t.TempDir()

	cases := map[string]string{
		"空名":  "",
		"点":   ".",
		"双点":  "..",
		"反斜杠": `a\b`,
		"正斜杠": "a/b",
		"冒号":  "a:b",
		"星号":  "a*b",
		"问号":  "a?b",
		"双引号": `a"b`,
		"小于号": "a<b",
		"大于号": "a>b",
		"竖线":  "a|b",
		"尾部点": "abc.",
	}
	for name, input := range cases {
		if _, err := CreateDirectory(root, input); err == nil {
			t.Fatalf("%s: want error for %q", name, input)
		}
	}
}

func TestCreateDirectoryTrimsSurroundingSpaces(t *testing.T) {
	root := t.TempDir()

	created, err := CreateDirectory(root, "  spaced  ")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if want := filepath.Join(root, "spaced"); created != want {
		t.Fatalf("path = %q, want %q", created, want)
	}
}

func TestCreateDirectoryRejectsMissingParent(t *testing.T) {
	root := t.TempDir()

	if _, err := CreateDirectory(filepath.Join(root, "missing"), "child"); err == nil {
		t.Fatal("want error for missing parent")
	}
}

func TestCreateDirectoryRejectsFileParent(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "note.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	if _, err := CreateDirectory(filePath, "child"); err == nil {
		t.Fatal("want error when parent is a file")
	}
}
