package chat

import (
	"slices"
	"strings"

	"lathe/internal/config"
	"lathe/internal/store"
)

// ModelCapabilities 返回当前协议下的模型视图，不把切换协议产生的投影写回模型。
func ModelCapabilities(target config.NativeToolTarget, model store.Model, presets []store.ModelCapabilityPreset) (string, error) {
	tools, err := availableNativeTools(target, model, func() ([]store.ModelCapabilityPreset, error) { return presets, nil })
	if err != nil {
		return "", err
	}
	caps := config.SplitCapabilities(model.Capabilities)
	if config.IsCLI(target.Protocol) {
		caps = narrowCapabilities(target.Protocol, model.Capabilities)
	}
	caps = slices.DeleteFunc(caps, func(name string) bool {
		return name == config.CapabilityWebSearch || name == config.CapabilityReadURL
	})
	return strings.Join(append(caps, tools.Names()...), ","), nil
}

// 展示、保存会话偏好和发送共用。只有从未配置过的协议才查能力库；显式空集不回退。
func availableNativeTools(target config.NativeToolTarget, model store.Model, load func() ([]store.ModelCapabilityPreset, error)) (config.NativeTools, error) {
	supported := target.Supported(model.Name)
	// A CLI must be explicitly configured for its own protocol. A legacy
	// HTTP declaration, a catalog refresh or a preset is not consent.
	if config.IsCLI(target.Protocol) {
		rules, err := model.NativeTools.Rules("")
		return rules[target.Protocol] & supported, err
	}
	if model.NativeTools == "" {
		return config.DeclaredNativeTools(model.Capabilities) & supported, nil
	}
	rules, err := model.NativeTools.Rules("")
	if err != nil {
		return 0, err
	}
	if declared, ok := rules[target.Protocol]; ok {
		return declared & supported, nil
	}
	presets, err := load()
	if err != nil {
		return 0, err
	}
	declared, err := presetNativeTools(model.Name, target.Protocol, matchModelPreset(model.Name, presets))
	return declared & supported, err
}

func presetNativeTools(name, protocol string, preset *store.ModelCapabilityPreset) (config.NativeTools, error) {
	if preset == nil {
		return 0, nil
	}
	// 不能把 V4 Pro 的标准搜索通过网关别名变成 Flash 的专属请求。
	if protocol == config.ProtocolDeepSeekResponses && preset.ModelID == config.DeepSeekPro && name != config.DeepSeekPro {
		return 0, nil
	}
	rules, err := preset.NativeTools.Rules(preset.WebSearchProtocol)
	if err != nil {
		return 0, err
	}
	return rules[protocol], nil
}
