package cli

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Client stderr and server errors may contain credentials, URLs or prompts.
// Only fixed categories and the locally selected RPC method may reach the UI.
func (p *process) codexExit(method string, err error) error {
	if !errors.Is(err, errProcess) {
		return err
	}
	if p.diagnostic != nil {
		select {
		case <-p.exited: // cmd.Wait has joined the stderr copy
			if reason := codexDiagnosis(p.diagnostic.String()); reason != "" {
				return fmt.Errorf("Codex %s：%s", method, reason)
			}
		case <-time.After(150 * time.Millisecond):
		}
	}
	if method == "initialize" {
		return errors.New("Codex App Server 启动失败，请检查客户端版本、启动选项和配置目录权限")
	}
	return fmt.Errorf("Codex %s：%w", method, err)
}

func codexFailure(method, diagnostic string) error {
	reason := codexDiagnosis(diagnostic)
	if reason == "" {
		reason = "请求失败，请检查模型权限、服务地址、客户端版本或网络"
	}
	return fmt.Errorf("Codex %s：%s", method, reason)
}

func codexDiagnosis(text string) string {
	text = strings.ToLower(text)
	switch {
	case strings.Contains(text, "unknown configuration field"), strings.Contains(text, "unexpected argument"), strings.Contains(text, "unknown feature"):
		return "客户端不支持当前启动选项，请检查 Codex CLI 与 Lathe 版本"
	case strings.Contains(text, "error loading config"), strings.Contains(text, "invalid configuration"), strings.Contains(text, "toml parse error"):
		return "无法加载 Codex 配置，请检查配置格式和权限"
	case strings.Contains(text, "alpha/search"), strings.Contains(text, "supports_standalone_web_search"):
		return codexSearchDiagnosis(text)
	case strings.Contains(text, "unauthorized"), strings.Contains(text, "invalid_api_key"), strings.Contains(text, "401 "):
		return "鉴权失败，请检查当前供应商的 API Key 或登录状态"
	case strings.Contains(text, "forbidden"), strings.Contains(text, "403 "):
		return "服务拒绝访问，请检查当前账号与模型权限"
	case strings.Contains(text, "model_not_found"), strings.Contains(text, "404 "):
		return "未找到模型或接口，请检查模型 ID 和 Base URL"
	case strings.Contains(text, "rate_limit"), strings.Contains(text, "429 "), strings.Contains(text, "insufficient_quota"):
		return "达到服务限额，请检查配额或稍后再试"
	}
	return ""
}

// A search failure can arrive as an item error or a failed turn. Only classify
// the error payload; never inspect or echo search queries or results.
var searchHTTPStatus = regexp.MustCompile(`\b(401|403|404|405|429|501)\b`)

func codexSearchDiagnosis(diagnostic string) string {
	text := strings.ToLower(diagnostic)
	code := searchHTTPStatus.FindString(text)
	switch {
	case code == "401", strings.Contains(text, "unauthorized"), strings.Contains(text, "invalid_api_key"):
		return "原生搜索鉴权失败，请检查当前供应商的 API Key 或登录状态"
	case code == "403", strings.Contains(text, "forbidden"):
		return "原生搜索被拒绝，请检查当前账号的搜索权限"
	case code == "404", code == "405", code == "501", strings.Contains(text, "not supported"), strings.Contains(text, "unsupported"):
		return "原生搜索接口不存在或不受支持，请确认网关支持 Base URL 下的 POST /alpha/search"
	case code == "429", strings.Contains(text, "rate_limit"), strings.Contains(text, "insufficient_quota"):
		return "原生搜索达到服务限额，请检查配额或稍后再试"
	default:
		return "原生搜索失败，请检查搜索服务、网络和当前供应商的搜索权限"
	}
}
