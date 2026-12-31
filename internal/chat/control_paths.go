package chat

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"lathe/internal/attachments"
	"lathe/internal/media"
	"lathe/internal/tools"
)

const controlPathHint = "默认工作目录内的相对或绝对路径，或主控附件目录内的绝对路径。可直接复用以往的文件路径。"

// 相对路径和命令、生成输出共用一个基准。绝对路径只在这两个根目录内解析，
// 不查上传记录，也不在找不到文件时换目录重试。
func (f *controlFiles) workspacePath(path string) (dir, rel string, err error) {
	if f.readErr != nil {
		return "", "", f.readErr
	}
	if !f.shared || strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\x00\r\n") {
		return "", "", errors.New("主控文件路径无效")
	}
	if filepath.IsAbs(path) {
		root := filepath.Join(f.dir, ".lathe", "attachments")
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
			// 副本目录不能被替换为指向其他位置的符号链接。
			for _, parent := range []string{f.dir, filepath.Dir(root), root} {
				info, err := os.Lstat(parent)
				if err != nil {
					return "", "", err
				}
				if !info.IsDir() {
					return "", "", errors.New("主控附件目录必须为真实目录，不能是符号链接")
				}
			}
			return root, rel, nil
		}
	}
	if f.workDir == "" || f.realWorkDir == "" {
		return "", "", errors.New("主控默认工作目录不可用，请检查设置或使用主控附件的绝对路径")
	}
	root, err := filepath.EvalSymlinks(f.workDir)
	if err != nil {
		return "", "", fmt.Errorf("主控默认工作目录不可用：%w", err)
	}
	if root != f.realWorkDir {
		return "", "", errors.New("主控工作目录已变化，请重新发起")
	}
	if filepath.IsLocal(path) {
		return root, filepath.Clean(path), nil
	}
	for _, base := range []string{f.workDir, root} {
		if rel, err := filepath.Rel(base, path); err == nil && filepath.IsLocal(rel) {
			return root, rel, nil
		}
	}
	return "", "", errors.New("路径不在主控附件目录或默认工作目录内")
}

// ReadRaw 实现 media.WorkspaceReader。使用完整路径区分两个目录里的同名文件。
func (f *controlFiles) ReadRaw(path string) (media.RawFile, error) {
	dir, rel, err := f.workspacePath(path)
	if err != nil {
		return media.RawFile{}, err
	}
	file, err := (workspaceReader{workDir: dir}).ReadRaw(rel)
	if err != nil {
		return media.RawFile{}, err
	}
	file.Path = filepath.Join(dir, rel)
	return file, nil
}

func (f *controlFiles) readWorkspaceText(path string) ([]byte, error) {
	file, err := f.ReadRaw(path)
	if err != nil {
		return nil, fmt.Errorf("读取主控文本「%s」失败：%w", path, err)
	}
	if file.Truncated || file.Size > 2<<20 || len(file.Data) > 2<<20 {
		return nil, errors.New("主控文本文件超过 2 MiB 上限")
	}
	if attachments.KindOf(file.MimeType) != "" || file.MimeType == "application/pdf" || !utf8.Valid(file.Data) || bytes.IndexByte(file.Data, 0) >= 0 {
		return nil, errors.New("read 只能读取 UTF-8 文本，媒体文件请使用对应的媒体工具")
	}
	f.private = true
	return file.Data, nil
}

func (f *controlFiles) readReference(path string) ([]byte, error) {
	dir, rel, err := f.workspacePath(path)
	if err != nil {
		return nil, err
	}
	return tools.NewBrowser(dir).ReadGenerationInput(rel)
}
