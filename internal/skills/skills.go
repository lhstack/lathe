// Package skills 负责加载 SKILL.md 技能包，并把它们暴露成 read_skill 工具。
//
// 技能不是一次性全部塞进指令：那样会让每轮对话都背上全部技能正文。
// 这里只把「名字 + 一句话描述」放进系统指令，模型判断需要时再调 read_skill
// 读取完整步骤，等价于按需翻阅手册。
//
// 目录约定（本项目自己的目录，不读取 ~/.claude 或 ~/.codex）：
//   - 全局：<dataDir>/skills/<name>/SKILL.md
//   - 项目：<workDir>/.lathe/skills/<name>/SKILL.md
//
// 同名技能以项目为准：项目规则总是比全局默认更贴近当前代码。
package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileName 是技能入口文件名。
const FileName = "SKILL.md"

// maxBodyRunes 限制技能正文注入长度，避免单个技能吃掉上下文。
const maxBodyRunes = 24 * 1024

// Skill 是一个已加载的技能包。
type Skill struct {
	// Name 是技能标识，来自 frontmatter 或目录名。
	Name string
	// Description 是一句话说明，供模型判断是否需要使用。
	Description string
	// Body 是去掉 frontmatter 后的正文。
	Body string
	// Path 是 SKILL.md 的绝对路径，用于诊断。
	Path string
	// Scope 是 global 或 project。
	Scope       string
	Disabled    bool
	SwitchError bool // 状态无法读取时，项目覆盖也不能强制启用。
}

// Scope 取值。
const (
	ScopeGlobal  = "global"
	ScopeProject = "project"
)

// GlobalDir 返回全局技能目录。
func GlobalDir(dataDir string) string {
	return filepath.Join(dataDir, "skills")
}

// ProjectDir 返回某个工作目录下的项目技能目录。
func ProjectDir(workDir string) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	return filepath.Join(workDir, ".lathe", "skills")
}

// Load 返回会话可用的技能。同名的已启用技能以项目为准。
func Load(dataDir, workDir string) ([]Skill, []error) {
	items, errs := LoadConfigured(dataDir, workDir)
	return Active(items), errs
}

// Active 先决定同名来源，再应用开关，停用项目技能不会意外回落到全局。
func Active(items []Skill) []Skill {
	var out []Skill
	seen := make(map[string]bool)
	for _, item := range items {
		if seen[item.Name] {
			continue
		}
		seen[item.Name] = true
		if item.Disabled || item.SwitchError {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LoadConfigured 列出两个作用域的技能，包括停用和被遮蔽的条目。
func LoadConfigured(dataDir, workDir string) ([]Skill, []error) {
	project, projectErrs := loadDir(ProjectDir(workDir), ScopeProject)
	global, globalErrs := loadDir(GlobalDir(dataDir), ScopeGlobal)
	return append(project, global...), append(projectErrs, globalErrs...)
}

// loadDir 读取一个作用域的技能；单个技能读取失败不影响其它技能。
func loadDir(dir, scope string) ([]Skill, []error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []error{fmt.Errorf("读取技能目录 %s 失败：%w", dir, err)}
	}

	var out []Skill
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), FileName)
		skill, err := parseFile(path, entry.Name(), scope)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if skill == nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, entry.Name(), disabledMarker)); err == nil {
			skill.Disabled = true
		} else if !errors.Is(err, os.ErrNotExist) {
			skill.Disabled = true // 无法读取状态时不假定已启用。
			skill.SwitchError = true
			errs = append(errs, fmt.Errorf("读取技能「%s」的开关状态失败：%w", skill.Name, err))
		}
		out = append(out, *skill)
	}
	return out, errs
}

// parseFile 解析一个 SKILL.md；文件不存在返回 nil。
func parseFile(path, dirName, scope string) (*Skill, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取技能 %s 失败：%w", path, err)
	}

	name, description, body := splitFrontMatter(string(raw))
	if strings.TrimSpace(name) == "" {
		name = dirName
	}
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	return &Skill{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		Body:        strings.TrimSpace(body),
		Path:        path,
		Scope:       scope,
	}, nil
}

// splitFrontMatter 拆出 frontmatter 里的 name/description 与正文。
//
// frontmatter 使用 YAML 语法，支持 block scalar（例如 description: |）。
// 未闭合的 frontmatter 仍按整篇正文处理，避免因为格式错误静默丢失内容。
func splitFrontMatter(raw string) (name, description, body string) {
	text := strings.TrimPrefix(strings.ReplaceAll(raw, "\r\n", "\n"), "\ufeff")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", text
	}

	end := -1
	for i := 1; i < len(lines); i++ {
		// 块标量内缩进的 --- 是描述的一部分，不是 frontmatter 结束符。
		if strings.TrimRight(lines[i], " \t") == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", text
	}

	var frontMatter struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	front := strings.Join(lines[1:end], "\n")
	if err := yaml.Unmarshal([]byte(front), &frontMatter); err == nil {
		return frontMatter.Name, frontMatter.Description, strings.Join(lines[end+1:], "\n")
	}

	// 兼容历史上只按 key: value 读取的简单格式。格式不完整时仍保留
	// frontmatter 边界和正文，不因为元数据解析失败而丢掉技能正文。
	for _, line := range lines[1:end] {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(strings.ToLower(key)) {
		case "name":
			name = unquote(value)
		case "description":
			description = unquote(value)
		}
	}
	return name, description, strings.Join(lines[end+1:], "\n")
}

// unquote 去掉值两端的引号。
func unquote(raw string) string {
	value := strings.TrimSpace(raw)
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') ||
			(value[0] == '\'' && value[len(value)-1] == '\'') {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// Find 按名字精确查找技能。
func Find(items []Skill, name string) (Skill, bool) {
	for _, item := range items {
		if item.Name == name {
			return item, true
		}
	}
	return Skill{}, false
}

// Catalog 生成注入系统指令的技能清单。
//
// 只列名字、描述与来源作用域：正文交给 read_skill 按需读取。
func Catalog(items []Skill) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("可用技能（需要时调用 read_skill 读取完整步骤）：\n")
	for _, item := range items {
		scope := "项目"
		if item.Scope == ScopeGlobal {
			scope = "全局"
		}
		desc := item.Description
		if desc == "" {
			desc = "（无描述）"
		}
		fmt.Fprintf(&b, "- %s：%s（%s）\n", item.Name, desc, scope)
	}
	return b.String()
}
