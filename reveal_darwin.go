//go:build darwin

package main

import (
	"fmt"
	"os/exec"
)

// revealInFileManager 在 macOS 上用 Finder 选中该文件。
func revealInFileManager(abs string) error {
	if err := exec.Command("open", "-R", abs).Start(); err != nil {
		return fmt.Errorf("在访达中打开失败: %w", err)
	}
	return nil
}
// openPathInFileManager opens a directory or reveals the referenced file in Finder.
func openPathInFileManager(path string, isDir bool) error {
	if isDir {
		if err := exec.Command("open", path).Start(); err != nil {
			return fmt.Errorf("在访达中打开目录失败: %w", err)
		}
		return nil
	}
	return revealInFileManager(path)
}
