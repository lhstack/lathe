//go:build !web

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"lathe/internal/shell"
)

// Only version numbers and predefined installation choices cross the UI boundary.
// The shell, its executable, command arguments and environment are owned here.
type Toolchain struct {
	ShellID string       `json:"shellId"`
	Shell   string       `json:"shell"`
	Tools   []ToolStatus `json:"tools"`
}

type ToolStatus struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Problem string `json:"problem,omitempty"`
	Method  string `json:"method,omitempty"`
	Plan    string `json:"plan,omitempty"`
	command string // backend-only; executed from the fresh preflight, never from RPC
}

type packageShell struct {
	program string
	option  shell.Option
	run     func(context.Context, shell.Invocation, bool) (string, error)
}

var packageTools = [...]string{"node", "npm", "pnpm", "bun"}

func (m *Manager) Toolchain() (Toolchain, error) {
	if err := m.waitReady(); err != nil {
		return Toolchain{}, err
	}
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	chain := m.chain
	chain.Tools = slices.Clone(chain.Tools)
	return chain, m.chainErr
}

func (m *Manager) setToolchain(chain Toolchain, err error) {
	m.stateMu.Lock()
	m.chain, m.chainErr = chain, err
	m.stateMu.Unlock()
}

// Bind the confirmation to a specific installer and shell. If another process
// changed the environment meanwhile, require a new decision rather than retrying.
func (m *Manager) InstallTool(name, method, shellID string) (Toolchain, error) {
	if !m.tryInstallLock() {
		return Toolchain{}, errors.New("正在检查或安装 CLI，请稍后再试")
	}
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return Toolchain{}, err
	}
	s, err := m.packageShell()
	if err != nil {
		return Toolchain{}, err
	}
	if s.option.ID != shellID {
		return Toolchain{}, errors.New("生效 Shell 已变更，请重新检测并确认")
	}
	before, err := s.detect(m.ctx)
	m.setToolchain(before, err)
	if err != nil {
		return Toolchain{}, err
	}
	target := before.lookup(name)
	if target == nil || target.Version != "" || method == "" || method != target.Method {
		return Toolchain{}, errors.New("工具或安装方式不可用，请重新检测并确认")
	}
	if err := s.install(m.ctx, target.command, target.Plan); err != nil {
		return Toolchain{}, err
	}
	m.refreshLocal()
	after, err := m.Toolchain()
	if err != nil {
		return Toolchain{}, err
	}
	if after.lookup(name).Version == "" {
		return Toolchain{}, errors.New("安装命令已结束，但当前 Shell 中仍不可用。请检查 PATH，必要时重启 Lathe 后重新检测")
	}
	return after, nil
}

func (c Toolchain) lookup(name string) *ToolStatus {
	for i := range c.Tools {
		if c.Tools[i].Name == name {
			return &c.Tools[i]
		}
	}
	return nil
}

func resolvePackageShell(configured string) (packageShell, error) {
	inv, option, err := shell.ResolveEffective(configured)
	if err != nil {
		return packageShell{}, err
	}
	return packageShell{program: inv.Program, option: option, run: runPackageCommand}, nil
}

func (s packageShell) detect(ctx context.Context) (Toolchain, error) {
	c := Toolchain{ShellID: s.option.ID, Shell: s.option.Label, Tools: make([]ToolStatus, len(packageTools))}
	var wg sync.WaitGroup
	for i, name := range packageTools {
		wg.Go(func() { c.Tools[i] = s.probe(ctx, name) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Toolchain{}, err
	}
	// Standalone pnpm and Bun can work without the node executable. Only
	// offer Node setup for pnpm if the actual pnpm probe also failed.
	node := c.lookup("node").Version != ""
	npm := node && c.lookup("npm").Version != ""
	var unavailable string
	if !npm {
		if runtime.GOOS == "windows" {
			if s.probe(ctx, "winget").Version == "" {
				unavailable = "WinGet 不可用，请安装或修复应用安装程序，或手动安装所需工具后重新检测"
			}
		} else if s.probe(ctx, "brew").Version == "" {
			unavailable = "Homebrew 不可用，请手动安装所需工具后重新检测"
		}
		if err := ctx.Err(); err != nil {
			return Toolchain{}, err
		}
	}
	for i := range c.Tools {
		t := &c.Tools[i]
		if !node && (t.Name == "npm" || t.Name == "pnpm" && t.Version == "") {
			t.Version, t.Problem = "", "请先安装 Node.js"
			continue
		}
		if t.Version != "" {
			continue
		}
		if unavailable != "" {
			t.Problem += "；" + unavailable
			continue
		}
		plan := toolInstallPlan(t.Name, npm, runtime.GOOS)
		t.Method, t.Plan, t.command = plan.method, plan.description, plan.command
	}
	return c, nil
}

func (s packageShell) probe(parent context.Context, name string) ToolStatus {
	t := ToolStatus{Name: name}
	switch name {
	case "node", "npm", "pnpm", "bun", "winget", "brew":
	default:
		t.Problem = "不支持的工具"
		return t
	}
	inv, err := s.invocation(name + " --version")
	if err != nil {
		t.Problem = "无法构造版本检查命令"
		return t
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	text, err := s.run(ctx, inv, false)
	if ctx.Err() == context.DeadlineExceeded {
		t.Problem = "版本检查超时"
		return t
	}
	if err != nil {
		t.Problem = "未安装或无法运行"
		return t
	}
	// Ignore login profile banners, never return arbitrary child output.
	text = strings.TrimSpace(text)
	if name == "brew" {
		for line := range strings.SplitSeq(text, "\n") {
			if version, ok := strings.CutPrefix(line, "Homebrew "); ok {
				text = strings.TrimSpace(version)
				break
			}
		}
	}
	v := strings.TrimPrefix(strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:]), "v")
	if len(v) > 80 || !releasePattern.MatchString(v) {
		t.Problem = "无法识别版本"
		return t
	}
	t.Version = v
	return t
}

type toolPlan struct{ method, description, command string }

// No URL, path, argument or command fragment provided by the renderer is run.
func toolInstallPlan(name string, npm bool, platform string) toolPlan {
	if name == "bun" && npm {
		return toolPlan{"npm", "使用 npm 全局安装 Bun（npm install -g bun）", "npm install -g bun"}
	}
	if name == "pnpm" && npm {
		return toolPlan{"npm", "使用 npm 全局安装 pnpm@latest", "npm install -g pnpm@latest"}
	}
	if platform == "windows" {
		const flags = " --exact --source winget --disable-interactivity"
		switch name {
		case "node":
			return toolPlan{"winget", "使用 WinGet 安装 Node.js LTS（含 npm）", "winget install --id OpenJS.NodeJS.LTS" + flags}
		case "npm":
			return toolPlan{"winget", "使用 WinGet 修复 Node.js LTS 及其附带的 npm", "winget repair --id OpenJS.NodeJS.LTS" + flags}
		case "pnpm":
			return toolPlan{"winget", "使用 WinGet 安装 pnpm", "winget install --id pnpm.pnpm" + flags}
		case "bun":
			return toolPlan{"winget", "使用 WinGet 独立安装 Bun", "winget install --id Oven-sh.Bun" + flags}
		}
	} else {
		switch name {
		case "node":
			return toolPlan{"brew", "使用 Homebrew 安装 Node.js（含 npm）", "brew install node"}
		case "npm":
			return toolPlan{"brew", "使用 Homebrew 重新安装 Node.js 以修复 npm，可能改变 Node.js 版本", "brew reinstall node"}
		case "pnpm":
			return toolPlan{"brew", "使用 Homebrew 安装 pnpm", "brew install pnpm"}
		case "bun":
			return toolPlan{"brew", "使用 Homebrew 独立安装 Bun", "brew install oven-sh/bun/bun"}
		}
	}
	return toolPlan{}
}

// installArgs has already restricted the manager, action and package. Probe
// that exact manager again; a fallback is suggested only before confirmation.
func (m *Manager) installPackage(ctx context.Context, name, shellID string, args []string) error {
	s, err := m.packageShell()
	if err != nil {
		return err
	}
	if shellID == "" || shellID != s.option.ID {
		return errors.New("生效 Shell 已变更，请重新检测并确认")
	}
	if s.probe(ctx, name).Version == "" || (name == "npm" && s.probe(ctx, "node").Version == "") {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("确认的包管理器不可用，请重新检测后选择")
	}
	if s.option.Dialect == shell.DialectPowerShell {
		args[2] = "'" + args[2] + "'"
	}
	return s.install(ctx, name+" "+strings.Join(args, " "), name+" 全局安装 CLI")
}

func (s packageShell) install(parent context.Context, script, description string) error {
	inv, err := s.invocation(script)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	output, err := s.run(ctx, inv, true)
	if ctx.Err() != nil {
		return fmt.Errorf("安装已取消或超时：%w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("%s失败：%s；未尝试其他方式", description, installDiagnostic(output, err))
	}
	return nil
}

// Only known categories and the numeric exit code may leave this package.
func installDiagnostic(output string, err error) string {
	text := strings.ToUpper(output)
	reason := "请检查安装工具和全局安装目录"
	for _, item := range []struct{ markers, hint string }{
		{"EACCES|EPERM|ACCESS IS DENIED|PERMISSION DENIED|0X80070005|拒绝访问", "写入权限不足或文件被占用，请检查全局安装目录的权限"},
		{"ENOSPC|0X80070070|NO SPACE LEFT", "磁盘空间不足"},
		{"EEXIST|ALREADY EXISTS|已存在", "安装目标已存在，请检查全局安装目录和 PATH 优先级"},
		{"CERT_|CERTIFICATE|SELF_SIGNED|证书", "证书验证失败，请检查网络代理和证书配置"},
		{"E401|E403|401 UNAUTHORIZED|403 FORBIDDEN", "软件源拒绝访问，请检查源的访问权限"},
		{"E404|ETARGET|NO PACKAGE FOUND|未找到匹配", "软件源未找到目标包或版本，请检查软件源"},
		{"ENOTFOUND|ECONN|ETIMEDOUT|EAI_AGAIN|NETWORK|网络", "无法连接软件源，请检查网络、代理和软件源配置"},
		{"EBADPLATFORM|UNSUPPORTED PLATFORM|UNSUPPORTED ARCH", "安装包不支持当前系统或处理器架构"},
		{"COMMANDNOTFOUND|NOT RECOGNIZED|COMMAND NOT FOUND|不是内部或外部命令", "找不到安装工具，请检查 PATH 并重新检测"},
	} {
		matched := false
		for marker := range strings.SplitSeq(item.markers, "|") {
			if strings.Contains(text, marker) {
				matched = true
				break
			}
		}
		if matched {
			reason = item.hint
			break
		}
	}
	var code commandExit
	if errors.As(err, &code) {
		return fmt.Sprintf("%s（退出码 %d）", reason, code)
	}
	return reason
}

// PowerShell can prefer a .ps1 shim that is not executable under the machine's
// policy. Use the published .cmd/.exe application for both actions, without
// changing the execution policy. The program and arguments are fixed above.
func (s packageShell) invocation(script string) (shell.Invocation, error) {
	if s.option.Dialect == shell.DialectPowerShell {
		name, args, _ := strings.Cut(script, " ")
		script = "& (Get-Command -Name '" + name + "' -CommandType Application -ErrorAction Stop | Select-Object -First 1) " + args
	}
	return shell.BuildInvocation(s.program, s.option.ID, script)
}

func runPackageCommand(ctx context.Context, inv shell.Invocation, install bool) (string, error) {
	dir, err := os.MkdirTemp("", "lathe-package-*")
	if err != nil {
		return "", errors.New("无法创建包管理器临时目录")
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(inv.Program, inv.Args...)
	cmd.Dir = dir
	cmd.Env = append(baseEnv(), "NO_COLOR=1", "NO_UPDATE_NOTIFIER=1", "COREPACK_ENABLE_AUTO_PIN=0")
	for _, key := range []string{"PNPM_HOME", "BUN_INSTALL", "NPM_CONFIG_PREFIX", "COREPACK_HOME", "NVM_HOME", "NVM_SYMLINK", "VOLTA_HOME"} {
		if v := os.Getenv(key); v != "" {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	if !install {
		// Running a Corepack shim must never bootstrap a manager on detection.
		cmd.Env = append(cmd.Env, "COREPACK_ENABLE_NETWORK=0", "COREPACK_DEFAULT_TO_LATEST=0", "NPM_CONFIG_OFFLINE=true")
		return capture(ctx, cmd)
	}
	var output bounded
	err = runCommand(ctx, cmd, &output)
	return output.String(), err
}
