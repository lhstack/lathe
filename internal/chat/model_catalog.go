package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/store"
)

// InitialModelReasoning 仅用于建供应商时同时登记首个模型的旧入口。
// 仅在模型也支持时沿用原有的 none；SyncModels 导入和手动添加仍不指定默认档。
func InitialModelReasoning(protocol, modelName string, presets []store.ModelCapabilityPreset) string {
	if protocol == config.ProtocolGemini || config.IsResponsesProtocol(protocol) ||
		!slices.Contains(ModelReasoningLevels(protocol, modelName, presets), config.ReasoningNone) {
		return ""
	}
	return config.ReasoningNone
}

// ModelReasoningLevels 在选择时匹配远端模型 ID，不把档位列表复制到 models。
// 未收录的模型沿用协议档位；命中空预设或没有交集时返回 []，只允许跟随默认。
func ModelReasoningLevels(protocol, modelName string, presets []store.ModelCapabilityPreset) []string {
	return modelReasoningLevels(protocol, modelName, presets, cli.CodexModel{})
}

func modelReasoningLevels(protocol, modelName string, presets []store.ModelCapabilityPreset, client cli.CodexModel) []string {
	levels := config.ReasoningLevelsFor(protocol)
	preset := matchModelPreset(strings.TrimSpace(modelName), presets)
	if protocol == config.ProtocolCodexCLI {
		if client.Efforts != nil {
			levels = slices.DeleteFunc(levels, func(level string) bool { return !slices.Contains(client.Efforts, level) })
		} else if preset == nil {
			// Do not infer advanced modes for an unknown gateway ID.
			levels = slices.DeleteFunc(levels, func(level string) bool { return level == config.ReasoningMax || level == config.ReasoningPersistent })
		}
	}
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
	p, err := s.store.GetProvider(ctx, current.ProviderID)
	if err != nil {
		return fmt.Errorf("读取模型所属供应商的协议：%w", err)
	}
	if err := s.ValidateCLIModel(ctx, p, current.Name, model.MaxOutputTokens, model.Capabilities); err != nil {
		return err
	}
	target := config.NativeToolsFor(p.Protocol, p.BaseURL)
	declared := config.DeclaredNativeTools(model.Capabilities)
	if err := target.Validate(current.Name, declared); err != nil {
		return err
	}
	model.NativeTools, err = current.NativeTools.WithProtocol(target.Protocol, declared)
	if err != nil {
		return err
	}
	if err := s.validateModelReasoning(ctx, target.Protocol, current, model.Reasoning); err != nil {
		return err
	}
	return s.store.UpdateModel(ctx, model)
}

// ValidateCLIModel applies only to new model settings. Existing HTTP models
// retain their original declarations when their provider changes protocol.
func ValidateCLIModel(protocol, name string, maxOutput int, capabilities string) error {
	if !config.IsCLI(protocol) {
		return nil
	}
	if !config.DesktopCLI {
		return errors.New("请在桌面端管理 CLI 模型")
	}
	for _, cap := range config.SplitCapabilities(capabilities) {
		if protocol == config.ProtocolCodexCLI && (cap == config.CapabilityWebSearch || cap == config.CapabilityAudio) {
			continue
		}
		if cap != config.CapabilityText && cap != config.CapabilityImage {
			return errors.New("当前 CLI 不支持所选输入模态或原生联网工具，请检查模型能力")
		}
	}
	return cli.ValidateModel(name, maxOutput)
}

// 重新读取预设，防止旧页面在预设变更后提交已经不支持的档位。空串不是显式档位。
func (s *Service) validateModelReasoning(ctx context.Context, protocol string, model store.Model, level string) error {
	if level == "" {
		return nil
	}
	presets, err := s.store.ListModelCapabilityPresets(ctx)
	if err != nil {
		return fmt.Errorf("读取模型推理档位：%w", err)
	}
	var client cli.CodexModel
	if protocol == config.ProtocolCodexCLI {
		p, err := s.store.GetProvider(ctx, model.ProviderID)
		if err != nil {
			return fmt.Errorf("读取 Codex 模型配置：%w", err)
		}
		client = s.codexModel(p, model.Name)
	}
	if !slices.Contains(modelReasoningLevels(protocol, model.Name, presets, client), level) {
		return fmt.Errorf("推理级别%s不适用于当前模型%s，请重新选择推理级别或在「供应商」中修改模型默认值", quoteValue(level), quoteValue(model.Name))
	}
	return nil
}

// CreateModelCapabilityPreset 仅新增；已有同 ID 预设时保留原数据。
func (s *Service) CreateModelCapabilityPreset(ctx context.Context, p store.ModelCapabilityPreset) error {
	if err := normalizeModelCapabilityPreset(&p); err != nil {
		return err
	}
	err := s.store.CreateModelCapabilityPreset(ctx, p)
	if errors.Is(err, store.ErrModelCapabilityPresetExists) {
		return fmt.Errorf("模型 ID%s已存在，请编辑对应预设或使用批量导入更新", quoteValue(p.ModelID))
	}
	return err
}

func (s *Service) UpdateModelCapabilityPreset(ctx context.Context, p store.ModelCapabilityPreset) error {
	if err := normalizeModelCapabilityPreset(&p); err != nil {
		return err
	}
	err := s.store.UpdateModelCapabilityPreset(ctx, p)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("该预设已不存在，请刷新模型能力库后重试")
	}
	return err
}

func normalizeModelCapabilityPreset(p *store.ModelCapabilityPreset) error {
	p.ModelID = strings.TrimSpace(p.ModelID)
	p.Label = strings.TrimSpace(p.Label)
	p.WebSearchProtocol = strings.TrimSpace(p.WebSearchProtocol)
	if p.Label == "" || p.ModelID == "" {
		return errors.New("模型 ID 和名称不能为空")
	}
	if strings.ContainsAny(p.ModelID, "\x00\r\n") {
		return errors.New("模型 ID 不能包含换行或空字符")
	}
	if p.ContextWindow <= 0 {
		return errors.New("上下文窗口必须大于 0")
	}
	if p.MaxOutputTokens < 0 || p.MaxOutputTokens > config.MaxOutputTokensLimit || p.MaxOutputTokens > p.ContextWindow {
		return fmt.Errorf("输出预算必须在 0 到 %d 之间，且不能大于上下文窗口", config.MaxOutputTokensLimit)
	}
	rules, err := p.NativeTools.Rules(p.WebSearchProtocol)
	if err != nil {
		return err
	}
	for protocol, tools := range rules {
		if !slices.Contains(config.Protocols(), protocol) || tools == 0 {
			return errors.New("原生工具协议无效或未选择工具")
		}
		// 预设可供兼容网关使用；导入时再按实际端点和远端 ID 取交集。
		target := config.NativeToolTarget{Protocol: protocol, Gateway: true}
		if err := target.Validate(p.ModelID, tools); err != nil {
			return err
		}
	}
	// 旧模板同样转成按协议分组的 JSON；仅在单协议包含搜索时镜像旧字段。
	encoded, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	p.NativeTools = config.NativeToolMap(encoded)
	p.WebSearchProtocol = ""
	if len(rules) == 1 {
		for protocol, tools := range rules {
			if tools&config.NativeSearch != 0 {
				p.WebSearchProtocol = protocol
			}
		}
	}
	caps, err := config.NormalizeCapabilities([]string{p.Capabilities})
	if err != nil {
		return err
	}
	if config.DeclaredNativeTools(caps) != 0 {
		return errors.New("请在原生工具中单独设置联网搜索和读取链接")
	}
	p.Capabilities = caps
	p.Aliases = normalizeCatalogList(p.Aliases)
	p.ReasoningLevels = normalizeCatalogList(p.ReasoningLevels)
	for level := range strings.SplitSeq(p.ReasoningLevels, ",") {
		if !validCatalogReasoning(level) {
			return fmt.Errorf("不支持的推理档位：%s", level)
		}
	}
	return nil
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
