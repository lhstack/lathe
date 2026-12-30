package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

var errModelList = errors.New("模型目录格式或分页异常，请检查客户端版本或服务地址，也可手动添加模型 ID")

// ListModels only discovers candidates. It never submits a turn or changes auth source.
func ListModels(parent context.Context, o Options) ([]string, error) {
	if !config.IsCLI(o.Protocol) {
		return nil, errSource
	}
	if err := ValidateProvider(o, false); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 40*time.Second)
	defer cancel()
	if o.Source == config.CLIAuthOfficial {
		return clientModels(ctx, o)
	}
	// Static API discovery does not require an installed CLI or a client login.
	if o.Source == config.CLIAuthLocal {
		var err error
		o, err = localConfig(o)
		if err != nil {
			return nil, err
		}
	}
	return apiModels(ctx, o)
}

func clientModels(ctx context.Context, o Options) ([]string, error) {
	exe, err := locate(program(o.Protocol))
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "lathe-cli-models-*")
	if err != nil {
		return nil, errors.New("无法创建模型目录查询临时文件夹，请检查目录权限")
	}
	defer os.RemoveAll(dir)
	if o.Protocol == config.ProtocolCodexCLI {
		o.WebSearch = false // Discovery must not inherit a chat turn's permission.
		p, _, err := codexProcess(ctx, o, exe, dir)
		if err != nil {
			return nil, err
		}
		defer p.close()
		return codexModels(ctx, p, o.OnCodexCatalog)
	}
	if err := checkLogin(ctx, exe, o.Protocol); err != nil {
		return nil, err
	}
	t := &turn{ctx: ctx}
	// Empty catalog: strict MCP configuration, no servers, tools, prompt or model.
	mcp, err := t.openMCP(dir)
	if err != nil {
		return nil, errIsolation
	}
	defer mcp.close()
	p, err := t.claudeProcess(o, exe, dir, mcp.file, "")
	if err != nil {
		return nil, err
	}
	defer p.close()
	return claudeModels(t, p)
}

func claudeModels(t *turn, p *process) ([]string, error) {
	items, err := t.claudeInit(p, true)
	if err != nil {
		return nil, err
	}
	var list modelList
	if err := list.add(items, "value", ""); err != nil {
		return nil, err
	}
	return list.ids, nil
}

// Missing fields are unknown (nil); an explicit empty list supports no values.
type CodexModel struct{ Efforts, Inputs []string }
type CodexCatalog map[string]CodexModel

func codexModels(ctx context.Context, p *process, publish func(CodexCatalog)) ([]string, error) {
	if err := codexInit(ctx, p, true); err != nil {
		return nil, err
	}
	list, err := codexDirectory(ctx, p)
	if err != nil {
		return nil, err
	}
	if publish != nil {
		publish(list.codex)
	}
	return list.ids, nil
}

// The caller has already initialized and verified this app-server process.
func codexDirectory(ctx context.Context, p *process) (*modelList, error) {
	list := &modelList{codex: make(CodexCatalog)}
	params := fields{"limit": 100, "includeHidden": false}
	for id := 6; ; id++ {
		page, err := p.exchange(ctx, id, "model/list", params)
		if err != nil {
			return nil, err
		}
		if err := list.add(page.Get("data"), "id", ""); err != nil {
			return nil, err
		}
		next := page.Get("nextCursor")
		if next.Type == gjson.Null {
			return list, nil
		}
		if !list.advance(next) {
			return nil, errModelList
		}
		params["cursor"] = next.Str
	}
}

func apiModels(ctx context.Context, o Options) ([]string, error) {
	base := strings.TrimRight(o.BaseURL, "/")
	anthropic := o.Protocol == config.ProtocolClaudeCLI
	if anthropic {
		for _, suffix := range []string{"/v1/messages", "/v1/models", "/v1"} {
			if strings.HasSuffix(base, suffix) {
				base = strings.TrimSuffix(base, suffix)
				break
			}
		}
		base += "/v1"
	}
	endpoint := base + "/models"
	var list modelList
	for {
		page, err := apiModelPage(ctx, endpoint, o)
		if err != nil {
			return nil, err
		}
		if err := list.add(page.Get("data"), "id", o.APIKey); err != nil {
			return nil, err
		}
		if !anthropic || !page.Get("has_more").Bool() {
			return list.ids, nil
		}
		next := page.Get("last_id")
		if !list.advance(next) || !modelPattern.MatchString(next.Str) || next.Str == o.APIKey {
			return nil, errModelList
		}
		endpoint = base + "/models?after_id=" + url.QueryEscape(next.Str)
	}
}

func apiModelPage(ctx context.Context, endpoint string, o Options) (gjson.Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return gjson.Result{}, errSource
	}
	req.Header.Set("Accept", "application/json")
	if o.Protocol == config.ProtocolClaudeCLI {
		req.Header.Set("x-api-key", o.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	// Never forward a static key to a redirect or include remote text/URL in errors.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return gjson.Result{}, ctx.Err()
		}
		return gjson.Result{}, errors.New("无法连接模型列表接口，请检查服务地址、网络与证书")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return gjson.Result{}, fmt.Errorf("模型列表接口返回 HTTP %d，请检查服务地址、密钥和访问权限", resp.StatusCode)
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return gjson.Result{}, ctx.Err()
	}
	if err != nil || len(body) > limit || !gjson.ValidBytes(body) {
		return gjson.Result{}, errModelList
	}
	return gjson.ParseBytes(body), nil
}

type modelList struct {
	ids           []string
	seen, cursors map[string]bool
	codex         CodexCatalog
}

func (m *modelList) add(data gjson.Result, field, key string) error {
	if !data.IsArray() {
		return errModelList
	}
	if m.seen == nil {
		m.ids = []string{}
		m.seen = make(map[string]bool)
	}
	data.ForEach(func(_, item gjson.Result) bool {
		id := item.Get(field).Str
		if item.Get("hidden").Bool() || m.seen[id] || !modelPattern.MatchString(id) || (key != "" && strings.Contains(id, key)) {
			return true
		}
		// Do not keep entire protocol frames (including account metadata) alive.
		id = strings.Clone(id)
		m.ids = append(m.ids, id)
		m.seen[id] = true
		if m.codex != nil {
			m.codex[id] = codexCapabilities(item)
		}
		return len(m.ids) <= 5000
	})
	if len(m.ids) > 5000 {
		return errors.New("模型目录超过 5000 项，请手动添加模型 ID")
	}
	return nil
}

func codexCapabilities(item gjson.Result) CodexModel {
	var caps CodexModel
	if values := item.Get("supportedReasoningEfforts"); values.IsArray() {
		caps.Efforts = []string{}
		for _, entry := range values.Array() {
			effort := entry.Get("reasoningEffort").Str
			if effort != "" && config.IsValidReasoningFor(config.ProtocolCodexCLI, effort) && !slices.Contains(caps.Efforts, effort) {
				caps.Efforts = append(caps.Efforts, strings.Clone(effort))
			}
		}
	}
	if values := item.Get("inputModalities"); values.IsArray() {
		caps.Inputs = []string{}
		for _, entry := range values.Array() {
			switch entry.Str {
			case config.CapabilityText, config.CapabilityImage, config.CapabilityAudio:
				if !slices.Contains(caps.Inputs, entry.Str) {
					caps.Inputs = append(caps.Inputs, strings.Clone(entry.Str))
				}
			}
		}
	}
	return caps
}

func (m *modelList) advance(next gjson.Result) bool {
	if m.cursors == nil {
		m.cursors = make(map[string]bool)
	}
	if len(m.cursors) >= 100 || next.Str == "" || len(next.Str) > 4096 || m.cursors[next.Str] {
		return false
	}
	m.cursors[strings.Clone(next.Str)] = true
	return true
}
