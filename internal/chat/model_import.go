package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"lathe/internal/config"
	"lathe/internal/store"
)

// SyncModels imports selected IDs with built-in presets. An ID used to match a
// preset is never substituted for the remote ID sent back to the provider.
func (s *Service) SyncModels(ctx context.Context, providerID string, modelNames []string) ([]store.Model, error) {
	p, err := s.store.GetProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	isCLI := config.IsCLI(p.Protocol)
	if isCLI && !config.DesktopCLI {
		return nil, errors.New("请在桌面端管理 CLI 模型")
	}
	presets, err := s.store.ListModelCapabilityPresets(ctx)
	if err != nil {
		return nil, err
	}
	target := config.NativeToolsFor(p.Protocol, p.BaseURL)
	models := make([]store.Model, 0, len(modelNames))
	seen := make(map[string]struct{}, len(modelNames))
	for _, name := range modelNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		m := store.Model{
			ID:            uuid.NewString(),
			ProviderID:    providerID,
			Name:          name,
			Label:         name,
			ContextWindow: config.DefaultContextTokens,
			Capabilities:  config.DefaultCapabilities,
		}
		preset := matchModelPreset(name, presets)
		if preset != nil {
			m.ContextWindow = preset.ContextWindow
			m.MaxOutputTokens = preset.MaxOutputTokens
			m.Capabilities = importModalities(*preset, target)
		}
		if isCLI {
			// The client owns its output budget and never inherits native tools.
			m.MaxOutputTokens = 0
			if p.Protocol == config.ProtocolCodexCLI && supportsCodexAudio(s.codexModel(p, name), preset) {
				m.Capabilities += "," + config.CapabilityAudio
			}
			if err := ValidateCLIModel(p.Protocol, m.Name, m.MaxOutputTokens, m.Capabilities); err != nil {
				return nil, err
			}
			models = append(models, m)
			continue
		}
		// 保存当前协议的声明，不将端点或工具开关造成的临时过滤写回声明。
		declared, err := presetNativeTools(name, target.Protocol, preset)
		if err != nil {
			return nil, err
		}
		m.NativeTools, err = m.NativeTools.WithProtocol(target.Protocol, declared)
		if err != nil {
			return nil, err
		}
		if tools := declared & target.Supported(name); tools != 0 {
			m.Capabilities += "," + strings.Join(tools.Names(), ",")
		}
		models = append(models, m)
	}
	if err := s.store.AddMissingModels(ctx, providerID, models); err != nil {
		return nil, err
	}
	stored, err := s.store.ListModels(ctx, providerID)
	if err != nil {
		return nil, err
	}
	for i := range stored {
		stored[i].Capabilities, err = ModelCapabilities(target, stored[i], presets)
		if err != nil {
			return nil, err
		}
	}
	return stored, nil
}

func matchModelPreset(name string, presets []store.ModelCapabilityPreset) *store.ModelCapabilityPreset {
	name = strings.ToLower(name)
	// Exact canonical IDs take precedence over aliases, even when an alias was edited.
	for i := range presets {
		if strings.EqualFold(name, presets[i].ModelID) {
			return &presets[i]
		}
	}
	var best *store.ModelCapabilityPreset
	longest := 0
	for i := range presets {
		p := &presets[i]
		for key := range strings.SplitSeq(p.ModelID+","+p.Aliases, ",") {
			key = strings.ToLower(strings.TrimSpace(key))
			if len(key) > longest && strings.Contains(name, key) {
				best, longest = p, len(key)
			}
		}
	}
	// Specialized GPT variants are not among the general-purpose presets.
	if best != nil && strings.HasPrefix(strings.ToLower(best.ModelID), "gpt-") &&
		(strings.Contains(name, "-healthcare") || strings.Contains(name, "-cyber")) {
		return nil
	}
	return best
}

func importModalities(preset store.ModelCapabilityPreset, target config.NativeToolTarget) string {
	caps := []string{config.CapabilityText}
	if config.HasCapability(preset.Capabilities, config.CapabilityImage) {
		caps = append(caps, config.CapabilityImage)
	}
	if target.Protocol == config.ProtocolOpenAIResponses {
		for _, kind := range []string{config.CapabilityVideo, config.CapabilityAudio} {
			if config.HasCapability(preset.Capabilities, kind) {
				caps = append(caps, kind)
			}
		}
	}
	return strings.Join(caps, ",")
}
