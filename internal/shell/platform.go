package shell

import "runtime"

// Platform 是 shell 目录所面向的操作系统族。
//
// 单独定义而不直接用 runtime.GOOS：目录/解析/调用三条逻辑都要按
// 「Windows 还是 Unix」分叉，而 GOOS 有十几个取值，直接比较字符串
// 会让调用点散落同一段判断。
type Platform int

const (
	// PlatformWindows 是 Windows。
	PlatformWindows Platform = iota
	// PlatformUnix 涵盖 macOS 与 Linux：两者的 shell 处理完全一致。
	PlatformUnix
)

// CurrentPlatform 返回当前运行平台的族。
func CurrentPlatform() Platform {
	if runtime.GOOS == "windows" {
		return PlatformWindows
	}
	return PlatformUnix
}

// 这些变量保留成 var 而不是直接调 runtime：
// 测试需要在不改 GOOS 的前提下切换平台分支。
var currentGOOS = func() string { return runtime.GOOS }

// IsWindows 报告当前是否运行在 Windows 上。
func IsWindows() bool { return currentGOOS() == "windows" }

// IsDarwin 报告当前是否运行在 macOS 上。
func IsDarwin() bool { return currentGOOS() == "darwin" }
