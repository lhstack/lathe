//go:build !web

package main

import "lathe/internal/tools"

func (a *App) BrowsePromptJSON(path string) (tools.DirectoryFiles, error) {
	return tools.BrowseDirectoryFiles(path, ".json")
}

func (a *App) ImportPromptFile(path string) (int, error) {
	service, err := a.chatService()
	if err != nil {
		return 0, err
	}
	return service.ImportPromptFile(a.ctx, path)
}
