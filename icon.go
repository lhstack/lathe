// 应用图标与展示名。
//
// 图标用 .ico 内嵌：Windows 托盘的 Shell_NotifyIcon 只认图标文件路径或句柄，
// 把 ico 字节交给 systray 后它会自己落一个临时文件再加载。
//
// 这份 ico 由 build/winres/main.go 生成，与给链接器用的
// rsrc_windows_amd64.syso 同源，因此窗口图标、exe 图标、托盘图标始终一致。
// 改图标只需重跑 `go run build/winres/main.go`，不要手工编辑二进制。
package main

import (
	_ "embed"

	"lathe/internal/config"
)

//go:embed build/windows/icon.ico
var appIconBytes []byte

// appDisplayName 是托盘提示与窗口标题共用的展示名。
const appDisplayName = config.AppName
