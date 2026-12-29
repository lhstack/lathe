//go:build !web

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type Status struct {
	Protocol  string `json:"protocol"`
	Installed string `json:"installed"`
	Latest    string `json:"latest"`
	Update    bool   `json:"update"`
	Problem   string `json:"problem,omitempty"`
	CheckedAt int64  `json:"checkedAt"`
}

var clientProtocols = []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI}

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
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex // serialize detection, installs and the daily check
	file    string
	cache   versionCache
	latest  func(context.Context, string) (string, error)
	detect  func(context.Context, string) (string, error)
	install func(context.Context, string, []string) error
	checked func()
}

func NewManager(parent context.Context, dataDir string, checked func()) *Manager {
	ctx, cancel := context.WithCancel(parent)
	m := &Manager{ctx: ctx, cancel: cancel, done: make(chan struct{}), file: filepath.Join(dataDir, "cli-versions.json"), latest: latestVersion, detect: detectVersion, install: installPackage}
	m.checked = checked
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
func (m *Manager) Status(refresh bool) ([]Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	if refresh {
		if err := m.check(time.Now()); err != nil {
			return nil, err
		}
	}
	return m.status()
}

func (m *Manager) Install(protocol, manager, action string) ([]Status, error) {
	args, err := installArgs(protocol, manager, action)
	if err != nil {
		return nil, err
	}
	if !m.mu.TryLock() {
		return nil, errors.New("正在检查或安装 CLI，请稍后再试")
	}
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	before, _ := m.detect(m.ctx, protocol)
	if action == "update" && (before == "" || !hasUpdate(before, m.cache.Latest[protocol])) {
		return nil, errors.New("没有确认可用的更新，请重新检查版本")
	}
	if action == "install" && before != "" {
		return nil, errors.New("客户端已安装，请重新检查版本")
	}
	if err := m.install(m.ctx, manager, args); err != nil {
		return nil, err
	}
	list, err := m.status()
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if s.Protocol == protocol && (s.Installed == "" || (before != "" && !hasUpdate(before, s.Installed))) {
			return nil, errors.New("包管理器已结束，但未检测到新版本，请检查全局安装目录和 PATH 优先级")
		}
	}
	return list, nil
}

func (m *Manager) status() ([]Status, error) {
	out := make([]Status, 0, len(clientProtocols))
	for _, p := range clientProtocols {
		s := Status{Protocol: p, CheckedAt: m.cache.CheckedAt}
		v, err := m.detect(m.ctx, p)
		if m.ctx.Err() != nil {
			return nil, m.ctx.Err()
		}
		if err != nil {
			s.Problem = err.Error()
		} else {
			s.Installed = v
		}
		if latest := m.cache.Latest[p]; releasePattern.MatchString(latest) && len(latest) <= 80 {
			s.Latest = latest
			s.Update = hasUpdate(v, latest)
		} else if s.CheckedAt > 0 {
			s.Problem = strings.TrimSpace(s.Problem + " 未获取到 npm 版本，请检查网络后重试")
		}
		out = append(out, s)
	}
	return out, nil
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
	for _, p := range clientProtocols {
		if v, err := m.latest(m.ctx, p); err == nil {
			cache.Latest[p] = v
		}
		if err := m.ctx.Err(); err != nil {
			return err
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

func detectVersion(ctx context.Context, p string) (string, error) {
	x, err := locate(program(p))
	if err != nil {
		return "", err
	}
	return installedVersion(ctx, x, p)
}

func latestVersion(parent context.Context, p string) (string, error) {
	pkg := packageName(p)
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

func installPackage(parent context.Context, name string, args []string) error {
	x, err := locate(name)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "lathe-install-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	env := baseEnv()
	for _, key := range []string{"PNPM_HOME", "BUN_INSTALL", "NPM_CONFIG_PREFIX"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	if err := runCommand(ctx, x.command(dir, env, args...), io.Discard); err != nil {
		return fmt.Errorf("%s 安装失败，请检查网络、全局目录和写入权限：%w", name, err)
	}
	return nil
}
