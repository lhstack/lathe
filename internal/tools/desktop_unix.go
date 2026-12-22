//go:build !windows

package tools

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DesktopDirectory 优先使用 Linux 用户配置的桌面（可能已本地化或移到其他盘）。
func DesktopDirectory() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法确定用户主目录，请手动选择目录")
	}
	fallback := filepath.Join(home, "Desktop")
	if runtime.GOOS != "linux" {
		return fallback, nil
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return "", errors.New("无法确定用户配置目录，请手动选择目录")
	}
	file, err := os.Open(filepath.Join(config, "user-dirs.dirs"))
	if os.IsNotExist(err) {
		return fallback, nil
	}
	if err != nil {
		return "", errors.New("无法读取桌面目录配置，请检查访问权限")
	}
	defer file.Close()

	// 只解析 XDG 的绝对路径或 $HOME 前缀，不执行配置中的 shell 代码。
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, raw, ok := strings.Cut(scanner.Text(), "=")
		if !ok || strings.TrimSpace(key) != "XDG_DESKTOP_DIR" {
			continue
		}
		dir := strings.Trim(strings.TrimSpace(raw), `"`)
		if dir == "$HOME" || strings.HasPrefix(dir, "$HOME/") {
			dir = home + strings.TrimPrefix(dir, "$HOME")
		}
		if !filepath.IsAbs(dir) {
			return "", errors.New("桌面目录配置无效，请手动选择目录")
		}
		dir = filepath.Clean(dir)
		if dir == filepath.Clean(home) {
			return "", errors.New("当前用户未启用桌面目录")
		}
		return dir, nil
	}
	if scanner.Err() != nil {
		return "", errors.New("无法读取桌面目录配置，请手动选择目录")
	}
	return fallback, nil
}
