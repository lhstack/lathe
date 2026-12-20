package filesystem

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"lathe/internal/fileops"
	"lathe/internal/textfile"
	"lathe/internal/tools"
)

const (
	maxEntries        = 1000
	maxSelection      = 500
	maxArchiveBytes   = 64 << 20
	maxArchiveEntries = 100_000
)

type Entry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsDir     bool   `json:"isDir"`
	IsSymlink bool   `json:"isSymlink"`
	Editable  bool   `json:"editable"`
	Size      int64  `json:"size"`
	ModTime   int64  `json:"modTime"`
}
type Listing struct {
	Path      string  `json:"path"`
	Parent    string  `json:"parent"`
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated"`
}
type Preview struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	Content    string `json:"content"`
	DataURL    string `json:"dataUrl"`
	Size       int64  `json:"size"`
	TotalLines int    `json:"totalLines"`
	Revision   string `json:"revision"`
	Editable   bool   `json:"editable"`
	Binary     bool   `json:"binary"`
	Truncated  bool   `json:"truncated"`
}
type Download struct {
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

func canonicalDirectory(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		return "", errors.New("目录路径不能为空")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("解析目录失败：%w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("访问目录失败：%w", err)
	}
	if !info.IsDir() {
		return "", errors.New("路径不是目录")
	}
	return filepath.Clean(abs), nil
}

func List(raw string) (Listing, error) {
	path, err := canonicalDirectory(raw)
	if err != nil {
		return Listing{}, err
	}
	items, err := os.ReadDir(path)
	if err != nil {
		return Listing{}, fmt.Errorf("读取目录失败：%w", err)
	}
	sort.SliceStable(items, func(i, j int) bool {
		di, dj := isDirectoryEntry(path, items[i]), isDirectoryEntry(path, items[j])
		if di != dj {
			return di
		}
		return strings.ToLower(items[i].Name()) < strings.ToLower(items[j].Name())
	})
	out := Listing{Path: path, Parent: parent(path), Entries: make([]Entry, 0, min(len(items), maxEntries))}
	for i, item := range items {
		if i >= maxEntries {
			out.Truncated = true
			break
		}
		info, err := item.Info()
		if err != nil {
			continue
		}
		entryPath := filepath.Join(path, item.Name())
		isDir := item.IsDir()
		if item.Type()&os.ModeSymlink != 0 {
			if targetInfo, err := os.Stat(entryPath); err == nil {
				info = targetInfo
				isDir = targetInfo.IsDir()
			}
		}
		entry := Entry{Name: item.Name(), Path: entryPath, IsDir: isDir, IsSymlink: item.Type()&os.ModeSymlink != 0, Size: info.Size(), ModTime: info.ModTime().UnixMilli()}
		entry.Editable = !entry.IsDir && !entry.IsSymlink && textfile.IsEditableFile(entryPath, info.Mode(), info.Size())
		out.Entries = append(out.Entries, entry)
	}
	return out, nil
}

func isDirectoryEntry(parentPath string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(filepath.Join(parentPath, entry.Name()))
	return err == nil && info.IsDir()
}

func parent(path string) string {
	up := filepath.Dir(path)
	if up == path {
		return ""
	}
	return up
}

func ReadPreview(raw string) (Preview, error) {
	path, err := filepath.Abs(strings.TrimSpace(raw))
	if err != nil || strings.TrimSpace(raw) == "" {
		return Preview{}, errors.New("文件路径无效")
	}
	info, err := os.Stat(path)
	if err != nil {
		return Preview{}, fmt.Errorf("访问文件失败：%w", err)
	}
	if info.IsDir() {
		return Preview{}, errors.New("目录不能作为文件预览")
	}
	browser := tools.NewBrowser(filepath.Dir(path))
	if strings.EqualFold(filepath.Ext(path), ".pdf") || isMediaExt(path) {
		binary, err := browser.ReadBinary(path)
		if err != nil {
			return Preview{}, err
		}
		return Preview{Path: path, Name: filepath.Base(path), MimeType: binary.MimeType, DataURL: binary.DataURL, Size: binary.Size, Truncated: binary.Truncated}, nil
	}
	text, err := browser.Read(path)
	if err != nil {
		return Preview{}, err
	}
	mimeType := mime.TypeByExtension(filepath.Ext(path))
	return Preview{Path: path, Name: filepath.Base(path), MimeType: mimeType, Content: text.Content, Size: text.Size, TotalLines: text.TotalLines, Revision: text.Revision, Editable: text.Editable, Binary: text.Binary, Truncated: text.Truncated}, nil
}

func isMediaExt(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".avif", ".ico", ".mp4", ".webm", ".mov", ".mkv", ".avi", ".m4v", ".ogv", ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".opus", ".oga", ".pdf", ".xlsx", ".xls", ".xlsm", ".ods", ".docx", ".docm", ".odt":
		return true
	default:
		return false
	}
}

// SaveText updates one explicitly selected regular text file outside a session workspace.
func SaveText(rawPath, content, expectedRevision string) (string, error) {
	path := strings.TrimSpace(rawPath)
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("文件路径必须是绝对路径")
	}
	return textfile.Save(path, content, expectedRevision)
}

// Delete removes selected host files/directories recursively, but never a filesystem root.
func Delete(paths []string) error {
	if len(paths) == 0 || len(paths) > maxSelection {
		return errors.New("删除项目数量无效")
	}
	resolved := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			return errors.New("删除路径不能为空")
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return fmt.Errorf("解析删除路径失败：%w", err)
		}
		abs = filepath.Clean(abs)
		if filepath.Dir(abs) == abs {
			return errors.New("不能删除文件系统根目录")
		}
		if _, err := os.Lstat(abs); err != nil {
			return fmt.Errorf("访问 %s 失败：%w", filepath.Base(abs), err)
		}
		if _, exists := seen[abs]; exists {
			continue
		}
		seen[abs] = struct{}{}
		resolved = append(resolved, abs)
	}
	for _, path := range resolved {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("删除 %s 失败：%w", filepath.Base(path), err)
		}
	}
	return nil
}

// CreateFile creates an empty regular file without overwriting an existing entry.
func CreateFile(rawParent, rawName string) (string, error) {
	parent, err := canonicalDirectory(rawParent)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(rawName)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return "", errors.New("文件名无效")
	}
	path := filepath.Join(parent, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("创建文件失败：%w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("关闭新文件失败：%w", err)
	}
	return path, nil
}

func Rename(rawPath, newName string) (string, error) {
	path, err := filepath.Abs(strings.TrimSpace(rawPath))
	if err != nil || strings.TrimSpace(rawPath) == "" {
		return "", errors.New("文件路径无效")
	}
	name := strings.TrimSpace(newName)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return "", errors.New("名称无效")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("访问项目失败：%w", err)
	}
	if info == nil {
		return "", errors.New("项目不存在")
	}
	target := filepath.Join(filepath.Dir(path), name)
	if _, err := os.Lstat(target); err == nil {
		return "", errors.New("目标名称已存在")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(path, target); err != nil {
		return "", fmt.Errorf("重命名失败：%w", err)
	}
	return target, nil
}

func Move(rawPaths []string, rawDestination string) error {
	if len(rawPaths) == 0 || len(rawPaths) > maxSelection {
		return errors.New("移动项目数量无效")
	}
	destination, err := canonicalDirectory(rawDestination)
	if err != nil {
		return err
	}
	type move struct{ src, dst string }
	moves := make([]move, 0, len(rawPaths))
	seen := map[string]bool{}
	for _, raw := range rawPaths {
		if strings.TrimSpace(raw) == "" {
			return errors.New("移动路径不能为空")
		}
		src, err := filepath.Abs(raw)
		if err != nil {
			return err
		}
		info, err := os.Lstat(src)
		if err != nil {
			return fmt.Errorf("访问 %s 失败：%w", filepath.Base(src), err)
		}
		if filepath.Dir(src) == src {
			return errors.New("不能移动文件系统根目录")
		}
		if info.IsDir() {
			rel, err := filepath.Rel(src, destination)
			if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return errors.New("不能把目录移动到自身内部")
			}
		}
		dst := filepath.Join(destination, filepath.Base(src))
		key := strings.ToLower(filepath.Clean(dst))
		if seen[key] {
			return errors.New("所选项目存在同名冲突")
		}
		seen[key] = true
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("目标已存在：%s", filepath.Base(dst))
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		moves = append(moves, move{src, dst})
	}
	for _, item := range moves {
		if err := movePath(item.src, item.dst); err != nil {
			return fmt.Errorf("移动 %s 失败：%w", filepath.Base(item.src), err)
		}
	}
	return nil
}

func movePath(source, destination string) error {
	if err := fileops.RenameNew(source, destination); !fileops.CrossDevice(err) {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".lathe-move-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "entry")
	if err := copyEntry(source, tmp); err != nil {
		return fmt.Errorf("跨卷移动复制失败：%w", err)
	}
	if err := fileops.RenameNew(tmp, destination); err != nil {
		return fmt.Errorf("提交跨卷移动失败：%w", err)
	}
	if err := os.RemoveAll(source); err != nil {
		return fmt.Errorf("文件已复制到目标，但无法删除源文件：%w", err)
	}
	return nil
}

func copyEntry(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(target, destination)
	}
	if info.IsDir() {
		if err := os.Mkdir(destination, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyEntry(filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())); err != nil {
				return err
			}
		}
		return os.Chtimes(destination, info.ModTime(), info.ModTime())
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("不支持移动特殊文件：%s", filepath.Base(source))
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chtimes(destination, info.ModTime(), info.ModTime())
}

func CreateDownload(rawPaths []string) (Download, error) {
	if len(rawPaths) == 0 || len(rawPaths) > maxSelection {
		return Download{}, errors.New("下载项目数量无效")
	}
	paths := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		if strings.TrimSpace(raw) == "" {
			return Download{}, errors.New("下载路径不能为空")
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return Download{}, err
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return Download{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return Download{}, fmt.Errorf("拒绝下载符号链接：%s", filepath.Base(abs))
		}
		paths = append(paths, abs)
	}
	if len(paths) == 1 {
		info, err := os.Stat(paths[0])
		if err != nil {
			return Download{}, err
		}
		if !info.IsDir() {
			data, err := os.ReadFile(paths[0])
			if err != nil {
				return Download{}, err
			}
			if len(data) > maxArchiveBytes {
				return Download{}, errors.New("单文件下载超过 64 MiB 限制")
			}
			return Download{Name: filepath.Base(paths[0]), MimeType: "application/octet-stream", Data: base64.StdEncoding.EncodeToString(data)}, nil
		}
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := map[string]bool{}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			_ = zw.Close()
			return Download{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = zw.Close()
			return Download{}, fmt.Errorf("拒绝将符号链接打包下载：%s", filepath.Base(path))
		}
		base := filepath.Base(path)
		if info.IsDir() {
			err = filepath.WalkDir(path, func(file string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.Type()&os.ModeSymlink != 0 {
					return nil
				}
				rel, e := filepath.Rel(filepath.Dir(path), file)
				if e != nil {
					return e
				}
				return addZipEntry(zw, &buf, names, file, filepath.ToSlash(rel), entry.IsDir())
			})
		} else {
			err = addZipEntry(zw, &buf, names, path, base, false)
		}
		if err != nil {
			_ = zw.Close()
			return Download{}, fmt.Errorf("压缩下载失败：%w", err)
		}
	}
	if err := zw.Close(); err != nil {
		return Download{}, err
	}
	name := filepath.Base(paths[0])
	if len(paths) > 1 {
		name = "selected-items"
	}
	name += ".zip"
	return Download{Name: name, MimeType: "application/zip", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
}

func addZipEntry(zw *zip.Writer, buf *bytes.Buffer, names map[string]bool, path, name string, isDir bool) error {
	if len(names) >= maxArchiveEntries {
		return errors.New("压缩包项目数量超过 100000 项限制")
	}
	if buf.Len() > maxArchiveBytes {
		return errors.New("压缩包超过 256 MiB 限制")
	}
	name = filepath.ToSlash(name)
	if isDir {
		name += "/"
	}
	if names[name] {
		return fmt.Errorf("压缩包内有重名项目：%s", name)
	}
	names[name] = true
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = name
	if !isDir {
		header.Method = zip.Deflate
	}
	w, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	if isDir {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(w, io.LimitReader(file, int64(maxArchiveBytes-buf.Len())+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if buf.Len() > maxArchiveBytes {
		return errors.New("压缩包超过 256 MiB 限制")
	}
	return closeErr
}
