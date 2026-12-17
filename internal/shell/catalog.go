// Package shell 提供跨平台的命令 shell 目录、解析与调用构造。
//
// 设计参照 PI-Desktop 的 selectable command shell catalog：
//
//  1. shell 只用**稳定 ID** 表达，不接受界面传来的任意可执行文件路径；
//  2. 只从「文档化的安装位置」与 PATH 里发现，不做启发式猜测；
//  3. 每次执行前重新解析（不缓存）：装/卸 shell 后立即生效；
//  4. 持久化的 ID 失效时回落到首个可用 shell，并标记 fallback。
//
// 工具名始终是 bash，shell 只是请求数据；因此同一个工具 schema
// 在三种平台上保持形状不变。
package shell

import (
	"fmt"
	"strings"
)

// 稳定 shell ID。写成常量而不是字符串字面量：
// 它们会落进数据库（settings.command_shell），改名等于数据迁移。
const (
	// IDWindowsPowerShell 是 Windows 自带的 PowerShell 5.1。
	// 它保持平台默认：pwsh 装了也不会被隐式选中，避免升级即换行为。
	IDWindowsPowerShell = "windows-powershell"
	// IDPowerShell7 是 PowerShell 7+（pwsh.exe）。
	IDPowerShell7 = "windows-pwsh"
	// IDCmd 是命令提示符。
	IDCmd = "cmd"
	// IDGitBash 是 Git for Windows 附带的 bash。
	IDGitBash = "git-bash"
	// IDBash 是 Unix 上的 bash。
	IDBash = "bash"
	// IDZsh 是 macOS 的默认候选。
	IDZsh = "zsh"
	// IDSh 是 Unix 上提供 POSIX shell 语法的 sh。
	IDSh = "sh"
)

// 方言（dialect）决定调用参数与路径格式，与具体可执行文件无关。
const (
	DialectPowerShell = "powershell"
	DialectCmd        = "cmd"
	DialectPosix      = "posix"
)

// Option 是目录里的一项。
type Option struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Dialect string `json:"dialect"`
	// Available 表示当前机器上真的能解析到这个 shell。
	Available bool `json:"available"`
	// IsDefault 表示这是平台默认项（不是当前选中项）。
	IsDefault bool `json:"isDefault"`
	// Detail 在不可用时说明原因（例如「未找到 pwsh.exe」）。
	Detail string `json:"detail,omitempty"`
}

// Catalog 是界面要展示的完整目录快照。
type Catalog struct {
	// ConfiguredID 是持久化配置的 ID（已按白名单与平台校正）。
	ConfiguredID string `json:"configuredId"`
	// Effective 是真正会被使用的 shell；目录为空时为 nil。
	Effective *Option `json:"effective,omitempty"`
	// Fallback 为真表示配置的 shell 不可用、已回落到别的 shell。
	Fallback bool `json:"fallback"`
	// Choices 是当前平台的全部候选。
	Choices []Option `json:"choices"`
}

// KnownID 判断 ID 是否属于跨平台白名单。
//
// 白名单按平台收窄在 Available 里做：这里只拦「拼错/注入」的 ID，
// 因为它同时是 settings 的写入校验入口。
func KnownID(id string) bool {
	switch strings.TrimSpace(id) {
	case IDWindowsPowerShell, IDPowerShell7, IDCmd, IDGitBash, IDBash, IDZsh, IDSh:
		return true
	default:
		return false
	}
}

// DialectOf 返回 ID 对应的方言；未知 ID 返回空串。
func DialectOf(id string) string {
	switch id {
	case IDWindowsPowerShell, IDPowerShell7:
		// 两代 PowerShell 共用一套调用契约，方言相同、ID 不同。
		return DialectPowerShell
	case IDCmd:
		return DialectCmd
	case IDGitBash, IDBash, IDZsh, IDSh:
		return DialectPosix
	default:
		return ""
	}
}

// invocationError 在构造参数失败时返回给调用方。
//
// 文案直接进 UI 与工具结果，因此写中文：英文诊断（NUL / too long）
// 只作为前缀供代码分支判断。
type invocationError struct {
	kind string
	msg  string
}

func (e *invocationError) Error() string { return e.msg }

// ErrNUL 表示命令里含 NUL 字节。
func isNUL(err error) bool {
	e, ok := err.(*invocationError)
	return ok && e.kind == "nul"
}

// 判断某 ID 是否属于某个平台。
func isWindowsID(id string) bool {
	switch id {
	case IDWindowsPowerShell, IDPowerShell7, IDCmd, IDGitBash:
		return true
	default:
		return false
	}
}

// platformDefaultID 返回平台默认 shell。
//
// Windows 默认 PowerShell 5.1（系统自带、无需额外安装）；
// Unix 按 zsh → bash → sh 的优先顺序选择。
func platformDefaultID(platform Platform) string {
	switch platform {
	case PlatformWindows:
		return IDWindowsPowerShell
	case PlatformDarwin:
		return IDZsh
	default:
		return IDZsh
	}
}

// choicesFor 返回某平台的候选列表（固定顺序，供目录稳定渲染）。
func choicesFor(platform Platform) []Option {
	switch platform {
	case PlatformWindows:
		return []Option{
			{ID: IDWindowsPowerShell, Label: "Windows PowerShell 5.1", Dialect: DialectPowerShell, IsDefault: true},
			{ID: IDPowerShell7, Label: "PowerShell 7 (pwsh)", Dialect: DialectPowerShell},
			{ID: IDCmd, Label: "命令提示符 (cmd)", Dialect: DialectCmd},
			{ID: IDGitBash, Label: "Git Bash", Dialect: DialectPosix},
		}
	case PlatformDarwin:
		return []Option{
			{ID: IDZsh, Label: "zsh", Dialect: DialectPosix, IsDefault: true},
			{ID: IDBash, Label: "bash", Dialect: DialectPosix},
			{ID: IDSh, Label: "sh (POSIX)", Dialect: DialectPosix},
		}
	default:
		return []Option{
			{ID: IDZsh, Label: "zsh", Dialect: DialectPosix, IsDefault: true},
			{ID: IDBash, Label: "bash", Dialect: DialectPosix},
			{ID: IDSh, Label: "sh (POSIX)", Dialect: DialectPosix},
		}
	}
}

// buildCatalog 是 catalog 的纯函数内核，便于测试注入可用性判定。
//
// configuredID 为空或非法时取平台默认；默认项也不可用时取首个可用项，
// 并置 Fallback。
func buildCatalog(
	platform Platform,
	configuredID string,
	probe func(id string) (string, bool),
) Catalog {
	choices := choicesFor(platform)

	for index := range choices {
		path, ok := probe(choices[index].ID)
		choices[index].Available = ok
		if !ok {
			// 原因写在这里而不是让界面自己猜：不同 shell 的排查方式不同。
			choices[index].Detail = missingDetail(choices[index].ID)
		}
		_ = path
	}

	wanted := strings.TrimSpace(configuredID)
	if !KnownID(wanted) || !belongsToPlatform(wanted, platform) {
		wanted = platformDefaultID(platform)
	}

	catalog := Catalog{ConfiguredID: wanted, Choices: choices}

	// 配置项可用就直接用；否则回落首个可用项。
	for index := range choices {
		if choices[index].ID == wanted && choices[index].Available {
			chosen := choices[index]
			catalog.Effective = &chosen
			return catalog
		}
	}
	for index := range choices {
		if choices[index].Available {
			chosen := choices[index]
			catalog.Effective = &chosen
			catalog.Fallback = true
			return catalog
		}
	}
	return catalog
}

// belongsToPlatform 判断 ID 是否属于目标平台。
func belongsToPlatform(id string, platform Platform) bool {
	switch platform {
	case PlatformWindows:
		return isWindowsID(id)
	case PlatformDarwin:
		return id == IDZsh || id == IDBash || id == IDSh
	default:
		return id == IDZsh || id == IDBash || id == IDSh
	}
}

// missingDetail 给出某个 shell 缺失时的排查提示。
func missingDetail(id string) string {
	switch id {
	case IDWindowsPowerShell:
		return "未找到 powershell.exe（应随系统自带，请检查 %SystemRoot%\\System32\\WindowsPowerShell\\v1.0）"
	case IDPowerShell7:
		return "未找到 pwsh.exe（请安装 PowerShell 7，或把安装目录加入 PATH）"
	case IDCmd:
		return "未找到 cmd.exe（请检查 ComSpec 环境变量或 %SystemRoot%\\System32）"
	case IDGitBash:
		return "未找到 Git Bash（请安装 Git for Windows，或把 bin 目录加入 PATH）"
	case IDBash:
		return "未找到 bash（请确认 /bin/bash 存在）"
	case IDZsh:
		return "未找到 zsh（请检查 /bin/zsh 或 PATH）"
	case IDSh:
		return "未找到 sh（请检查 /bin/sh 或 PATH）"
	default:
		return fmt.Sprintf("未知 shell %q", id)
	}
}
