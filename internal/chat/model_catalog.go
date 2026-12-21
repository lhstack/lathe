package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"lathe/internal/config"
	"lathe/internal/store"
)

// InitialModelReasoning 仅用于建供应商时同时登记首个模型的旧入口。
// 仅在模型也支持时沿用原有的 none；SyncModels 导入和手动添加仍不指定默认档。
func InitialModelReasoning(protocol, modelName string, presets []store.ModelCapabilityPreset) string {
	if protocol == config.ProtocolGemini || protocol == config.ProtocolOpenAIResponses ||
		!slices.Contains(ModelReasoningLevels(protocol, modelName, presets), config.ReasoningNone) {
		return ""
	}
	return config.ReasoningNone
}

// ModelReasoningLevels 在选择时匹配远端模型 ID，不把档位列表复制到 models。
// 未收录的模型沿用协议档位；命中空预设或没有交集时返回 []，只允许跟随默认。
func ModelReasoningLevels(protocol, modelName string, presets []store.ModelCapabilityPreset) []string {
	levels := config.ReasoningLevelsFor(protocol)
	preset := matchModelPreset(strings.TrimSpace(modelName), presets)
	if preset == nil {
		return levels
	}
	// 按协议顺序展示；只记录在能力库中的值（如 no_think）不转换成其他协议参数。
	supported := strings.Split(normalizeCatalogList(preset.ReasoningLevels), ",")
	return slices.DeleteFunc(levels, func(level string) bool {
		return !slices.Contains(supported, level)
	})
}

// UpdateModel 校验模型默认档位时以已保存的模型 ID 和供应商为准，而非可编辑的显示名。
func (s *Service) UpdateModel(ctx context.Context, model store.Model) error {
	current, err := s.store.GetModel(ctx, model.ID)
	if err != nil {
		return fmt.Errorf("读取待更新的模型：%w", err)
	}
	protocol, err := s.providerProtocol(ctx, current.ProviderID)
	if err != nil {
		return fmt.Errorf("读取模型所属供应商的协议：%w", err)
	}
	if err := s.validateModelReasoning(ctx, protocol, current.Name, model.Reasoning); err != nil {
		return err
	}
	return s.store.UpdateModel(ctx, model)
}

// 重新读取预设，防止旧页面在预设变更后提交已经不支持的档位。空串不是显式档位。
func (s *Service) validateModelReasoning(ctx context.Context, protocol, modelName, level string) error {
	if level == "" {
		return nil
	}
	presets, err := s.store.ListModelCapabilityPresets(ctx)
	if err != nil {
		return fmt.Errorf("读取模型推理档位：%w", err)
	}
	if !slices.Contains(ModelReasoningLevels(protocol, modelName, presets), level) {
		return fmt.Errorf("推理级别%s不适用于当前模型%s，请重新选择或跟随默认", quoteValue(level), quoteValue(modelName))
	}
	return nil
}

// UpdateModelCapabilityPreset validates an edit to the catalog before persisting it.
func (s *Service) UpdateModelCapabilityPreset(ctx context.Context, p store.ModelCapabilityPreset) error {
	if p.Label == "" || p.ModelID == "" {
		return errors.New("模型 ID 和名称不能为空")
	}
	if p.ContextWindow <= 0 {
		return errors.New("上下文窗口必须大于 0")
	}
	if p.MaxOutputTokens < 0 || p.MaxOutputTokens > config.MaxOutputTokensLimit || p.MaxOutputTokens > p.ContextWindow {
		return fmt.Errorf("输出预算必须在 0 到 %d 之间，且不能大于上下文窗口", config.MaxOutputTokensLimit)
	}
	switch p.WebSearchProtocol {
	case "", config.ProtocolAnthropic, config.ProtocolOpenAIResponses:
	default:
		return errors.New("不支持该联网搜索协议")
	}
	caps, err := config.NormalizeCapabilities([]string{p.Capabilities})
	if err != nil {
		return err
	}
	if config.HasCapability(caps, config.CapabilityWebSearch) {
		return errors.New("请单独设置联网搜索协议")
	}
	p.Capabilities = caps
	p.Aliases = normalizeCatalogList(p.Aliases)
	p.ReasoningLevels = normalizeCatalogList(p.ReasoningLevels)
	for level := range strings.SplitSeq(p.ReasoningLevels, ",") {
		if !validCatalogReasoning(level) {
			return fmt.Errorf("不支持的推理档位：%s", level)
		}
	}
	err = s.store.UpdateModelCapabilityPreset(ctx, p)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("该预设已不存在，请刷新模型能力库后重试")
	}
	return err
}

// DeleteModelCapabilityPresets 只按明确指定的预设 ID 删除，不按导入规则匹配别名或子串。
func (s *Service) DeleteModelCapabilityPresets(ctx context.Context, modelIDs []string) error {
	if len(modelIDs) == 0 {
		return errors.New("请选择要删除的模型预设")
	}
	ids := make([]string, 0, len(modelIDs))
	seen := make(map[string]bool, len(modelIDs))
	for _, raw := range modelIDs {
		id := strings.TrimSpace(raw)
		key := strings.ToLower(id)
		if id == "" || seen[key] {
			return errors.New("预设 ID 不能为空或重复，请重新选择")
		}
		seen[key] = true
		ids = append(ids, id)
	}
	err := s.store.DeleteModelCapabilityPresets(ctx, ids)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("部分预设已不存在，未删除任何预设，请刷新后重试")
	}
	return err
}

// 预设不绑定供应商，允许记录任一协议的档位；实际选择时与协议取交集。
func validCatalogReasoning(level string) bool {
	if level == "no_think" {
		return true
	}
	for _, protocol := range config.Protocols() {
		if config.IsValidReasoningFor(protocol, level) {
			return true
		}
	}
	return false
}

func normalizeCatalogList(value string) string {
	seen := map[string]struct{}{}
	var items []string
	for part := range strings.SplitSeq(strings.ReplaceAll(value, "，", ","), ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if _, ok := seen[part]; ok || part == "" {
			continue
		}
		seen[part] = struct{}{}
		items = append(items, part)
	}
	return strings.Join(items, ",")
}
