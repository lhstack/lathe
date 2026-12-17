//go:build !windows

package clipboard

// 其他平台使用 WebView 提供的剪贴板文件和内嵌图。
func readBitmap() ([]byte, error) { return nil, nil }
