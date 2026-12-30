//go:build !web

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

const loginFixtureURL = "https://auth.openai.com/oauth/authorize?response_type=code&state=synthetic&redirect_uri=http%3A%2F%2Flocalhost%3A1455%2Fauth%2Fcallback"

type loginRequests struct{ bytes.Buffer }

func (*loginRequests) Close() error { return nil }

func TestCodexLoginOfficialURL(t *testing.T) {
	if !validCodexLoginURL(loginFixtureURL) || !validCodexLoginURL(strings.Replace(loginFixtureURL, "localhost", "127.0.0.1", 1)) {
		t.Fatal("expected an official login with a local callback")
	}
	for _, u := range []string{
		strings.Replace(loginFixtureURL, "https:", "http:", 1),
		strings.Replace(loginFixtureURL, "auth.openai.com", "auth.openai.com.invalid", 1),
		strings.Replace(loginFixtureURL, "auth.openai.com", "x@auth.openai.com", 1),
		strings.Replace(loginFixtureURL, "localhost", "example.org", 1),
		strings.Replace(loginFixtureURL, "callback", "unrelated", 1),
		strings.Replace(loginFixtureURL, "state=synthetic", "state=", 1),
		loginFixtureURL + "&redirect_uri=http://localhost:1/auth/callback",
		loginFixtureURL + "&state=other",
		loginFixtureURL + "&response_type=token",
		loginFixtureURL + "%23fragment",
		strings.Replace(loginFixtureURL, "1455", "0", 1),
	} {
		if validCodexLoginURL(u) {
			t.Fatal("invalid authorization URL accepted")
		}
	}
}

func TestCodexBrowserLogin(t *testing.T) {
	for _, scenario := range []string{"ok", "wrongURL", "openFailed", "cancel", "rejected", "unmatched"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			requests := new(loginRequests)
			p := &process{in: requests, frames: make(chan []byte, 6)}
			address := loginFixtureURL
			if scenario == "wrongURL" {
				address = "https://example.org/invalid?secret=synthetic"
			}
			first, err := json.Marshal(fields{"id": 3, "result": fields{"type": "chatgpt", "loginId": "local", "authUrl": address}})
			if err != nil {
				t.Fatal(err)
			}
			p.frames <- first
			p.frames <- []byte(`{"method":"account/updated","params":{"authMode":"chatgpt"}}`)
			p.frames <- []byte(`{"method":"account/login/completed","params":{"loginId":"other","success":true}}`)
			switch scenario {
			case "ok":
				p.frames <- []byte(`{"method":"account/login/completed","params":{"loginId":"local","success":true,"error":null}}`)
			case "rejected":
				p.frames <- []byte(`{"method":"account/login/completed","params":{"loginId":"local","success":false,"error":"synthetic"}}`)
			}
			if scenario != "unmatched" {
				p.frames <- []byte(`{"id":4,"result":{"status":"canceled"}}`)
			}
			close(p.frames)
			opened := false
			err = p.browserLogin(ctx, func(u string) error {
				opened = true
				if u != loginFixtureURL {
					t.Fatal("wrong browser URL")
				}
				if scenario == "cancel" {
					cancel()
				}
				if scenario == "openFailed" {
					return errors.New("synthetic")
				}
				return nil
			})
			if opened != (scenario != "wrongURL") || (err == nil) != (scenario == "ok") || err != nil && strings.Contains(err.Error(), "synthetic") {
				t.Fatalf("unexpected browser flow: opened=%v, err=%v", opened, err)
			}
			var methods []string
			gjson.ForEachLine(requests.String(), func(m gjson.Result) bool {
				methods = append(methods, m.Get("method").Str)
				if m.Get("id").Int() == 4 && m.Get("params.loginId").Str != "local" {
					t.Fatal("cancellation not scoped to this login")
				}
				return true
			})
			want := "account/login/start"
			if scenario != "ok" {
				want += ",account/login/cancel"
			}
			if strings.Join(methods, ",") != want || strings.Contains(requests.String(), "synthetic") {
				t.Fatalf("unexpected account operations: %v", methods)
			}
		})
	}
}

func TestCodexLoginLifetime(t *testing.T) {
	m := &Manager{ctx: t.Context()}
	m.CancelCodexLogin("unmounted")
	if err := m.login.run(m.ctx, "unmounted", func(context.Context) error { t.Fatal("started after unmount"); return nil }); err == nil {
		t.Fatal("missed early cancellation")
	}
	err := m.login.run(m.ctx, "current", func(ctx context.Context) error {
		if err := m.login.run(m.ctx, "other", func(context.Context) error { t.Fatal("duplicate login"); return nil }); err == nil {
			t.Fatal("duplicate login accepted")
		}
		m.CancelCodexLogin("other")
		if ctx.Err() != nil {
			t.Fatal("stale cancellation stopped new login")
		}
		m.CancelCodexLogin("current")
		return ctx.Err()
	})
	if err == nil || !strings.Contains(err.Error(), "停止等待") {
		t.Fatalf("cancel: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err = m.login.run(ctx, "second", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("timeout: %v", err)
	}
	m.login.wait()
}

func TestCodexLoginManagerClose(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	m := &Manager{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	close(m.done)
	started := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		_ = m.login.run(m.ctx, "quit", func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		})
	}()
	<-started
	m.Close()
	select {
	case <-stopped:
	default:
		t.Error("manager returned before login shutdown")
	}
}
