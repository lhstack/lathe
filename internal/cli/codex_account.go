package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"lathe/internal/config"
	"lathe/internal/store"
)

var (
	errProfileMissing = errors.New("Codex 授权目录不可用，请检查数据目录权限或重新授权")
	errSignedOut      = errors.New("Codex 未登录或授权已失效，请在供应商的「官方登录」中授权")
	errDifferentOwner = errors.New("登录的 ChatGPT 账号或工作区与原授权不一致，请使用原账号重新授权，或选择新增授权")
)

// Each operation pins a single immutable generation. Reauthorizing the same
// account never mutates the CODEX_HOME used by an existing turn.
type CodexProfile struct {
	ID, Generation string
	home, owner    string
}

func ResolveCodexProfile(ctx context.Context, db *store.Store, dataDir, id string) (CodexProfile, error) {
	a, err := db.CodexAccount(ctx, id)
	if err != nil {
		return CodexProfile{}, errors.New("无法读取选中的 Codex 授权，请重新选择账号")
	}
	return CodexProfile{ID: id, Generation: a.Profile, home: filepath.Join(dataDir, "codex-accounts", a.Profile), owner: a.Owner}, nil
}

func privateProfileDir(home string) bool {
	if !filepath.IsAbs(home) {
		return false
	}
	for _, dir := range []string{filepath.Dir(home), home} {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
			return false
		}
	}
	return true
}

// The account/read response may include routing, internal identifiers and
// other account details. Only a display subset can reach the view or SQLite.
func readCodexAccount(ctx context.Context, p *process) (store.CodexAccount, error) {
	r, err := p.exchange(ctx, 2, "account/read", fields{"refreshToken": false})
	if err != nil {
		return store.CodexAccount{}, err
	}
	account := r.Get("account")
	if account.Raw == "null" {
		return store.CodexAccount{}, errSignedOut
	}
	if account.Get("type").String() != "chatgpt" || r.Get("requiresOpenaiAuth").Raw != "true" {
		return store.CodexAccount{}, errSource
	}
	email := strings.ToLower(strings.TrimSpace(account.Get("email").String()))
	user := r.Get("userId").String()
	if user == "" {
		user = email
	} // older servers may only report the email
	workspace := account.Get("workspaceName").String()
	workspaceID := r.Get("workspaceRouting.chatgptAccountId").String()
	if workspaceID == "" {
		workspaceID = workspace
	}
	a := store.CodexAccount{Plan: displayField(account.Get("planType").String()), Workspace: displayField(workspace)}
	if user != "" {
		a.Owner = fmt.Sprintf("%x", sha256.Sum256([]byte(user+"\x00"+workspaceID)))
	}
	if p.expectedOwner != "" && a.Owner != p.expectedOwner {
		return store.CodexAccount{}, errDifferentOwner
	}
	if name, domain, ok := strings.Cut(email, "@"); ok && name != "" && domain != "" && !strings.Contains(domain, "@") {
		a.Email = displayField(string([]rune(name)[0]) + "***@" + domain)
	}
	return a, nil
}

func displayField(s string) string {
	if len(s) > 160 || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return strings.TrimSpace(s)
}

func accountProcess(ctx context.Context, exe executable, profile CodexProfile, login bool) (*process, func(), error) {
	dir, err := os.MkdirTemp("", "lathe-codex-account-*")
	if err != nil {
		return nil, nil, errors.New("无法创建 Codex 授权工作目录，请检查临时目录权限")
	}
	opts := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthOfficial, CodexProfile: profile}
	// Login must be able to initialize before there is an account to read.
	p, err := startCodex(ctx, opts, exe, dir, nil, 0)
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	p.loginFlow = login
	cleanup := func() { p.close(); os.RemoveAll(dir) }
	if _, err := codexHandshake(ctx, p, opts.Source); err != nil {
		cleanup()
		return nil, nil, err
	}
	return p, cleanup, nil
}

func probeCodexAccount(parent context.Context, exe executable, profile CodexProfile) (store.CodexAccount, error) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if profile.home == "" {
		if _, err := exe.env.configDir(config.ProtocolCodexCLI); err != nil {
			return store.CodexAccount{}, err
		}
	}
	p, closeProcess, err := accountProcess(ctx, exe, profile, false)
	if err != nil {
		return store.CodexAccount{}, err
	}
	defer closeProcess()
	a, err := readCodexAccount(ctx, p)
	a.ID = profile.ID
	return a, err
}
