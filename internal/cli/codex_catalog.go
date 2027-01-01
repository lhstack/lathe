package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"lathe/internal/config"
)

const maxCodexCatalog = 32 << 20

// Codex reads its effective catalog using the selected profile. Only the
// per-turn copy receives Lathe's override, never the profile's source files.
func codexModelCatalog(parent context.Context, exe executable, dir string, o Options, native *CodexSession) (string, error) {
	if err := parent.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if o.Source == config.CLIAuthKey && native != nil {
		if err := copyCodexCache(native.Home, dir); err != nil {
			return "", fmt.Errorf("准备 Codex 模型目录缓存失败：%w", err)
		}
	}
	data, err := readCodexCatalog(ctx, exe, dir, o)
	if err != nil {
		return "", fmt.Errorf("读取 Codex 模型目录失败，请检查客户端版本和供应商配置：%w", err)
	}
	if !json.Valid(data) {
		return "", errors.New("Codex 返回了无效的模型目录")
	}
	list := gjson.GetBytes(data, "models")
	if !list.IsArray() {
		return "", errors.New("Codex 模型目录缺少 models 数组")
	}
	models := list.Array()
	index, err := codexModelIndex(models, o.Model)
	if err != nil {
		return "", err
	}
	inputs := config.SplitCapabilities(o.InputModalities)
	if index >= 0 {
		// Preserve unknown fields, including large integers and model instructions.
		data, err = sjson.SetBytes(data, "models."+strconv.Itoa(index)+".input_modalities", inputs)
	} else {
		data, err = codexMissingModel(ctx, exe, dir, o, data, inputs)
	}
	if err != nil {
		return "", fmt.Errorf("设置 Codex 模型输入能力失败：%w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "lathe-models.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return "", fmt.Errorf("创建临时 Codex 模型目录失败：%w", err)
	}
	return path, nil
}

// An OpenAI-style list of IDs may have no ModelInfo at all. Use the generic
// descriptor from Codex's models-manager/model_info.rs, never a different
// model's tools, instructions, effort or token limits.
func codexMissingModel(ctx context.Context, exe executable, dir string, o Options, data []byte, inputs []string) ([]byte, error) {
	// Do not let a provider cache in the turn directory influence the offline probe.
	probe, err := os.MkdirTemp(dir, "metadata-*")
	if err != nil {
		return nil, err
	}
	instructions, err := codexDefaultInstructions(ctx, exe, probe)
	if err != nil {
		return nil, fmt.Errorf("读取 Codex 默认模型指令失败：%w", err)
	}
	return sjson.SetBytes(data, "models.-1", fields{
		"slug": o.Model, "display_name": o.Model, "base_instructions": instructions,
		"supported_reasoning_levels": []string{}, "shell_type": "unified_exec",
		"visibility": "none", "supported_in_api": true, "priority": 99,
		"include_skills_usage_instructions": false, "include_plugin_usage_instructions": false,
		"include_apps_usage_instructions": false, "supports_reasoning_summary_parameter": true,
		"default_reasoning_summary": "auto", "support_verbosity": false,
		"truncation_policy": fields{"mode": "bytes", "limit": 10000},
		"context_window":    272000, "max_context_window": 272000,
		"experimental_supported_tools": []string{}, "input_modalities": inputs,
	})
}

// Codex does not export its generic instructions via model/list. Materialize
// only a private rollout header, never starting a turn or using a real thread.
func codexDefaultInstructions(ctx context.Context, exe executable, dir string) (string, error) {
	// No endpoint, key or user profile. The lookup must miss the bundled
	// models even if the gateway omitted a known OpenAI ID from its catalog.
	const generic = "lathe-generic"
	args := append(codexArgs(Options{}), "-c", `model_provider="lathe"`, "-c",
		`model_providers.lathe={name="Lathe",wire_api="responses",requires_openai_auth=false}`)
	p, err := start(ctx, exe.command(dir, exe.clientEnv(false, dir), args...))
	if err != nil {
		return "", err
	}
	defer p.close()
	provider, err := codexHandshake(ctx, p, config.CLIAuthKey)
	if err != nil {
		return "", err
	}
	r, err := p.exchange(ctx, 3, "thread/start", fields{
		"cwd": dir, "model": generic, "modelProvider": provider, "allowProviderModelFallback": false,
		"approvalPolicy": "never", "sandbox": "read-only", "disableImplicitProjectTrust": true,
		"useSearchMcp": false,
	})
	if err != nil {
		return "", err
	}
	id := r.Get("thread.id").Str
	if id == "" || r.Get("model").Str != generic || r.Get("modelProvider").Str != provider || r.Get("sandbox.type").Str != "readOnly" {
		return "", errIsolation
	}
	// A new thread has no header until its first item. No user content is
	// involved and thread/inject_items never triggers a model response.
	_, err = p.exchange(ctx, 4, "thread/inject_items", fields{"threadId": id, "items": []fields{
		{"type": "message", "role": "developer", "content": []fields{{"type": "input_text", "text": ""}}},
	}})
	if err != nil {
		return "", err
	}
	return readCodexHeader(dir, r.Get("thread.path").Str, id)
}

func readCodexHeader(dir, rollout, id string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	path, err := filepath.Rel(root, rollout)
	if err != nil || !filepath.IsLocal(path) {
		return "", errIsolation
	}
	f, err := os.OpenInRoot(root, path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	header, err := bufio.NewReader(io.LimitReader(f, 1<<20)).ReadBytes('\n')
	if err != nil {
		return "", err
	}
	meta := gjson.ParseBytes(header)
	text := meta.Get("payload.base_instructions.text").Str
	if !json.Valid(header) || meta.Get("type").Str != "session_meta" || meta.Get("payload.id").Str != id || text == "" {
		return "", errProtocol
	}
	return text, nil
}

// Copy only the cache from Lathe's provider-scoped rollout directory. A cold
// start has no snapshot. Codex verifies the copy's identity, version and TTL.
func copyCodexCache(home, dir string) error {
	const name = "models_cache.json"
	root, err := os.OpenRoot(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("Codex 模型缓存不是普通文件")
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCodexCatalog+1))
	if err != nil {
		return err
	}
	if len(data) > maxCodexCatalog {
		return errors.New("Codex 模型缓存超过 32 MiB")
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0600)
}

func readCodexCatalog(ctx context.Context, exe executable, dir string, o Options) ([]byte, error) {
	env, err := codexEnv(exe, dir, o)
	if err != nil {
		return nil, err
	}
	args := codexClientArgs(o, "debug", "models")
	if o.Source == config.CLIAuthKey {
		url, err := json.Marshal(strings.TrimRight(o.BaseURL, "/"))
		if err != nil {
			return nil, errSource
		}
		args = codexProviderArgs(args, string(url), 0, false)
	}
	p, err := start(ctx, exe.command(dir, env, args...))
	if err != nil {
		return nil, err
	}
	defer p.close()
	// debug models prints pretty JSON. Keep stderr (which may mention
	// credentials) separate, and reject truncated output or a nonzero exit.
	var out bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case line, ok := <-p.frames:
			if !ok {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-p.exited:
					if p.cmd.ProcessState == nil || !p.cmd.ProcessState.Success() {
						return nil, errProcess
					}
					return out.Bytes(), nil
				}
			}
			if out.Len()+len(line)+1 > maxCodexCatalog {
				return nil, errors.New("Codex 模型目录超过 32 MiB")
			}
			out.Write(line)
			out.WriteByte('\n')
		}
	}
}

var codexNamespace = regexp.MustCompile(`^[a-zA-Z0-9_-]+/([^/]+)$`)

// Match Codex's model metadata lookup, independently of Lathe's preset
// matching. The model actually sent to the gateway always remains o.Model.
func codexModelIndex(models []gjson.Result, model string) (int, error) {
	best, length := -1, 0
	for i, entry := range models {
		slug := entry.Get("slug").Str
		if slug == "" {
			return -1, errors.New("Codex 模型目录缺少模型 ID")
		}
		if len(slug) > length && strings.HasPrefix(model, slug) {
			best, length = i, len(slug)
		}
	}
	if best < 0 {
		if match := codexNamespace.FindStringSubmatch(model); match != nil {
			return codexModelIndex(models, match[1])
		}
	}
	return best, nil
}
