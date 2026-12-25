//go:build web || (!windows && (!darwin || !cgo))

package clipboard

import "errors"

func CopyFile(string) error {
	return errors.New("当前环境不支持复制文件到系统剪贴板")
}
