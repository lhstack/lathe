package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestCodexStaticConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("Lathe_TestToken", "synthetic-secret")
	t.Setenv("LATHE_EMPTY_FIXTURE", "")
	const selected = "model_provider='demo'\n[model_providers.demo]\n"
	const endpoint = "base_url='https://example.invalid/v1'\n"
	const direct = "experimental_bearer_token='synthetic-secret'\n"
	const env = "env_key='Lathe_TestToken'\n"
	const legacy = "api_key='synthetic-secret'\n"
	const valid = selected + endpoint
	for _, tc := range []struct{ name, body, problem string }{
		{"missing file", "", "找不到 config.toml"},
		{"syntax", "[invalid synthetic-secret", "解析失败"},
		{"no provider", "model_provider='elsewhere'\n" + endpoint + legacy, "找不到所选提供商"},
		{"never guess", "[model_providers.demo]\n" + endpoint + env, "未选择"},
		{"wrong profile", "profile='missing'\n" + valid + env, "profile"},
		{"wrong wire", valid + "wire_api='chat'\n" + direct, "wire_api"},
		{"missing URL", endpoint + selected + direct, "未声明 base_url"},
		{"invalid URL", selected + "base_url='https://synthetic-secret@example.invalid/v1'\n" + direct, "地址无效"},
		{"bad URL types", "base_url=[]\nopenai_base_url=[]\n" + direct, "地址无效"},
		{"conflicting URLs", endpoint + "openai_base_url='https://other.invalid'\n" + direct, "地址冲突"},
		{"wrong scheme", selected + "base_url='http://example.invalid/v1'\n" + direct, "地址无效"},
		{"unrelated key", legacy + valid, "未声明静态密钥"},
		{"no env", valid + "env_key='LATHE_EMPTY_FIXTURE'", "环境变量不存在或为空"},
		{"not an env name", valid + "env_key='$synthetic-secret'", "环境变量名"},
		{"login variable", valid + "env_key='CODEX_ACCESS_TOKEN'", "不支持登录令牌"},
		{"mixed", valid + env + direct, "授权来源冲突"},
		{"empty declaration", valid + env + "api_key=''", "授权来源冲突"},
		{"helper", valid + "auth={ command='synthetic-secret' }", "凭据助手"},
		{"login", valid + "requires_openai_auth=true\n" + legacy, "冲突"},
		{"oauth", valid + direct + "gateway_oauth={client_id='synthetic-secret'}", "冲突"},
		{"auth header", valid + env + "http_headers={ Authorization='synthetic-secret' }", "授权请求头"},
		{"bad type", valid + "api_key=42", "静态密钥为空"},
		{"line break", valid + `api_key="synthetic-secret\n"`, "非法字符"},
		{"old explicit", endpoint + legacy, ""},
		{"default selected", "model_provider='openai'\nopenai_base_url='https://example.invalid/v1'\n" + env, ""},
		{"explicit env", valid + env + "wire_api='responses'", ""},
		{"static bearer", valid + direct, ""},
		{"profile selection", "profile='work'\nmodel_provider='ignored'\n[profiles.work]\nmodel_provider='demo'\n[model_providers.ignored]\nenv_key='LATHE_EMPTY_FIXTURE'\n[model_providers.demo]\n" + endpoint + direct, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body != "" {
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			o, err := localConfig(Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal})
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || strings.Contains(err.Error(), "synthetic-secret") || o.APIKey != "" {
					t.Fatal("unexpected or unsafe error")
				}
				return
			}
			if err != nil || o.BaseURL != "https://example.invalid/v1" || o.APIKey != "synthetic-secret" || o.Source != config.CLIAuthLocal {
				t.Fatal("provider not resolved", err)
			}
			raw, err := json.Marshal(o)
			if err != nil || strings.Contains(string(raw), "synthetic-secret") {
				t.Fatal("serialized credential")
			}
		})
	}
}

func TestCodexConfigFileBoundary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	name := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(name, make([]byte, 1<<20+1), 0600); err != nil {
		t.Fatal(err)
	}
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal}
	if _, err := localConfig(o); err == nil || !strings.Contains(err.Error(), "1 MiB") {
		t.Fatal("oversized config not rejected")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := localConfig(o); err == nil || !strings.Contains(err.Error(), "普通文件") {
		t.Fatal("non-regular config not rejected")
	}
}
