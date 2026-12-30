// Package config 负责应用运行期参数、审批模式与推理级别约定。
//
// 供应商与模型的凭据由用户在界面配置并存入数据库，
// 这里只保留与模型无关的运行期参数。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Defaults 定义新建模型时的默认参数。
const (
	DefaultBaseURL   = "https://api.openai.com/v1"
	DefaultModelName = "gpt-4o-mini"
	// DefaultMaxIterations 是单轮模型调用次数上限。工具密集型任务默认需要更大的预算。
	DefaultMaxIterations = 100
	// MaxIterationsLimit 限制自动循环的最大开销。
	MaxIterationsLimit   = 1000
	DefaultContextTokens = 64000
	DefaultModelLabel    = "GPT-4o mini"
	// MaxOutputTokensLimit 是模型单次回复输出预算的上界。
	//
	// 它只防止把不合理的值落库（如 1e9），不表示供应商真的支持这么大：
	// 实际下发值仍会被模型的 context_window 封顶。
	MaxOutputTokensLimit = 2_000_000
)

// 供应商协议取值。
//
// 协议决定请求形状与推理参数，不能只看 BaseURL 猜：
// 不同协议的端点、鉴权和推理参数不同。
// 空值一律按 OpenAI chat completions 处理（旧库的存量行就是这个含义）。
const (
	// ProtocolOpenAIChat 是 OpenAI / 兼容网关的 chat completions 协议。
	ProtocolOpenAIChat        = "openai-chat"
	ProtocolOpenAIResponses   = "openai-responses"
	ProtocolDeepSeekResponses = "deepseek-responses"
	ProtocolGemini            = "gemini"
	// ProtocolAnthropic 是 Anthropic Messages 协议。
	ProtocolAnthropic = "anthropic"
	ProtocolCodexCLI  = "codex-cli"
	ProtocolClaudeCLI = "claude-cli"
)

// Protocols 返回当前支持的协议。
func Protocols() []string {
	protocols := []string{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolDeepSeekResponses, ProtocolAnthropic, ProtocolGemini}
	if DesktopCLI {
		protocols = append(protocols, ProtocolCodexCLI, ProtocolClaudeCLI)
	}
	return protocols
}

// Protocol 把空值归一为默认协议。
func Protocol(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ProtocolOpenAIChat
	}
	return trimmed
}

// IsValidProtocol 判断协议是否受支持。空值合法（等同 OpenAI chat）。
func IsValidProtocol(raw string) bool {
	return slices.Contains(Protocols(), Protocol(raw))
}

// IsResponsesProtocol 表示使用 HTTP Responses API 的协议，不代表支持同一组扩展。
func IsResponsesProtocol(raw string) bool {
	switch Protocol(raw) {
	case ProtocolOpenAIResponses, ProtocolDeepSeekResponses:
		return true
	default:
		return false
	}
}

// DefaultDeepSeekBaseURL 不含 /v1 或 /responses，模型探测与对话共用。
const DefaultDeepSeekBaseURL = "https://api.deepseek.com"

// DefaultAnthropicBaseURL 是 Anthropic 协议的默认端点。
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

// DefaultGeminiBaseURL 不含版本号，SDK 与探测共用版本解析。
const DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

// DefaultAnthropicModelName 是新建 Anthropic 供应商时登记的默认模型。
const DefaultAnthropicModelName = "claude-sonnet-4-5"

// DefaultAnthropicModelLabel 是上述默认模型的展示名。
const DefaultAnthropicModelLabel = "Claude Sonnet 4.5"

// App 的应用标识。
const (
	// AppName 是窗口标题与界面品牌名。
	AppName = "Lathe"
	// AppDirName 是用户主目录下的数据目录名。
	//
	// 全局 MCP 与 Skills 也放在这里，不读写其它工具的配置目录，
	// 避免与 Claude Code / Codex 互相踩文件。
	AppDirName = ".lathe"
)

// 推理级别取值。
//
// 这些值是 OpenAI 兼容协议的 reasoning_effort 枚举，原样进请求体：
// 驱动层不校验具体取值，供应商不支持时由服务端返回 400，错误必须原样上报，
// 不得静默降级到其它级别。
//
// 各协议独立定义档位，不跨协议硬套。
// Anthropic 的 effort 只有 low/medium/high/xhigh/max，没有 none/minimal。
// 具体取值见 ReasoningLevelsFor / IsValidReasoningFor。
const (
	ReasoningNone       = "none"
	ReasoningMinimal    = "minimal"
	ReasoningLow        = "low"
	ReasoningMedium     = "medium"
	ReasoningHigh       = "high"
	ReasoningXHigh      = "xhigh"
	ReasoningMax        = "max"
	ReasoningPersistent = "persistent"
)

// ReasoningLevels 返回 OpenAI 兼容协议下的合法推理级别，按由弱到强排列。
//
// xhigh / max 是较新的 effort 档位，驱动层把取值原样塞进 reasoning_effort，
// 不认识它的老服务端会返回 400，错误按原样上报，因此这里不必替服务端裁剪。
func ReasoningLevels() []string {
	return []string{ReasoningNone, ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax}
}

// anthropicReasoningLevels 是 Anthropic 协议的合法推理级别。
//
// none 表示关闭 thinking；其余取值直接作为 output_config.effort 下发。
// 刻意不含 minimal：Anthropic 没有这个档位，静默映射成 low 会让用户以为选中的档位生效了。
func anthropicReasoningLevels() []string {
	return []string{ReasoningNone, ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax}
}

// ReasoningLevelsFor 返回某个协议下可选的推理级别。
func ReasoningLevelsFor(protocol string) []string {
	switch Protocol(protocol) {
	case ProtocolOpenAIResponses:
		return append(ReasoningLevels(), ReasoningPersistent)
	case ProtocolDeepSeekResponses:
		return []string{ReasoningNone, ReasoningLow, ReasoningHigh, ReasoningMax}
	case ProtocolGemini:
		return []string{ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax}
	case ProtocolAnthropic:
		return anthropicReasoningLevels()
	case ProtocolCodexCLI:
		// Ultra delegates automatically and is not a standalone effort in an isolated thread.
		return []string{ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax, ReasoningPersistent}
	case ProtocolClaudeCLI:
		return []string{ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax}
	}
	return ReasoningLevels()
}

// ProtocolReasoningLevels 返回「协议 → 可选推理级别」的完整映射。
//
// 供界面一次拿全，不必按供应商逐个请求；也是协议与档位对应关系的唯一出口。
func ProtocolReasoningLevels() map[string][]string {
	out := make(map[string][]string, len(Protocols()))
	for _, protocol := range Protocols() {
		out[protocol] = ReasoningLevelsFor(protocol)
	}
	return out
}

// IsValidReasoningLevel 判断 OpenAI 兼容协议的推理级别是否合法。空值表示使用供应商默认。
func IsValidReasoningLevel(level string) bool {
	switch level {
	case "", ReasoningNone, ReasoningMinimal, ReasoningLow, ReasoningMedium, ReasoningHigh,
		ReasoningXHigh, ReasoningMax:
		return true
	default:
		return false
	}
}

// IsValidReasoningFor 判断某个协议下的推理级别是否合法。空值一律合法（表示跟随默认）。
func IsValidReasoningFor(protocol, level string) bool {
	trimmed := strings.TrimSpace(level)
	if trimmed == "" {
		return true
	}
	for _, item := range ReasoningLevelsFor(protocol) {
		if item == trimmed {
			return true
		}
	}
	return false
}

// 审批模式取值，与 Claude Code 的权限模式对齐。
const (
	// ApprovalSuggest 只读工具放行，写文件与执行命令都需要确认。
	ApprovalSuggest = "suggest"
	// ApprovalAutoEdit 文件编辑放行，执行命令仍需确认。
	ApprovalAutoEdit = "auto-edit"
	// ApprovalFullAuto 全部放行，不再询问。
	ApprovalFullAuto = "full-auto"
)

// ApprovalModes 返回全部合法的审批模式。
func ApprovalModes() []string {
	return []string{ApprovalSuggest, ApprovalAutoEdit, ApprovalFullAuto}
}

// IsValidApprovalMode 判断审批模式是否合法。空值按 suggest 处理。
func IsValidApprovalMode(mode string) bool {
	switch mode {
	case "", ApprovalSuggest, ApprovalAutoEdit, ApprovalFullAuto:
		return true
	default:
		return false
	}
}

// NormalizeApproval 把空值归一为默认审批模式。
func NormalizeApproval(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return ApprovalSuggest
	}
	return mode
}

// 模型输入模态。
//
// 值直接写进 models.capabilities（逗号分隔），并在装配时决定注册哪些读取工具：
// 只有声明了 image 的模型才会拿到 read_img，以此类推。
// 这是「按能力动态注册工具」的唯一依据，不要在别处再推断模型能看什么。
const (
	// CapabilityText 是文本输入，所有模型默认具备。
	CapabilityText = "text"
	// CapabilityImage 是图片输入，对应 read_img 工具。
	CapabilityImage = "image"
	// CapabilityVideo 是视频输入，对应 read_video 工具。
	CapabilityVideo = "video"
	// CapabilityAudio 是音频输入，对应 read_audio 工具。
	CapabilityAudio = "audio"
	// CapabilityWebSearch 允许用户在单轮对话中启用供应商原生搜索。
	CapabilityWebSearch = "web_search"
	CapabilityReadURL   = "read_url"
)

// DefaultCapabilities 是新建模型时的默认能力：只支持文本。
const DefaultCapabilities = CapabilityText

// Capabilities 返回全部合法的模型能力。
func Capabilities() []string {
	return []string{CapabilityText, CapabilityImage, CapabilityVideo, CapabilityAudio, CapabilityWebSearch, CapabilityReadURL}
}

// NormalizeCapabilities 校验并归一化模型能力列表。
//
// 逗号分隔、去重、去除空白；总是包含 text（纯文本是基座能力）；
// 空输入回落为默认值。遇到不认识的取值直接报错，不静默丢弃。
func NormalizeCapabilities(raw []string) (string, error) {
	seen := make(map[string]struct{}, len(raw)+1)
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			name := strings.TrimSpace(strings.ToLower(part))
			if name == "" {
				continue
			}
			if !slices.Contains(Capabilities(), name) {
				return "", fmt.Errorf("不支持的模型能力%s", quoteCapability(name))
			}
			seen[name] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return DefaultCapabilities, nil
	}
	seen[CapabilityText] = struct{}{}
	// 按固定顺序输出，避免同一组能力因提交顺序不同而在库里长得不一样。
	ordered := make([]string, 0, len(seen))
	for _, name := range Capabilities() {
		if _, ok := seen[name]; ok {
			ordered = append(ordered, name)
		}
	}
	return strings.Join(ordered, ","), nil
}

// HasCapability 判断一份 capabilities 字串是否包含指定能力。
func HasCapability(capabilities, want string) bool {
	for _, part := range strings.Split(capabilities, ",") {
		if strings.TrimSpace(part) == want {
			return true
		}
	}
	return false
}

// SplitCapabilities 把逗号分隔的能力字串拆成切片。
//
// 只在装配处使用（决定注册哪些工具），不参与校验：
// 非法取值会在写入时就入口处被 NormalizeCapabilities 拒绝，
// 这里不再二次报错，避免读旧数据时把整个 Agent 装不下去。
func SplitCapabilities(capabilities string) []string {
	parts := strings.Split(capabilities, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// quoteCapability 把能力名括起来，用于错误文案。
func quoteCapability(name string) string {
	return fmt.Sprintf("「%s」", name)
}

// MaxAttachmentBytes 是粘贴和选择文件共用的单文件落盘上限。
const MaxAttachmentBytes = 200 << 20

// 媒体输入模型的上限与本地附件大小独立，避免将大文件直接注入模型请求。
const (
	MaxImageBytes = 8 << 20
	MaxVideoBytes = 32 << 20
	MaxAudioBytes = 16 << 20
)

// ResponseAudioMIME normalizes inline audio for both Responses and Codex.
func ResponseAudioMIME(raw string) (string, error) {
	mime, _, _ := strings.Cut(raw, ";")
	mime = strings.ToLower(strings.TrimSpace(mime))
	switch mime {
	case "audio/x-wav":
		mime = "audio/wav"
	case "audio/m4a", "audio/x-m4a":
		mime = "audio/mp4"
	case "audio/mp3":
		mime = "audio/mpeg"
	case "audio/mpeg", "audio/wav", "audio/mp4", "audio/ogg", "audio/webm":
	default:
		return "", fmt.Errorf("Responses 不支持音频格式 %q，请使用 MP3、WAV、M4A、Ogg 或 WebM", mime)
	}
	return mime, nil
}

// ModelMediaLimit 返回单个媒体文件读入模型时的大小上限。
func ModelMediaLimit(kind string) int64 {
	switch kind {
	case CapabilityImage:
		return MaxImageBytes
	case CapabilityVideo:
		return MaxVideoBytes
	case CapabilityAudio:
		return MaxAudioBytes
	default:
		return 0
	}
}

// Config 是应用运行期参数。
type Config struct {
	// DataDir 存放 SQLite 数据库与 transcript 文件。
	DataDir string
	// DeviceIDPath 按本机系统用户定位，不随 AGENT_DATA_DIR 或会话库迁移。
	DeviceIDPath string
	// WorkDir 是内置工具解析相对路径与执行命令的基准目录。
	WorkDir string
	// WorkDirSource 标记默认工作目录来自应用默认值或启动环境变量。
	WorkDirSource string
}

// Load 解析运行期参数。
//
// AGENT_DATA_DIR 可覆盖数据目录，AGENT_WORK_DIR 可覆盖工作目录；
// 默认数据目录取用户主目录下的 .lathe，默认工作目录取 .lathe/working。
func Load() (*Config, error) {
	base, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("config: resolve user home dir: %w", err)
	}
	dataDir := strings.TrimSpace(os.Getenv("AGENT_DATA_DIR"))
	if dataDir == "" {
		dataDir = filepath.Join(base, AppDirName)
	}

	workDir := strings.TrimSpace(os.Getenv("AGENT_WORK_DIR"))
	workDirSource := "default"
	if workDir == "" {
		workDir = filepath.Join(base, AppDirName, "working")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			return nil, fmt.Errorf("config: create default work dir: %w", err)
		}
	} else {
		workDirSource = "env"
	}
	return &Config{
		DataDir:       dataDir,
		DeviceIDPath:  filepath.Join(base, ".lathe-device-id"),
		WorkDir:       workDir,
		WorkDirSource: workDirSource,
	}, nil
}
