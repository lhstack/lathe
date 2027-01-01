package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

// A plan is derived locally, both for the confirmation dialog and again under
// the install lock. Neither package names nor command lines come from RPC.
type installPlan struct {
	program string
	args    []string
	hint    string
}

func (m *Manager) Install(protocol, manager, action string) (Snapshot, error) {
	if !isClient(protocol) {
		return Snapshot{}, errors.New("不支持的客户端")
	}
	return m.runInstall(protocol, manager, action)
}

func (m *Manager) InstallManager(name, installer, action string) (Snapshot, error) {
	if !isManager(name) {
		return Snapshot{}, errors.New("不支持的包管理器或操作")
	}
	return m.runInstall(name, installer, action)
}

func (m *Manager) execute(job *installJob) (Snapshot, error) {
	ctx, target, action := job.ctx, job.state.Target, job.state.Action
	confirmed := job.plan
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	env, err := m.environment(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	before := m.version(ctx, env, target)
	if before.Problem != "" {
		return Snapshot{}, fmt.Errorf("无法确认当前版本：%s", before.Problem)
	}
	if action == "update" && !before.Update {
		return Snapshot{}, errors.New("没有确认可用的更新，请重新检查版本")
	}
	if action == "install" && !before.Missing {
		return Snapshot{}, errors.New("已安装，请重新检查版本")
	}

	plan := confirmed
	if isManager(target) {
		npm := before
		if target != "npm" {
			npm = m.version(ctx, env, "npm")
			if npm.Problem != "" {
				return Snapshot{}, fmt.Errorf("无法使用 npm 安装：%s", npm.Problem)
			}
		}
		plan = managerPlan(env, target, npm.Installed != "")
		if plan.program != confirmed.program {
			return Snapshot{}, errors.New("安装方式不可用或已改变，请重新检测并确认")
		}
	} else if manager := m.version(ctx, env, plan.program); manager.Installed == "" {
		if manager.Problem != "" {
			return Snapshot{}, fmt.Errorf("无法使用 %s 安装：%s", plan.program, manager.Problem)
		}
		return Snapshot{}, fmt.Errorf("%s 不可用，请先检查或安装该包管理器", plan.program)
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if plan.program == "pnpm" {
		env, err = m.pnpmInstallEnv(ctx, env, job.state.PrivateDir)
		if err != nil {
			return Snapshot{}, err
		}
	}
	if err := m.install(ctx, env, plan.program, plan.args); err != nil {
		return Snapshot{}, err
	}
	m.jobMu.Lock()
	if ctx.Err() != nil {
		m.jobMu.Unlock()
		return Snapshot{}, ctx.Err()
	}
	job.state.Phase = "checking"
	m.jobMu.Unlock()
	// An installer can change both the profile and the selected toolchain.
	after, err := m.status(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return Snapshot{}, ctx.Err()
		}
		return Snapshot{}, fmt.Errorf("安装命令已完成，但重新检测 Shell 失败：%w", err)
	}
	var checked Version
	for _, c := range after.Clients {
		if c.Protocol == target {
			checked = c.Version
		}
	}
	for _, pm := range after.Managers {
		if pm.Name == target {
			checked = pm.Version
		}
	}
	if checked.Problem != "" {
		return Snapshot{}, fmt.Errorf("安装命令已完成，但复检失败：%s", checked.Problem)
	}
	if checked.Installed == "" || (action == "update" && !hasUpdate(before.Installed, checked.Installed)) {
		return Snapshot{}, errors.New("安装命令已完成，但复检未找到新版本。请检查运行账号的全局安装目录和 PATH 顺序，必要时重启 Lathe 后重新检测")
	}
	return after, nil
}

func managerPlan(env commandEnv, name string, npmReady bool) installPlan {
	if npmReady {
		return installPlan{program: "npm", args: []string{"install", "-g", name + "@latest"}}
	}
	if name != "npm" {
		return installPlan{hint: "请先选择 npm 并完成安装或修复，再用 npm 安装或更新 " + name + "。"}
	}
	return nodePlan(runtime.GOOS, os.Geteuid() == 0, func(program string) bool {
		_, err := env.locate(program)
		return err == nil
	})
}

// Only use an existing installer and the running account's privileges. Never
// invoke sudo, an interactive shell, a downloaded script or a privilege prompt.
func nodePlan(platform string, root bool, available func(string) bool) installPlan {
	if (platform == "darwin" || platform == "linux") && available("brew") && !root {
		return installPlan{program: "brew", args: []string{"install", "node"}}
	}
	switch platform {
	case "windows":
		if available("winget") {
			return installPlan{program: "winget", args: []string{"install", "--id", "OpenJS.NodeJS.LTS", "--exact", "--source", "winget", "--scope", "user", "--silent", "--disable-interactivity"}}
		}
	case "linux":
		if root {
			for _, p := range []installPlan{
				{program: "apt-get", args: []string{"install", "-y", "--no-install-recommends", "nodejs", "npm"}},
				{program: "dnf", args: []string{"install", "-y", "nodejs", "npm"}},
				{program: "apk", args: []string{"add", "--no-cache", "nodejs", "npm"}},
			} {
				if available(p.program) {
					return p
				}
			}
		}
		return installPlan{hint: "请用发行版包管理器安装 nodejs 和 npm，或为 Lathe 运行账号安装 Node.js LTS 并配置登录 Shell 的 PATH。不会自动提权。"}
	}
	return installPlan{hint: "请为 Lathe 运行账号安装 Node.js LTS（含 npm），将其加入 PATH 后重启 Lathe 并重新检测。"}
}

func installPackage(parent context.Context, env commandEnv, name string, args []string) error {
	x, err := env.locate(name)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "lathe-install-*")
	if err != nil {
		return errors.New("无法创建安装目录，请检查临时目录权限")
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	vars := append(baseEnv(), "CI=1", "NONINTERACTIVE=1", "DEBIAN_FRONTEND=noninteractive", "HOMEBREW_NO_AUTO_UPDATE=1", "NPM_CONFIG_UPDATE_NOTIFIER=false")
	cmd, err := x.packageCommand(dir, vars, args...)
	if err != nil {
		return err
	}
	var output bounded
	if err := runCommand(ctx, cmd, &output); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s 安装中止：%w", name, ctx.Err())
		}
		text := strings.ToLower(output.String())
		if name == "pnpm" && pnpmPathMismatch(text) {
			return errPNPMPath
		}
		if installPermissionDenied(text) {
			return fmt.Errorf("%s 安装权限不足，请为 Lathe 运行账号配置可写的安装目录或手动安装，不会自动提权", name)
		}
		if name == "pnpm" && missingPNPMBin(text) {
			return errPNPMDir
		}
		if strings.Contains(text, "enotfound") || strings.Contains(text, "etimedout") || strings.Contains(text, "econnreset") || strings.Contains(text, "err_pnpm_meta_fetch_fail") {
			return fmt.Errorf("%s 无法连接软件源，请检查网络和源地址", name)
		}
		return fmt.Errorf("%s 安装失败：%w，请检查软件源、运行环境及全局安装目录", name, err)
	}
	return nil
}

func installPermissionDenied(text string) bool {
	for _, token := range []string{"eacces", "eperm", "permission denied", "access is denied", "not writable", "operation not permitted", "拒绝访问", "权限不够"} {
		if strings.Contains(text, token) {
			return true
		}
	}
	return false
}
