//go:build !web

package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/pkg/browser"
)

// OpenExternalURL 仅供桌面界面调用。Web 版用客户端浏览器的原生链接。
func (a *App) OpenExternalURL(address string) error {
	return openExternalURL(address, browser.OpenURL)
}

func openExternalURL(address string, open func(string) error) error {
	if strings.ContainsFunc(address, unicode.IsControl) {
		return errors.New("网页地址不能包含控制字符")
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return errors.New("仅支持不含凭据的完整 HTTP 或 HTTPS 地址")
	}
	// Windows 走系统 URL 关联，macOS/Linux 给系统打开程序传独立参数，
	// 不把 URL 当作 shell 命令，也不按 shell 元字符过滤网页地址。
	if err := open(u.String()); err != nil {
		return fmt.Errorf("无法启动系统默认浏览器：%w", err)
	}
	return nil
}
