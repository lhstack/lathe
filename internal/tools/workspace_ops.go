package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"lathe/internal/fileops"
	"lathe/internal/textfile"
)

type DownloadContent = fileops.DownloadContent

// ResolveWorkspaceEntry 返回文件列表中条目的绝对路径，供系统文件管理器选中。
// 与 Markdown 预览不同，不能定位工作区外的路径或打开工作区根的上级目录。
func (b *Browser) ResolveWorkspaceEntry(raw string) (string, error) {
	abs, err := b.workspace.resolve(raw)
	if err != nil {
		return "", err
	}
	rel, err := b.relOf(abs)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return "", fmt.Errorf("请选择工作区内的文件或文件夹")
	}
	if _, err := os.Lstat(abs); err != nil {
		return "", fmt.Errorf("找不到文件或目录%s，或没有访问权限", quotePath(raw))
	}
	return abs, nil
}

// WriteText saves a workspace-relative text file only when its revision still matches.
func (b *Browser) WriteText(rawPath, content, expectedRevision string) (string, error) {
	abs, err := b.workspace.resolve(rawPath)
	if err != nil {
		return "", err
	}
	return textfile.Save(abs, content, expectedRevision)
}

// Delete removes workspace-relative files and directories. The workspace root itself is never removable.
func (b *Browser) Delete(paths []string) error {
	for _, raw := range paths {
		abs, err := b.workspace.resolve(raw)
		if err != nil {
			return err
		}
		if filepath.Clean(abs) == filepath.Clean(b.workspace.root) {
			return fmt.Errorf("不能删除工作区根目录")
		}
		if err := os.RemoveAll(abs); err != nil {
			return fmt.Errorf("删除 %s 失败: %w", raw, err)
		}
	}
	return nil
}

// CreateFile creates an empty workspace-relative file without overwriting an existing entry.
func (b *Browser) CreateFile(rawParent, rawName string) (string, error) {
	parent, err := b.workspace.resolve(rawParent)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(rawName)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return "", fmt.Errorf("文件名无效")
	}
	path := filepath.Join(parent, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("创建文件失败：%w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("关闭新文件失败：%w", err)
	}
	return filepath.ToSlash(filepath.Join(rawParent, name)), nil
}

// CreateDirectory creates a workspace-relative directory without overwriting existing entries.
func (b *Browser) CreateDirectory(rawParent, rawName string) (string, error) {
	parent, err := b.workspace.resolve(rawParent)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(rawName)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return "", fmt.Errorf("文件夹名称无效")
	}
	path := filepath.Join(parent, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", fmt.Errorf("创建文件夹失败：%w", err)
	}
	return filepath.ToSlash(filepath.Join(rawParent, name)), nil
}

// Rename changes one entry's name without allowing path separators or escaping the workspace.
func (b *Browser) Rename(raw, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return fmt.Errorf("名称无效")
	}
	abs, err := b.workspace.resolve(raw)
	if err != nil {
		return err
	}
	if filepath.Clean(abs) == filepath.Clean(b.workspace.root) {
		return fmt.Errorf("不能重命名工作区根目录")
	}
	dest := filepath.Join(filepath.Dir(abs), name)
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("目标名称已存在: %s", name)
	}
	if err := os.Rename(abs, dest); err != nil {
		return fmt.Errorf("重命名失败: %w", err)
	}
	return nil
}

// Move moves one or more entries into a workspace-relative destination directory.
func (b *Browser) Move(paths []string, destination string) error {
	destDir, err := b.workspace.resolve(destination)
	if err != nil {
		return err
	}
	info, err := os.Stat(destDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("目标必须是目录")
	}
	for _, raw := range paths {
		src, err := b.workspace.resolve(raw)
		if err != nil {
			return err
		}
		if filepath.Clean(src) == filepath.Clean(b.workspace.root) {
			return fmt.Errorf("不能移动工作区根目录")
		}
		if filepath.Clean(filepath.Dir(src)) == filepath.Clean(destDir) || filepath.Clean(src) == filepath.Clean(destDir) {
			continue
		}
		rel, err := filepath.Rel(src, destDir)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("不能把目录移动到自身内部")
		}
		target := filepath.Join(destDir, filepath.Base(src))
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("目标已存在: %s", filepath.Base(src))
		}
		if err := os.Rename(src, target); err != nil {
			return fmt.Errorf("移动 %s 失败: %w", raw, err)
		}
	}
	return nil
}

// Download reads a file as-is or packages a directory for browser download.
func (b *Browser) Download(raw string) (DownloadContent, error) {
	download, err := b.PlanDownload([]string{raw})
	if err != nil {
		return DownloadContent{}, err
	}
	return download.Content()
}

// PlanDownload enforces the session workspace boundary for each selected entry.
func (b *Browser) PlanDownload(rawPaths []string) (fileops.Download, error) {
	if len(rawPaths) == 0 {
		return fileops.Download{}, fmt.Errorf("请选择下载项目")
	}
	paths := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		abs, err := b.workspace.resolve(raw)
		if err != nil {
			return fileops.Download{}, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return fileops.Download{}, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fileops.Download{}, fmt.Errorf("「%s」不是普通文件，无法下载", raw)
		}
		if len(rawPaths) == 1 {
			if info.IsDir() {
				return fileops.ZipDownload(filepath.Base(abs)+".zip", []string{abs}, true, 0, 0), nil
			}
			return fileops.FileDownload(abs, 0), nil
		}
		paths = append(paths, abs)
	}
	return fileops.ZipDownload("selected-items.zip", paths, false, 0, 0), nil
}

func (b *Browser) DownloadPreview(raw string) (DownloadContent, error) {
	download, err := b.PlanPreviewDownload(raw)
	if err != nil {
		return DownloadContent{}, err
	}
	return download.Content()
}

// PlanPreviewDownload allows explicitly referenced files outside the workspace, as previews do.
func (b *Browser) PlanPreviewDownload(raw string) (fileops.Download, error) {
	abs, isDir, err := b.ResolveAccessiblePreviewPath(raw)
	if err != nil {
		return fileops.Download{}, err
	}
	if isDir {
		return fileops.Download{}, fmt.Errorf("目录不能作为文件下载")
	}
	return fileops.FileDownload(abs, 0), nil
}
