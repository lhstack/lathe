package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const disabledMarker = ".lathe-disabled"

// SetEnabled changes a package's switch without rewriting SKILL.md or its assets.
func SetEnabled(dataDir, workDir, scope, name string, enabled bool) error {
	dir, err := ScopeDir(dataDir, workDir, scope)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("技能名不能为空")
	}
	items, errs := loadDir(dir, scope)
	var packageDir string
	for _, item := range items {
		if item.Name != name {
			continue
		}
		if packageDir != "" {
			return fmt.Errorf("有多个同名技能「%s」，请先检查目录", name)
		}
		packageDir = filepath.Base(filepath.Dir(item.Path))
	}
	if packageDir == "" {
		if err := errors.Join(errs...); err != nil {
			return err
		}
		return fmt.Errorf("当前作用域没有名为「%s」的技能", name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("打开技能目录失败：%w", err)
	}
	defer root.Close()
	marker := filepath.Join(packageDir, disabledMarker)
	if err := setDisabledMarker(root, marker, !enabled); err != nil {
		return fmt.Errorf("更新技能「%s」的开关状态失败：%w", name, err)
	}
	return nil
}

func setDisabledMarker(root *os.Root, marker string, disabled bool) error {
	entry, err := root.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		if !disabled {
			return nil
		}
		file, err := root.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		return file.Close()
	}
	if err != nil {
		return err
	}
	if !entry.Mode().IsRegular() {
		return fmt.Errorf("状态标记 %s 不是普通文件，请检查技能目录", marker)
	}
	if disabled {
		return nil
	}
	return root.Remove(marker)
}
