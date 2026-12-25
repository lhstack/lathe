package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"lathe/internal/agent"
	"lathe/internal/skills"
	"lathe/internal/store"
)

// Only local system tools are configurable here. MCP and provider-native tools
// have separate authorization and must never be enabled via this list.
var systemToolNames = []string{
	"read", "write", "edit", "glob", "grep", "bash", "todo_write", "ask_user",
	"run_command_background", "stop_background_task",
	"list_subagents", "run_subagent", "stop_subagent_task", skills.ToolName,
}

var managementToolNames = []string{
	toolMCPList, toolMCPSave, toolMCPImport, toolMCPDelete,
	toolSkillList, toolSkillSave, toolSkillImport, toolSkillDelete,
}

var configurableTools = slices.Concat(systemToolNames, managementToolNames)

// 只在新建时写入。旧会话没有偏好记录时仍使用原来的默认值。
func newSessionPreferences() store.SessionPreferences {
	disabled := slices.DeleteFunc(slices.Clone(managementToolNames), func(name string) bool { return name == toolSkillList })
	return store.SessionPreferences{SkillsOnDemand: true, DisabledTools: disabled}
}

// 未设置和显式全部开启（[]）语义不同。旧版保存的已下线工具不再参与配置。
func (s *Service) sessionPreferences(ctx context.Context, id string) (store.SessionPreferences, error) {
	p, err := s.store.SessionPreferences(ctx, id)
	if err != nil {
		return p, err
	}
	if p.DisabledTools == nil {
		p.DisabledTools = slices.Clone(managementToolNames)
	} else {
		p.DisabledTools = slices.DeleteFunc(p.DisabledTools, func(name string) bool {
			return !slices.Contains(configurableTools, name)
		})
	}
	return p, nil
}

type RuleStatus struct {
	store.InstructionFile
	Exists bool   `json:"exists"`
	Error  string `json:"error,omitempty"`
}

func (s *Service) SaveSessionPreferences(ctx context.Context, id string, p store.SessionPreferences) error {
	if id == "" {
		return errors.New("请先选择会话")
	}
	work, err := s.effectiveWorkDir(ctx, id)
	if err != nil {
		return err
	}
	old, err := s.store.SessionPreferences(ctx, id)
	if err != nil {
		return err
	}
	if p.PolishModelID != old.PolishModelID {
		if err := s.checkPolishModel(ctx, p.PolishModelID); err != nil {
			return err
		}
	}
	for _, name := range p.DisabledTools {
		if !slices.Contains(configurableTools, name) {
			return fmt.Errorf("未知系统工具：%s", name)
		}
	}
	if len(p.Rules) < 2 || len(p.Rules) > 66 {
		return errors.New("请保留两项默认规则，最多添加 64 个文件")
	}
	builtins, err := s.builtinRulePaths(work)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range p.Rules {
		r := &p.Rules[i]
		key := r.Kind
		switch r.Kind {
		case "global", "project":
			r.Path = ""
		case "custom":
			if !filepath.IsAbs(r.Path) {
				return errors.New("请选择绝对路径的提示词文件")
			}
			r.Path = filepath.Clean(r.Path)
			key = r.Path
			if key == builtins["global"] || key == builtins["project"] {
				return errors.New("此文件已在默认列表中")
			}
			if !slices.ContainsFunc(old.Rules, func(f store.InstructionFile) bool { return f.Kind == "custom" && f.Path == key }) {
				if _, _, err := readRuleFile(r.Path, true); err != nil {
					return fmt.Errorf("检查提示词文件 %s：%w", r.Path, err)
				}
			}
		default:
			return errors.New("不支持的提示词文件类型")
		}
		if seen[key] {
			return errors.New("提示词文件重复，请移除重复项")
		}
		seen[key] = true
	}
	if !seen["global"] || !seen["project"] {
		return errors.New("全局和项目规则不可删除")
	}
	return s.store.SetSessionPreferences(ctx, id, p)
}

func (s *Service) DefaultPolishModel(ctx context.Context) (string, error) {
	return s.store.DefaultPolishModel(ctx)
}
func (s *Service) SaveDefaultPolishModel(ctx context.Context, id string) error {
	if err := s.checkPolishModel(ctx, id); err != nil {
		return err
	}
	return s.store.SetDefaultPolishModel(ctx, id)
}
func (s *Service) checkPolishModel(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := s.store.GetModel(ctx, id)
	if err != nil {
		return fmt.Errorf("润色模型不可用，请重新选择：%w", err)
	}
	return nil
}
func (s *Service) effectivePolishModel(ctx context.Context, p store.SessionPreferences) (string, error) {
	if p.PolishModelID != "" {
		return p.PolishModelID, nil
	}
	return s.store.DefaultPolishModel(ctx)
}

func (s *Service) builtinRulePaths(work string) (map[string]string, error) {
	paths := map[string]string{"global": s.cfg.DataDir, "project": work}
	for kind, dir := range paths {
		if dir == "" {
			continue
		}
		path, err := filepath.Abs(filepath.Join(dir, "AGENTS.md"))
		if err != nil {
			return nil, fmt.Errorf("定位提示词文件失败：%w", err)
		}
		paths[kind] = path
	}
	return paths, nil
}

// Resolve both built-ins at read time so a moved data directory never points to an old copy.
func (s *Service) resolveRules(p store.SessionPreferences, work string) ([]RuleStatus, promptSections, error) {
	builtins, err := s.builtinRulePaths(work)
	if err != nil {
		return nil, nil, err
	}
	rules := p.Rules
	if rules == nil {
		rules = []store.InstructionFile{{Kind: "global", Enabled: true}, {Kind: "project", Enabled: true}}
	}
	var rows []RuleStatus
	var sections promptSections
	used := map[string]bool{}
	for _, file := range rules {
		if path, ok := builtins[file.Kind]; ok {
			file.Path = path
		}
		row := RuleStatus{InstructionFile: file}
		text, exists, err := readRuleFile(file.Path, file.Enabled)
		row.Exists = exists
		if err != nil {
			row.Error = err.Error()
		}
		if text != "" && !used[file.Path] {
			label := "自定义 · " + filepath.Base(file.Path)
			switch file.Kind {
			case "global":
				label = "全局 AGENTS.md"
			case "project":
				label = "项目 AGENTS.md"
			}
			sections = append(sections, PromptSection{Label: label, Path: file.Path, Text: text, Separator: "\n\n"})
			used[file.Path] = true
		}
		rows = append(rows, row)
	}
	return rows, sections, nil
}
func readRuleFile(path string, enabled bool) (string, bool, error) {
	if path == "" {
		return "", false, nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !enabled {
		return "", true, nil
	}
	const limit = 2 << 20
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", true, errors.New("仅支持不超过 2 MiB 的普通 UTF-8 文本文件，不跟随符号链接")
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", true, err
	}
	if !os.SameFile(info, opened) {
		return "", true, errors.New("文件已变更，请重试")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", true, err
	}
	if len(b) > limit || !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return "", true, errors.New("请使用不超过 2 MiB 的 UTF-8 文本文件")
	}
	return strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")), true, nil
}

func enabledSystemTools(all []agent.Tool, p store.SessionPreferences) []agent.Tool {
	return slices.DeleteFunc(all, func(t agent.Tool) bool { return slices.Contains(p.DisabledTools, t.Name) })
}
func skillInstruction(items []skills.Skill, p store.SessionPreferences) string {
	if len(items) == 0 || slices.Contains(p.DisabledTools, skills.ToolName) {
		return ""
	}
	if !p.SkillsOnDemand {
		return "\n\n" + skills.Catalog(items)
	}
	if slices.Contains(p.DisabledTools, toolSkillList) {
		return ""
	}
	return "\n\n分析用户意图，需要技能时先调用 skill_list 查询可用技能，再用 read_skill 读取详细步骤及所需资源。"
}
