package cli

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

// CodexLoginTicket is returned once to the caller, never emitted or logged.
// Codex, not Lathe, owns the OAuth callback, PKCE and credential storage.
type CodexLoginTicket struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	UserCode string `json:"userCode,omitempty"`
}

type CodexLoginResult struct {
	State   string              `json:"state"`
	Account *store.CodexAccount `json:"account,omitempty"`
	Problem string              `json:"problem,omitempty"`
}

type CodexAccountStatus struct {
	LoggedIn bool               `json:"loggedIn"`
	Account  store.CodexAccount `json:"account"`
}

type loginAttempt struct {
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	result   CodexLoginResult
	finished time.Time
}

// One interactive login per host (the local callback listener is exclusive).
// Probes and already running conversations are independent of this lock.
type CodexAuthorizer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	db       *store.Store
	dataDir  string
	shell    func(context.Context) (string, error)
	device   bool
	mu       sync.Mutex
	attempts map[string]*loginAttempt
	wg       sync.WaitGroup
}

func NewCodexAuthorizer(parent context.Context, db *store.Store, dataDir string, shell func(context.Context) (string, error), device bool) *CodexAuthorizer {
	ctx, cancel := context.WithCancel(parent)
	return &CodexAuthorizer{ctx: ctx, cancel: cancel, db: db, dataDir: dataDir, shell: shell, device: device, attempts: make(map[string]*loginAttempt)}
}

func (m *CodexAuthorizer) Close() {
	m.mu.Lock()
	m.cancel()
	m.mu.Unlock()
	m.wg.Wait()
}

func (m *CodexAuthorizer) List() ([]store.CodexAccount, error) {
	return m.db.CodexAccounts(m.ctx)
}

func (m *CodexAuthorizer) Check(id string) (CodexAccountStatus, error) {
	m.mu.Lock()
	if err := m.ctx.Err(); err != nil {
		m.mu.Unlock()
		return CodexAccountStatus{}, err
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	var profile CodexProfile
	if id != "" {
		var err error
		profile, err = ResolveCodexProfile(m.ctx, m.db, m.dataDir, id)
		if err != nil {
			return CodexAccountStatus{}, err
		}
	}
	exe, err := m.executable(m.ctx)
	if err != nil {
		return CodexAccountStatus{}, err
	}
	a, err := probeCodexAccount(m.ctx, exe, profile)
	if errors.Is(err, errSignedOut) {
		return CodexAccountStatus{}, nil
	}
	if err != nil {
		return CodexAccountStatus{}, err
	}
	return CodexAccountStatus{LoggedIn: true, Account: a}, nil
}

func (m *CodexAuthorizer) Begin(id string, renew bool) (CodexLoginTicket, error) {
	if !renew && id != "" {
		return CodexLoginTicket{}, errSource
	}
	key := uuid.NewString()
	attempt, err := m.reserve(key)
	if err != nil {
		return CodexLoginTicket{}, err
	}
	// The worker owns its process and staging directory even when the initiating
	// view goes away before the CLI has produced the URL.
	ready := make(chan loginStart, 1)
	go func() {
		defer m.wg.Done()
		defer close(attempt.done)
		defer attempt.cancel()
		if err := m.run(attempt, key, id, renew, ready); err != nil {
			m.mu.Lock()
			attempt.finished = time.Now()
			attempt.result = loginFailure(attempt.ctx, err)
			m.mu.Unlock()
			select {
			case ready <- loginStart{err: err}:
			default:
			}
		}
	}()
	start := <-ready
	return start.ticket, start.err
}

func (m *CodexAuthorizer) Status(key string) (CodexLoginResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.attempts[key]
	if a == nil {
		return CodexLoginResult{}, errUnknownLogin
	}
	return a.result, nil
}

func (m *CodexAuthorizer) Cancel(key string) error {
	m.mu.Lock()
	a := m.attempts[key]
	if a == nil {
		m.mu.Unlock()
		return errUnknownLogin
	}
	if a.result.State == "succeeded" {
		m.mu.Unlock()
		return errors.New("授权已完成，请刷新账号列表")
	}
	a.cancel()
	m.mu.Unlock()
	// Do not release the caller until the worker has reaped the listener and
	// removed its staging directory. Never wait while holding the publish lock.
	<-a.done
	return nil
}

var errUnknownLogin = errors.New("授权请求已失效，请重新发起授权")

func (m *CodexAuthorizer) reserve(key string) (*loginAttempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	for k, a := range m.attempts {
		if a.finished.IsZero() {
			return nil, errors.New("已有 Codex 授权正在进行，请先完成或取消该授权")
		}
		if time.Since(a.finished) > 5*time.Minute {
			delete(m.attempts, k)
		}
	}
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Minute)
	a := &loginAttempt{ctx: ctx, cancel: cancel, done: make(chan struct{}), result: CodexLoginResult{State: "pending"}}
	m.attempts[key] = a
	m.wg.Add(1)
	return a, nil
}

func (m *CodexAuthorizer) executable(ctx context.Context) (executable, error) {
	name, err := m.shell(ctx)
	if err != nil {
		return executable{}, err
	}
	env, err := clientEnvironment(ctx, name, m.dataDir)
	if err != nil {
		return executable{}, err
	}
	return env.locate(program(config.ProtocolCodexCLI))
}

type loginStart struct {
	ticket CodexLoginTicket
	err    error
}

func (m *CodexAuthorizer) run(a *loginAttempt, key, id string, renew bool, ready chan<- loginStart) (err error) {
	var previous store.CodexAccount
	if id != "" {
		previous, err = m.db.CodexAccount(a.ctx, id)
		if err != nil {
			return errors.New("未找到原授权，请刷新账号列表")
		}
	}
	exe, err := m.executable(a.ctx)
	if err != nil {
		return err
	}
	if renew && id == "" {
		// A system login is read-only. Renewing creates a separate grant for
		// the same identity, without changing the user's terminal login.
		previous, err = probeCodexAccount(a.ctx, exe, CodexProfile{})
		if err != nil {
			return err
		}
		if previous.Owner == "" {
			return errors.New("无法核对系统账号，请使用新增授权")
		}
	}
	profile, err := m.stage(previous.Owner)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			if cleanupErr := os.RemoveAll(profile.home); cleanupErr != nil {
				err = errors.Join(err, errors.New("未能清理本次临时授权目录，请检查权限"))
			}
		}
	}()
	if err := runOfficialLogin(a.ctx, exe, profile, key, m.device, ready); err != nil {
		return err
	}
	// A completion notification alone is insufficient. Require an independent
	// new process to read the persisted login and verify the original owner.
	account, err := probeCodexAccount(a.ctx, exe, profile)
	if err != nil {
		return err
	}
	if account.Owner == "" {
		return errors.New("客户端未返回可验证的账号身份，请更新 Codex 后重试")
	}
	account.ID, account.Profile = id, profile.Generation
	if id == "" {
		account.ID = uuid.NewString()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := a.ctx.Err(); err != nil {
		return err
	}
	if err := m.db.SaveCodexAccount(a.ctx, account, previous.Profile); err != nil {
		return errors.New("保存授权失败，原授权未替换，请刷新后重试")
	}
	account.Profile, account.Owner = "", ""
	a.finished = time.Now()
	a.result = CodexLoginResult{State: "succeeded", Account: &account}
	return nil
}

func (m *CodexAuthorizer) stage(owner string) (CodexProfile, error) {
	root := filepath.Join(m.dataDir, "codex-accounts")
	if !filepath.IsAbs(root) {
		return CodexProfile{}, errProfileMissing
	}
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return CodexProfile{}, errProfileMissing
	}
	if st, err := os.Lstat(root); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return CodexProfile{}, errProfileMissing
	}
	generation := uuid.NewString()
	home := filepath.Join(root, generation)
	if err := os.Mkdir(home, 0700); err != nil {
		return CodexProfile{}, errProfileMissing
	}
	if !privateProfileDir(home) {
		os.Remove(home)
		return CodexProfile{}, errProfileMissing
	}
	return CodexProfile{Generation: generation, home: home, owner: owner}, nil
}

func loginFailure(ctx context.Context, err error) CodexLoginResult {
	switch ctx.Err() {
	case context.Canceled:
		return CodexLoginResult{State: "cancelled"}
	case context.DeadlineExceeded:
		return CodexLoginResult{State: "expired", Problem: "本次授权已超时，请重新发起"}
	}
	return CodexLoginResult{State: "failed", Problem: err.Error()}
}

func runOfficialLogin(ctx context.Context, exe executable, profile CodexProfile, key string, device bool, ready chan<- loginStart) error {
	// Allow time for a protocol cancellation before killing the tree.
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	detach := context.AfterFunc(ctx, func() { time.AfterFunc(time.Second, stop) })
	defer detach()
	p, closeProcess, err := accountProcess(life, exe, profile, true)
	if err != nil {
		return err
	}
	defer closeProcess()
	kind := "chatgpt"
	if device {
		kind = "chatgptDeviceCode"
	}
	result, err := p.exchange(ctx, 3, "account/login/start", fields{"type": kind})
	if err != nil {
		return err
	}
	ticket, err := loginTicket(key, result, device)
	if err != nil {
		return err
	}
	loginID := result.Get("loginId").String()
	ready <- loginStart{ticket: ticket}
	err = waitLogin(ctx, p, loginID)
	if ctx.Err() != nil {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		defer cancel()
		_, cancelErr := p.exchange(cancelCtx, 4, "account/login/cancel", fields{"loginId": loginID})
		return errors.Join(ctx.Err(), cancelErr)
	}
	return err
}

var userCodePattern = regexp.MustCompile(`^[a-zA-Z0-9-]{4,32}$`)

func loginTicket(key string, r gjson.Result, device bool) (CodexLoginTicket, error) {
	if id := r.Get("loginId"); id.Type != gjson.String || id.Str == "" || len(id.Str) > 128 {
		return CodexLoginTicket{}, errProtocol
	}
	ticket := CodexLoginTicket{ID: key}
	if device {
		ticket.URL = r.Get("verificationUrl").String()
		ticket.UserCode = r.Get("userCode").String()
		if r.Get("type").String() != "chatgptDeviceCode" || ticket.URL != "https://auth.openai.com/codex/device" || !userCodePattern.MatchString(ticket.UserCode) {
			return CodexLoginTicket{}, errProtocol
		}
	} else {
		ticket.URL = r.Get("authUrl").String()
		u, err := url.Parse(ticket.URL)
		if r.Get("type").String() != "chatgpt" || err != nil || len(ticket.URL) > 8192 || u.Scheme != "https" || u.Host != "auth.openai.com" || u.User != nil || u.EscapedPath() != "/oauth/authorize" || u.Fragment != "" || u.RawQuery == "" {
			return CodexLoginTicket{}, errProtocol
		}
	}
	return ticket, nil
}

func waitLogin(ctx context.Context, p *process, loginID string) error {
	for {
		var data []byte
		if len(p.early) > 0 {
			data, p.early = p.early[0], p.early[1:]
		} else {
			var err error
			data, err = p.next(ctx, 16*time.Minute)
			if err != nil {
				return err
			}
		}
		msg := gjson.ParseBytes(data)
		if msg.Get("id").Exists() {
			return errProtocol
		}
		switch msg.Get("method").String() {
		case "error":
			return errProcess
		case "account/login/completed":
			params := msg.Get("params")
			if params.Get("loginId").Str != loginID {
				continue
			}
			if params.Get("success").Type != gjson.True {
				return errors.New("官方授权未完成或已失效，请重新发起。原账号未更改")
			}
			return nil
		}
	}
}
