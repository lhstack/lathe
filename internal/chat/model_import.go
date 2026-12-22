package chat

import (
	"context"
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
		if preset := matchModelPreset(name, presets); preset != nil {
			m.ContextWindow = preset.ContextWindow
			m.MaxOutputTokens = preset.MaxOutputTokens
			m.Capabilities, err = importCapabilities(*preset, target, name)
			if err != nil {
				return nil, err
			}
		}
		models = append(models, m)
	}
	if err := s.store.AddMissingModels(ctx, providerID, models); err != nil {
		return nil, err
	}
	return s.store.ListModels(ctx, providerID)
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

func importCapabilities(preset store.ModelCapabilityPreset, target config.NativeToolTarget, modelName string) (string, error) {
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
	rules, err := preset.NativeTools.Rules(preset.WebSearchProtocol)
	if err != nil {
		return "", err
	}
	tools := rules[target.Protocol] & target.Supported(modelName)
	// V4 Pro 预设的标准搜索不是 Flash 工具。网关自定义 ID 需匹配自己的 Flash 预设，
	// 不能仅凭名称包含 deepseek-v4-pro 把标准搜索换成另一种请求。
	if target.Gateway && preset.ModelID == config.DeepSeekPro && modelName != config.DeepSeekPro {
		tools = 0
	}
	caps = append(caps, tools.Names()...)
	return strings.Join(caps, ","), nil
}
