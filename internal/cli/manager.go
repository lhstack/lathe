package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"lathe/internal/config"
)

type Snapshot struct {
	Shell     string          `json:"shell"`
	CheckedAt int64           `json:"checkedAt"`
	Clients   []Status        `json:"clients"`
	Managers  []ManagerStatus `json:"managers"`
}

type Status struct {
	Protocol string `json:"protocol"`
	Version
}

type ManagerStatus struct {
	Name string `json:"name"`
	Version
	Installer string `json:"installer,omitempty"`
	Command   string `json:"command,omitempty"`
	Hint      string `json:"hint,omitempty"`
	PNPMDir   string `json:"pnpmDir,omitempty"`
}

type Version struct {
	Missing         bool   `json:"missing"`
	Installed       string `json:"installed"`
	Latest          string `json:"latest"`
	Update          bool   `json:"update"`
	Problem         string `json:"problem,omitempty"`
	RegistryProblem string `json:"registryProblem,omitempty"`
}

var clientProtocols = []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI}
var managerNames = []string{"npm", "pnpm", "bun"}

func isManager(name string) bool {
	return name == "npm" || name == "pnpm" || name == "bun"
}

func packageName(protocol string) string {
	switch protocol {
	case config.ProtocolCodexCLI:
		return "@openai/codex"
	case config.ProtocolClaudeCLI:
		return "@anthropic-ai/claude-code"
	}
	return ""
}

// The cache contains only version numbers and timestamps. It is shared across
// restarts, not across providers; no configuration or credentials belong here.
type versionCache struct {
	Date      string            `json:"date"`
	Latest    map[string]string `json:"latest"`
	CheckedAt int64             `json:"checkedAt"`
}

type Manager struct {
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	mu          sync.Mutex // serialize detection, installs and the daily check
	file        string
	cache       versionCache
	latest      func(context.Context, string) (string, error)
	environment func(context.Context) (commandEnv, error)
	detect      func(context.Context, commandEnv, string) (string, error)
	install     func(context.Context, commandEnv, string, []string) error
	checked     func()
	dataDir     string
	pnpmProbe   func(context.Context, commandEnv) (string, error)
	jobMu       sync.Mutex // independent of mu: status and cancellation never queue behind an install
	job         *installJob
}

func NewManager(parent context.Context, dataDir string, configured func(context.Context) (string, error), checked func()) *Manager {
	ctx, cancel := context.WithCancel(parent)
	m := &Manager{ctx: ctx, cancel: cancel, done: make(chan struct{}), file: filepath.Join(dataDir, "cli-versions.json"), latest: latestVersion, detect: detectVersion, install: installPackage}
	m.checked = checked
	m.dataDir, m.pnpmProbe = dataDir, probePNPM
	m.environment = func(ctx context.Context) (commandEnv, error) {
		id, err := configured(ctx)
		if err != nil {
			return commandEnv{}, err
		}
		return clientEnvironment(ctx, id, dataDir)
	}
	if data, err := os.ReadFile(m.file); err == nil {
		var cached versionCache
		if json.Unmarshal(data, &cached) == nil {
			m.cache = cached
		}
	}
	go m.schedule()
	return m
}

func (m *Manager) Close() {
	m.cancel()
	<-m.done
	m.mu.Lock() // also wait for a manual command and its process tree
	m.mu.Unlock()
}

// Status(false) refreshes local executables, never the registry.
func (m *Manager) Status(refresh bool) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if refresh {
		if err := m.check(time.Now()); err != nil {
			if m.ctx.Err() != nil {
				return Snapshot{}, m.ctx.Err()
			}
			return Snapshot{}, errors.New("无法保存 CLI 版本检查结果，请检查应用数据目录权限")
		}
	}
	return m.status(m.ctx)
}

func (m *Manager) status(ctx context.Context) (Snapshot, error) {
	env, err := m.environment(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	out := Snapshot{Shell: env.shell, CheckedAt: m.cache.CheckedAt}
	for _, p := range clientProtocols {
		out.Clients = append(out.Clients, Status{Protocol: p, Version: m.version(ctx, env, p)})
	}
	var npmReady bool
	for _, name := range managerNames {
		out.Managers = append(out.Managers, ManagerStatus{Name: name, Version: m.version(ctx, env, name)})
		if name == "npm" {
			npmReady = out.Managers[len(out.Managers)-1].Installed != ""
		}
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	for i := range out.Managers {
		manager := &out.Managers[i]
		if manager.Name == "pnpm" && manager.Installed != "" {
			bin, err := m.pnpmProbe(ctx, env)
			if err != nil {
				manager.PNPMDir, manager.Hint = "error", err.Error()
			} else if bin == "" {
				manager.PNPMDir = "missing"
			} else {
				manager.PNPMDir = "configured"
			}
		}
		if !manager.Missing && !manager.Update {
			continue
		}
		plan := managerPlan(env, manager.Name, npmReady)
		manager.Installer = plan.program
		if plan.hint != "" {
			manager.Hint = plan.hint
		}
		if plan.program != "" {
			manager.Command = plan.program + " " + strings.Join(plan.args, " ")
		}
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	return out, nil
}

func (m *Manager) version(ctx context.Context, env commandEnv, key string) Version {
	v, err := m.detect(ctx, env, key)
	s := Version{Installed: v, Missing: errors.Is(err, errMissing)}
	if err != nil && !s.Missing {
		s.Problem = err.Error()
	}
	if latest := m.cache.Latest[key]; releasePattern.MatchString(latest) && len(latest) <= 80 {
		s.Latest = latest
		s.Update = hasUpdate(v, latest)
	} else if m.cache.CheckedAt > 0 {
		s.RegistryProblem = "未获取到 npm 最新版本，请检查网络后重试"
	}
	return s
}

func (m *Manager) schedule() {
	defer close(m.done)
	for m.ctx.Err() == nil {
		m.mu.Lock()
		now := time.Now()
		check := due(now, m.cache.Date)
		if check {
			if err := m.check(now); err != nil && m.ctx.Err() == nil {
				m.cache.Date = now.Format(time.DateOnly)
			}
		}
		m.mu.Unlock()
		if check && m.checked != nil && m.ctx.Err() == nil {
			m.checked()
		}
		// Bounded wakeups also handle suspend/resume, time zone and DST changes.
		timer := time.NewTimer(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)))
		select {
		case <-timer.C:
		case <-m.ctx.Done():
			timer.Stop()
			return
		}
	}
}

func due(now time.Time, last string) bool {
	return now.Hour() >= 6 && now.Format(time.DateOnly) != last
}

func (m *Manager) check(now time.Time) error {
	cache := versionCache{Date: m.cache.Date, CheckedAt: now.UnixMilli(), Latest: map[string]string{}}
	if now.Hour() >= 6 {
		cache.Date = now.Format(time.DateOnly)
	}
	// Bound the whole registry refresh to a single request timeout window.
	keys := append(clientProtocols[:len(clientProtocols):len(clientProtocols)], managerNames...)
	versions := make([]string, len(keys))
	var wg sync.WaitGroup
	for i, key := range keys {
		wg.Go(func() {
			if v, err := m.latest(m.ctx, key); err == nil {
				versions[i] = v
			}
		})
	}
	wg.Wait()
	if err := m.ctx.Err(); err != nil {
		return err
	}
	for i, key := range keys {
		if versions[i] != "" {
			cache.Latest[key] = versions[i]
		}
	}
	m.cache = cache
	b, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(m.file), ".cli-check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), m.file)
}

func detectVersion(ctx context.Context, env commandEnv, p string) (string, error) {
	name := program(p)
	if isManager(p) {
		name = p
	}
	x, err := env.locate(name)
	if err != nil {
		return "", err
	}
	return installedVersion(ctx, x, p)
}

func latestVersion(parent context.Context, p string) (string, error) {
	pkg := packageName(p)
	if isManager(p) {
		pkg = p
	}
	if pkg == "" {
		return "", errSource
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.npmjs.org/"+strings.ReplaceAll(pkg, "/", "%2F")+"/latest", nil)
	if err != nil {
		return "", err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var entry struct{ Name, Version string }
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&entry) != nil || entry.Name != pkg || len(entry.Version) > 80 || !releasePattern.MatchString(entry.Version) {
		return "", errors.New("npm 版本信息无效")
	}
	return entry.Version, nil
}

// npm's latest channel is stable. Compare numeric components, not strings,
// and treat a prerelease as older than the stable build with the same numbers.
func hasUpdate(installed, latest string) bool {
	a, b := releasePattern.FindStringSubmatch(installed), releasePattern.FindStringSubmatch(latest)
	if a == nil || b == nil || b[4] != "" {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return y > x
		}
	}
	return a[4] != ""
}

func installArgs(protocol, manager, action string) ([]string, error) {
	pkg := packageName(protocol)
	if pkg == "" || (action != "install" && action != "update") {
		return nil, errors.New("不支持的客户端或操作")
	}
	switch manager {
	case "npm":
		return []string{"install", "-g", pkg + "@latest"}, nil
	case "pnpm", "bun":
		return []string{"add", "-g", pkg + "@latest"}, nil
	}
	return nil, errors.New("请选择 npm、pnpm 或 bun")
}
