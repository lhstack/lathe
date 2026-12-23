//go:build !web

package main

import (
	"lathe/internal/chat"
	"lathe/internal/fileops"
	"lathe/internal/filesystem"
)

// SaveFileSystemDownload 将文件系统中选中的项目保存到用户选择的本机目录。
func (a *App) SaveFileSystemDownload(paths []string, directory string) (fileops.SaveResult, error) {
	download, err := filesystem.PlanDownload(paths)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

// SaveWorkspaceDownload 保存会话工作区内的文件，目录或多选内容保存为 ZIP。
func (a *App) SaveWorkspaceDownload(sessionID string, paths []string, directory string) (fileops.SaveResult, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	download, err := browser.PlanDownload(paths)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

// SavePreviewDownload 将已明确选择的 Markdown / 预览资源按原始字节保存。
func (a *App) SavePreviewDownload(sessionID, path, directory string) (fileops.SaveResult, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	download, err := browser.PlanPreviewDownload(path)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

// SaveSessionMarkdownDownload saves the export into a directory selected on the desktop.
func (a *App) SaveSessionMarkdownDownload(sessionID, directory string) (fileops.SaveResult, error) {
	download, err := a.planSessionMarkdownDownload(sessionID)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

func (a *App) SavePromptDownload(ids []string, directory string) (fileops.SaveResult, error) {
	download, err := a.planPromptDownload(ids)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

// SaveModelCapabilityTemplateDownload 保存模板到用户选定的桌面目录。
func (a *App) SaveModelCapabilityTemplateDownload(directory string) (fileops.SaveResult, error) {
	return a.downloads.Save(chat.PlanModelCapabilityTemplateDownload(), directory)
}

func (a *App) SaveAttachmentDownload(name, path, dataURL, directory string) (fileops.SaveResult, error) {
	download, err := a.service.PlanAttachmentDownload(name, path, dataURL)
	if err != nil {
		return fileops.SaveResult{}, err
	}
	return a.downloads.Save(download, directory)
}

// ResolveDownloadConflict 只接受一次性标识，不允许另传任意文件路径。
func (a *App) ResolveDownloadConflict(token string, overwrite bool) error {
	return a.downloads.Resolve(token, overwrite)
}
