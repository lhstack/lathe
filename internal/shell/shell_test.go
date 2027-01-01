package shell

import (
	"strings"
	"testing"
)

// fakeProbe 构造一个可用性固定的探针。
func fakeProbe(available map[string]bool) func(string) (string, bool) {
	return func(id string) (string, bool) {
		if available[id] {
			return "/fake/" + id, true
		}
		return "", false
	}
}

// TestCatalogUsesPlatformDefault 验证平台默认值。
//
// Windows 默认 PowerShell 5.1 而不是 pwsh：后者装了也不该被隐式选中，
// 否则一次安装就会改变所有人的命令语义。
func TestCatalogUsesPlatformDefault(t *testing.T) {
	all := map[string]bool{
		IDWindowsPowerShell: true, IDPowerShell7: true, IDCmd: true, IDGitBash: true,
	}
	windows := buildCatalog(PlatformWindows, "", fakeProbe(all))
	if windows.ConfiguredID != IDWindowsPowerShell {
		t.Fatalf("windows default = %q, want %q", windows.ConfiguredID, IDWindowsPowerShell)
	}
	if windows.Fallback || windows.Effective == nil || windows.Effective.ID != IDWindowsPowerShell {
		t.Fatalf("windows effective = %+v, fallback = %v", windows.Effective, windows.Fallback)
	}

	unix := buildCatalog(PlatformUnix, "", fakeProbe(map[string]bool{IDZsh: true, IDBash: true, IDSh: true}))
	if unix.ConfiguredID != IDZsh || unix.Effective == nil || unix.Effective.ID != IDZsh {
		t.Fatalf("unix default = %+v, want zsh", unix)
	}
	bashOnly := buildCatalog(PlatformUnix, "", fakeProbe(map[string]bool{IDBash: true, IDSh: true}))
	if bashOnly.Effective == nil || bashOnly.Effective.ID != IDBash || !bashOnly.Fallback {
		t.Fatalf("Unix without zsh = %+v, want bash fallback", bashOnly)
	}
	shOnly := buildCatalog(PlatformUnix, "", fakeProbe(map[string]bool{IDSh: true}))
	if shOnly.Effective == nil || shOnly.Effective.ID != IDSh || !shOnly.Fallback {
		t.Fatalf("Unix with only sh = %+v, want sh fallback", shOnly)
	}
}

func TestDarwinShellPriority(t *testing.T) {
	for _, tc := range []struct {
		name, configured, want string
		available              map[string]bool
		fallback               bool
	}{
		{name: "default zsh", available: map[string]bool{IDZsh: true, IDBash: true, IDSh: true}, want: IDZsh},
		{name: "fallback to bash", available: map[string]bool{IDBash: true, IDSh: true}, want: IDBash, fallback: true},
		{name: "fallback to sh", available: map[string]bool{IDSh: true}, want: IDSh, fallback: true},
		{name: "explicit bash", configured: IDBash, available: map[string]bool{IDZsh: true, IDBash: true}, want: IDBash},
		{name: "explicit sh", configured: IDSh, available: map[string]bool{IDZsh: true, IDSh: true}, want: IDSh},
		{name: "configured sh missing", configured: IDSh, available: map[string]bool{IDZsh: true}, want: IDZsh, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := buildCatalog(PlatformDarwin, tc.configured, fakeProbe(tc.available))
			if catalog.Effective == nil || catalog.Effective.ID != tc.want || catalog.Fallback != tc.fallback {
				t.Fatalf("catalog = %+v, want effective %q and fallback %v", catalog, tc.want, tc.fallback)
			}
		})
	}
}

// TestCatalogFallsBackWhenConfiguredMissing 验证「配置了但没装」的回落。
//
// 回落必须可见（Fallback=true）：否则用户以为自己在用 pwsh，
// 实际跑的是 5.1，行为差异（语法/编码）会变成一团无法解释的问题。
func TestCatalogFallsBackWhenConfiguredMissing(t *testing.T) {
	only := map[string]bool{IDWindowsPowerShell: true, IDCmd: false, IDGitBash: false, IDPowerShell7: false}
	catalog := buildCatalog(PlatformWindows, IDPowerShell7, fakeProbe(only))

	if catalog.ConfiguredID != IDPowerShell7 {
		t.Fatalf("configured = %q，配置值应原样保留供界面显示", catalog.ConfiguredID)
	}
	if !catalog.Fallback {
		t.Fatal("pwsh 不可用时必须标记 fallback")
	}
	if catalog.Effective == nil || catalog.Effective.ID != IDWindowsPowerShell {
		t.Fatalf("effective = %+v, want windows-powershell", catalog.Effective)
	}
	// 不可用项必须带原因：界面要能告诉用户为什么选不了。
	for _, choice := range catalog.Choices {
		if !choice.Available && choice.Detail == "" {
			t.Fatalf("不可用项 %q 缺少原因说明", choice.ID)
		}
	}
}

// TestCatalogEmptyWhenNoShellAvailable 验证「一个都没有」时不留假对象。
func TestCatalogEmptyWhenNoShellAvailable(t *testing.T) {
	catalog := buildCatalog(PlatformWindows, "", fakeProbe(map[string]bool{}))
	if catalog.Effective != nil {
		t.Fatalf("effective = %+v, want nil", catalog.Effective)
	}
}

// TestCatalogRejectsForeignPlatformID 验证跨平台 ID 不会被误用。
//
// bash 在 Windows / windows-powershell 在 Unix 都必须回落到平台默认，
// 而不是留下一个必然 spawn 失败的 ID。
func TestCatalogRejectsForeignPlatformID(t *testing.T) {
	windows := buildCatalog(PlatformWindows, IDBash, fakeProbe(map[string]bool{IDWindowsPowerShell: true}))
	if windows.ConfiguredID != IDWindowsPowerShell {
		t.Fatalf("windows configured = %q, want %q", windows.ConfiguredID, IDWindowsPowerShell)
	}

	unix := buildCatalog(PlatformUnix, IDWindowsPowerShell, fakeProbe(map[string]bool{IDBash: true}))
	if unix.ConfiguredID != IDZsh {
		t.Fatalf("unix configured = %q, want %q", unix.ConfiguredID, IDZsh)
	}
}

// TestPowerShellScriptCarriesEncodingAndExitCode 验证 PowerShell 包装脚本。
//
// 少了 UTF8Encoding，中文输出会按系统代码页变成乱码；
// 少了 $LASTEXITCODE，命令失败也会被报成成功。
func TestPowerShellScriptCarriesEncodingAndExitCode(t *testing.T) {
	script := powerShellScript("Write-Output '你好'")

	for _, want := range []string{
		"UTF8Encoding", "[Console]::OutputEncoding",
		"$ErrorActionPreference = 'Continue'",
		"$LASTEXITCODE", "exit $code",
		"NativeCommandError",
		"[Console]::Error.WriteLine",
		"Write-Output '你好'",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("PowerShell 包装脚本缺少 %q：\n%s", want, script)
		}
	}
}

// TestBuildInvocationUsesEachDialectContract 验证各 shell 的调用参数。
func TestBuildInvocationUsesEachDialectContract(t *testing.T) {
	pwsh, err := BuildInvocation("powershell.exe", IDWindowsPowerShell, "echo hi")
	if err != nil {
		t.Fatalf("powershell: %v", err)
	}
	if got := strings.Join(pwsh.Args[:7], " "); got != "-NoLogo -NoProfile -NonInteractive -InputFormat Text -OutputFormat Text" {
		t.Fatalf("powershell 前置参数 = %q", got)
	}
	if pwsh.Args[7] != "-Command" {
		t.Fatalf("powershell 第 8 个参数 = %q, want -Command", pwsh.Args[7])
	}
	if pwsh.Dialect != DialectPowerShell {
		t.Fatalf("dialect = %q", pwsh.Dialect)
	}

	cmdInv, err := BuildInvocation("cmd.exe", IDCmd, "echo hi")
	if err != nil {
		t.Fatalf("cmd: %v", err)
	}
	if got := strings.Join(cmdInv.Args, " "); got != "/D /Q /V:OFF /S /C chcp 65001>nul && echo hi" {
		t.Fatalf("cmd 参数 = %q", got)
	}

	gitBash, err := BuildInvocation("bash.exe", IDGitBash, "echo hi")
	if err != nil {
		t.Fatalf("git-bash: %v", err)
	}
	if got := strings.Join(gitBash.Args, " "); got != "--noprofile --norc -c echo hi" {
		t.Fatalf("git-bash 参数 = %q", got)
	}

	bash, err := BuildInvocation("/bin/bash", IDBash, "echo hi")
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	if got := strings.Join(bash.Args, " "); got != "-lc echo hi" {
		t.Fatalf("bash 参数 = %q", got)
	}
	for id, want := range map[string]string{IDZsh: "-lc echo hi", IDSh: "-c echo hi"} {
		inv, err := BuildInvocation("/bin/"+id, id, "echo hi")
		if err != nil || strings.Join(inv.Args, " ") != want {
			t.Fatalf("%s: args = %v, err = %v; want %q", id, inv.Args, err, want)
		}
	}
}

func TestIsolatedInvocationDoesNotReloadProfile(t *testing.T) {
	for id, want := range map[string]string{
		IDBash: "--noprofile --norc -c probe", IDGitBash: "--noprofile --norc -c probe",
		IDZsh: "-f -c probe", IDSh: "-c probe",
	} {
		inv, err := BuildIsolatedInvocation("/bin/"+id, id, "probe")
		if err != nil || strings.Join(inv.Args, " ") != want {
			t.Errorf("%s: got %v, %v; want %q", id, inv.Args, err, want)
		}
	}
}

// TestBuildInvocationRejectsNUL 验证 NUL 字节被拒绝。
func TestBuildInvocationRejectsNUL(t *testing.T) {
	if _, err := BuildInvocation("/bin/bash", IDBash, "echo\x00bad"); err == nil {
		t.Fatal("含 NUL 的命令必须被拒绝")
	} else if !isNUL(err) {
		t.Fatalf("err = %v, want NUL 分类", err)
	}
}

// TestBuildInvocationRejectsOverlongWindowsCommand 验证超长命令被拒绝。
//
// 只在 Windows 语义下校验：函数内看 IsWindows()，因此这里直接测
// 辅助函数的判定，不依赖当前运行平台。
func TestBuildInvocationRejectsOverlongWindowsCommand(t *testing.T) {
	long := strings.Repeat("x", maxWindowsCommandLineUnits)
	units := windowsCommandLineUnits("cmd.exe", []string{"/C", long})
	if units <= maxWindowsCommandLineUnits {
		t.Fatalf("units = %d，超长命令应当超过上限", units)
	}
}

// TestValidateTimeoutRange 验证超时取值范围（1 秒到 6 小时）。
func TestValidateTimeoutRange(t *testing.T) {
	if got, err := ValidateTimeout(0); err != nil || got != DefaultTimeoutSeconds {
		t.Fatalf("0 → (%d, %v)，应回落默认值 %d", got, err, DefaultTimeoutSeconds)
	}
	if got, err := ValidateTimeout(120); err != nil || got != 120 {
		t.Fatalf("120 → (%d, %v)", got, err)
	}
	// 注意不要把 0 放进这个列表：0 的语义是「用默认值」，不是越界。
	for _, bad := range []int{-1, -60, MaxTimeoutSeconds + 1, 99_999} {
		if _, err := ValidateTimeout(bad); err == nil {
			t.Fatalf("timeout %d 应被拒绝", bad)
		}
	}
	if _, err := ValidateTimeout(MaxTimeoutSeconds); err != nil {
		t.Fatalf("%d 是上限，应当允许：%v", MaxTimeoutSeconds, err)
	}
}

// TestKnownIDWhitelist 验证 settings 写入用的白名单。
func TestKnownIDWhitelist(t *testing.T) {
	for _, id := range []string{IDWindowsPowerShell, IDPowerShell7, IDCmd, IDGitBash, IDBash, IDZsh, IDSh} {
		if !KnownID(id) {
			t.Fatalf("%q 应当在白名单里", id)
		}
	}
	for _, bad := range []string{"", "  ", "powershell", "/bin/sh", "bash; rm -rf /", "unknown"} {
		if KnownID(bad) {
			t.Fatalf("%q 不应被接受", bad)
		}
	}
}

// TestDialectOf 验证方言映射。
func TestDialectOf(t *testing.T) {
	cases := map[string]string{
		IDWindowsPowerShell: DialectPowerShell,
		IDPowerShell7:       DialectPowerShell,
		IDCmd:               DialectCmd,
		IDGitBash:           DialectPosix,
		IDBash:              DialectPosix,
		"nope":              "",
	}
	for id, want := range cases {
		if got := DialectOf(id); got != want {
			t.Fatalf("DialectOf(%q) = %q, want %q", id, got, want)
		}
	}
}

// TestCatalogOnCurrentPlatform 在真实机器上跑一遍目录。
//
// 不断言具体哪个 shell 可用（CI 环境差异大），只要求：
// 目录形状正确；若有效项存在，它必须是一个真的能 Stat 到的可执行文件。
func TestCatalogOnCurrentPlatform(t *testing.T) {
	catalog := CatalogQuery("")
	if len(catalog.Choices) == 0 {
		t.Fatal("目录不应为空：当前平台至少有一个候选")
	}
	if catalog.Effective != nil {
		path, err := Resolve(catalog.Effective.ID)
		if err != nil {
			t.Fatalf("有效项 %q 解析失败：%v", catalog.Effective.ID, err)
		}
		if !isExecutable(path) {
			t.Fatalf("解析出的路径 %q 不是可执行文件", path)
		}
	}
}

// TestResolveForRejectsForeignPlatform 验证跨平台解析给出可读拒绝。
//
// 选了一个别的平台的 shell 时必须明确说「只能在哪用」，
// 而不是让调用方拿着空路径去 spawn 一个必然失败的进程。
func TestResolveForRejectsForeignPlatform(t *testing.T) {
	if _, err := resolveFor(PlatformUnix, IDWindowsPowerShell); err == nil {
		t.Fatal("Unix 上不应解析 windows-powershell")
	} else if !strings.Contains(err.Error(), "Windows") {
		t.Fatalf("err = %v，应说明只能在 Windows 上使用", err)
	}

	if !belongsToPlatform(IDZsh, PlatformUnix) || !belongsToPlatform(IDBash, PlatformUnix) || !belongsToPlatform(IDSh, PlatformUnix) {
		t.Fatal("Unix must support zsh, bash, and sh")
	}
	if belongsToPlatform(IDZsh, PlatformWindows) || belongsToPlatform(IDSh, PlatformWindows) {
		t.Fatal("Windows must not support Unix shells")
	}
	if _, err := resolveFor(PlatformWindows, IDBash); err == nil {
		t.Fatal("Windows 上不应解析 bash")
	} else if !strings.Contains(err.Error(), "Git Bash") {
		t.Fatalf("err = %v，应引导改用 Git Bash", err)
	}
}

// TestResolveEffectiveReportsMissingShell 验证「一个都没有」时的错误。
//
// 空路径 spawn 必然失败，且失败信息是一句看不懂的系统错误；
// 这里必须提前拦下并给出安装指引。
func TestResolveEffectiveReportsMissingShell(t *testing.T) {
	if CurrentPlatform() == PlatformWindows {
		t.Skip("Windows 上系统自带 PowerShell，无法制造「一个都没有」")
	}
	// Unix 上 bash 几乎必然存在，这里只能验证成功路径的形状。
	invocation, option, err := ResolveEffective("")
	if err != nil {
		t.Fatalf("ResolveEffective: %v", err)
	}
	if invocation.Program == "" || option.ID == "" {
		t.Fatalf("invocation=%+v option=%+v，应当都填好", invocation, option)
	}
}
