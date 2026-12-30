package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// NativeTools 在进程内是可比较、可按值复制的授权快照；存储和 API 都用稳定名称数组。
type NativeTools uint8

const (
	NativeSearch NativeTools = 1 << iota
	NativeReadURL
)

func (t NativeTools) Names() []string {
	names := []string{}
	if t&NativeSearch != 0 {
		names = append(names, CapabilityWebSearch)
	}
	if t&NativeReadURL != 0 {
		names = append(names, CapabilityReadURL)
	}
	return names
}

func (t NativeTools) MarshalJSON() ([]byte, error) { return json.Marshal(t.Names()) }

func (t *NativeTools) UnmarshalJSON(data []byte) error {
	var names []string
	if err := json.Unmarshal(data, &names); err != nil || names == nil {
		return errors.New("原生工具必须是名称数组")
	}
	var tools NativeTools
	for _, name := range names {
		switch name {
		case CapabilityWebSearch:
			tools |= NativeSearch
		case CapabilityReadURL:
			tools |= NativeReadURL
		default:
			return fmt.Errorf("不支持的原生工具「%s」", name)
		}
	}
	*t = tools
	return nil
}

func DeclaredNativeTools(capabilities string) NativeTools {
	var tools NativeTools
	if HasCapability(capabilities, CapabilityWebSearch) {
		tools |= NativeSearch
	}
	if HasCapability(capabilities, CapabilityReadURL) {
		tools |= NativeReadURL
	}
	return tools
}

// NativeToolRule 只描述适配器能发送的工具，不含用户许可。按顺序匹配，具体型号优先于网关兜底。
type NativeToolRule struct {
	Protocol    string      `json:"protocol"`
	Models      []string    `json:"models,omitempty"`
	Tools       NativeTools `json:"tools"`
	GatewayOnly bool        `json:"gatewayOnly,omitempty"`
}

const (
	DeepSeekFlash = "deepseek-flash"
	DeepSeekPro   = "deepseek-v4-pro"
)

func NativeToolRules() []NativeToolRule {
	rules := []NativeToolRule{
		{Protocol: ProtocolOpenAIChat, Tools: NativeSearch},
		{Protocol: ProtocolOpenAIResponses, Tools: NativeSearch},
		{Protocol: ProtocolAnthropic, Tools: NativeSearch},
		{Protocol: ProtocolGemini, Tools: NativeSearch},
		{Protocol: ProtocolDeepSeekResponses, Models: []string{DeepSeekFlash}, Tools: NativeSearch | NativeReadURL},
		{Protocol: ProtocolDeepSeekResponses, Models: []string{DeepSeekPro}, Tools: NativeSearch},
		{Protocol: ProtocolDeepSeekResponses, GatewayOnly: true, Tools: NativeSearch | NativeReadURL},
	}
	if DesktopCLI {
		rules = append(rules, NativeToolRule{Protocol: ProtocolCodexCLI, Tools: NativeSearch})
	}
	return rules
}

// NativeToolTarget 区分官方端点与用户指定的兼容网关，不根据名称子串猜测远端模型。
type NativeToolTarget struct {
	Protocol string
	Gateway  bool
}

func NativeToolsFor(protocol, baseURL string) NativeToolTarget {
	target := NativeToolTarget{Protocol: Protocol(protocol)}
	if target.Protocol == ProtocolDeepSeekResponses {
		u, err := url.Parse(strings.TrimSpace(baseURL))
		if err == nil && u.Hostname() != "" {
			target.Gateway = !strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "api.deepseek.com")
		}
	}
	return target
}

func (target NativeToolTarget) Supported(model string) NativeTools {
	for _, rule := range NativeToolRules() {
		if rule.Protocol == target.Protocol && (!rule.GatewayOnly || target.Gateway) &&
			(len(rule.Models) == 0 || slices.Contains(rule.Models, strings.TrimSpace(model))) {
			return rule.Tools
		}
	}
	return 0
}

func (target NativeToolTarget) Validate(model string, tools NativeTools) error {
	if tools&^target.Supported(model) != 0 {
		return errors.New("当前协议和模型不支持所选原生工具，请检查模型 ID 和工具选项")
	}
	return nil
}

// NativeToolMap 的 SQLite 表示是规范化 JSON。空串仅表示旧记录，{} 表示明确禁用。
// 绑定层直接收发对象，不需要前端拼接 JSON 或传 API 工具名。
type NativeToolMap string

func (m NativeToolMap) MarshalJSON() ([]byte, error) {
	if m == "" {
		return []byte("{}"), nil
	}
	return []byte(m), nil
}

func (m *NativeToolMap) UnmarshalJSON(data []byte) error {
	var rules map[string]NativeTools
	if err := json.Unmarshal(data, &rules); err != nil {
		return fmt.Errorf("原生工具配置无效：%w", err)
	}
	if rules == nil {
		return errors.New("原生工具配置必须是按协议分组的对象")
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	*m = NativeToolMap(raw)
	return nil
}

func (m NativeToolMap) Rules(legacy string) (map[string]NativeTools, error) {
	if m == "" {
		if legacy != "" {
			return map[string]NativeTools{legacy: NativeSearch}, nil
		}
		return map[string]NativeTools{}, nil
	}
	var rules map[string]NativeTools
	if err := json.Unmarshal([]byte(m), &rules); err != nil || rules == nil {
		return nil, errors.New("原生工具配置无效，请按协议填写工具名称数组")
	}
	return rules, nil
}

// WithProtocol 只替换当前协议的声明；空数组表示明确关闭，不能回退到预设。
func (m NativeToolMap) WithProtocol(protocol string, tools NativeTools) (NativeToolMap, error) {
	rules, err := m.Rules("")
	if err != nil {
		return "", err
	}
	rules[Protocol(protocol)] = tools
	encoded, err := json.Marshal(rules)
	if err != nil {
		return "", fmt.Errorf("编码模型原生工具配置：%w", err)
	}
	return NativeToolMap(encoded), nil
}
