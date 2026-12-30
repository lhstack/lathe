package cli

import (
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Decode only the selected provider's fields. Never include TOML diagnostics,
// config values or raw environment names in errors returned to the renderer.
func codexStaticConfig(o Options, data []byte) (Options, error) {
	var root map[string]any
	if toml.Unmarshal(data, &root) != nil {
		return Options{}, errors.New("config.toml 解析失败，请检查 TOML 语法和重复字段")
	}
	provider, err := selectedCodexProvider(root)
	if err != nil {
		return Options{}, err
	}
	if wire, ok := provider["wire_api"]; ok && wire != "responses" {
		return Options{}, errors.New("config.toml 当前提供商的 wire_api 仅支持 responses")
	}
	o.BaseURL, _ = provider["base_url"].(string)
	if _, set := provider["base_url"]; !set {
		return Options{}, errors.New("config.toml 当前提供商未声明 base_url；内置 OpenAI 请明确填写 openai_base_url")
	}
	if validateEndpoint(o, true) != nil {
		return Options{}, errors.New("config.toml 提供商地址无效，base_url 必须是不含凭据或参数的 HTTPS 地址（回环允许 HTTP）")
	}
	o.APIKey, err = codexStaticKey(provider)
	if err != nil {
		return Options{}, err
	}
	if validateEndpoint(o, false) != nil {
		return Options{}, errors.New("config.toml 当前提供商的静态密钥为空或包含非法字符")
	}
	return o, nil
}

func selectedCodexProvider(root map[string]any) (map[string]any, error) {
	id := root["model_provider"]
	if profile, set := root["profile"]; set {
		name, _ := profile.(string)
		profiles, _ := root["profiles"].(map[string]any)
		selected, _ := profiles[name].(map[string]any)
		if name == "" || selected == nil {
			return nil, errors.New("config.toml 的 profile 未在 profiles 中定义")
		}
		if override, ok := selected["model_provider"]; ok {
			id = override
		}
	}
	providers, _ := root["model_providers"].(map[string]any)
	if id == nil || id == "openai" {
		if _, reserved := providers["openai"]; reserved {
			return nil, errors.New("config.toml 不能覆盖内置 openai，请用独立的 model_provider 名称")
		}
		// Keep compatibility with Lathe's explicit top-level base_url/api_key.
		if url, set := root["openai_base_url"]; set {
			address, ok := url.(string)
			if !ok {
				return nil, errors.New("config.toml 的 openai_base_url 地址无效，请填写字符串")
			}
			if base, exists := root["base_url"]; exists && base != address {
				return nil, errors.New("config.toml 的 base_url 和 openai_base_url 地址冲突")
			}
			root["base_url"] = url
		}
		if id == nil && len(providers) > 0 && root["base_url"] == nil {
			return nil, errors.New("config.toml 未选择自定义提供商，请用 model_provider 指定 model_providers 中的名称")
		}
		return root, nil
	}
	name, _ := id.(string)
	provider, _ := providers[name].(map[string]any)
	if strings.TrimSpace(name) == "" || provider == nil {
		return nil, errors.New("config.toml 的 model_provider 无效或在 model_providers 中找不到所选提供商")
	}
	return provider, nil
}

func codexStaticKey(p map[string]any) (string, error) {
	var field string
	for _, key := range []string{"env_key", "experimental_bearer_token", "api_key"} {
		if _, ok := p[key]; ok {
			if field != "" {
				return "", errors.New("config.toml 授权来源冲突：env_key、experimental_bearer_token 和 api_key 只能指定一个")
			}
			field = key
		}
	}
	if p["auth"] != nil || p["gateway_oauth"] != nil || p["aws"] != nil || (p["requires_openai_auth"] != nil && p["requires_openai_auth"] != false) {
		return "", errors.New("config.toml 授权来源与静态密钥模式冲突：不读取账号登录、OAuth 或凭据助手，请检查当前提供商的授权设置")
	}
	for _, key := range []string{"http_headers", "env_http_headers"} {
		headers, _ := p[key].(map[string]any)
		for name := range headers {
			switch strings.ToLower(name) {
			case "authorization", "api-key", "x-api-key":
				return "", errors.New("config.toml 存在额外授权请求头，请改用单一的 env_key 或静态密钥")
			}
		}
	}
	if field == "" {
		return "", errors.New("config.toml 当前提供商未声明静态密钥，请设置 env_key 或 experimental_bearer_token，或改为手动填写")
	}
	value, _ := p[field].(string)
	if field == "env_key" {
		upper := strings.ToUpper(value)
		if !envKeyPattern.MatchString(value) || strings.Contains(upper, "OAUTH") || strings.HasSuffix(upper, "ACCESS_TOKEN") || strings.HasSuffix(upper, "REFRESH_TOKEN") {
			return "", errors.New("config.toml 的 env_key 必须是静态 API 密钥的环境变量名，不支持登录令牌")
		}
		var found bool
		value, found = os.LookupEnv(value)
		if !found || strings.TrimSpace(value) == "" {
			return "", errors.New("config.toml 的 env_key 指定的环境变量不存在或为空，请设置后重启 Lathe")
		}
	}
	return value, nil
}
