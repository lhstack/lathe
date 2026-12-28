package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 预览读取的两条边界。二者刻意分开：
//
//	沙箱读取（workspace.resolve）：Agent 工具与目录浏览使用，越界即拒；
//	只读预览（resolvePreview）：仅供界面「点开看一眼」，允许工作区外，
//	                  但**只读**、有体积上限、不进模型上下文。
//
// 合并两条边界会让人以为「工具也能读工作区外」，那是完全不同的事。
const (
	// maxPreviewPathBytes 是预览路径长度上限：挡住异常超长串。
	maxPreviewPathBytes = 4096
)

// resolvePreview 把预览路径解析为绝对路径，允许落在工作区之外。
//
// 规则：
//   - 相对路径仍按工作区根解析（沿用用户直觉，不会莫名其妙失败）；
//   - 绝对路径（盘符 / UNC / POSIX）原样使用；
//   - `file:///` 前缀先剥掉；
//   - 必须存在且是普通文件（目录不在此接口内）。
//
// 不做符号链接的越界判定：这里本来就是「任意路径只读」，再判越界没有意义，
// 反而会让合法链接打不开。写操作仍走 workspace.resolve。
func (b *Browser) resolvePreview(rawPath string) (string, error) {
	raw := rawPath
	if raw == "" {
		return "", errors.New("path is required")
	}
	if len(raw) > maxPreviewPathBytes {
		return "", fmt.Errorf("path is longer than %d characters", maxPreviewPathBytes)
	}
	// 网络地址不能当本地路径读：不拦的话会被拼到工作目录下，
	// 得到 `D:\...\https:\host\path` 这种怪路径，报错也看不懂。
	// 外部图片由前端直接渲染，本不需要经过这里。
	if isRemoteURL(raw) {
		return "", fmt.Errorf("「%s」是网络地址，不需要本地预览", raw)
	}
	raw = stripFileURI(raw)

	candidate := raw
	if !filepath.IsAbs(candidate) {
		root := b.workspace.root
		if root == "" {
			return "", errors.New("preview path is relative but the workspace is not configured")
		}
		candidate = filepath.Join(root, raw)
	}
	return filepath.Clean(candidate), nil
}

// isRemoteURL 判断是否是 http(s) 等网络地址。
//
// data/blob 不走这里：data URL 已经是内容本体，前端直接渲染，
// 不会有人把它传给预览接口。
func isRemoteURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// statPreviewFile 确认路径存在且是普通文件。
func statPreviewFile(abs, rawPath string) (os.FileInfo, error) {
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			// 文案直达界面：说清是哪条路径找不到，而不是「no such file or directory」。
			return nil, fmt.Errorf("找不到文件「%s」", rawPath)
		}
		if os.IsPermission(err) {
			return nil, fmt.Errorf("没有权限读取「%s」", rawPath)
		}
		return nil, fmt.Errorf("读取「%s」失败：%w", rawPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("「%s」是目录，无法作为文件预览", rawPath)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("「%s」不是普通文件，无法预览", rawPath)
	}
	return info, nil
}

// PreviewPathInfo describes whether a referenced path can be offered in the UI menu.
type PreviewPathInfo struct {
	Version string `json:"version,omitempty"`
	Exists  bool   `json:"exists"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
}

// 同名、同大小文件也可能被替换。纳秒时间戳以字符串传输，避免 JS 舍入。
func previewVersion(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

// InspectPreviewPath checks a referenced file or directory without reading its contents.
func (b *Browser) InspectPreviewPath(rawPath string) (PreviewPathInfo, error) {
	abs, err := b.resolvePreview(rawPath)
	if err != nil {
		return PreviewPathInfo{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return PreviewPathInfo{}, nil
		}
		return PreviewPathInfo{}, fmt.Errorf("检查「%s」失败：%w", rawPath, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return PreviewPathInfo{}, nil
	}
	return PreviewPathInfo{Exists: true, IsDir: info.IsDir(), Size: info.Size(), Version: previewVersion(info)}, nil
}

// ResolveAccessiblePreviewPath validates and returns an existing file or directory.
func (b *Browser) ResolveAccessiblePreviewPath(rawPath string) (string, bool, error) {
	info, err := b.InspectPreviewPath(rawPath)
	if err != nil {
		return "", false, err
	}
	if !info.Exists {
		return "", false, fmt.Errorf("找不到文件或目录「%s」", rawPath)
	}
	abs, err := b.resolvePreview(rawPath)
	return abs, info.IsDir, err
}

// displayPathOf 给预览结果一个展示用路径。
//
// 工作区内的文件用相对路径（短、可读）；工作区外的用绝对路径——
// 否则界面显示一个相对路径，用户根本不知道它指的是哪。
func (b *Browser) displayPathOf(abs string) string {
	root, err := filepath.Abs(b.workspace.root)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	if rel, relErr := filepath.Rel(root, abs); relErr == nil && !strings.HasPrefix(rel, "..") {
		if rel == "." {
			return "."
		}
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(abs)
}
