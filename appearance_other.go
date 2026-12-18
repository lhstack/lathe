//go:build !windows && (!darwin || !cgo)

package main

import "context"

// 其他桌面平台的标题栏主题由系统/宿主管理，此入口保持无操作。
func setNativeAppearance(context.Context, string) {}
