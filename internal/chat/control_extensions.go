package chat

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"lathe/internal/generation"
	"lathe/internal/mcps"
	"lathe/internal/store"
)

func (t *controlDispatch) adminGeneration(ctx context.Context, a controlArgs) (any, error) {
	s := t.service
	view, err := s.GenerationSettings(ctx, "")
	if err != nil {
		return nil, err
	}
	switch a.Domain {
	case "generation":
		switch a.Action {
		case "get":
			return map[string]any{"selected": view.Global, "effective": view.Effective, "issues": view.Issues}, nil
		case "update":
			selected := view.Global
			if err = a.readData(&selected); err != nil {
				return nil, err
			}
			return nil, s.SaveGenerationSelection(ctx, "", selected)
		}
	case "generation_providers":
		if a.Action == "list" {
			return view.Providers, nil
		}
		if a.Action == "delete" {
			return nil, s.DeleteGenerationEntry(ctx, a.ID, true)
		}
		if a.Action == "create" && a.ID == "" {
			return nil, t.saveControlGenerationProvider(ctx, a, GenerationProviderView{})
		}
		if a.Action != "get" && a.Action != "update" {
			return nil, errControlAction
		}
		for _, p := range view.Providers {
			if p.ID != a.ID {
				continue
			}
			if a.Action == "get" {
				return p, nil
			}
			return nil, t.saveControlGenerationProvider(ctx, a, p)
		}
		return nil, errors.New("生成供应商不存在")
	case "generation_models":
		if a.Action == "list" {
			return controlPage(view.Models, a), nil
		}
		if a.Action == "delete" {
			return nil, s.DeleteGenerationEntry(ctx, a.ID, false)
		}
		var m generation.Model
		if a.Action != "create" {
			for _, item := range view.Models {
				if item.ID == a.ID {
					m = item
					break
				}
			}
			if m.ID == "" {
				return nil, errors.New("生成模型不存在")
			}
			if a.Action == "get" {
				return m, nil
			}
		}
		if a.Action == "update" || a.Action == "create" {
			if err = a.readData(&m); err != nil {
				return nil, err
			}
			if err = a.checkID(m.ID); err != nil {
				return nil, err
			}
			if m.ProviderID == "" {
				return nil, errors.New("请指定生成供应商")
			}
			return nil, s.SaveGenerationModel(ctx, m)
		}
	}
	return nil, errControlAction
}

func (t *controlDispatch) saveControlGenerationProvider(ctx context.Context, a controlArgs, old GenerationProviderView) error {
	d := struct {
		Name, BaseURL string
		ReplaceKey    bool
	}{Name: old.Name, BaseURL: old.BaseURL}
	if err := a.readData(&d); err != nil {
		return err
	}
	p := generation.Provider{Name: strings.TrimSpace(d.Name), BaseURL: strings.TrimRight(strings.TrimSpace(d.BaseURL), "/")}
	if err := p.Validate(); err != nil {
		return err
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return err
	}
	// 只在原地址保留原密钥。HTTP 回环服务可不使用密钥。
	needsKey := u.Scheme == "https" && !old.HasAPIKey || old.HasAPIKey && p.BaseURL != old.BaseURL
	if d.ReplaceKey || needsKey {
		p.Key, err = t.progress.requestProviderKey(ctx, store.Provider{Name: p.Name, BaseURL: p.BaseURL, Protocol: "生成式"})
		if err != nil {
			return err
		}
	}
	return t.service.SaveGenerationProvider(ctx, old.ID, p.Name, p.BaseURL, p.Key, false)
}

func (s *Service) adminExtension(ctx context.Context, a controlArgs) (any, error) {
	if a.Scope == "" && a.WorkDir == "" {
		a.Scope = "global"
	}
	if a.Scope != "global" && a.Scope != "project" || (a.Scope == "project") != (a.WorkDir != "") {
		return nil, errors.New("全局范围请留空目录，项目范围需指定工作目录")
	}
	if a.WorkDir != "" {
		dir, err := s.createWorkDirSnapshot(ctx, a.WorkDir)
		if err != nil {
			return nil, err
		}
		a.WorkDir = dir
	}
	if a.Action != "list" && a.Action != "save" && a.ID == "" {
		return nil, errors.New("请指定目标名称 id")
	}
	if a.Domain == "skills" {
		switch a.Action {
		case "list", "get":
			v, err := s.SkillStatus(ctx, a.WorkDir)
			if err != nil {
				return nil, err
			}
			items := []SkillView{}
			for _, item := range v.Skills {
				if item.Scope != a.Scope {
					continue
				}
				if a.Action == "get" && item.Name == a.ID {
					return item, nil
				}
				item.Body = ""
				items = append(items, item)
			}
			if a.Action == "get" {
				return nil, errors.New("技能不存在")
			}
			return map[string]any{"items": items, "errors": v.Errors}, nil
		case "save":
			var d struct{ Name, Description, Body string }
			if err := a.readData(&d); err != nil {
				return nil, err
			}
			if a.ID != "" && a.ID != d.Name {
				return nil, errControlAction
			}
			return nil, s.SaveSkill(ctx, a.WorkDir, a.Scope, d.Name, d.Description, d.Body)
		case "delete":
			return nil, s.DeleteSkill(ctx, a.WorkDir, a.Scope, a.ID)
		case "enable", "disable":
			return nil, s.SetSkillEnabled(a.WorkDir, a.Scope, a.ID, a.Action == "enable")
		}
		return nil, errControlAction
	}
	switch a.Action {
	case "list", "get":
		policy, err := s.extensionPolicy(ctx, a.WorkDir)
		if err != nil {
			return nil, err
		}
		configs, errs := mcps.Load(s.cfg.DataDir, a.WorkDir)
		if len(errs) > 0 {
			return nil, fmt.Errorf("读取 MCP 配置失败：%w", errors.Join(errs...))
		}
		items := []MCPServerView{}
		for _, item := range configs {
			view := mcpServerView(item, policy.server(item).Enabled, policy)
			if view.Scope != a.Scope {
				continue
			}
			if view.Name == a.ID && a.Action == "get" {
				return view, nil
			}
			items = append(items, view)
		}
		if a.Action == "get" {
			return nil, errors.New("MCP 不存在")
		}
		return items, nil
	case "save":
		var d struct {
			Name, Transport, Command, URL string
			Args                          []string
		}
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if a.ID != "" && a.ID != d.Name {
			return nil, errControlAction
		}
		return nil, s.SaveMCPServer(ctx, a.WorkDir, mcps.ServerConfig{Name: d.Name, Transport: d.Transport, Command: d.Command, URL: d.URL, Args: d.Args}, a.Scope)
	case "delete":
		return nil, s.DeleteMCPServer(ctx, a.WorkDir, a.ID, a.Scope)
	case "enable", "disable":
		return nil, s.SetMCPServerEnabled(a.WorkDir, a.Scope, a.ID, a.Action == "enable")
	}
	return nil, errControlAction
}
