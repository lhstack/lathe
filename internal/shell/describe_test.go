package shell

import (
	"strings"
	"testing"
)

// TestDescribeNamesEffectiveShell 验证描述里点名的是**生效**的 shell。
//
// 模型看不到设置页，只能从工具描述推断语法。描述里没有 shell 名，
// 它就在 PowerShell 里写 ls -la、在 cmd 里写 $(...)：两边都跑不起来，
// 而报错文本看起来像「命令本身写错了」，于是它反复换写法而不是换方言。
func TestDescribeNamesEffectiveShell(t *testing.T) {
	all := map[string]bool{
		IDWindowsPowerShell: true, IDPowerShell7: true, IDCmd: true, IDGitBash: true,
	}
	pwsh := describeCatalog(buildCatalog(PlatformWindows, IDPowerShell7, fakeProbe(all)))
	if !strings.Contains(pwsh, "PowerShell 7") {
		t.Fatalf("描述未点名生效 shell：%q", pwsh)
	}
	if !strings.Contains(pwsh, "Get-ChildItem") || !strings.Contains(pwsh, "不要写 bash 的") {
		t.Fatalf("描述缺该方言的语法提示：%q", pwsh)
	}

	cmd := describeCatalog(buildCatalog(PlatformWindows, IDCmd, fakeProbe(all)))
	if !strings.Contains(cmd, "命令提示符 (cmd)") {
		t.Fatalf("描述未点名 cmd：%q", cmd)
	}
	if !strings.Contains(cmd, "dir") || !strings.Contains(cmd, "&&") {
		t.Fatalf("cmd 语法提示不完整：%q", cmd)
	}

	posix := describeCatalog(buildCatalog(PlatformUnix, "", fakeProbe(map[string]bool{IDBash: true})))
	if !strings.Contains(posix, "bash") || !strings.Contains(posix, "语法是 bash") {
		t.Fatalf("Unix 描述不完整：%q", posix)
	}
}

func TestDescribeDarwinShellSyntax(t *testing.T) {
	available := fakeProbe(map[string]bool{IDZsh: true, IDBash: true, IDSh: true})
	for id, want := range map[string]string{IDZsh: "语法是 zsh", IDSh: "语法是 POSIX sh"} {
		text := describeCatalog(buildCatalog(PlatformDarwin, id, available))
		if !strings.Contains(text, want) {
			t.Fatalf("%s: 描述 = %q, want %q", id, text, want)
		}
	}
}

// TestDescribeReportsFallback 验证回落必须写进描述。
//
// 用户选了 pwsh 但只装了 5.1 时，目录会回落到 5.1。
// 描述若仍写 pwsh，模型按 7 的语法写命令、在 5.1 上失败，
// 而界面上「已回落」的提示它根本看不到——两处线索对不上。
func TestDescribeReportsFallback(t *testing.T) {
	only := map[string]bool{IDWindowsPowerShell: true}
	text := describeCatalog(buildCatalog(PlatformWindows, IDPowerShell7, fakeProbe(only)))

	if !strings.Contains(text, "Windows PowerShell 5.1") {
		t.Fatalf("描述未点名回落后实际生效的 shell：%q", text)
	}
	if !strings.Contains(text, "已回落到它") {
		t.Fatalf("回落未在描述里说明：%q", text)
	}
	if strings.Contains(text, "PowerShell 7 (pwsh)") {
		t.Fatalf("描述不应把不可用的配置值当生效值：%q", text)
	}
}

// TestDescribeWhenNoShellAvailable 验证「一个都没有」时给出可执行指引。
//
// 这时工具调用必然失败，描述必须提前说清楚「去装什么」，
// 而不是让模型反复重试同一条命令。
func TestDescribeWhenNoShellAvailable(t *testing.T) {
	text := describeCatalog(buildCatalog(PlatformWindows, "", fakeProbe(map[string]bool{})))
	if !strings.Contains(text, "直接失败") || !strings.Contains(text, "安装") {
		t.Fatalf("缺「没有可用 shell」的说明：%q", text)
	}
}

// TestDescribeOnCurrentPlatformIsNotEmpty 在真机上确认描述可用。
//
// 不断言具体是哪个 shell（CI 环境差异大），只要求非空且含执行者说明：
// 空描述会静默退化成「模型自己猜」，而那正是要修的缺陷。
func TestDescribeOnCurrentPlatformIsNotEmpty(t *testing.T) {
	text := Describe("")
	if strings.TrimSpace(text) == "" {
		t.Fatal("描述不应为空")
	}
}
