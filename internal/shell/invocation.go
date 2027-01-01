package shell

import (
	"errors"
	"strings"
)

// DefaultTimeoutSeconds 是 bash 工具的默认超时（秒）。
const DefaultTimeoutSeconds = 60

// MinTimeoutSeconds 与 MaxTimeoutSeconds 是允许的取值范围。
//
// 上限 6 小时：Agent 里确有长跑构建/测试的需求，但更长的等待应该在
// 后台任务里做，而不是占着一次工具调用。
const (
	MinTimeoutSeconds = 1
	MaxTimeoutSeconds = 6 * 60 * 60
)

// maxWindowsCommandLineUnits 是 Windows CreateProcess 的命令行上限
// （UTF-16 码元）。超限直接拒绝，而不是让系统在中间截断命令。
const maxWindowsCommandLineUnits = 32_767

// Invocation 是一次可执行的调用：程序 + 参数。
type Invocation struct {
	Program string
	Args    []string
	// Dialect 供调用方决定路径格式等细节。
	Dialect string
}

// BuildInvocation 按 shell 方言构造调用参数。
//
// script 是模型给出的原始命令。各方言的差异集中在这里：
//   - PowerShell 需要一个包装脚本（编码 + exit code + 错误流），
//     否则中文输出乱码、命令失败也会被当成成功；
//   - cmd 需要 chcp 65001 才能留下 UTF-8 输出；
//   - Bash 与 Zsh 用 -lc 加载登录配置，不启动交互模式；通用 sh 用 -c。
func BuildInvocation(program, id, script string) (Invocation, error) {
	return buildInvocation(program, id, script, true)
}

// BuildIsolatedInvocation runs in a previously probed environment. Reopening
// the login profile would import unfiltered variables and overwrite PATH.
func BuildIsolatedInvocation(program, id, script string) (Invocation, error) {
	return buildInvocation(program, id, script, false)
}

func buildInvocation(program, id, script string, login bool) (Invocation, error) {
	dialect := DialectOf(id)
	if dialect == "" {
		return Invocation{}, &invocationError{kind: "unknown", msg: "未知的 shell 标识 " + id}
	}
	if strings.ContainsRune(script, 0) {
		return Invocation{}, &invocationError{kind: "nul", msg: "命令里包含 NUL 字节，无法执行"}
	}

	args, err := argsFor(id, dialect, script, login)
	if err != nil {
		return Invocation{}, err
	}
	if IsWindows() {
		// 只对 Windows 校验：Unix 的 argv 没有这个上限。
		if units := windowsCommandLineUnits(program, args); units > maxWindowsCommandLineUnits {
			return Invocation{}, &invocationError{
				kind: "toolong",
				msg:  "命令过长，超过 Windows 命令行上限 32767 个字符，请写入临时脚本再执行",
			}
		}
	}
	return Invocation{Program: program, Args: args, Dialect: dialect}, nil
}

// argsFor 返回某 ID 的参数列表。
func argsFor(id, dialect, script string, login bool) ([]string, error) {
	switch dialect {
	case DialectPowerShell:
		return []string{
			"-NoLogo", "-NoProfile", "-NonInteractive",
			"-InputFormat", "Text", "-OutputFormat", "Text",
			"-Command", powerShellScript(script),
		}, nil
	case DialectCmd:
		// /D 关自动运行、/Q 关回显、/V:OFF 关延迟展开、/S 保留引号语义。
		return []string{"/D", "/Q", "/V:OFF", "/S", "/C", "chcp 65001>nul && " + script}, nil
	case DialectPosix:
		switch {
		case id == IDGitBash || (id == IDBash && !login):
			return []string{"--noprofile", "--norc", "-c", script}, nil
		case id == IDZsh && !login:
			return []string{"-f", "-c", script}, nil
		case id == IDSh:
			return []string{"-c", script}, nil
		default:
			// -l 让登录 profile 生效（nvm/conda 等工具链依赖它），
			// 但不加 -i：交互模式会打印提示符、等待输入。
			return []string{"-lc", script}, nil
		}
	default:
		return nil, &invocationError{kind: "unknown", msg: "未支持的 shell 方言 " + dialect}
	}
}

// powerShellScript 包装用户命令。
//
// 三件事缺一不可：
//  1. 强制 UTF-8：Windows PowerShell 5.1 默认按系统代码页输出，
//     中文会变成乱码。
//  2. $LASTEXITCODE 透传：5.1 在 cmdlet 之间会吞掉退出码，
//     不显式取出来，工具永远报「成功」。
//  3. 把 ErrorRecord 转到 stderr：默认它会和正常输出混在一起，
//     调用方无法区分「输出」与「错误」。
func powerShellScript(script string) string {
	var b strings.Builder
	b.WriteString("$OutputEncoding = New-Object System.Text.UTF8Encoding($false); ")
	b.WriteString("[Console]::OutputEncoding = $OutputEncoding; ")
	b.WriteString("$ErrorActionPreference = 'Continue'; ")
	b.WriteString("$ProgressPreference = 'SilentlyContinue'; ")
	b.WriteString("$global:LASTEXITCODE = 0; ")
	b.WriteString("$script:agentShellError = $false; ")
	b.WriteString("& { ")
	b.WriteString(script)
	b.WriteString(" } 2>&1 | ForEach-Object { ")
	b.WriteString("if ($_ -is [System.Management.Automation.ErrorRecord]) { ")
	b.WriteString("if ($_.FullyQualifiedErrorId -notlike 'NativeCommandError*') { $script:agentShellError = $true }; ")
	b.WriteString("[Console]::Error.WriteLine($_.Exception.Message) ")
	b.WriteString("} else { [Console]::Out.WriteLine($_) } }; ")
	b.WriteString("$code = $LASTEXITCODE; ")
	b.WriteString("if ($script:agentShellError) { exit 1 }; ")
	b.WriteString("exit $code")
	return b.String()
}

// windowsCommandLineUnits 估算命令行占用的 UTF-16 码元数。
//
// 粗略但保守：按 rune 计数，再为每个参数加上引号与分隔空格。
// 只为拦住明显超限的命令，不追求逐字符精确（精确值取决于
// CreateProcess 的引号规则，此处无需复刻）。
func windowsCommandLineUnits(program string, args []string) int {
	units := len([]rune(program)) + 2
	for _, arg := range args {
		units += len([]rune(arg)) + 3
	}
	return units
}

// ValidateTimeout 把秒数校正到允许范围。
//
// 越界返回错误而不是静默夹取：模型给了 10 小时的超时说明它理解错了预算，
// 让它看见明确的拒绝比偷偷改小更有用。
func ValidateTimeout(seconds int) (int, error) {
	if seconds == 0 {
		return DefaultTimeoutSeconds, nil
	}
	if seconds < MinTimeoutSeconds || seconds > MaxTimeoutSeconds {
		return 0, errors.New(
			"timeout_seconds 超出范围：允许 1 到 21600 秒（6 小时）",
		)
	}
	return seconds, nil
}
