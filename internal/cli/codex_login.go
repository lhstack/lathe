//go:build !web

package cli

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

// The renderer's attempt ID only scopes cancellation. The OAuth login ID, URL
// and account response are private to the dedicated Codex process and backend.
type codexLogin struct {
	mu      sync.Mutex
	attempt string
	stopped string // a close/unmount can race dispatch of the start RPC
	cancel  context.CancelFunc
	done    chan struct{}
}

func (m *Manager) LoginCodex(attempt string, open func(string) error) error {
	return m.login.run(m.ctx, attempt, func(ctx context.Context) error {
		client, err := locate(program(config.ProtocolCodexCLI))
		if err != nil {
			return err
		}
		if err := runBrowserLogin(ctx, client, open); err != nil {
			return err
		}
		// Reopen after completion: the next Lathe run must see a persisted
		// ChatGPT account, not just an in-process login or an API key.
		if err := checkLogin(ctx, client, config.ProtocolCodexCLI); err != nil {
			return errors.New("授权已结束，但无法确认 Codex 的 ChatGPT 登录状态，请检查本机账号后重试")
		}
		return nil
	})
}

func (m *Manager) CancelCodexLogin(attempt string) {
	l := &m.login
	l.mu.Lock()
	if l.cancel != nil && l.attempt == attempt {
		l.cancel()
	} else if attempt != "" && len(attempt) <= 64 {
		l.stopped = attempt
	}
	l.mu.Unlock()
}

func (l *codexLogin) run(parent context.Context, attempt string, fn func(context.Context) error) error {
	if attempt == "" || len(attempt) > 64 {
		return errors.New("无效的 Codex 授权请求")
	}
	l.mu.Lock()
	if l.stopped == attempt {
		l.mu.Unlock()
		return errors.New("已停止等待 ChatGPT 授权")
	}
	if l.done != nil || parent.Err() != nil {
		l.mu.Unlock()
		return errors.New("Codex 授权正在进行或客户端已关闭")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	l.attempt, l.cancel, l.done = attempt, cancel, make(chan struct{})
	l.mu.Unlock()
	defer func() {
		cancel()
		l.mu.Lock()
		close(l.done)
		l.attempt, l.cancel, l.done = "", nil, nil
		l.mu.Unlock()
	}()
	err := fn(ctx)
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return errors.New("等待 ChatGPT 授权超时，请重试")
	case context.Canceled:
		return errors.New("已停止等待 ChatGPT 授权")
	}
	return err
}

func (l *codexLogin) wait() {
	l.mu.Lock()
	done := l.done
	l.mu.Unlock()
	if done != nil {
		<-done
	}
}

func runBrowserLogin(ctx context.Context, client executable, open func(string) error) (err error) {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	dir, err := os.MkdirTemp("", "lathe-codex-login-*")
	if err != nil {
		return errors.New("无法创建 Codex 授权临时目录，请检查目录权限")
	}
	defer func() {
		if removeTurnDir(dir) != nil {
			err = errors.Join(err, errors.New("无法清理 Codex 授权临时目录"))
		}
	}()
	// Give account/login/cancel a bounded window before tearing down stdio.
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	release := context.AfterFunc(ctx, func() { time.AfterFunc(2*time.Second, stop) })
	defer release()
	p, _, err := codexProcess(life, Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthOfficial}, client, dir)
	if err != nil {
		return err
	}
	defer p.close()
	if err := codexHandshake(ctx, p, true); err != nil {
		return errors.New("无法确认 Codex 官方登录端点，请检查客户端版本和自定义地址")
	}
	return p.browserLogin(ctx, open)
}

func (p *process) browserLogin(ctx context.Context, open func(string) error) (err error) {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r, err := p.exchange(ctx, 3, "account/login/start", fields{"type": "chatgpt"})
	if err != nil {
		return errors.New("无法启动 ChatGPT 授权，请检查 Codex 版本和本机回调端口")
	}
	id := r.Get("loginId").Str
	if r.Get("type").Str != "chatgpt" || id == "" || len(id) > 128 {
		return errProtocol
	}
	defer func() {
		if err == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, e := p.exchange(cleanup, 4, "account/login/cancel", fields{"loginId": id}); e != nil {
			err = errors.Join(err, errors.New("未收到取消确认，已停止登录进程"))
		}
	}()
	address := r.Get("authUrl").Str
	if !validCodexLoginURL(address) {
		return errors.New("Codex 返回的地址不符合官方授权或本机回调要求，未打开浏览器")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := open(address); err != nil {
		return errors.New("无法打开系统浏览器，请检查默认浏览器后重试")
	}
	for {
		frame, err := p.next(ctx, 5*time.Minute)
		if err != nil {
			return err
		}
		msg := gjson.ParseBytes(frame)
		if msg.Get("id").Exists() || msg.Get("method").Str == "error" {
			return errProtocol
		}
		if msg.Get("method").Str != "account/login/completed" || msg.Get("params.loginId").Str != id {
			continue
		}
		if msg.Get("params.success").Type != gjson.True || msg.Get("params.error").Type != gjson.Null {
			return errors.New("ChatGPT 授权未完成，请在浏览器确认登录后重试")
		}
		return ctx.Err()
	}
}

func validCodexLoginURL(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" || strings.ContainsAny(address, `\#`) {
		return false
	}
	if u.Host != "auth.openai.com" && u.Host != "chatgpt.com" {
		return false
	}
	if u.Path != "/oauth/authorize" && u.Path != "/api/accounts/authorize" {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["redirect_uri"]) != 1 || len(q["state"]) != 1 || q.Get("state") == "" || len(q["response_type"]) != 1 || q.Get("response_type") != "code" {
		return false
	}
	callback, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || callback.Scheme != "http" || callback.User != nil || callback.ForceQuery || callback.RawQuery != "" || strings.Contains(q.Get("redirect_uri"), "#") || callback.EscapedPath() != "/auth/callback" {
		return false
	}
	host := callback.Hostname()
	port, err := strconv.ParseUint(callback.Port(), 10, 16)
	return err == nil && port > 0 && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}
