package shell

import "runtime"

// Platform 是 shell 目录所面向的操作系统族。
type Platform int

const (
	// PlatformWindows 是 Windows。
	PlatformWindows Platform = iota
	// PlatformUnix 是 macOS 之外的 Unix 平台。
	PlatformUnix
	// PlatformDarwin 是 macOS（与其他 Unix 共用 shell 优先级）。
	PlatformDarwin
)

// CurrentPlatform 返回当前运行平台的族。
func CurrentPlatform() Platform {
	switch currentGOOS() {
	case "windows":
		return PlatformWindows
	case "darwin":
		return PlatformDarwin
	default:
		return PlatformUnix
	}
}

// 这些变量保留成 var 而不是直接调 runtime：
// 测试需要在不改 GOOS 的前提下切换平台分支。
var currentGOOS = func() string { return runtime.GOOS }

// IsWindows 报告当前是否运行在 Windows 上。
func IsWindows() bool { return currentGOOS() == "windows" }

// IsDarwin 报告当前是否运行在 macOS 上。
func IsDarwin() bool { return currentGOOS() == "darwin" }
