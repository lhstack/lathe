//go:build !web

package main

import "lathe/internal/filesystem"

// SaveFileSystemDownload 将文件系统中选中的项目保存到用户选择的本机目录。
func (a *App) SaveFileSystemDownload(paths []string, directory string) (string, error) {
	download, err := filesystem.PlanDownload(paths)
	if err != nil {
		return "", err
	}
	return download.SaveTo(directory)
}

// SaveWorkspaceDownload 保存会话工作区内的文件，目录或多选内容保存为 ZIP。
func (a *App) SaveWorkspaceDownload(sessionID string, paths []string, directory string) (string, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return "", err
	}
	download, err := browser.PlanDownload(paths)
	if err != nil {
		return "", err
	}
	return download.SaveTo(directory)
}

// SavePreviewDownload 将已明确选择的 Markdown / 预览资源按原始字节保存。
func (a *App) SavePreviewDownload(sessionID, path, directory string) (string, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return "", err
	}
	download, err := browser.PlanPreviewDownload(path)
	if err != nil {
		return "", err
	}
	return download.SaveTo(directory)
}

// SaveSessionMarkdownDownload saves the export into a directory selected on the desktop.
func (a *App) SaveSessionMarkdownDownload(sessionID, directory string) (string, error) {
	download, err := a.planSessionMarkdownDownload(sessionID)
	if err != nil {
		return "", err
	}
	return download.SaveTo(directory)
}
