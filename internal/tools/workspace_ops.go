package tools

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"lathe/internal/textfile"
)

// DownloadContent carries a file or ZIP archive across the Wails bridge.
type DownloadContent struct {
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64
}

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

// Download reads a file as-is or packages a directory into a ZIP archive.
func (b *Browser) Download(raw string) (DownloadContent, error) {
	abs, err := b.workspace.resolve(raw)
	if err != nil {
		return DownloadContent{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DownloadContent{}, err
	}
	name := filepath.Base(abs)
	if !info.IsDir() {
		data, err := os.ReadFile(abs)
		if err != nil {
			return DownloadContent{}, err
		}
		return DownloadContent{Name: name, MimeType: "application/octet-stream", Data: base64.StdEncoding.EncodeToString(data)}, nil
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err = filepath.WalkDir(abs, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(abs, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			rel += "/"
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(fileInfo)
		if err != nil {
			return err
		}
		header.Name = rel
		if !entry.IsDir() {
			header.Method = zip.Deflate
		}
		writer, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(writer, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		_ = zw.Close()
		return DownloadContent{}, fmt.Errorf("打包目录失败: %w", err)
	}
	if err := zw.Close(); err != nil {
		return DownloadContent{}, err
	}
	return DownloadContent{Name: name + ".zip", MimeType: "application/zip", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
}

// DownloadPreview reads an existing preview reference, including absolute paths outside the workspace.
// It is deliberately file-only; directory references are opened in the file manager instead.
func (b *Browser) DownloadPreview(raw string) (DownloadContent, error) {
	abs, isDir, err := b.ResolveAccessiblePreviewPath(raw)
	if err != nil {
		return DownloadContent{}, err
	}
	if isDir {
		return DownloadContent{}, fmt.Errorf("目录不能作为文件下载")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return DownloadContent{}, fmt.Errorf("读取「%s」失败：%w", raw, err)
	}
	return DownloadContent{
		Name:     filepath.Base(abs),
		MimeType: "application/octet-stream",
		Data:     base64.StdEncoding.EncodeToString(data),
	}, nil
}
