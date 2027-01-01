package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"lathe/internal/chat"
	"lathe/internal/cli"
	"lathe/internal/clipboard"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/fileops"
	"lathe/internal/filesystem"
	"lathe/internal/mcps"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/scheduler"
	"lathe/internal/shell"
	"lathe/internal/skills"
	"lathe/internal/store"
	"lathe/internal/terminal"
	"lathe/internal/tools"
)

// App 是 Wails 绑定层：这里导出的方法即前端可调用的 API。
type App struct {
	ctx               context.Context
	cfg               *config.Config
	store             *store.Store
	service           *chat.Service
	schedules         *scheduler.Engine
	webEvents         chat.Emitter
	downloads         fileops.DownloadSaver
	closeWebDownloads func()
	media             mediaPreviews
	terminalMu        sync.Mutex
	terminals         *terminal.Manager
	clients           cliClients
	// quit 是宿主注册的「真正退出」入口。
	//
	// 不能让这里直接调 runtime.Quit：那样会绕过托盘把 quitting 置位，
	// OnBeforeClose 会把退出当成关闭拦成隐藏，进程反而退不掉。
	quit func()
}

// NewApp 构造绑定层。
func NewApp(cfg *config.Config, st *store.Store) *App {
	return &App{cfg: cfg, store: st}
}

// AttachService 注入对话服务。
//
// 服务需要 App 作为事件出口，因此必须在本结构创建之后再装配。
func (a *App) AttachService(service *chat.Service) {
	a.service = service
	if service != nil {
		service.AttachControlCatalog(controlCatalog{a})
	}
}

// SetQuitHandler 注入宿主的退出入口（Windows 下是托盘退出，其他平台是直接退出）。
func (a *App) SetQuitHandler(quit func()) {
	a.quit = quit
}

// Quit 从界面退出应用。
//
// 提供它的理由：托盘不可见时（Windows 把图标收进溢出浮层、或用户把图标拖掉了）
// 关闭按钮只会隐藏窗口，界面上再无退出入口，用户只能用任务管理器杀进程。
// 退出仍然走同一条路，不绕开 store.Close（否则 SQLite 的 WAL 不会合并）。
func (a *App) Quit() {
	if a.quit == nil {
		return
	}
	a.quit()
}

// FileSystemCreateFile creates an empty file in an arbitrary host directory.
func (a *App) FileSystemCreateFile(parentPath, name string) (string, error) {
	return filesystem.CreateFile(parentPath, name)
}

// FileSystemList lists an arbitrary host directory for the file manager.
func (a *App) FileSystemList(path string) (filesystem.Listing, error) {
	if strings.TrimSpace(path) == "" {
		path = a.WorkDir()
	}
	return filesystem.List(path)
}

// FileSystemPreview reads a host file for in-app preview.
func (a *App) FileSystemPreview(path string) (filesystem.Preview, error) {
	return filesystem.ReadPreview(path)
}

// FileSystemSaveText saves an explicitly selected host text file outside any session workspace.
func (a *App) FileSystemSaveText(path, content, expectedRevision string) (string, error) {
	return filesystem.SaveText(path, content, expectedRevision)
}

// FileSystemDelete removes selected host files/directories after explicit UI confirmation.
func (a *App) FileSystemDelete(paths []string) error {
	return filesystem.Delete(paths)
}

// FileSystemMove moves selected host files/directories into a destination directory.
func (a *App) FileSystemMove(paths []string, destination string) error {
	return filesystem.Move(paths, destination)
}

// FileSystemRename renames one host file/directory and returns its new absolute path.
func (a *App) FileSystemRename(path, newName string) (string, error) {
	return filesystem.Rename(path, newName)
}

// FileSystemDownload downloads one file or creates a ZIP archive for directories/multiple selections.
func (a *App) FileSystemDownload(paths []string) (filesystem.Download, error) {
	return filesystem.CreateDownload(paths)
}

// SetNativeAppearance 设置桌面窗口的原生外观。Web 版本不调用此方法。
func (a *App) SetNativeAppearance(mode string) error {
	if mode != "light" && mode != "dark" {
		return fmt.Errorf("app: unsupported appearance %q", mode)
	}
	setNativeAppearance(a.ctx, mode)
	return nil
}

// startup 保存 Wails 上下文。
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.startClients(ctx)
	if a.service != nil && a.store != nil {
		a.schedules = scheduler.Start(ctx, a.store, a.service)
	}
}

// shutdown 关闭数据库与日志。
func (a *App) shutdown(_ context.Context) {
	if a.schedules != nil {
		a.schedules.Close()
	}
	a.clients.close()
	a.media.close()
	if a.closeWebDownloads != nil {
		a.closeWebDownloads()
	}
	// 终端是宿主级交互进程，退出时必须先结束，不能遗留 shell。
	a.terminalMu.Lock()
	if a.terminals != nil {
		a.terminals.Close()
		a.terminals = nil
	}
	a.terminalMu.Unlock()
	// 日志先关：它只影响排查，不能因为它的错误影响数据库收尾。
	if a.service != nil {
		a.service.Close()
	}
	if err := a.store.Close(); err != nil {
		log.Printf("close store: %v", err)
	}
}

// Emit 实现 chat.Emitter，把事件推给前端。
func (a *App) Emit(name string, payload any) {
	if a.webEvents != nil {
		a.webEvents.Emit(name, payload)
		return
	}
	runtime.EventsEmit(a.ctx, name, payload)
}

// --- 供应商与模型 ---

// ProviderView 是暴露给前端的供应商视图，不包含凭据明文。
type ProviderView struct {
	Responses         config.ResponsesOptions `json:"responses"`
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	BaseURL           string                  `json:"baseURL"`
	Protocol          string                  `json:"protocol"`
	HasAPIKey         bool                    `json:"hasAPIKey"`
	APIKeyPreview     string                  `json:"apiKeyPreview"`
	Models            []ProviderModelView     `json:"models"`
	NativeToolGateway bool                    `json:"nativeToolGateway,omitempty"`
}

// ProviderModelView 的档位随当前能力库和供应商协议计算，不属于持久化模型字段。
type ProviderModelView struct {
	store.Model
	ReasoningLevels      []string           `json:"reasoningLevels"`
	SupportedNativeTools config.NativeTools `json:"supportedNativeTools"`
}

// ListProviders 返回供应商及其模型列表。
func (a *App) ListProviders() ([]ProviderView, error) {
	providers, err := a.store.ListProviders(a.ctx)
	if err != nil {
		return nil, err
	}
	models, err := a.store.ListAllModels(a.ctx)
	if err != nil {
		return nil, err
	}
	presets, err := a.store.ListModelCapabilityPresets(a.ctx)
	if err != nil {
		return nil, err
	}
	views := make([]ProviderView, 0, len(providers))
	for _, p := range providers {
		view, err := providerView(p, models, presets)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

func providerView(p store.Provider, models []store.Model, presets []store.ModelCapabilityPreset) (ProviderView, error) {
	target := config.NativeToolsFor(p.Protocol, p.BaseURL)
	view := ProviderView{
		ID:                p.ID,
		Name:              p.Name,
		BaseURL:           p.BaseURL,
		Protocol:          target.Protocol,
		NativeToolGateway: target.Gateway,
		Responses:         p.Responses,
		HasAPIKey:         strings.TrimSpace(p.APIKey) != "",
		APIKeyPreview:     maskKey(p.APIKey),
	}
	if config.IsCLI(p.Protocol) {
		view.APIKeyPreview = ""
	}
	for _, m := range models {
		if m.ProviderID == p.ID {
			caps, err := chat.ModelCapabilities(target, m, presets)
			if err != nil {
				return ProviderView{}, fmt.Errorf("读取模型「%s」的联网工具：%w", m.Name, err)
			}
			m.Capabilities = caps
			m.MaxOutputTokens = config.MaxOutputTokensFor(target.Protocol, m.MaxOutputTokens)
			view.Models = append(view.Models, ProviderModelView{
				Model:                m,
				ReasoningLevels:      chat.ModelReasoningLevels(view.Protocol, m.Name, presets),
				SupportedNativeTools: target.Supported(m.Name),
			})
		}
	}
	return view, nil
}

// CreateProvider 新建供应商，模型的登记交给调用方另行添加。
//
// protocol 决定请求形状与推理参数，必须是 config.Protocols() 里的取值。
// 内置离线供应商 mock 不需要真实凭据，apiKey 允许为空。
//
// **不再为用户自动落一个默认模型**：默认名（gpt-4o-mini / claude-sonnet-4-5）
// 只是当年的约定，用户看不到也不一定用得上，落到库里后还得手动删。
// 因此只有显式传入 modelName 时才登记那一个；空串就是零模型供应商，
// 由用户在供应商页自行「获取远端模型」或「手动添加」。
// mock 仍一次登记全部内置模型，因为它存在的意义就是一次到位地做端到端自测。
func (a *App) CreateProvider(name, baseURL, apiKey, modelName, protocol string) (ProviderView, error) {
	return a.CreateProviderWithOptions(name, baseURL, apiKey, modelName, protocol, config.ResponsesOptions{})
}

func (a *App) CreateProviderWithOptions(name, baseURL, apiKey, modelName, protocol string, opts config.ResponsesOptions) (ProviderView, error) {
	name = strings.TrimSpace(name)
	baseURL = strings.TrimSpace(baseURL)
	if name == "" {
		return ProviderView{}, errors.New("app: provider name is required")
	}
	if !config.IsValidProtocol(protocol) {
		return ProviderView{}, fmt.Errorf("app: 不支持的协议%q，可选：%s",
			protocol, strings.Join(config.Protocols(), "|"))
	}
	protocol = config.Protocol(protocol)
	isMock := name == provider.MockProviderName
	if isMock && protocol == config.ProtocolOpenAIChat && opts.InstructionMode == "" {
		// 一键添加的离线 Mock 不走 Chat Completions 网关。
		opts.InstructionMode = config.InstructionNative
	}
	if config.IsCLI(protocol) {
		if err := validateClientProvider(name, baseURL, apiKey, protocol, opts, store.Provider{}); err != nil {
			return ProviderView{}, err
		}
		if model := strings.TrimSpace(modelName); model != "" {
			if err := cli.ValidateModel(model, 0); err != nil {
				return ProviderView{}, err
			}
		}
	} else if baseURL == "" {
		switch protocol {
		case config.ProtocolGemini:
			baseURL = config.DefaultGeminiBaseURL
		case config.ProtocolAnthropic:
			baseURL = config.DefaultAnthropicBaseURL
		case config.ProtocolDeepSeekResponses:
			baseURL = config.DefaultDeepSeekBaseURL
		default:
			baseURL = config.DefaultBaseURL
		}
	}
	if !isMock && !config.IsCLI(protocol) && strings.TrimSpace(apiKey) == "" {
		return ProviderView{}, errors.New("app: api key is required")
	}

	if config.IsResponsesProtocol(protocol) {
		if err := config.ValidateResponsesURL(baseURL); err != nil {
			return ProviderView{}, err
		}
	}
	modelName = strings.TrimSpace(modelName)
	var presets []store.ModelCapabilityPreset
	var declarations config.NativeToolMap
	if modelName != "" || isMock {
		var err error
		presets, err = a.store.ListModelCapabilityPresets(a.ctx)
		if err != nil {
			return ProviderView{}, err
		}
		declarations, err = declarations.WithProtocol(protocol, 0)
		if err != nil {
			return ProviderView{}, err
		}
	}
	p, err := a.store.CreateProvider(a.ctx, store.Provider{
		Responses: opts,
		ID:        uuid.NewString(),
		Name:      name,
		BaseURL:   baseURL,
		APIKey:    strings.TrimSpace(apiKey),
		Protocol:  protocol,
	})
	if err != nil {
		return ProviderView{}, err
	}

	var modelNames []string
	switch {
	case isMock:
		// 离线供应商一次登记全部内置模型，便于在同一会话里切换演示与审批两条路径。
		modelNames = mockmodel.Names()
	case modelName != "":
		modelNames = []string{modelName}
	}
	created := make([]store.Model, 0, len(modelNames))
	seen := make(map[string]struct{}, len(modelNames))
	for _, name := range modelNames {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		model, err := a.store.CreateModel(a.ctx, store.Model{
			ID:            uuid.NewString(),
			ProviderID:    p.ID,
			Name:          name,
			Label:         name,
			ContextWindow: config.DefaultContextTokens,
			Capabilities:  config.DefaultCapabilities,
			NativeTools:   declarations,
			Reasoning:     chat.InitialModelReasoning(protocol, name, presets),
		})
		if err != nil {
			return ProviderView{}, err
		}
		created = append(created, model)
	}

	return providerView(p, created, presets)
}

// UpdateProvider 更新供应商。apiKey 为空表示保留原凭据。
//
// 协议同样可改：改了协议后旧模型上不合法的推理级别由 SetSessionModel 拦下。
func (a *App) UpdateProvider(providerID, name, baseURL, apiKey, protocol string) error {
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return err
	}
	// 旧绑定不能指定指令模式。仅在目标协议不支持 Developer 时重置。
	if p.Responses.InstructionMode == config.InstructionDeveloper && !config.SupportsDeveloperInstructions(protocol) {
		p.Responses.InstructionMode = config.InstructionNative
	}
	return a.UpdateProviderWithOptions(providerID, name, baseURL, apiKey, protocol, p.Responses)
}

func (a *App) UpdateProviderWithOptions(providerID, name, baseURL, apiKey, protocol string, opts config.ResponsesOptions) error {
	name = strings.TrimSpace(name)
	baseURL = strings.TrimSpace(baseURL)
	if name == "" || (baseURL == "" && !config.IsCLI(protocol)) {
		return errors.New("app: provider name and base url are required")
	}
	if !config.IsValidProtocol(protocol) {
		return fmt.Errorf("app: 不支持的协议%q，可选：%s",
			protocol, strings.Join(config.Protocols(), "|"))
	}
	previous, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return err
	}
	if config.IsCLI(protocol) {
		if err := validateClientProvider(name, baseURL, apiKey, config.Protocol(protocol), opts, previous); err != nil {
			return err
		}
	} else if config.IsCLI(previous.Protocol) && strings.TrimSpace(apiKey) == "" && name != provider.MockProviderName {
		return errors.New("从 CLI 切换为 HTTP 需重新填写 API Key")
	}
	if config.IsResponsesProtocol(protocol) {
		if err := config.ValidateResponsesURL(baseURL); err != nil {
			return err
		}
	}
	return a.store.UpdateProvider(a.ctx, store.Provider{
		Responses: opts,
		ID:        providerID,
		Name:      name,
		BaseURL:   baseURL,
		APIKey:    strings.TrimSpace(apiKey),
		Protocol:  config.Protocol(protocol),
	})
}

// DeleteProvider 删除供应商及其模型。
func (a *App) DeleteProvider(providerID string) error {
	return a.store.DeleteProvider(a.ctx, providerID)
}

// ClearProviderKey 清除供应商的 API 密钥（清除后该供应商失去认证）。
func (a *App) ClearProviderKey(providerID string) error {
	return a.store.ClearProviderKey(a.ctx, providerID)
}

// ListCodexModels is explicit: checking the executable must not query a catalog.
func (a *App) ListCodexModels(providerID string) ([]string, error) {
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return nil, err
	}
	if p.Protocol != config.ProtocolCodexCLI || p.Name == provider.MockProviderName {
		return nil, errors.New("该供应商不支持 Codex 模型目录")
	}
	o, err := a.cliProviderOptions(p)
	if err != nil {
		return nil, err
	}
	return cli.ListCodexModels(a.ctx, o)
}

func (a *App) cliProviderOptions(p store.Provider) (cli.Options, error) {
	o := provider.FromStore(p, store.Model{}, "").CLIOptions()
	shell, err := a.clientShell(a.ctx)
	if err != nil {
		return cli.Options{}, err
	}
	o.CommandShell = shell
	o.DataDir = a.cfg.DataDir
	if o.CodexAccountID != "" {
		o.CodexProfile, err = cli.ResolveCodexProfile(a.ctx, a.store, a.cfg.DataDir, o.CodexAccountID)
	}
	return o, err
}

// TestProvider 验证供应商凭据可用，并返回可用模型 ID。
func (a *App) TestProvider(providerID string) ([]string, error) {
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return nil, err
	}
	if config.IsCLI(p.Protocol) {
		options, err := a.cliProviderOptions(p)
		if err != nil {
			return nil, err
		}
		if err := cli.Check(a.ctx, options); err != nil {
			return nil, err
		}
		return []string{}, nil
	}
	if p.Name == provider.MockProviderName {
		// 离线供应商直接返回内置模型清单，不走 HTTP。
		return mockmodel.Names(), nil
	}
	ids, err := provider.ProbeModels(a.ctx, p.Protocol, p.BaseURL, p.APIKey)
	if err != nil {
		return nil, fmt.Errorf("app: test provider %q: %w", p.Name, err)
	}
	return ids, nil
}

// SyncModels 把探测到的模型写入数据库，已存在的模型跳过。
func (a *App) SyncModels(providerID string, modelNames []string) ([]store.Model, error) {
	return a.service.SyncModels(a.ctx, providerID, modelNames)
}

// NativeToolRules 供预设编辑器及手动添加模型时按协议和真实模型 ID 过滤选项。
func (a *App) NativeToolRules() []config.NativeToolRule { return config.NativeToolRules() }

// ListModelCapabilityPresets returns the application-owned import catalog.
func (a *App) ListModelCapabilityPresets() ([]store.ModelCapabilityPreset, error) {
	return a.store.ListModelCapabilityPresets(a.ctx)
}

// CreateModelCapabilityPreset 新增预设，不覆盖相同模型 ID 的现有预设。
func (a *App) CreateModelCapabilityPreset(p store.ModelCapabilityPreset) error {
	return a.service.CreateModelCapabilityPreset(a.ctx, p)
}

// SyncModelCapabilityPresets 只从当前应用内置预设同步，不接收前端提交的数据。
func (a *App) SyncModelCapabilityPresets() (store.ModelCapabilityImportResult, error) {
	return a.store.SyncModelCapabilityPresets(a.ctx)
}

func (a *App) ImportModelCapabilityPresets(csvText string) (store.ModelCapabilityImportResult, error) {
	return a.service.ImportModelCapabilityPresets(a.ctx, csvText)
}

func (a *App) DownloadModelCapabilityTemplate() (fileops.DownloadContent, error) {
	return chat.PlanModelCapabilityTemplateDownload().Content()
}

// UpdateModelCapabilityPreset saves a local edit to an import preset.
func (a *App) UpdateModelCapabilityPreset(p store.ModelCapabilityPreset) error {
	return a.service.UpdateModelCapabilityPreset(a.ctx, p)
}

// DeleteModelCapabilityPresets 删除一条或多条导入预设，与供应商下的模型删除分开。
func (a *App) DeleteModelCapabilityPresets(modelIDs []string) error {
	return a.service.DeleteModelCapabilityPresets(a.ctx, modelIDs)
}

// CreateModel 手动新增一个模型。
//
// capabilities 决定请求怎么组装：声明了 image 的模型才会收到 base64 图片部分。
// maxOutputTokens 是该模型的单次回复输出预算，0 表示不指定、跟随供应商语义。
func (a *App) CreateModel(
	providerID, modelName, label string,
	contextWindow, maxOutputTokens int,
	capabilities []string,
) (store.Model, error) {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return store.Model{}, errors.New("app: model name is required")
	}
	if contextWindow <= 0 {
		contextWindow = config.DefaultContextTokens
	}
	if err := validateMaxOutputTokens(maxOutputTokens); err != nil {
		return store.Model{}, err
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = modelName
	}
	normalized, err := config.NormalizeCapabilities(capabilities)
	if err != nil {
		return store.Model{}, err
	}
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return store.Model{}, err
	}
	if err := chat.ValidateCLIModel(p.Protocol, modelName, maxOutputTokens, normalized); err != nil {
		return store.Model{}, err
	}
	tools := config.DeclaredNativeTools(normalized)
	if err := config.NativeToolsFor(p.Protocol, p.BaseURL).Validate(modelName, tools); err != nil {
		return store.Model{}, err
	}
	declarations, err := config.NativeToolMap("").WithProtocol(p.Protocol, tools)
	if err != nil {
		return store.Model{}, err
	}
	return a.store.CreateModel(a.ctx, store.Model{
		ID:              uuid.NewString(),
		ProviderID:      providerID,
		Name:            modelName,
		Label:           label,
		ContextWindow:   contextWindow,
		MaxOutputTokens: maxOutputTokens,
		Capabilities:    normalized,
		NativeTools:     declarations,
	})
}

// UpdateModel 调整模型的显示名、上下文窗口、输出预算、默认推理级别与输入能力。
//
// 可选档位由供应商协议和当前模型能力预设共同决定。
func (a *App) UpdateModel(
	modelID, label string,
	contextWindow, maxOutputTokens int,
	reasoning string,
	capabilities []string,
) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	if contextWindow <= 0 {
		contextWindow = config.DefaultContextTokens
	}
	if err := validateMaxOutputTokens(maxOutputTokens); err != nil {
		return err
	}
	normalized, err := config.NormalizeCapabilities(capabilities)
	if err != nil {
		return err
	}
	return service.UpdateModel(a.ctx, store.Model{
		ID:              modelID,
		Label:           strings.TrimSpace(label),
		ContextWindow:   contextWindow,
		MaxOutputTokens: maxOutputTokens,
		Reasoning:       strings.TrimSpace(reasoning),
		Capabilities:    normalized,
	})
}

// validateMaxOutputTokens 校验模型的输出预算。
//
// 0 是合法值，含义是「不指定」；负数无意义，必须显式拒绝而不是静默当成 0。
func validateMaxOutputTokens(value int) error {
	if value < 0 || value > config.MaxOutputTokensLimit {
		return fmt.Errorf("最大输出 tokens 必须在 0 到 %d 之间，0 表示不指定", config.MaxOutputTokensLimit)
	}
	return nil
}

// DeleteModel 删除模型。
func (a *App) DeleteModel(modelID string) error {
	return a.store.DeleteModel(a.ctx, modelID)
}

// DeleteModels 只接受同一供应商下明确勾选的一组模型 ID。
func (a *App) DeleteModels(providerID string, modelIDs []string) error {
	if strings.TrimSpace(providerID) == "" || len(modelIDs) == 0 {
		return errors.New("请选择供应商和要删除的模型")
	}
	seen := make(map[string]bool, len(modelIDs))
	for _, id := range modelIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return errors.New("模型 ID 不能为空或重复，请重新选择")
		}
		seen[id] = true
	}
	err := a.store.DeleteModels(a.ctx, providerID, modelIDs)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("部分模型已不存在或不属于该供应商，未删除任何模型，请刷新后重试")
	}
	return err
}

// --- 会话 ---

// CreateSession 新建会话。
//
// workDir 为空表示沿用当前默认值；非空则作为该会话的工作目录快照。
// 创建后该目录不可修改：工具历史里全是相对路径，中途换根会让上下文失效。
func (a *App) CreateSession(title, workDir string) (store.Session, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Session{}, err
	}
	return service.CreateSession(a.ctx, title, workDir)
}

// ListSessions 按更新时间倒序列出会话。
func (a *App) ListSessions() ([]store.Session, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.ListSessions(a.ctx)
}

// GetSession 返回会话设置。
func (a *App) GetSession(sessionID string) (store.Session, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Session{}, err
	}
	return service.GetSession(a.ctx, sessionID)
}

// ListMessages 列出会话的持久化消息。
func (a *App) ListMessages(sessionID string) ([]store.Message, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.ListMessages(a.ctx, sessionID)
}

// ListMessagePage 按用户提问分页，beforeSeq 为上一页首条消息的序号。
func (a *App) ListMessagePage(sessionID string, beforeSeq int64, turnLimit int) (store.MessagePage, error) {
	service, err := a.chatService()
	if err != nil {
		return store.MessagePage{}, err
	}
	return service.ListMessagesPage(a.ctx, sessionID, beforeSeq, turnLimit)
}

// RenameSession 重命名会话。
func (a *App) RenameSession(sessionID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("app: session title is required")
	}
	return a.store.UpdateTitle(a.ctx, sessionID, title)
}

// DeleteSession 删除会话及其消息。
func (a *App) DeleteSession(sessionID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.DeleteSession(a.ctx, sessionID)
}

// SetSessionModel 切换会话使用的供应商、模型与推理级别。
func (a *App) SetSessionModel(sessionID, providerID, modelID, reasoning string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionModel(a.ctx, sessionID, providerID, modelID, reasoning)
}

// SendMessage 发送一条用户消息。输出通过 agent:* 事件推送。
//
// files 为空表示纯文本消息；非空时每个文件的模态都必须被模型声明支持。
// 附件只落盘并记录元信息，正文不内联 base64。
func (a *App) SendMessage(sessionID, content, reasoning string, files []chat.Attachment) error {
	return a.SendTrackedMessage(sessionID, content, reasoning, "", files)
}

// SendTrackedMessage 发送一条消息，并带上前端生成的本地占位 id。
//
// 会话忙时（排队、引导插队）后端无法把参数里的占位 id 与回执一一对应，
// 只能原样透传；前端靠它把 agent:user 回执贴回正确的气泡。
func (a *App) SendTrackedMessage(sessionID, content, reasoning, localID string, files []chat.Attachment) error {
	return a.SendTrackedMessageWithOptions(sessionID, content, reasoning, localID, files, chat.TurnOptions{})
}

func (a *App) SendTrackedMessageWithOptions(sessionID, content, reasoning, localID string, files []chat.Attachment, opts chat.TurnOptions) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SendWithOptions(a.ctx, sessionID, content, reasoning, localID, files, opts)
}

// SendQueuedMessage 会话忙时排队或插队发送，而不是直接报错。
//
// steer 为真时等待当前工具结束后追加到本轮，不中断正在执行的工具。
func (a *App) SendQueuedMessage(
	sessionID, content, reasoning string,
	files []chat.Attachment,
	steer bool,
) error {
	return a.SendTrackedQueuedMessage(sessionID, content, reasoning, "", files, steer)
}

// SendTrackedQueuedMessage 排队/插队发送，并带上前端生成的本地占位 id。
func (a *App) SendTrackedQueuedMessage(
	sessionID, content, reasoning, localID string,
	files []chat.Attachment,
	steer bool,
) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SendTracked(a.ctx, sessionID, content, reasoning, localID, files, steer)
}

// SteerQueuedMessage 将等待项追加到当前回合，不切换本轮的搜索设置。
func (a *App) SteerQueuedMessage(sessionID, localID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SteerQueued(a.ctx, sessionID, localID)
}

// SteerQueuedMessageWithOptions 核对界面看到的执行，避免引导误投到下一轮。
func (a *App) SteerQueuedMessageWithOptions(sessionID, localID string, target events.SteeringTarget) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SteerQueuedWithOptions(a.ctx, sessionID, localID, target)
}

// MoveQueuedMessage 调整等待顺序，不中断执行中的回合。
func (a *App) MoveQueuedMessage(sessionID, localID string, direction int) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.MoveQueued(a.ctx, sessionID, localID, direction)
}

// CancelQueuedMessage 把一条排队中的消息撤单（尚未开始执行的那一条）。
func (a *App) CancelQueuedMessage(sessionID, localID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.CancelQueued(a.ctx, sessionID, localID)
}

// EditQueuedMessage 原地替换一条排队消息的正文与附件。
//
// files 是整组替换：用户删掉的附件不应因为「后端没收到删除信号」而复活。
func (a *App) EditQueuedMessage(
	sessionID, localID, content string,
	files []chat.Attachment,
) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.EditQueued(a.ctx, sessionID, localID, content, files)
}

// QueuedMessageDetail 返回一条排队消息的完整内容（含附件 base64）。
//
// 只在用户点「编辑」时调：列表快照不带图片数据，否则每次队列变化都要搬运几 MB。
func (a *App) QueuedMessageDetail(sessionID, localID string) (events.QueuedItem, error) {
	service, err := a.chatService()
	if err != nil {
		return events.QueuedItem{}, err
	}
	return service.QueuedDetail(sessionID, localID)
}

// SessionRunState 是会话真实的后台执行状态。
//
// 前端在切换会话时会把面板整体卸载重建，本地 running 会归 false；
// 重新挂载后必须能问到这里，否则会出现「界面空闲、后端仍在跑」。
type SessionRunState struct {
	Persistent     *events.PersistentReasoning `json:"persistent,omitempty"`
	ActiveUserSeq  int64                       `json:"activeUserSeq"`
	Preview        *events.Delta               `json:"preview,omitempty"`
	CodexTools     []events.Tool               `json:"codexTools,omitempty"`
	SteeringTarget *events.SteeringTarget      `json:"steeringTarget,omitempty"`
	Subagents      []events.Subagent           `json:"subagents,omitempty"`
	Searches       []events.Search             `json:"searches,omitempty"`
	Tasks          []events.TaskNotice         `json:"tasks,omitempty"`
	QueueRevision  uint64                      `json:"queueRevision"`
	Running        bool                        `json:"running"`
	// Pending 是排队中的消息条数。
	Pending int `json:"pending"`
	// Queued 是排队消息的快照，供界面渲染可展开的队列列表。
	Queued     []events.QueuedItem `json:"queued,omitempty"`
	Retries    []events.Retry      `json:"retries,omitempty"`
	Compacting *events.Compacting  `json:"compacting,omitempty"`
}

// SessionRunState 读取会话的执行与排队状态。
func (a *App) SessionRunState(sessionID string) (SessionRunState, error) {
	service, err := a.chatService()
	if err != nil {
		return SessionRunState{}, err
	}
	id := strings.TrimSpace(sessionID)
	snapshot, compacting, retries, searches := service.RunSnapshot(id)
	return SessionRunState{
		Persistent:     snapshot.Persistent,
		ActiveUserSeq:  snapshot.ActiveUserSeq,
		Preview:        snapshot.Preview,
		CodexTools:     snapshot.CodexTools,
		SteeringTarget: snapshot.SteeringTarget,
		Subagents:      service.SubagentRuns(id),
		Searches:       searches,
		Tasks:          snapshot.Tasks,
		QueueRevision:  snapshot.QueueRevision,
		Running:        snapshot.Running,
		Pending:        snapshot.Pending,
		Queued:         snapshot.Items,
		Retries:        retries,
		Compacting:     compacting,
	}, nil
}

// RenewPersistentReasoning 核对执行轮和旧截止点，立即刷新本轮的本地 24 小时预算。
func (a *App) RenewPersistentReasoning(sessionID string, runID uint64, deadline string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.RenewPersistentReasoning(strings.TrimSpace(sessionID), runID, deadline)
}

func (a *App) StopPersistentReasoning(sessionID string, runID uint64) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.StopPersistentReasoning(strings.TrimSpace(sessionID), runID)
}

// PendingInteractions 返回会话当前挂起中的审批与提问。
//
// 前端切换会话时面板整体重建，本地 state 归零；
// 没有这个查询入口就会出现「回合仍在阻塞，但审批/提问卡片消失了」。
func (a *App) PendingInteractions(sessionID string) (events.Interaction, error) {
	service, err := a.chatService()
	if err != nil {
		return events.Interaction{}, err
	}
	return service.SessionInteractions(a.ctx, strings.TrimSpace(sessionID))
}

// AttachmentPath 返回附件在磁盘上的绝对路径。
//
// 供界面上的「复制文件路径」与「在系统中打开」使用。
// 路径越界（绝对路径或带 ..）由 attachments 包报错，不在这里额外判断。
func (a *App) AttachmentPath(path string) (string, error) {
	service, err := a.chatService()
	if err != nil {
		return "", err
	}
	return service.AttachmentPath(path)
}

// RevealAttachment 在系统文件管理器中定位该附件。
//
// Wails 没有内置的「在目录中选中文件」，因此按平台用系统命令实现
// （见 reveal_*.go）。
func (a *App) RevealAttachment(path string) error {
	abs, err := a.AttachmentPath(path)
	if err != nil {
		return err
	}
	return revealInFileManager(abs)
}

// CopyAttachmentFile 只向桌面剪贴板写入已验证的附件原件，不接受工作区路径。
func (a *App) CopyAttachmentFile(path string) error {
	abs, err := a.AttachmentPath(path)
	if err != nil {
		return err
	}
	return clipboard.CopyFile(abs)
}

// ReadClipboardImage 在粘贴事件缺少图片文件时读取系统位图。
func (a *App) ReadClipboardImage() (string, error) {
	return clipboard.ImageURL()
}

// ReadAttachment 把图片附件读成 data URL，供消息气泡显示缩略图。
//
// 只有 MIME、大小与相对路径落库，二进制在数据目录里按需读回；
// 路径越界由 attachments 包拒绝，这里不再额外做沙箱判断。
func (a *App) ReadAttachment(path, mimeType string) (string, error) {
	service, err := a.chatService()
	if err != nil {
		return "", err
	}
	return service.ReadAttachment(store.Attachment{Path: path, MimeType: mimeType})
}

// StopMessage 取消会话中正在执行的回合。
func (a *App) StopMessage(sessionID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.Stop(sessionID)
}

// StopCodexTurn 仅接受仍在运行、且无法单独取消的原生卡片的整轮停止确认。
func (a *App) StopCodexTurn(sessionID, turnID, callID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.StopCodexTurn(sessionID, turnID, callID)
}

// CancelToolCall 单独取消本轮里的一次工具调用，回合本身继续跑。
//
// 与 StopMessage 的区别是“停一次”与“停下整轮”：
// 用户只想拦住那个卡住的命令（例如一条写得不对的 run_command），
// 不应该连模型后面要说的话一起丢掉。
func (a *App) CancelToolCall(sessionID, callID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.CancelTool(sessionID, callID)
}

// RegenerateMessage 丢弃上一轮输出并基于最后一条用户消息重跑。
func (a *App) RegenerateMessage(sessionID string) error {
	return a.RegenerateMessageWithOptions(sessionID, chat.TurnOptions{})
}

func (a *App) RegenerateMessageWithOptions(sessionID string, opts chat.TurnOptions) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.RegenerateWithOptions(a.ctx, sessionID, opts)
}

// SearchMessages 按关键词跨会话检索消息正文。
func (a *App) SearchMessages(keyword string, limit int) ([]store.MessageHit, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.SearchMessages(a.ctx, keyword, limit)
}

// DownloadSessionMarkdown returns the rendered Markdown through the browser download pipeline.
func (a *App) DownloadSessionMarkdown(sessionID string) (fileops.DownloadContent, error) {
	download, err := a.planSessionMarkdownDownload(sessionID)
	if err != nil {
		return fileops.DownloadContent{}, err
	}
	return download.Content()
}

func (a *App) planSessionMarkdownDownload(sessionID string) (fileops.Download, error) {
	service, err := a.chatService()
	if err != nil {
		return fileops.Download{}, err
	}
	return service.PlanMarkdownDownload(a.ctx, sessionID)
}

// SetMessageFeedback 记录用户对某条消息的评价（good / bad / 空串清除）。
func (a *App) SetMessageFeedback(messageID, feedback string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetMessageFeedback(a.ctx, messageID, feedback)
}

// DeleteMessage 删除一条消息及其配对的工具消息。
func (a *App) DeleteMessage(sessionID, messageID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.DeleteMessage(a.ctx, sessionID, messageID)
}

// BranchSession 把会话历史（可截到 untilSeq）复制为新会话并返回它。
func (a *App) BranchSession(sessionID string, untilSeq int64) (store.Session, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Session{}, err
	}
	return service.BranchSession(a.ctx, sessionID, untilSeq)
}

// CompactSession 手动压缩会话历史，返回新的摘要边界与摘要字符数。
//
// 与自动压缩共用同一套摘要模型与落库路径，区别只在触发时机：
// 用户明确要求时立即执行，不等 token 阀值。
func (a *App) CompactSession(sessionID string) (chat.CompactResult, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.CompactResult{}, err
	}
	return service.Compact(a.ctx, sessionID)
}

// ClearSessionMessages 清空会话的聊天记录与摘要，保留标题与模型设置。
func (a *App) ClearSessionMessages(sessionID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.ClearMessages(a.ctx, sessionID)
}

// SetSessionCompactionModel 设置压缩摘要专用的供应商与模型。
//
// 两者传空表示跟随会话当前模型，这是新建会话的默认值。
func (a *App) SetSessionCompactionModel(sessionID, providerID, modelID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionCompactionModel(a.ctx, sessionID, providerID, modelID)
}

// SetSessionCompactionSync 设置会话的摘要请求模式。
func (a *App) SetSessionCompactionSync(sessionID string, synchronous bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionCompactionSync(a.ctx, strings.TrimSpace(sessionID), synchronous)
}

// ResolveAsk 把用户对带选项提问的回答回传给挂起的工具。
func (a *App) ResolveAsk(requestID, answer string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.ResolveAsk(a.ctx, requestID, answer)
}

// --- 会话提示词 ---

func (a *App) ListPrompts(keyword string, page, size int) (store.PromptPage, error) {
	service, err := a.chatService()
	if err != nil {
		return store.PromptPage{}, err
	}
	return service.ListPrompts(a.ctx, keyword, page, size)
}

func (a *App) ListPromptPreviews(keyword string, page, size int) (chat.PromptPreviewPage, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.PromptPreviewPage{}, err
	}
	return service.ListPromptPreviews(a.ctx, keyword, page, size)
}

func (a *App) GetPrompt(id string) (store.Prompt, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Prompt{}, err
	}
	return service.GetPrompt(a.ctx, id)
}

func (a *App) PromptOptions() ([]store.PromptOption, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.PromptOptions(a.ctx)
}

func (a *App) SavePrompt(item store.Prompt) (store.Prompt, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Prompt{}, err
	}
	return service.SavePrompt(a.ctx, item)
}

func (a *App) DeletePrompts(ids []string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.DeletePrompts(a.ctx, ids)
}

func (a *App) SetSessionPrompt(sessionID, promptID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionPrompt(a.ctx, sessionID, promptID)
}

func (a *App) ImportPrompts(text string) (int, error) {
	service, err := a.chatService()
	if err != nil {
		return 0, err
	}
	return service.ImportPrompts(a.ctx, text)
}

func (a *App) ExportPrompts(ids []string) (fileops.DownloadContent, error) {
	download, err := a.planPromptDownload(ids)
	if err != nil {
		return fileops.DownloadContent{}, err
	}
	return download.Content()
}

func (a *App) planPromptDownload(ids []string) (fileops.Download, error) {
	service, err := a.chatService()
	if err != nil {
		return fileops.Download{}, err
	}
	return service.PlanPromptDownload(a.ctx, ids)
}

// --- 子代理与后台命令 ---

// ListSubAgents 返回全部子代理定义。
func (a *App) ListSubAgents() ([]store.SubAgent, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.ListSubAgents(a.ctx)
}

// SaveSubAgent 新建或更新一条子代理定义。
func (a *App) SaveSubAgent(item store.SubAgent) (store.SubAgent, error) {
	service, err := a.chatService()
	if err != nil {
		return store.SubAgent{}, err
	}
	return service.SaveSubAgent(a.ctx, item)
}

// DeleteSubAgent 删除子代理定义及其会话关联。
func (a *App) DeleteSubAgent(id string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.DeleteSubAgent(a.ctx, id)
}

// SessionSubAgents 返回会话可用的全部子代理与已启用集合。
func (a *App) SessionSubAgents(sessionID string) (chat.SessionSubAgentView, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.SessionSubAgentView{}, err
	}
	agents, enabled, err := service.SessionSubAgents(a.ctx, sessionID)
	if err != nil {
		return chat.SessionSubAgentView{}, err
	}
	return chat.SessionSubAgentView{Agents: agents, Enabled: enabled}, nil
}

// SetSessionSubAgents 整体替换会话启用的子代理集合。
func (a *App) SetSessionSubAgents(sessionID string, ids []string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionSubAgents(a.ctx, sessionID, ids)
}

func (a *App) StartSubagentDebug(sessionID string, req chat.SubagentDebugRequest) (events.Subagent, error) {
	service, err := a.chatService()
	if err != nil {
		return events.Subagent{}, err
	}
	return service.StartSubagentDebug(a.ctx, sessionID, req)
}

func (a *App) SubagentDebugRuns(sessionID string) ([]events.Subagent, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.SubagentDebugRuns(a.ctx, sessionID)
}

func (a *App) StopSubagentDebug(sessionID, id string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.StopSubagentDebug(a.ctx, sessionID, id)
}

func (a *App) DeleteSubagentDebugRuns(sessionID, agentID string, ids []string) ([]events.Subagent, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.DeleteSubagentDebugRuns(a.ctx, sessionID, agentID, ids)
}

// BackgroundTasks 返回会话工作目录下的后台命令任务。
func (a *App) BackgroundTasks(sessionID string) ([]chat.BackgroundTaskView, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.BackgroundTasks(a.ctx, sessionID)
}

// StopSubagentTask 取消本会话中一项已转入后台的子代理任务。
func (a *App) StopSubagentTask(sessionID, taskID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.StopSubagentTask(a.ctx, sessionID, taskID)
}

// StopBackgroundTask 终止一条后台命令。
func (a *App) StopBackgroundTask(sessionID, taskID string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.StopBackgroundTask(a.ctx, sessionID, taskID)
}

// ReasoningLevels 返回 OpenAI 兼容协议下的可用推理级别。
func (a *App) ReasoningLevels() []string {
	return config.ReasoningLevels()
}

// Protocols 返回可选协议。
func (a *App) Protocols() []string {
	return config.Protocols()
}

// ProtocolReasoningLevels 返回设置页展示的协议档位全集。
// 具体模型的选择器使用 ProviderModelView.ReasoningLevels，不直接使用协议全集。
func (a *App) ProtocolReasoningLevels() map[string][]string {
	return config.ProtocolReasoningLevels()
}

// ReasoningLevelsForProtocol 返回某个协议可用的推理级别。
func (a *App) ReasoningLevelsForProtocol(protocol string) ([]string, error) {
	if !config.IsValidProtocol(protocol) {
		return nil, fmt.Errorf("app: 不支持的协议%q", protocol)
	}
	return config.ReasoningLevelsFor(protocol), nil
}

// ApprovalModes 返回可选的审批模式。
func (a *App) ApprovalModes() []string {
	return config.ApprovalModes()
}

// SetSessionWebSearch 保存当前会话的联网搜索开关。
func (a *App) SetSessionWebSearch(sessionID string, enabled bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionWebSearch(a.ctx, strings.TrimSpace(sessionID), enabled)
}

func (a *App) SetSessionNativeTools(sessionID string, tools config.NativeTools) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionNativeTools(a.ctx, strings.TrimSpace(sessionID), tools)
}

// SetCodexSandbox 保存当前会话对指定 Codex CLI 供应商的沙箱选择。
func (a *App) SetCodexSandbox(sessionID, providerID string, enabled bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetCodexSandbox(a.ctx, strings.TrimSpace(sessionID), strings.TrimSpace(providerID), enabled)
}

// SetSessionApproval 切换会话的审批模式。
func (a *App) SetSessionApproval(sessionID, approval string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionApproval(a.ctx, sessionID, approval)
}

// ResolveApproval 回应一次工具调用审批请求。
func (a *App) ResolveApproval(requestID string, approved, alwaysAllow bool, reason string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.ResolveApproval(a.ctx, requestID, approved, alwaysAllow, reason)
}

// SetSessionPinned 设置会话是否置顶。
func (a *App) SetSessionPinned(sessionID string, pinned bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionPinned(a.ctx, sessionID, pinned)
}

// SetSessionArchived 设置会话是否归档。
func (a *App) SetSessionArchived(sessionID string, archived bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetSessionArchived(a.ctx, sessionID, archived)
}

// ListApprovals 返回审批审计记录。sessionID 为空表示跨会话读取，limit <= 0 不限条数。
func (a *App) ListApprovals(sessionID string, limit int) ([]store.ApprovalRecord, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.ListApprovals(a.ctx, sessionID, limit)
}

// SessionUsage 返回会话累计 token 用量。
func (a *App) SessionUsage(sessionID string) (store.SessionUsage, error) {
	service, err := a.chatService()
	if err != nil {
		return store.SessionUsage{}, err
	}
	return service.Usage(a.ctx, sessionID)
}

// UsageTotals 返回全部会话累计 token 用量。
func (a *App) UsageTotals() (store.SessionUsage, error) {
	service, err := a.chatService()
	if err != nil {
		return store.SessionUsage{}, err
	}
	return service.UsageTotalsAll(a.ctx)
}

// UsageBySession 返回各会话的用量明细，按总量倒序。
func (a *App) UsageBySession(limit int) ([]store.SessionUsageRow, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.UsageBySession(a.ctx, limit)
}

// WorkDir 返回默认工作目录，供界面展示与新建会话时参考。
//
// 这是「新建会话的默认值」，不代表已有关话的实际目录：
// 会话目录在创建时已快照，要用 RuntimeInfo(sessionID) 查询。
func (a *App) WorkDir() string {
	service, err := a.chatService()
	if err != nil {
		return a.cfg.WorkDir
	}
	info, err := service.RuntimeInfo(a.ctx, "")
	if err != nil {
		return a.cfg.WorkDir
	}
	return info.WorkDir
}

// StartTerminal starts an interactive shell from the global default work directory.
func (a *App) StartTerminal() (terminal.Snapshot, error) {
	settings, err := a.store.LoadSettings(a.ctx)
	if err != nil {
		return terminal.Snapshot{}, err
	}
	a.terminalMu.Lock()
	if a.terminals == nil {
		a.terminals = terminal.NewManager()
	}
	manager := a.terminals
	a.terminalMu.Unlock()
	return manager.Start(settings.CommandShell, a.WorkDir())
}

// WriteTerminal sends input to an interactive shell.
func (a *App) WriteTerminal(id, input string) error {
	manager, err := a.terminalManager()
	if err != nil {
		return err
	}
	return manager.Write(id, input)
}

// ResizeTerminal updates the interactive terminal dimensions.
func (a *App) ResizeTerminal(id string, cols, rows int) error {
	manager, err := a.terminalManager()
	if err != nil {
		return err
	}
	return manager.Resize(id, cols, rows)
}

// PollTerminal reads newly emitted PTY output, waiting briefly when the shell is idle.
func (a *App) PollTerminal(id string, offset int64) (terminal.Snapshot, error) {
	manager, err := a.terminalManager()
	if err != nil {
		return terminal.Snapshot{}, err
	}
	return manager.PollWait(id, offset, 500*time.Millisecond)
}

// StopTerminal closes one interactive shell.
func (a *App) StopTerminal(id string) error {
	manager, err := a.terminalManager()
	if err != nil {
		return err
	}
	return manager.Stop(id)
}

func (a *App) terminalManager() (*terminal.Manager, error) {
	a.terminalMu.Lock()
	defer a.terminalMu.Unlock()
	if a.terminals == nil {
		return nil, errors.New("没有运行中的终端")
	}
	return a.terminals, nil
}

// GetSettings 返回全局偏好。
func (a *App) GetSettings() (store.Settings, error) {
	service, err := a.chatService()
	if err != nil {
		return store.Settings{}, err
	}
	return service.Settings(a.ctx)
}

// SaveSettings 保存全局偏好。
//
// 工作目录在此语义上降为「新建会话的默认值」，已有关话的目录不受影响。
func (a *App) SaveSettings(in store.Settings) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SaveSettings(a.ctx, in)
}

// GetDefaultSessionModel 返回新建普通会话的模型偏好。
func (a *App) GetDefaultSessionModel() (store.DefaultSessionModel, error) {
	service, err := a.chatService()
	if err != nil {
		return store.DefaultSessionModel{}, err
	}
	return service.DefaultSessionModel(a.ctx)
}

// SaveDefaultSessionModel 保存模型和推理级别，不修改已有会话。
func (a *App) SaveDefaultSessionModel(in store.DefaultSessionModel) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SaveDefaultSessionModel(a.ctx, in)
}

func (a *App) SaveDefaultPolishModel(id string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SaveDefaultPolishModel(a.ctx, id)
}
func (a *App) SaveSessionPreferences(id string, p store.SessionPreferences) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SaveSessionPreferences(a.ctx, id, p)
}
func (a *App) BrowseRuleFiles(path string) (tools.DirectoryFiles, error) {
	return tools.BrowseDirectoryFiles(path, "*")
}
func (a *App) ContextBreakdown(id string) (store.ContextBreakdown, error) {
	s, err := a.chatService()
	if err != nil {
		return store.ContextBreakdown{}, err
	}
	return s.ContextBreakdown(a.ctx, id)
}
func (a *App) SystemPromptPreview(id string) (chat.SystemPromptView, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.SystemPromptView{}, err
	}
	return s.SystemPromptPreview(a.ctx, id)
}
func (a *App) ComposerDraft(id string) (chat.ComposerDraft, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.ComposerDraft{}, err
	}
	return s.ComposerDraft(a.ctx, id)
}
func (a *App) SaveComposerDraft(id string, d chat.DraftChange) (string, error) {
	s, err := a.chatService()
	if err != nil {
		return "", err
	}
	return s.SaveComposerDraft(a.ctx, id, d)
}
func (a *App) PolishDraft(id string, in chat.PolishRequest) ([]string, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return s.PolishDraft(a.ctx, id, in)
}

func (a *App) ControlPolishModel() (string, error) {
	s, err := a.chatService()
	if err != nil {
		return "", err
	}
	return s.DefaultPolishModel(a.ctx)
}

func (a *App) PolishControlDraft(in chat.PolishRequest) ([]string, error) {
	return a.polishControlDraft(a.ctx, in)
}

func (a *App) polishControlDraft(ctx context.Context, in chat.PolishRequest) ([]string, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return s.PolishControlDraft(ctx, in)
}

func (a *App) ControlChat(in chat.ControlRequest) (chat.ControlReply, error) {
	if in.Personal {
		s, err := a.chatService()
		if err != nil {
			return chat.ControlReply{}, err
		}
		return controlResponse(s.DesktopControl(a.ctx, in))
	}
	return a.controlChat(a.ctx, in)
}

func (a *App) controlChat(ctx context.Context, in chat.ControlRequest) (chat.ControlReply, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.ControlReply{}, err
	}
	reply, err := s.ControlChat(ctx, in)
	if ctx.Err() != nil {
		return chat.ControlReply{}, ctx.Err()
	}
	return controlResponse(reply, err)
}

// Web/Wails 在返回 error 时会丢弃结果。已产生过程的失败以显式失败字段交付。
func controlResponse(reply chat.ControlReply, err error) (chat.ControlReply, error) {
	if err != nil && (reply.Progress != nil || reply.BashRevoked) {
		reply.Failure = err.Error()
		return reply, nil
	}
	return reply, err
}

func (a *App) ControlProgress(id string, after int) (*chat.ControlProgress, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return s.ControlProgress(id, after), nil
}

func (a *App) ResolveControlAsk(progressID, requestID, answer string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.ResolveControlAsk(a.ctx, progressID, requestID, answer)
}

func (a *App) StopControlReasoning(runID string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.StopControlReasoning(runID)
}

func (a *App) ControlStatus() (chat.ControlSnapshot, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.ControlSnapshot{}, err
	}
	return s.ControlStatus(a.ctx)
}

func (a *App) RequestControlCommand(sessionID, command string) (bool, error) {
	s, err := a.chatService()
	if err != nil {
		return false, err
	}
	return s.RequestControlCommand(a.ctx, sessionID, command)
}

// ShellCatalog 返回当前平台可用的命令 shell 目录。
//
// 设置页据此渲染下拉：不可用项置灰并给出原因，配置项失效时
// Fallback 为真，界面必须提示「已回落到某个 shell」。
func (a *App) ShellCatalog() (shell.Catalog, error) {
	service, err := a.chatService()
	if err != nil {
		return shell.Catalog{}, err
	}
	return service.ShellCatalog(a.ctx)
}

// RuntimeInfo 返回当前生效的运行期参数（工作目录、AGENTS.md 注入、压缩阈值）。
func (a *App) RuntimeInfo(sessionID string) (chat.RuntimeInfo, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.RuntimeInfo{}, err
	}
	return service.RuntimeInfo(a.ctx, sessionID)
}

// BrowseDir 列出工作区内目录内容，供「工作区」页只读浏览。
//
// 根目录取自会话自身的 work_dir：工作区页展示的必须是与当前对话同一个目录，
// 否则用户看到的是另一份文件树。path 为空表示该会话的工作区根。
func (a *App) BrowseDir(sessionID, path string) (tools.DirListing, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.DirListing{}, err
	}
	return browser.List(path)
}

// CreateWorkspaceFile creates an empty file inside a session's workspace.
func (a *App) CreateWorkspaceFile(sessionID, parentPath, name string) (string, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return "", err
	}
	return browser.CreateFile(parentPath, name)
}

// CreateWorkspaceDirectory creates a directory inside a session's workspace.
func (a *App) CreateWorkspaceDirectory(sessionID, parentPath, name string) (string, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return "", err
	}
	return browser.CreateDirectory(parentPath, name)
}

// DeleteWorkspace removes workspace entries after explicit UI confirmation.
func (a *App) DeleteWorkspace(sessionID string, paths []string) error {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return err
	}
	return browser.Delete(paths)
}

func (a *App) RenameWorkspace(sessionID, path, name string) error {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return err
	}
	return browser.Rename(path, name)
}

func (a *App) MoveWorkspace(sessionID string, paths []string, destination string) error {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return err
	}
	return browser.Move(paths, destination)
}

func (a *App) DownloadWorkspace(sessionID, path string) (tools.DownloadContent, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.DownloadContent{}, err
	}
	return browser.Download(path)
}

// DownloadPreviewWorkspace downloads a file referenced by a read-only preview, even outside the workspace.
func (a *App) DownloadPreviewWorkspace(sessionID, path string) (tools.DownloadContent, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.DownloadContent{}, err
	}
	return browser.DownloadPreview(path)
}

// WorkspacePathInfo checks whether a Markdown reference resolves to an existing file or directory.
func (a *App) WorkspacePathInfo(sessionID, path string) (tools.PreviewPathInfo, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.PreviewPathInfo{}, err
	}
	return browser.InspectPreviewPath(path)
}

// RevealWorkspace opens a referenced file's containing directory, or opens a referenced directory itself.
func (a *App) RevealWorkspace(sessionID, path string) error {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return err
	}
	abs, isDir, err := browser.ResolveAccessiblePreviewPath(path)
	if err != nil {
		return err
	}
	return openPathInFileManager(abs, isDir)
}

// RevealWorkspaceEntry 仅供桌面版工作区右键菜单使用，目录也在父目录中定位。
func (a *App) RevealWorkspaceEntry(sessionID, path string) error {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return err
	}
	abs, err := browser.ResolveWorkspaceEntry(path)
	if err != nil {
		return err
	}
	return revealInFileManager(abs)
}

// WorkspaceFilePaths 为 @ 补全提供会话工作区的相对文件路径，不读取文件正文。
func (a *App) WorkspaceFilePaths(sessionID string) (tools.FilePaths, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.FilePaths{}, err
	}
	return browser.FilePaths(a.ctx)
}

// ReadWorkspaceFile 读取工作区内的文本文件，超过上限会截断。
func (a *App) ReadWorkspaceFile(sessionID, path string) (tools.FileContent, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.FileContent{}, err
	}
	return browser.Read(path)
}

// SaveWorkspaceText saves text only within the specified session's workspace.
func (a *App) SaveWorkspaceText(sessionID, path, content, expectedRevision string) (string, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return "", err
	}
	return browser.WriteText(path, content, expectedRevision)
}

// ReadWorkspaceBinary 读取工作区内的文件并编码成 data URL，供界面预览。
//
// 与 ReadWorkspaceFile 的分工：后者只返回文本、遇到二进制就置 binary，
// 预览图片/视频/音频必须拿到原始字节。两者共用同一个工作区边界，
// 因此这里不会成为「从界面读宿主任意文件」的通道。
func (a *App) ReadWorkspaceBinary(sessionID, path string) (tools.BinaryContent, error) {
	browser, err := a.browserFor(sessionID)
	if err != nil {
		return tools.BinaryContent{}, err
	}
	return browser.ReadBinary(path)
}

// BrowseDirectories 列出任意路径下的子目录，供目录选择器使用。
//
// 不受工作区沙箱限制：用户要选的正是一个尚未成为工作区的目录。
// 它只返回目录名与路径，不读取文件内容。
func (a *App) BrowseDirectories(path string) (tools.DirTree, error) {
	return tools.BrowseDirectories(path)
}

// DesktopDirectory 只解析宿主用户的桌面路径，目录和文件列表仍通过各自的浏览接口读取。
func (a *App) DesktopDirectory() (string, error) {
	return tools.DesktopDirectory()
}

// CreateDirectory 在指定父目录下新建子目录，返回新目录的绝对路径。
//
// 与 BrowseDirectories 一样不受工作区沙箱限制：用户正在挑的是一个
// 尚未成为工作区的目录。
func (a *App) CreateDirectory(parentPath, name string) (string, error) {
	return tools.CreateDirectory(parentPath, name)
}

// PickDirectory 调起系统原生目录选择框。
//
// 取消时返回空串且不报错：取消是用户的正常操作，不是失败。
func (a *App) PickDirectory() (string, error) {
	path, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择目录",
	})
	if err != nil {
		return "", fmt.Errorf("打开目录选择框失败: %w", err)
	}
	return path, nil
}

// browserFor 按会话的工作目录临时构造只读浏览器。
//
// 不再缓存单个 browser 字段：缓存会让「当前会话」这个概念泄漏到全局状态里，
// 切会话后忘了重建就会静默读写到上一个会话的目录。
func (a *App) browserFor(sessionID string) (*tools.Browser, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	info, err := service.RuntimeInfo(a.ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if info.WorkDir == "" {
		return nil, errors.New("会话没有工作目录，无法浏览文件")
	}
	return tools.NewBrowser(info.WorkDir), nil
}

// SessionTodos 返回会话当前的待办清单。
//
// 界面打开会话时回填当前待办；重启后由会话快照恢复。
func (a *App) SessionTodos(sessionID string) ([]events.TodoItem, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	items, err := service.SessionTodos(a.ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]events.TodoItem, 0, len(items))
	for _, item := range items {
		out = append(out, events.TodoItem{
			ID:         item.ID,
			Content:    item.Content,
			ActiveForm: item.ActiveForm,
			Status:     item.Status,
		})
	}
	return out, nil
}

// chatService 返回已装配的对话服务。
func (a *App) chatService() (*chat.Service, error) {
	if a.service == nil {
		return nil, errors.New("app: chat service is not attached")
	}
	return a.service, nil
}

// --- MCP 与 Skills ---
//
// 定位参数统一是工作目录，不是会话：项目级配置属于目录，
// 侧栏按目录进入时没有「当前会话」。未指定目录时回落到默认目录，
// 与 effectiveWorkDir 的回落链保持一致。

// resolveProjectDir 把前端传来的项目目录解析成实际使用值。
//
// 只在**项目作用域**调用：全局配置写在数据目录下，与工作目录无关。
// 曾无条件解析，导致全局页也会去读默认目录的 .lathe/mcp.json，
// 把某个项目的配置错误显示到全局页上。
func (a *App) resolveProjectDir(workDir string) (string, error) {
	trimmed := strings.TrimSpace(workDir)
	if trimmed != "" {
		return trimmed, nil
	}
	service, err := a.chatService()
	if err != nil {
		return "", err
	}
	info, err := service.RuntimeInfo(a.ctx, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(info.WorkDir) == "" {
		return "", errors.New("尚未确定工作目录：先在设置里指定默认目录，或从侧栏的项目分组进入")
	}
	return info.WorkDir, nil
}

// SetExtensionPreference 设置独立工具开关或本项目对全局资源的偏好。
func (a *App) SetExtensionPreference(workDir string, change chat.ExtensionChange) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.SetExtensionPreference(a.ctx, strings.TrimSpace(workDir), change)
}

// ResetProjectOverrides 仅恢复所选项目中对应分区的全局继承。
func (a *App) ResetProjectOverrides(workDir, section string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	return service.ResetProjectOverrides(a.ctx, strings.TrimSpace(workDir), section)
}

// MCPStatus 返回某个工作目录下的 MCP 服务器、工具与故障。
//
// workDir 为空表示只看全局配置（不读任何项目的 .lathe 目录）。
//
// retry 为 true 时清掉失败缓存重新探测，供界面的「重新连接」按钮使用。
func (a *App) MCPStatus(workDir string, retry bool) (chat.MCPStatus, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.MCPStatus{}, err
	}
	return service.MCPStatus(a.ctx, strings.TrimSpace(workDir), retry)
}

// DebugMCPTool 保留当前项目目录，继承的全局工具也要遵守该项目的开关。
func (a *App) DebugMCPTool(workDir string, req chat.MCPDebugRequest) (chat.MCPDebugResult, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.MCPDebugResult{}, err
	}
	return service.DebugMCPTool(a.ctx, strings.TrimSpace(workDir), req)
}

// SaveMCPServer 写入或更新一台 MCP 服务器。
//
// env 与 headers 为 nil 表示保持原值：界面不回传凭据，
// 不应因为「这次没填」就把上次填的密钥抹掉。
// scopeDir 返回目标作用域对应的工作目录：只有项目作用域需要它。
//
// 全局配置写在数据目录下，与项目无关；若对全局写操作也去解析目录，
// 在没配默认目录时会因为一个不相关的原因失败。
func (a *App) scopeDir(workDir, scope string) (string, error) {
	if mcps.Scope(strings.TrimSpace(scope)) == mcps.ScopeGlobal {
		return "", nil
	}
	return a.resolveProjectDir(workDir)
}

func (a *App) SaveMCPServer(
	workDir, scope, name, transport, command string,
	args []string,
	url string,
	env map[string]string,
	headers map[string]string,
) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.SaveMCPServer(a.ctx, dir, mcps.ServerConfig{
		Name:      name,
		Transport: transport,
		Command:   command,
		Args:      args,
		URL:       url,
		Env:       env,
		Headers:   headers,
	}, scope)
}

// SetMCPServerEnabled 启用或停用一台 MCP 服务器，不删除配置。
func (a *App) SetMCPServerEnabled(workDir, scope, name string, enabled bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.SetMCPServerEnabled(dir, strings.TrimSpace(scope), name, enabled)
}

// DeleteMCPServer 删除某台 MCP 服务器。
func (a *App) DeleteMCPServer(workDir, scope, name string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.DeleteMCPServer(a.ctx, dir, name, scope)
}

// SkillStatus 返回某个工作目录下的技能包清单。
func (a *App) SkillStatus(workDir string) (chat.SkillStatus, error) {
	service, err := a.chatService()
	if err != nil {
		return chat.SkillStatus{}, err
	}
	return service.SkillStatus(a.ctx, strings.TrimSpace(workDir))
}

// SaveSkill 写入或更新一个技能包。
func (a *App) SaveSkill(workDir, scope, name, description, body string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.SaveSkill(a.ctx, dir, scope, name, description, body)
}

// CreateSkillPackage creates a directory with one raw SKILL.md entry.
func (a *App) CreateSkillPackage(workDir, scope, directory, content string) error {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return err
	}
	return pkg.Create(content)
}

func (a *App) ListSkillFiles(workDir, scope, directory string) ([]skills.PackageEntry, error) {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return nil, err
	}
	return pkg.List()
}

func (a *App) ReadSkillFile(workDir, scope, directory, path string) (skills.PackageText, error) {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return skills.PackageText{}, err
	}
	return pkg.Read(path)
}

func (a *App) SaveSkillFile(workDir, scope, directory, path, content, revision string) (string, error) {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return "", err
	}
	return pkg.Save(path, content, revision)
}

func (a *App) CreateSkillEntry(workDir, scope, directory, path string, folder bool) error {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return err
	}
	return pkg.CreateEntry(path, folder)
}

func (a *App) DeleteSkillEntry(workDir, scope, directory, path string) error {
	pkg, err := a.skillPackage(workDir, scope, directory)
	if err != nil {
		return err
	}
	return pkg.RemoveEntry(path)
}

func (a *App) skillPackage(workDir, scope, directory string) (skills.PackageFiles, error) {
	service, err := a.chatService()
	if err != nil {
		return skills.PackageFiles{}, err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return skills.PackageFiles{}, err
	}
	return service.SkillPackage(dir, scope, directory), nil
}

// SetSkillEnabled 启用或停用一个技能，不修改技能正文。
func (a *App) SetSkillEnabled(workDir, scope, name string, enabled bool) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.SetSkillEnabled(dir, scope, name, enabled)
}

// DeleteSkill 删除一个技能包。
func (a *App) DeleteSkill(workDir, scope, name string) error {
	service, err := a.chatService()
	if err != nil {
		return err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return err
	}
	return service.DeleteSkill(a.ctx, dir, scope, name)
}

// ImportSkills 把来源目录下的一整批技能复制进指定作用域。
func (a *App) ImportSkills(workDir, scope, sourceDir string) ([]chat.SkillImportResult, error) {
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	dir, err := a.scopeDir(workDir, scope)
	if err != nil {
		return nil, err
	}
	return service.ImportSkills(a.ctx, dir, scope, sourceDir)
}

// maskKey 生成凭据的展示用摘要，绝不返回完整明文。
func maskKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if len(key) <= 8 {
		return "••••"
	}
	return key[:4] + "••••" + key[len(key)-4:]
}
