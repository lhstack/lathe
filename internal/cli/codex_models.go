package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
)

// ListCodexModels never probes a gateway with credentials from an official
// account. Conversely API providers must not see the built-in Codex catalog.
func ListCodexModels(parent context.Context, o Options) ([]string, error) {
	if o.Protocol != config.ProtocolCodexCLI {
		return nil, errSource
	}
	if err := ValidateProvider(o, false); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 40*time.Second)
	defer cancel()
	if o.Source == config.CLIAuthKey {
		return gatewayModels(ctx, o)
	}
	env, err := clientEnvironment(ctx, o.CommandShell, o.DataDir)
	if err != nil {
		return nil, err
	}
	if o.Source == config.CLIAuthLocal {
		resolved, err := env.localConfig(ctx, o)
		if err != nil {
			return nil, err
		}
		return gatewayModels(ctx, resolved)
	}
	if o.CodexAccountID == "" {
		if _, err := env.configDir(o.Protocol); err != nil {
			return nil, err
		}
	}
	exe, err := env.locate("codex")
	if err != nil {
		return nil, err
	}
	return officialModels(ctx, o, exe)
}

func officialModels(ctx context.Context, o Options, exe executable) ([]string, error) {
	dir, err := os.MkdirTemp("", "lathe-codex-models-*")
	if err != nil {
		return nil, errors.New("无法创建模型查询临时目录")
	}
	defer os.RemoveAll(dir)
	p, provider, err := codexProcess(ctx, o, exe, dir)
	if err != nil {
		return nil, err
	}
	defer p.close()
	if err := codexInit(ctx, p, true); err != nil {
		return nil, err
	}
	return codexPages(ctx, provider, p.exchange)
}

func codexPages(ctx context.Context, provider string, exchange func(context.Context, int, string, fields) (gjson.Result, error)) ([]string, error) {
	params := fields{"modelProvider": provider, "includeHidden": false, "limit": 100}
	cursors := map[string]bool{}
	var list modelIDs
	for page := 0; page < 100; page++ {
		r, err := exchange(ctx, 10+page, "model/list", params)
		if err != nil {
			return nil, err
		}
		if !r.Get("data").IsArray() {
			return nil, errProtocol
		}
		for _, row := range r.Get("data").Array() {
			if row.Get("hidden").Bool() {
				continue
			}
			// `model`, not the display label or picker ID, is sent to thread/start.
			if err := list.add(row.Get("model")); err != nil {
				return nil, err
			}
		}
		next := r.Get("nextCursor")
		if next.Type == gjson.Null {
			return list.ids, nil
		}
		if next.Type != gjson.String || next.Str == "" || len(next.Str) > 4096 || cursors[next.Str] {
			return nil, errors.New("Codex 返回了无效或重复的模型分页标识")
		}
		cursors[next.Str] = true
		params["cursor"] = next.Str
	}
	return nil, errors.New("Codex 模型列表超过分页限制")
}

type modelIDs struct {
	ids  []string
	seen map[string]bool
}

func (m *modelIDs) add(value gjson.Result) error {
	if value.Type != gjson.String || ValidateModel(value.Str, 0) != nil {
		return errors.New("模型目录包含无效的 CLI 模型 ID")
	}
	if m.seen == nil {
		m.seen = make(map[string]bool)
	}
	if !m.seen[value.Str] {
		if len(m.ids) >= 10000 {
			return errors.New("模型目录超过 10000 项")
		}
		m.seen[value.Str] = true
		m.ids = append(m.ids, value.Str)
	}
	return nil
}

func gatewayModels(ctx context.Context, o Options) ([]string, error) {
	if err := validateEndpoint(o, false); err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(o.BaseURL, "/") + "/models"
	if o.Source == config.CLIAuthLocal && o.CatalogURL != "" {
		base, err := url.Parse(o.BaseURL)
		catalog, parseErr := url.Parse(o.CatalogURL)
		if err != nil || parseErr != nil || config.ValidateResponsesURL(o.CatalogURL) != nil || strings.ContainsAny(o.CatalogURL, "?#\\") || catalog.Scheme != base.Scheme || !strings.EqualFold(catalog.Host, base.Host) {
			return nil, errors.New("model_catalog_url 必须与 base_url 同源，不得包含凭据、查询参数或片段")
		}
		endpoint = o.CatalogURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("无效的模型目录地址")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+o.APIKey)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法连接模型目录，请检查网络、证书和服务地址")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, codexFailure("模型目录", fmt.Sprintf("%d ", res.StatusCode))
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit || !json.Valid(data) {
		return nil, errors.New("模型目录不是有效 JSON 或超过 4 MiB")
	}
	r := gjson.ParseBytes(data)
	rows, key := r.Get("data"), "id"
	if !rows.Exists() && r.Get("models").IsArray() {
		rows, key = r.Get("models"), "slug"
	}
	if !rows.IsArray() {
		return nil, errors.New("模型目录缺少 data 或 models 数组")
	}
	var list modelIDs
	for _, row := range rows.Array() {
		if row.Get("hidden").Bool() || row.Get("visibility").String() == "hide" {
			continue
		}
		if err := list.add(row.Get(key)); err != nil {
			return nil, err
		}
	}
	return list.ids, nil
}
