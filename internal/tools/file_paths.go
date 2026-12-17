package tools

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
)

// FilePaths 是一次 @ 文件补全的候选快照，不含正文或文件元数据。
type FilePaths struct {
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated"`
}

// FilePaths 只从会话根目录开始，按默认搜索规则剪枝，不跟随符号链接。
func (b *Browser) FilePaths(ctx context.Context) (FilePaths, error) {
	root, err := b.workspace.resolve(".")
	if err != nil {
		return FilePaths{}, err
	}
	ignore := newIgnoreIndex(root)
	result := FilePaths{Paths: []string{}}
	remaining := 1 << 20 // 限制长路径占用的传输量。
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			if !entry.IsDir() {
				return fmt.Errorf("工作目录「%s」不是目录", root)
			}
			return nil
		}
		if entry.IsDir() {
			if skipSearchDir(entry.Name(), false) || ignore.ignored(path, true) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || ignore.ignored(path, false) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if len(result.Paths) >= globMaxCandidates || len(rel) > remaining {
			result.Truncated = true
			return fs.SkipAll
		}
		remaining -= len(rel)
		result.Paths = append(result.Paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return FilePaths{}, fmt.Errorf("列举工作区文件：%w", err)
	}
	return result, nil
}
