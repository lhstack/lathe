// Package fileops 提供同目录暂存、完整发布文件的操作。
package fileops

import (
	"fmt"
	"os"
	"path/filepath"
)

func WriteNew(path string, content []byte, mode os.FileMode) error {
	return publish(path, content, mode, RenameNew)
}

func Replace(path string, content []byte, mode os.FileMode) error {
	return publish(path, content, mode, os.Rename)
}

// 只清理本次创建的临时文件，绝不在失败时删除最终路径。
func publish(path string, content []byte, mode os.FileMode, commit func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".lathe-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(content)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("写入暂存文件失败：%w", err)
	}
	return commit(tmp, path)
}
