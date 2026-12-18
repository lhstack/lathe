package textfile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const MaxBytes = 200 * 1024

var editableExtensions = map[string]struct{}{
	".bash": {}, ".bat": {}, ".c": {}, ".cc": {}, ".cfg": {}, ".cmd": {}, ".conf": {},
	".cpp": {}, ".cs": {}, ".css": {}, ".csv": {}, ".cxx": {}, ".env": {}, ".fish": {},
	".fs": {}, ".go": {}, ".h": {}, ".hpp": {}, ".htm": {}, ".html": {}, ".ini": {},
	".java": {}, ".js": {}, ".json": {}, ".json5": {}, ".jsonc": {}, ".jsx": {},
	".kt": {}, ".log": {}, ".lua": {}, ".md": {}, ".markdown": {}, ".mdown": {},
	".mjs": {}, ".properties": {}, ".ps1": {}, ".py": {}, ".pyi": {}, ".rb": {},
	".rs": {}, ".sass": {}, ".scss": {}, ".sh": {}, ".sql": {}, ".swift": {},
	".tex": {}, ".toml": {}, ".ts": {}, ".tsx": {}, ".tsv": {}, ".txt": {},
	".xml": {}, ".yaml": {}, ".yml": {}, ".zsh": {},
}

var editableNames = map[string]struct{}{
	".dockerignore": {}, ".editorconfig": {}, ".gitignore": {}, ".npmrc": {},
	"dockerfile": {}, "license": {}, "makefile": {},
}

func IsEditablePath(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	if _, ok := editableNames[name]; ok {
		return true
	}
	_, ok := editableExtensions[strings.ToLower(filepath.Ext(name))]
	return ok
}

func IsEditableFile(path string, mode fs.FileMode, size int64) bool {
	if !IsEditablePath(path) || !mode.IsRegular() || size < 0 || size > MaxBytes {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func Revision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// Save replaces a small UTF-8 text file only if its on-disk revision still matches the editor snapshot.
func Save(path, content, expectedRevision string) (string, error) {
	if !IsEditablePath(path) {
		return "", errors.New("此文件类型不支持文本编辑")
	}
	if len(content) > MaxBytes {
		return "", errors.New("文本文件超过 200 KiB 编辑上限")
	}
	if !validText([]byte(content)) {
		return "", errors.New("编辑内容必须是有效的 UTF-8 文本")
	}
	if len(expectedRevision) != sha256.Size*2 {
		return "", errors.New("文件版本无效，请重新载入后再编辑")
	}

	rawPath := strings.TrimSpace(path)
	if rawPath == "" {
		return "", errors.New("文件路径无效")
	}
	path, err := filepath.Abs(rawPath)
	if err != nil {
		return "", errors.New("文件路径无效")
	}
	originalInfo, original, err := readEditableFile(path)
	if err != nil {
		return "", err
	}
	if Revision(original) != expectedRevision {
		return "", errors.New("文件已被外部修改，请重新载入后再编辑")
	}
	if string(original) == content {
		return Revision(original), nil
	}

	temporary, err := os.CreateTemp(filepath.Dir(path), ".lathe-edit-*")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败：%w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	if err := temporary.Chmod(originalInfo.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("保留文件权限失败：%w", err)
	}
	if _, err := temporary.WriteString(content); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("写入文本失败：%w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("同步文本失败：%w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("关闭临时文件失败：%w", err)
	}

	currentInfo, current, err := readEditableFile(path)
	if err != nil {
		return "", err
	}
	if !os.SameFile(originalInfo, currentInfo) || Revision(current) != expectedRevision {
		return "", errors.New("文件已被外部修改，请重新载入后再编辑")
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return "", fmt.Errorf("保存文件失败：%w", err)
	}
	return Revision([]byte(content)), nil
}

func readEditableFile(path string) (fs.FileInfo, []byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("访问文件失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("只支持编辑普通文本文件，不支持符号链接或特殊文件")
	}
	if info.Size() > MaxBytes {
		return nil, nil, errors.New("文本文件超过 200 KiB 编辑上限")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("读取文件失败：%w", err)
	}
	if !validText(content) {
		return nil, nil, errors.New("此文件不是有效的 UTF-8 文本，无法编辑")
	}
	return info, content, nil
}

func validText(content []byte) bool {
	return utf8.Valid(content) && !strings.ContainsRune(string(content), '\x00')
}
