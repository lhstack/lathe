package shell

import (
	"os"
	"os/exec"
	"path/filepath"
)

// resolveFor 解析某 ID 在当前平台上的可执行文件。
//
// 返回错误文案会直接进界面，因此写中文并指明查过的位置——
// 用户据此就能自己修安装或 PATH，而不是猜「为什么选了却不能用」。
func resolveFor(platform Platform, id string) (string, error) {
	if DialectOf(id) == "" {
		return "", &invocationError{kind: "unknown", msg: "未知的 shell 标识 " + id}
	}
	if !belongsToPlatform(id, platform) {
		return "", &invocationError{kind: "platform", msg: unsupportedShellOnPlatform(id)}
	}

	switch id {
	case IDWindowsPowerShell:
		return findWindowsPowerShell()
	case IDPowerShell7:
		return findPowerShell7()
	case IDCmd:
		return findCmd()
	case IDGitBash:
		return findGitBash()
	case IDBash, IDZsh, IDSh:
		return findUnixShell(id)
	default:
		return "", &invocationError{kind: "unknown", msg: "未知的 shell 标识 " + id}
	}
}

func unsupportedShellOnPlatform(id string) string {
	switch id {
	case IDBash:
		return "bash 只能在 Unix 上使用；Windows 请选择 Git Bash"
	case IDZsh:
		return id + " 仅支持 Unix 系统"
	case IDSh:
		return id + " 仅支持 Unix 系统"
	default:
		return id + " 只能在 Windows 上使用"
	}
}

// findWindowsPowerShell 定位 PowerShell 5.1。
//
// 系统自带的位置优先（不受 PATH 污染影响），再退回 PATH。
func findWindowsPowerShell() (string, error) {
	if root := os.Getenv("SystemRoot"); root != "" {
		candidate := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath("powershell.exe"); err == nil {
		return path, nil
	}
	return "", &invocationError{kind: "missing", msg: missingDetail(IDWindowsPowerShell)}
}

// findPowerShell7 定位 PowerShell 7。
//
// 机器级安装落在 %ProgramFiles%\PowerShell\7；Store / 用户级 / 便携版
// 只通过 PATH 出现，所以两处都要探。
func findPowerShell7() (string, error) {
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
		if root == "" {
			continue
		}
		candidate := filepath.Join(root, "PowerShell", "7", "pwsh.exe")
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath("pwsh.exe"); err == nil {
		return path, nil
	}
	return "", &invocationError{kind: "missing", msg: missingDetail(IDPowerShell7)}
}

// findCmd 定位 cmd.exe：ComSpec 优先，其次系统目录，最后 PATH。
func findCmd() (string, error) {
	if comspec := os.Getenv("ComSpec"); comspec != "" && isExecutable(comspec) {
		return comspec, nil
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		candidate := filepath.Join(root, "System32", "cmd.exe")
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath("cmd.exe"); err == nil {
		return path, nil
	}
	return "", &invocationError{kind: "missing", msg: missingDetail(IDCmd)}
}

// findGitBash 定位 Git for Windows 的 bash。
//
// 先探几个常见的安装目录（用户没把 bin 加进 PATH 的机器很常见），
// 再退回 PATH 里的 bash.exe。
func findGitBash() (string, error) {
	// 每个根都单独 Join：某个环境变量为空时 filepath.Join 会产出
	// 相对路径（如 Git\bin\bash.exe），stat 它等于拿 cwd 赌运气。
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
		if root == "" {
			continue
		}
		if path, ok := firstExecutable(
			filepath.Join(root, "Git", "bin", "bash.exe"),
			filepath.Join(root, "Git", "usr", "bin", "bash.exe"),
		); ok {
			return path, nil
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		if path, ok := firstExecutable(filepath.Join(local, "Programs", "Git", "bin", "bash.exe")); ok {
			return path, nil
		}
	}
	if path, err := exec.LookPath("bash.exe"); err == nil {
		return path, nil
	}
	return "", &invocationError{kind: "missing", msg: missingDetail(IDGitBash)}
}

// firstExecutable 返回第一个存在的候选路径。
func firstExecutable(candidates ...string) (string, bool) {
	for _, candidate := range candidates {
		if isExecutable(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// findUnixShell 优先检查系统与包管理器的固定路径，再使用 PATH。
// Finder/Dock 启动的进程 PATH 往往很短，不能只查裸命令名。
func findUnixShell(id string) (string, error) {
	for _, dir := range []string{"/bin", "/usr/bin", "/usr/local/bin", "/opt/homebrew/bin"} {
		if path, err := exec.LookPath(filepath.Join(dir, id)); err == nil {
			return path, nil
		}
	}
	if path, err := exec.LookPath(id); err == nil {
		return path, nil
	}
	return "", &invocationError{kind: "missing", msg: missingDetail(id)}
}

// isExecutable 判断路径是否是一个可执行文件。
func isExecutable(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return true
}
