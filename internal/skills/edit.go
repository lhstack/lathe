// 技能包的写入与删除：把界面上的一次保存变成一个 SKILL.md。
//
// 只操作本项目自己的技能目录（全局 <dataDir>/skills、项目 <workDir>/.lathe/skills），
// 目录名来自用户输入，因此每一步都先校验名字，拒绝任何路径分隔符与点前缀：
// 这是唯一能阻止「保存一个技能」变成「在任意位置写文件」的地方。
package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"lathe/internal/fileops"
)

// maxNameRunes 限制技能目录名长度。
const maxNameRunes = 64

// ScopeDir 返回某个作用域下的技能根目录。
func ScopeDir(dataDir, workDir, scope string) (string, error) {
	switch scope {
	case ScopeGlobal:
		return GlobalDir(dataDir), nil
	case ScopeProject:
		dir := ProjectDir(workDir)
		if dir == "" {
			return "", errors.New("这个会话没有工作目录，无法保存项目级技能")
		}
		return dir, nil
	default:
		return "", fmt.Errorf("未知的技能作用域「%s」", scope)
	}
}

// validateName 校验技能名能否安全地当作目录名。
//
// 只允许汉字、小写字母、数字、连字符与下划线：技能名同时是 read_skill 的调用参数，
// 出现空格或路径分隔符既难调用也可能越出技能目录。
func validateName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", errors.New("技能名不能为空")
	}
	if len([]rune(trimmed)) > maxNameRunes {
		return "", fmt.Errorf("技能名过长，最多 %d 个字符", maxNameRunes)
	}
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) || unicode.IsLower(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			continue
		}
		return "", fmt.Errorf("技能名只能用汉字、小写字母、数字、连字符与下划线，不接受「%c」", r)
	}
	return trimmed, nil
}

// Save 写入或更新一个技能包。
//
// 正文整体重写成规范形状：frontmatter 只有 name 与 description 两个字段，
// 这样界面存下去的每个技能都能被同一个解析器读回来。
func Save(dataDir, workDir, scope, name, description, body string) error {
	dir, err := ScopeDir(dataDir, workDir, scope)
	if err != nil {
		return err
	}
	name, err = validateName(name)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("技能正文不能为空：空技能不会有任何效果")
	}

	target, err := skillTarget(dir, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("创建技能目录 %s 失败：%w", target, err)
	}

	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + yamlString(name) + "\n")
	if desc := strings.TrimSpace(strings.ReplaceAll(description, "\r\n", "\n")); desc != "" {
		writeDescription(&b, desc)
	}
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(body))
	b.WriteString("\n")

	path := filepath.Join(target, FileName)
	if err := fileops.Replace(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("写入技能 %s 失败：%w", path, err)
	}
	return nil
}

// JSON 双引号字符串也是 YAML 标量。避免注释、null 和引号改变原始单行值。
func yamlString(s string) string {
	quoted, _ := json.Marshal(s)
	return string(quoted)
}

func writeDescription(b *strings.Builder, description string) {
	if !strings.Contains(description, "\n") {
		b.WriteString("description: " + yamlString(description) + "\n")
		return
	}
	b.WriteString("description: |-\n")
	for _, line := range strings.Split(description, "\n") {
		b.WriteString("  ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
}

// Delete 删除一个技能包目录。
//
// 只删含 SKILL.md 的目录：技能目录下面完全可能同时放着脚本与参考资料，
// 但若目标目录里没有 SKILL.md，说明名字指向的不是一个技能，此时拒绝删除，
// 而不是把用户放在同名目录里的其它内容一并删掉。
func Delete(dataDir, workDir, scope, name string) error {
	dir, err := ScopeDir(dataDir, workDir, scope)
	if err != nil {
		return err
	}
	name, err = validateName(name)
	if err != nil {
		return err
	}

	target, err := skillTarget(dir, name)
	if err != nil {
		return err
	}
	path := filepath.Join(target, FileName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s 不是技能目录：里面没有 %s", target, FileName)
	} else if err != nil {
		return fmt.Errorf("读取技能 %s 失败：%w", path, err)
	}
	if err := os.RemoveAll(target); err != nil {
		return fmt.Errorf("删除技能目录 %s 失败：%w", target, err)
	}
	return nil
}

// skillTarget 从当前作用域重新解析逻辑名。不接受前端路径，也不把逻辑名当成已有目录的身份。
func skillTarget(dir, name string) (string, error) {
	items, errs := loadDir(dir, "")
	if err := errors.Join(errs...); err != nil {
		return "", err
	}
	var target string
	for _, item := range items {
		if item.Name != name {
			continue
		}
		if target != "" {
			return "", fmt.Errorf("有多个同名技能 %s，请先检查目录", name)
		}
		target = filepath.Dir(item.Path)
	}
	if target != "" {
		return target, nil
	}
	target = filepath.Join(dir, name)
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("目录 %s 已存在且不是此技能，拒绝覆盖或删除", target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return target, nil
}
