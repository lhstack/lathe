//go:build !web

package main

import (
	"lathe/internal/store"
	"lathe/internal/tools"
)

// BrowseModelCapabilityCSV 仅供桌面弹窗列出子目录和本机 CSV 文件。
func (a *App) BrowseModelCapabilityCSV(path string) (tools.DirectoryFiles, error) {
	return tools.BrowseDirectoryFiles(path, ".csv")
}

// ImportModelCapabilityPresetFile 从桌面用户选中的 CSV 文件导入预设。
func (a *App) ImportModelCapabilityPresetFile(path string) (store.ModelCapabilityImportResult, error) {
	return a.service.ImportModelCapabilityPresetFile(a.ctx, path)
}
