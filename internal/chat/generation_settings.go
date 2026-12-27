package chat

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"lathe/internal/generation"
	"lathe/internal/store"
)

type GenerationProviderView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	BaseURL   string   `json:"baseURL"`
	HasAPIKey bool     `json:"hasAPIKey"`
	Protocols []string `json:"protocols"`
	ListAPIs  []string `json:"listAPIs"`
}
type GenerationView struct {
	Providers []GenerationProviderView `json:"providers"`
	Models    []generation.Model       `json:"models"`
	Presets   []generation.Model       `json:"presets"`
	Limits    []generation.Model       `json:"limits"`
	Global    map[string]string        `json:"global"`
	Local     map[string]string        `json:"local"`
	Effective map[string]string        `json:"effective"`
	Issues    map[string]string        `json:"issues"`
}

func (s *Service) GenerationSettings(ctx context.Context, session string) (GenerationView, error) {
	if session != "" {
		if _, err := s.store.GetSession(ctx, session); err != nil {
			return GenerationView{}, err
		}
	}
	state, err := s.store.GenerationState(ctx, session, true)
	if err != nil {
		return GenerationView{}, err
	}
	v := GenerationView{Providers: []GenerationProviderView{}, Models: []generation.Model{}, Presets: []generation.Model{}, Limits: generation.Presets(), Global: state.Global, Local: state.Local, Effective: map[string]string{}, Issues: map[string]string{}}
	for _, p := range state.Providers {
		v.Providers = append(v.Providers, GenerationProviderView{ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, HasAPIKey: p.Key != "", Protocols: p.Protocols(), ListAPIs: p.ListAPIs()})
	}
	for _, m := range state.Models {
		if m.ProviderID == "" {
			v.Presets = append(v.Presets, m)
		} else {
			v.Models = append(v.Models, m)
		}
	}
	for _, kind := range generation.Kinds {
		_, m, err := resolveGeneration(state, kind)
		if err != nil {
			v.Issues[kind] = err.Error()
		} else if m.ID != "" {
			v.Effective[kind] = m.ID
		}
	}
	return v, nil
}

func resolveGeneration(state store.GenerationState, kind string) (generation.Provider, generation.Model, error) {
	id, ok := state.Local[kind]
	if !ok {
		id = state.Global[kind]
	}
	if id == "" {
		return generation.Provider{}, generation.Model{}, nil
	}
	for _, m := range state.Models {
		if m.ID != id || m.Kind != kind || m.ProviderID == "" {
			continue
		}
		if err := m.Validate(); err != nil {
			return generation.Provider{}, generation.Model{}, err
		}
		for _, p := range state.Providers {
			if p.ID == m.ProviderID {
				if err := p.Validate(); err != nil {
					return generation.Provider{}, generation.Model{}, err
				}
				if err := p.CheckModel(m); err != nil {
					return generation.Provider{}, generation.Model{}, err
				}
				u, err := url.Parse(p.BaseURL)
				if err != nil {
					return generation.Provider{}, generation.Model{}, err
				}
				if p.Key == "" && u.Scheme == "https" {
					return generation.Provider{}, generation.Model{}, fmt.Errorf("请为生成供应商「%s」填写 API Key", p.Name)
				}
				return p, m, nil
			}
		}
	}
	return generation.Provider{}, generation.Model{}, errors.New("生成模型已失效，请重新选择或关闭该类别")
}

func (s *Service) SaveGenerationProvider(ctx context.Context, id, name, baseURL, key string, clear bool) error {
	p := generation.Provider{ID: id, Name: strings.TrimSpace(name), BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), Key: strings.TrimSpace(key)}
	if clear && p.Key != "" {
		return errors.New("不能同时清除和修改密钥")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	return s.store.SaveGenerationProvider(ctx, p, clear)
}
func (s *Service) SaveGenerationModel(ctx context.Context, m generation.Model) error {
	m.Label = strings.TrimSpace(m.Label)
	m.Name = strings.TrimSpace(m.Name)
	m.Aliases = strings.TrimSpace(strings.ReplaceAll(m.Aliases, "，", ","))
	if err := m.Validate(); err != nil {
		return err
	}
	if m.ProviderID != "" {
		p, err := s.store.GenerationProvider(ctx, m.ProviderID)
		if err != nil {
			return fmt.Errorf("读取生成供应商失败：%w", err)
		}
		if err = p.CheckModel(m); err != nil {
			return err
		}
	}
	if err := s.store.SaveGenerationModel(ctx, m); err != nil {
		return fmt.Errorf("保存失败，请确认供应商存在、模型 ID 不重复且未变更：%w", err)
	}
	return nil
}
func (s *Service) DeleteGenerationEntry(ctx context.Context, id string, provider bool) error {
	if !provider && strings.HasPrefix(id, "builtin:") {
		return s.DeleteGenerationPresets(ctx, []string{id})
	}
	return s.store.DeleteGenerationEntry(ctx, id, provider)
}
func (s *Service) SaveGenerationSelection(ctx context.Context, session string, selected map[string]string) error {
	if selected == nil {
		return errors.New("缺少生成设置")
	}
	for kind := range selected {
		if !slices.Contains(generation.Kinds, kind) {
			return errors.New("未知生成类型")
		}
	}
	return s.store.SaveGenerationSelection(ctx, session, selected)
}

func (s *Service) DeleteGenerationPresets(ctx context.Context, ids []string) error {
	return s.store.DeleteGenerationPresets(ctx, ids)
}

func (s *Service) RestoreGenerationPresets(ctx context.Context) error {
	return s.store.RestoreGenerationPresets(ctx)
}

type GenerationDiscovery struct {
	Total   int               `json:"total"`
	Matches []generation.Pick `json:"matches"`
}

func (s *Service) ProbeGenerationModels(ctx context.Context, providerID, baseURL, api string) (GenerationDiscovery, error) {
	var result GenerationDiscovery
	p, err := s.store.GenerationProvider(ctx, providerID)
	if err != nil {
		return result, fmt.Errorf("读取生成供应商失败：%w", err)
	}
	if p.BaseURL != baseURL {
		return result, errors.New("供应商地址已变化，请先刷新")
	}
	names, err := p.RemoteNames(ctx, api)
	if err != nil {
		return result, err
	}
	presets, err := s.store.GenerationPresets(ctx)
	if err != nil {
		return result, fmt.Errorf("读取生成预设失败：%w", err)
	}
	matcher, err := p.Matcher(api, presets)
	if err != nil {
		return result, err
	}
	result = GenerationDiscovery{Total: len(names), Matches: []generation.Pick{}}
	for _, name := range names {
		if m, ok := matcher.Match(name); ok {
			result.Matches = append(result.Matches, generation.Pick{Name: name, PresetID: m.ID})
		}
	}
	return result, nil
}

func (s *Service) ImportGenerationModels(ctx context.Context, providerID, baseURL, api string, picks []generation.Pick) error {
	return s.store.ImportGenerationModels(ctx, providerID, baseURL, api, picks)
}
