//go:build windows

package main

import (
	"fmt"
	"os/exec"
)

// revealInFileManager 在 Windows 上打开资源管理器并选中该文件。
func revealInFileManager(abs string) error {
	// explorer 选中文件成功时也可能返回非 0 退出码，因此不检查退出码。
	if err := exec.Command("explorer", "/select,"+abs).Start(); err != nil {
		return fmt.Errorf("在资源管理器中打开失败: %w", err)
	}
	return nil
}
// openPathInFileManager opens a directory itself or selects a referenced file.
func openPathInFileManager(path string, isDir bool) error {
	if isDir {
		if err := exec.Command("explorer", path).Start(); err != nil {
			return fmt.Errorf("在资源管理器中打开目录失败: %w", err)
		}
		return nil
	}
	return revealInFileManager(path)
}
