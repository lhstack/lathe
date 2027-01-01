package cli

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
)

// The ID identifies a single install, not just a package. In particular, a
// delayed cancel from a closed dialog must never cancel a subsequent retry.
type InstallState struct {
	ID         string `json:"id"`
	Target     string `json:"target"`
	Installer  string `json:"installer"`
	Action     string `json:"action"`
	PrivateDir bool   `json:"privateDir"`
	Phase      string `json:"phase"`
	Problem    string `json:"problem,omitempty"`
}

type installJob struct {
	state  InstallState
	plan   installPlan
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func (m *Manager) StartInstall(target, installer, action string, privateDir bool) (InstallState, error) {
	job, err := m.reserveInstall(target, installer, action, privateDir)
	if err != nil {
		return InstallState{}, err
	}
	m.jobMu.Lock()
	initial := job.state
	m.jobMu.Unlock()
	go m.finishInstall(job)
	return initial, nil
}

// The most recent result stays available for a dialog that was closed or
// unmounted. No process output, file paths or arguments are exposed.
func (m *Manager) InstallStatus() InstallState {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	if m.job == nil {
		return InstallState{}
	}
	return m.job.state
}

func (m *Manager) CancelInstall(id string) (InstallState, error) {
	m.jobMu.Lock()
	job := m.job
	if id == "" || job == nil || job.state.ID != id {
		m.jobMu.Unlock()
		return InstallState{}, errors.New("该安装任务已结束或已被替换，请重新查看当前任务")
	}
	if job.state.Phase == "running" {
		job.state.Phase = "cancelling"
		job.cancel()
	}
	m.jobMu.Unlock()
	// Do not report cancellation until the process tree has been reaped and
	// the install lock released. If checking already began, report its result.
	<-job.done
	return job.state, nil
}

func (m *Manager) runInstall(target, installer, action string) (Snapshot, error) {
	job, err := m.reserveInstall(target, installer, action, false)
	if err != nil {
		return Snapshot{}, err
	}
	return m.finishInstall(job)
}

func isClient(name string) bool { return slices.Contains(clientProtocols, name) }

func isManagerInstaller(name string) bool {
	return slices.Contains([]string{"npm", "brew", "winget", "apt-get", "dnf", "apk"}, name)
}

func (m *Manager) reserveInstall(target, installer, action string, privateDir bool) (*installJob, error) {
	plan := installPlan{program: installer}
	if isClient(target) {
		args, err := installArgs(target, installer, action)
		if err != nil {
			return nil, err
		}
		plan.args = args
	} else if !isManager(target) || (action != "install" && action != "update") || !isManagerInstaller(installer) {
		return nil, errors.New("不支持的包管理器或操作")
	}
	if privateDir && installer != "pnpm" {
		return nil, errors.New("仅可为 pnpm 安装客户端选择专用目录")
	}
	if !m.mu.TryLock() {
		return nil, errors.New("正在检查或安装 CLI，请稍后再试")
	}
	if err := m.ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	ctx, cancel := context.WithCancel(m.ctx)
	job := &installJob{ctx: ctx, cancel: cancel, done: make(chan struct{}), plan: plan,
		state: InstallState{ID: uuid.NewString(), Target: target, Installer: installer, Action: action, PrivateDir: privateDir, Phase: "running"}}
	m.jobMu.Lock()
	m.job = job
	m.jobMu.Unlock()
	return job, nil
}

func (m *Manager) finishInstall(job *installJob) (Snapshot, error) {
	if m.checked != nil {
		m.checked()
	}
	result, err := m.execute(job)
	m.jobMu.Lock()
	switch {
	case job.ctx.Err() != nil:
		job.state.Phase = "cancelled"
		err = job.ctx.Err()
	case err != nil:
		job.state.Phase, job.state.Problem = "failed", err.Error()
	default:
		job.state.Phase = "succeeded"
	}
	job.cancel()
	m.mu.Unlock()
	close(job.done)
	m.jobMu.Unlock()
	if m.checked != nil && m.ctx.Err() == nil {
		m.checked()
	}
	return result, err
}
