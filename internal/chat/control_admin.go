package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

type ControlCatalog interface {
	AddControlProvider(store.Provider) (string, error)
	UpdateProviderWithOptions(string, string, string, string, string, config.ResponsesOptions) error
	DeleteProvider(string) error
	CreateModel(string, string, string, int, int, []string) (store.Model, error)
	UpdateModel(string, string, int, int, string, []string) error
	DeleteModel(string) error
}

func (s *Service) AttachControlCatalog(c ControlCatalog) { s.controlCatalog = c }

var adminCommands = map[string]string{
	"sessions":             "create: data={title,workDir}；get/delete/clear/branch：id；rename:{title}；model:{providerId,modelId,reasoning}；prompt:{promptId}；pin/archive:{enabled}；subagents:{ids}；preferences: 会话工具偏好字段，get 获取现有值；native:{tools}。",
	"providers":            "list/get/create/update/delete。data={name,baseURL,protocol,responses}。HTTP 新建时用户通过专用输入框填写密钥，禁止在对话或工具中索要或填写密钥。",
	"models":               "list/get/create/update/delete。data={providerId,name,label,contextWindow,maxOutputTokens,reasoning,capabilities:字符串数组}；更新不改归属和远端 ID。",
	"catalog":              "list/get/create/update/delete。data={modelId,label,capabilities,aliases,contextWindow,maxOutputTokens,reasoningLevels,...}，更新以 id 指定原 modelId。",
	"prompts":              "list/get/create/update/delete。data={name,content}。",
	"subagents":            "list/get/create/update/delete。data 使用子代理字段，先 list/get 获取已有定义。",
	"settings":             "get/update 部分字段 {workDir,commandShell,defaultApproval,contextTokens,maxIterations,retryMax,retryDelayMs}；get_default/default 设置新会话默认模型，polish 设置默认润色模型 id。",
	"usage":                "list 全部会话统计；get 可传会话 id，省略查询总量。",
	"generation":           "get 全局配置；update data 为按类型选择实例的映射，如 {image:模型ID}，空字符串表示关闭。",
	"generation_providers": "list/get/create/update/delete。data={name,baseURL,replaceKey?:布尔}。HTTPS 新建或更换地址时自动单独填写密钥；主动更换密钥或本机 HTTP 需要密钥时传 replaceKey=true，不要在对话或工具中填写密钥。",
	"generation_models":    "list/get/create/update/delete，data 为生成模型配置，先查已有模型；providerId 必填。",
	"mcp":                  "list/get/save/delete/enable/disable；scope=global|project，项目必须提供 workDir，id 为服务器名。save data={name,transport,command,args,url}；保留原凭据。",
	"skills":               "list/get/save/delete/enable/disable；scope=global|project，项目必须提供 workDir，id 为名称。save data={name,description,body}。",
}

func (t *controlDispatch) admin(ctx context.Context, a controlArgs) (any, error) {
	help, ok := adminCommands[a.Domain]
	if !ok {
		return nil, errors.New("未知管理领域")
	}
	if a.Action == "help" {
		return help + " 更新和删除需提供 id，data 是 JSON 对象字符串。", nil
	}
	if a.Action == "delete" && strings.TrimSpace(a.ID) == "" {
		return nil, errors.New("删除需要明确目标 id")
	}
	s := t.service
	switch a.Domain {
	case "sessions":
		return s.adminSession(ctx, a)
	case "models", "providers", "catalog":
		return t.adminCatalog(ctx, a)
	case "mcp", "skills":
		return s.adminExtension(ctx, a)
	case "generation", "generation_providers", "generation_models":
		return t.adminGeneration(ctx, a)
	case "settings":
		return s.adminSettings(ctx, a)
	case "usage":
		if a.Action == "list" {
			return s.UsageBySession(ctx, a.Limit)
		}
		if a.Action == "get" {
			if a.ID == "" {
				return s.UsageTotalsAll(ctx)
			}
			return s.Usage(ctx, a.ID)
		}
	case "prompts":
		switch a.Action {
		case "list":
			return s.ListPromptPreviews(ctx, a.Query, a.Offset/a.Limit+1, a.Limit)
		case "get":
			return s.GetPrompt(ctx, a.ID)
		case "delete":
			return nil, s.DeletePrompts(ctx, []string{a.ID})
		case "create", "update":
			var p store.Prompt
			if a.Action == "update" {
				old, err := s.GetPrompt(ctx, a.ID)
				if err != nil {
					return nil, err
				}
				p = old
			}
			if err := a.readData(&p); err != nil {
				return nil, err
			}
			if err := a.checkID(p.ID); err != nil {
				return nil, err
			}
			return s.SavePrompt(ctx, p)
		}
	case "subagents":
		switch a.Action {
		case "list":
			return s.ListSubAgents(ctx)
		case "get":
			return s.store.GetSubAgent(ctx, a.ID)
		case "delete":
			return nil, s.DeleteSubAgent(ctx, a.ID)
		case "create", "update":
			var sub store.SubAgent
			if a.Action == "update" {
				old, err := s.store.GetSubAgent(ctx, a.ID)
				if err != nil {
					return nil, err
				}
				sub = old
			}
			if err := a.readData(&sub); err != nil {
				return nil, err
			}
			if err := a.checkID(sub.ID); err != nil {
				return nil, err
			}
			return s.SaveSubAgent(ctx, sub)
		}
	}
	return nil, errControlAction
}

func (a controlArgs) readData(v any) error {
	if controlSecret.MatchString(a.Data) {
		return errors.New("请在对应设置页单独填写凭据")
	}
	return decodeControlObject(a.Data, nil, nil, v)
}
func (a controlArgs) checkID(actual string) error {
	if (a.Action == "update" && (actual == "" || actual != a.ID)) || (a.Action == "create" && (actual != "" || a.ID != "")) {
		return errors.New("对象 ID 与操作不符，请重新查询")
	}
	return nil
}

func (s *Service) adminSession(ctx context.Context, a controlArgs) (any, error) {
	if a.Action == "create" {
		var d struct{ Title, WorkDir string }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if strings.TrimSpace(d.WorkDir) == "" {
			return nil, errors.New("新建会话请指定工作目录")
		}
		return s.CreateSession(ctx, d.Title, d.WorkDir)
	}
	id := a.ID
	item, err := s.GetSession(ctx, id)
	if err != nil {
		return nil, err
	}
	switch a.Action {
	case "get":
		prefs, err := s.sessionPreferences(ctx, id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"session": item, "preferences": prefs}, nil
	case "delete":
		return nil, s.DeleteSession(ctx, id)
	case "clear":
		return nil, s.ClearMessages(ctx, id)
	case "branch":
		return s.BranchSession(ctx, id, 0)
	case "preferences":
		prefs, err := s.sessionPreferences(ctx, id)
		if err != nil {
			return nil, err
		}
		if err = a.readData(&prefs); err != nil {
			return nil, err
		}
		return nil, s.SaveSessionPreferences(ctx, id, prefs)
	case "rename":
		var d struct{ Title string }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if strings.TrimSpace(d.Title) == "" {
			return nil, errors.New("标题不能为空")
		}
		return nil, s.store.UpdateTitle(ctx, id, strings.TrimSpace(d.Title))
	case "pin", "archive":
		var d struct{ Enabled *bool }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if d.Enabled == nil {
			return nil, errControlAction
		}
		if a.Action == "pin" {
			return nil, s.SetSessionPinned(ctx, id, *d.Enabled)
		}
		return nil, s.SetSessionArchived(ctx, id, *d.Enabled)
	case "model":
		var d struct{ ProviderID, ModelID, Reasoning string }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if d.ModelID == "" || d.ProviderID == "" {
			return nil, errControlAction
		}
		return nil, s.SetSessionModel(ctx, id, d.ProviderID, d.ModelID, d.Reasoning)
	case "prompt":
		var d struct{ PromptID *string }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if d.PromptID == nil {
			return nil, errControlAction
		}
		return nil, s.SetSessionPrompt(ctx, id, *d.PromptID)
	case "subagents":
		var d struct{ IDs []string }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if d.IDs == nil {
			return nil, errControlAction
		}
		return nil, s.SetSessionSubAgents(ctx, id, d.IDs)
	case "native":
		var d struct{ Tools *config.NativeTools }
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		if d.Tools == nil {
			return nil, errControlAction
		}
		return nil, s.SetSessionNativeTools(ctx, id, *d.Tools)
	}
	return nil, errControlAction
}

func (s *Service) adminSettings(ctx context.Context, a controlArgs) (any, error) {
	switch a.Action {
	case "get":
		return s.Settings(ctx)
	case "update":
		current, err := s.Settings(ctx)
		if err != nil {
			return nil, err
		}
		if err = a.readData(&current); err != nil {
			return nil, err
		}
		return nil, s.SaveSettings(ctx, current)
	case "get_default":
		return s.DefaultSessionModel(ctx)
	case "default":
		var d store.DefaultSessionModel
		if err := a.readData(&d); err != nil {
			return nil, err
		}
		return nil, s.SaveDefaultSessionModel(ctx, d)
	case "polish":
		return nil, s.SaveDefaultPolishModel(ctx, a.ID)
	}
	return nil, errControlAction
}

func (t *controlDispatch) adminCatalog(ctx context.Context, a controlArgs) (any, error) {
	s := t.service
	if a.Domain == "catalog" {
		if a.Action == "delete" {
			return nil, s.DeleteModelCapabilityPresets(ctx, []string{a.ID})
		}
		if a.Action == "create" {
			var p store.ModelCapabilityPreset
			if err := a.readData(&p); err != nil {
				return nil, err
			}
			return nil, s.CreateModelCapabilityPreset(ctx, p)
		}
		list, err := s.store.ListModelCapabilityPresets(ctx)
		if err != nil {
			return nil, err
		}
		if a.Action == "list" {
			return controlPage(list, a), nil
		}
		for _, p := range list {
			if p.ModelID != a.ID {
				continue
			}
			if a.Action == "get" {
				return p, nil
			}
			if a.Action != "update" {
				return nil, errControlAction
			}
			if err = a.readData(&p); err != nil {
				return nil, err
			}
			if p.ModelID != a.ID {
				return nil, errControlAction
			}
			return nil, s.UpdateModelCapabilityPreset(ctx, p)
		}
		return nil, errors.New("模型预设不存在")
	}
	c := s.controlCatalog
	if a.Action != "list" && a.Action != "get" && c == nil {
		return nil, errors.New("应用未接入供应商管理器")
	}
	if a.Domain == "providers" {
		switch a.Action {
		case "list":
			return s.store.ListProviders(ctx)
		case "get":
			return s.store.GetProvider(ctx, a.ID)
		case "delete":
			return nil, c.DeleteProvider(a.ID)
		case "create", "update":
			var p store.Provider
			if a.Action == "update" {
				old, err := s.store.GetProvider(ctx, a.ID)
				if err != nil {
					return nil, err
				}
				p = old
				p.APIKey = ""
			}
			if err := a.readData(&p); err != nil {
				return nil, err
			}
			if err := a.checkID(p.ID); err != nil {
				return nil, err
			}
			if a.Action == "create" {
				if strings.TrimSpace(p.Name) == "" || !config.IsValidProtocol(p.Protocol) {
					return nil, errors.New("请提供供应商名称和正确的协议")
				}
				if strings.TrimSpace(p.Name) != provider.MockProviderName && !config.IsCLI(config.Protocol(p.Protocol)) {
					key, err := t.progress.requestProviderKey(ctx, p)
					if err != nil {
						return nil, err
					}
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					p.APIKey = key
				}
				id, err := c.AddControlProvider(p)
				return map[string]string{"id": id}, err
			}
			return nil, c.UpdateProviderWithOptions(a.ID, p.Name, p.BaseURL, "", p.Protocol, p.Responses)
		}
		return nil, errControlAction
	}
	switch a.Action {
	case "list":
		list, err := s.store.ListAllModels(ctx)
		if err != nil {
			return nil, err
		}
		return controlPage(list, a), nil
	case "get":
		return s.store.GetModel(ctx, a.ID)
	case "delete":
		return nil, c.DeleteModel(a.ID)
	case "create", "update":
		var d struct {
			ProviderID, Name, Label, Reasoning string
			ContextWindow, MaxOutputTokens     int
			Capabilities                       []string
		}
		if a.Action == "create" {
			if err := a.readData(&d); err != nil {
				return nil, err
			}
			if d.Reasoning != "" {
				return nil, errors.New("先创建模型，再 update 设置推理档位")
			}
			return c.CreateModel(d.ProviderID, d.Name, d.Label, d.ContextWindow, d.MaxOutputTokens, d.Capabilities)
		}
		old, err := s.store.GetModel(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		d.ProviderID, d.Name, d.Label, d.Reasoning = old.ProviderID, old.Name, old.Label, old.Reasoning
		d.ContextWindow, d.MaxOutputTokens, d.Capabilities = old.ContextWindow, old.MaxOutputTokens, config.SplitCapabilities(old.Capabilities)
		if err = a.readData(&d); err != nil {
			return nil, err
		}
		if d.Name != old.Name || d.ProviderID != old.ProviderID {
			return nil, fmt.Errorf("不可更改模型归属或远端 ID")
		}
		return nil, c.UpdateModel(a.ID, d.Label, d.ContextWindow, d.MaxOutputTokens, d.Reasoning, d.Capabilities)
	}
	return nil, errControlAction
}

func controlPage[T any](list []T, a controlArgs) any {
	start := min(a.Offset, len(list))
	return map[string]any{"total": len(list), "items": list[start:min(len(list), start+a.Limit)]}
}
