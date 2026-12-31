package cli

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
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

func codexFailure(method, diagnostic string) *CodexError {
	d := codexErrorDetail(method, diagnostic)
	reason, transient := codexReason(d, diagnostic)
	if d.Status != 0 {
		reason += fmt.Sprintf("（HTTP %d）", d.Status)
	}
	return &CodexError{public: fmt.Sprintf("Codex %s：%s", method, reason), detail: d, transient: transient}
}

// Keep Codex's own error type even if a nested gateway error supplied a more
// specific type for the request log. A 429 may be a hard budget rejection.
func codexErrorKind(d CodexDetail, raw string) string {
	info := d.Type
	if len(raw) <= 64<<10 {
		root := gjson.Parse(raw)
		for _, key := range []string{"codexErrorInfo", "data.codexErrorInfo", "error.codexErrorInfo", "data.error.codexErrorInfo"} {
			v := root.Get(key)
			if v.Type == gjson.String {
				info = v.Str
				break
			}
			if v.IsObject() {
				v.ForEach(func(k, _ gjson.Result) bool { info = k.Str; return false })
				break
			}
		}
	}
	return info
}

func codexReason(d CodexDetail, raw string) (string, bool) {
	info := codexErrorKind(d, raw)
	text := strings.ToLower(d.Type + " " + d.Code + " " + d.Message)
	if strings.Contains(raw, "alpha/search") || strings.Contains(raw, "supports_standalone_web_search") {
		return codexSearchDiagnosis(raw), false
	}
	switch info {
	case "contextWindowExceeded":
		return "上下文超出模型窗口，请先压缩会话或减少输入", false
	case "sessionBudgetExceeded":
		return "本次会话预算已用完，请检查会话预算设置", false
	case "usageLimitExceeded", "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded", "gatewaySpendLimitExceeded":
		return "服务额度已用完或达到消费上限，请检查账号配额和重置时间", false
	case "modelNotFound":
		return "未找到模型，请核对模型 ID 和账号可用模型", false
	case "unauthorized":
		return "鉴权失败，请检查当前供应商的 API Key 或登录状态", false
	case "sandboxError":
		return "沙箱执行失败，请检查工作目录权限和 Codex 沙箱配置", false
	case "inferenceHookDenied", "cyberPolicy", "bioPolicy", "misalignmentPolicyViolation", "tooManyDenials":
		return "请求被服务策略拒绝，请检查账号权限与工作区策略", false
	case "activeTurnNotSteerable":
		return "当前回合不能接收引导输入，请等待操作结束", false
	}
	switch {
	case codexQuotaExceeded(text):
		return "服务额度不足，请检查当前账号的配额、余额和重置时间", false
	case d.Status == 401, strings.Contains(text, "unauthorized"), strings.Contains(text, "invalid_api_key"):
		return "鉴权失败，请检查当前供应商的 API Key 或登录状态", false
	case d.Status == 403, strings.Contains(text, "forbidden"), strings.Contains(text, "permission_denied"), strings.Contains(text, "permission_error"):
		return "服务拒绝访问，请检查当前账号与模型权限", false
	case d.Status == 404, strings.Contains(text, "model_not_found"):
		return "未找到模型或接口，请检查模型 ID 和 Base URL", false
	case strings.Contains(text, "does not support uploaded audio"):
		return "当前 Codex 模型不支持上传的音频，请切换支持音频的模型或移除音频附件", false
	case info == "badRequest", d.Status == 400, d.Status == 422:
		return "服务不接受请求参数，请检查模型、输入类型和客户端配置", false
	case info == "responseTooManyFailedAttempts" && d.Status != 429:
		return "Codex 已用尽请求重试次数，请检查网络和上游服务状态", false
	case d.Status == 408, d.Status == 504:
		return "上游请求超时，请检查网络或网关状态", true
	// api_bridge maps an ordinary 429 without Retry-After to RetryLimit on
	// the very first request. An observed willRetry still forbids host replay.
	case d.Status == 429, info == "rateLimitExceeded" && d.Status == 0:
		return "服务暂时限流，请降低请求频率或稍后再试", true
	case d.Status == 500, d.Status == 502, d.Status == 503, d.Status == 529:
		return "上游服务暂时不可用，请检查服务或网关状态", true
	case d.Status != 0:
		return "服务拒绝请求，请在请求日志中核对错误类型和参数", false
	case info == "internalServerError", info == "serverOverloaded", info == "policyCapacityUnavailable", info == "flexUnavailable", d.Code == "-32001":
		return "上游服务繁忙或暂时不可用，请稍后再试", true
	case info == "responseStreamDisconnected", info == "responseStreamConnectionFailed", info == "httpConnectionFailed":
		return "与上游服务的连接失败或中断，请检查网络和代理", true
	case strings.Contains(text, "rate_limit_exceeded"), strings.Contains(text, "rate limit exceeded"), strings.Contains(text, "too many requests"):
		return "服务暂时限流，请降低请求频率或稍后再试", true
	case strings.Contains(text, "connection reset"), strings.Contains(text, "connection refused"), strings.Contains(text, "stream disconnected"), strings.Contains(text, "request timed out"):
		return "与上游服务的连接失败或中断，请检查网络和代理", true
	}
	if reason := codexDiagnosis(raw); reason != "" {
		return reason, false
	}
	return "请求失败，服务未提供可识别的原因，请查看请求日志中的错误类型和请求 ID", false
}

func codexQuotaExceeded(text string) bool {
	for _, key := range []string{"insufficient_quota", "quota_exceeded", "usage_limit_reached", "usage limit", "spend_limit", "billing_hard_limit", "exceeded your current quota", "insufficient_balance", "credit_balance_exhausted", "organization_usage_limit_exceeded", "usage_not_included"} {
		if strings.Contains(text, key) {
			return true
		}
	}
	return false
}

func codexIsolation(reason string) error {
	return &CodexError{public: "Codex 工具隔离检查未通过：" + reason + "，已中止本轮", cause: errIsolation, detail: CodexDetail{Method: "工具隔离", Type: "isolation"}}
}

func codexDiagnosis(text string) string {
	text = strings.ToLower(text)
	switch {
	case strings.Contains(text, "unknown configuration field"), strings.Contains(text, "unexpected argument"), strings.Contains(text, "unknown feature"):
		return "客户端不支持当前启动选项，请检查 Codex CLI 与 Lathe 版本"
	case strings.Contains(text, "failed to read providers"), strings.Contains(text, "error loading config"), strings.Contains(text, "invalid configuration"), strings.Contains(text, "toml parse error"):
		return "无法加载 Codex 配置，请检查配置格式和权限"
	case strings.Contains(text, "missing environment variable"):
		return "Codex 缺少提供商所需的环境变量，请检查 env_key 和 Codex 配置目录中的 .env"
	case strings.Contains(text, "alpha/search"), strings.Contains(text, "supports_standalone_web_search"):
		return codexSearchDiagnosis(text)
	case strings.Contains(text, "unauthorized"), strings.Contains(text, "invalid_api_key"), strings.Contains(text, "401 "):
		return "鉴权失败，请检查当前供应商的 API Key 或登录状态"
	case strings.Contains(text, "forbidden"), strings.Contains(text, "403 "):
		return "服务拒绝访问，请检查当前账号与模型权限"
	case strings.Contains(text, "model_not_found"), strings.Contains(text, "404 "):
		return "未找到模型或接口，请检查模型 ID 和 Base URL"
	case strings.Contains(text, "insufficient_quota"):
		return "服务额度不足，请检查当前账号配额"
	case strings.Contains(text, "rate_limit"), strings.Contains(text, "429 "):
		return "服务暂时限流，请降低请求频率或稍后再试"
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
