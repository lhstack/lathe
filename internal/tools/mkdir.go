package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// invalidDirNameChars 是 Windows 文件名禁止的字符集合。
//
// 校验放在这里而不是交给 os.Mkdir：不同平台报错时机不同，
// 提前拦掉能给出稳定的中文提示，避免把系统错误原文抛给用户。
const invalidDirNameChars = `/\:*?"<>|`

// CreateDirectory 在 parentPath 下新建名为 name 的子目录，返回新目录的绝对路径。
//
// 与 BrowseDirectories 一样刻意不受工作区沙箱限制：用户正在挑的是一个
// 尚未成为工作区的目录。这里只创建目录，不写任何文件内容。
//
// 它的错误会直接进目录选择器的弹窗提示，所以校验类错误写成可读中文，
// 不带 tools: 前缀（那是给模型与日志看的内部诊断）。
func CreateDirectory(parentPath, name string) (string, error) {
	parent := strings.TrimSpace(parentPath)
	if parent == "" {
		return "", fmt.Errorf("父目录不能为空")
	}
	name = strings.TrimSpace(name)
	if err := validateDirName(name); err != nil {
		return "", err
	}

	abs, err := filepath.Abs(parent)
	if err != nil {
		return "", fmt.Errorf("tools: resolve %q: %w", parent, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("父目录%s不存在", quoteDirPath(abs))
		}
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s 不是目录", quoteDirPath(abs))
	}

	target := filepath.Join(abs, name)
	// 已存在的目录不当作成功：调用方要的是「新建」，静默复用会让用户以为创建了新的。
	if _, err := os.Stat(target); err == nil {
		return "", fmt.Errorf("目录「%s」已存在", name)
	} else if !os.IsNotExist(err) {
		return "", err
	}

	if err := os.Mkdir(target, 0o755); err != nil {
		return "", fmt.Errorf("创建目录「%s」失败: %w", name, err)
	}
	return target, nil
}

// validateDirName 校验目录名是否可用。
func validateDirName(name string) error {
	if name == "" {
		return fmt.Errorf("目录名不能为空")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("目录名不能是「%s」", name)
	}
	if strings.ContainsAny(name, invalidDirNameChars) {
		return fmt.Errorf("目录名不能包含 / \\ : * ? \" < > | 中的任何一个")
	}
	// 尾随空格与点在 Windows 上会被系统悄悄截掉，两边看到的目录名会不一致。
	if strings.TrimRight(name, " .") != name {
		return fmt.Errorf("目录名不能以空格或点结尾")
	}
	return nil
}

// quoteDirPath 把路径包成中文引号；空串渲染为「空值」，避免出现空的「」。
func quoteDirPath(path string) string {
	if path == "" {
		return "「空值」"
	}
	return "「" + path + "」"
}
