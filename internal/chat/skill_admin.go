// 技能包的用例层：列表、保存、删除、批量导入。
//
// 定位参数是工作目录而不是会话：技能目录属于项目（或全局），
// 侧栏按目录进入时没有会话可用。工作目录为空表示只用全局作用域。
package chat

import (
	"context"
	"path/filepath"
	"strings"

	"lathe/internal/skills"
)

// SkillView 是暴露给界面的一个技能包。
//
// Body 是解析后的正文，保留在列表契约中；编辑器通过目录和相对路径另读原文件。
type SkillView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"`
	Scope       string `json:"scope"`
	Directory   string `json:"directory"`
	Path        string `json:"path"`
	Active      bool   `json:"active"`
	extensionState
}

// SkillStatus 是某个工作目录下可见技能与目录位置。
type SkillStatus struct {
	WorkDir string `json:"workDir"`
	// GlobalDir 与 ProjectDir 供界面展示「保存到哪儿」，空串表示该作用域不可用。
	GlobalDir  string      `json:"globalDir"`
	ProjectDir string      `json:"projectDir"`
	Skills     []SkillView `json:"skills"`
	// Errors 是单个技能解析失败的说明，不影响其它技能。
	Errors []string `json:"errors"`
}

// SkillImportResult 是批量导入里单个技能的结果，与 skills.ImportResult 一一对应。
type SkillImportResult struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// Status 是 imported / skipped / failed。
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// SkillStatus 返回某个工作目录下的技能清单。
func (s *Service) SkillStatus(ctx context.Context, workDir string) (SkillStatus, error) {
	policy, err := s.extensionPolicy(ctx, workDir)
	if err != nil {
		return SkillStatus{}, err
	}
	items, errs := skills.LoadConfigured(s.cfg.DataDir, workDir)
	active := make(map[string]string, len(items))
	for _, item := range items {
		if _, ok := active[item.Name]; !ok {
			active[item.Name] = item.Path
		}
	}
	status := SkillStatus{
		WorkDir:    workDir,
		GlobalDir:  skills.GlobalDir(s.cfg.DataDir),
		ProjectDir: skills.ProjectDir(workDir),
		Skills:     make([]SkillView, 0, len(items)),
		Errors:     make([]string, 0, len(errs)),
	}
	for _, item := range items {
		status.Skills = append(status.Skills, SkillView{
			Name:           item.Name,
			Description:    item.Description,
			Body:           item.Body,
			Scope:          item.Scope,
			Directory:      filepath.Base(filepath.Dir(item.Path)),
			Path:           item.Path,
			Active:         active[item.Name] == item.Path,
			extensionState: policy.skill(item),
		})
	}
	for _, skillErr := range errs {
		status.Errors = append(status.Errors, skillErr.Error())
	}
	return status, nil
}

// SaveSkill 写入或更新一个技能包。
func (s *Service) SaveSkill(ctx context.Context, workDir, scope, name, description, body string) error {
	return skills.Save(s.cfg.DataDir, workDir, strings.TrimSpace(scope), name, description, body)
}

// SkillPackage resolves an editor target independently of the skill's logical name.
func (s *Service) SkillPackage(workDir, scope, directory string) skills.PackageFiles {
	return skills.PackageFiles{
		DataDir: s.cfg.DataDir, WorkDir: workDir, Scope: strings.TrimSpace(scope), Directory: directory,
	}
}

// SetSkillEnabled 更新开关；下一轮重新读取技能清单。
func (s *Service) SetSkillEnabled(workDir, scope, name string, enabled bool) error {
	return skills.SetEnabled(s.cfg.DataDir, workDir, strings.TrimSpace(scope), name, enabled)
}

// DeleteSkill 删除一个技能包。
func (s *Service) DeleteSkill(ctx context.Context, workDir, scope, name string) error {
	return skills.Delete(s.cfg.DataDir, workDir, strings.TrimSpace(scope), name)
}

// ImportSkills 把来源目录下的一整批技能复制进指定作用域。
//
// 重名一律跳过、不覆盖：覆盖一个已在用的技能是破坏性的，
// 要改请显式打开编辑保存。结果逐条返回给界面展示。
func (s *Service) ImportSkills(ctx context.Context, workDir, scope, sourceDir string) ([]SkillImportResult, error) {
	items, err := skills.Import(s.cfg.DataDir, workDir, strings.TrimSpace(scope), sourceDir)
	if err != nil {
		return nil, err
	}
	out := make([]SkillImportResult, 0, len(items))
	for _, item := range items {
		out = append(out, SkillImportResult{
			Name:   item.Name,
			Source: item.Source,
			Status: item.Status,
			Reason: item.Reason,
		})
	}
	return out, nil
}
