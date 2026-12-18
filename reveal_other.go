//go:build !windows && !darwin

package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
)

// revealInFileManager 在 Linux 上打开文件所在目录。
//
// 只能打开目录而非选中文件：不同文件管理器没有统一参数，
// 打开目录是唯一在各桌面环境下都成立的行为。
func revealInFileManager(abs string) error {
	if err := exec.Command("xdg-open", filepath.Dir(abs)).Start(); err != nil {
		return fmt.Errorf("在文件管理器中打开失败: %w", err)
	}
	return nil
}
// openPathInFileManager opens directories directly and files via their parent directory.
func openPathInFileManager(path string, isDir bool) error {
	target := path
	if !isDir {
		target = filepath.Dir(path)
	}
	if err := exec.Command("xdg-open", target).Start(); err != nil {
		return fmt.Errorf("在文件管理器中打开失败: %w", err)
	}
	return nil
}
