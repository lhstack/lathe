package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/store"
	"lathe/internal/subagent"
	"lathe/internal/tools"
)

// 子代理相关工具的默认等待上限。
const (
	defaultSubAgentWait = 60 * time.Second
	maxSubAgentWait     = 300 * time.Second
)

// subAgentTools 构造子代理的 list / run 工具。
//
// 启动相关工具的分工：
//   - list_subagents 只列本会话启用的子代理（界面上勾选的那些），
//     不让模型看到根本没启用的定义，避免它去调用一个用户明确没开的代理；
//   - run_subagent 支持前台与后台两种模式，后台模式立即返回任务 id，
//     与 run_command_background 的语义一致：不阻塞主会话。
func (s *Service) subAgentTools(ctx context.Context, target taskTarget, workDir, shellID string, settings store.Settings) []agent.Tool {
	defs, err := s.enabledSubAgents(ctx, target.sessionID)
	if err != nil {
		// 列表读不出来不能静默当成「没有子代理」：那样模型会以为用户没配，
		// 而实际上只是读取失败。
		s.emitError(target.sessionID, err)
		return nil
	}
	if len(defs) == 0 {
		return nil
	}

	return []agent.Tool{
		{
			Name:        "list_subagents",
			Description: "列出当前会话启用的子代理及其用途。需要专门的分工（例如独立调研、代码审查）时先用它确认可用代理。",
			Policy:      agent.PolicyRead,
			Params:      mustSchema(`{"type":"object","properties":{}}`),
			Run: func(_ context.Context, _ string) (string, error) {
				var b strings.Builder
				for _, def := range defs {
					access := "只读"
					if def.AllowBash {
						access = "可执行 bash，遵循会话审批模式"
					}
					fmt.Fprintf(&b, "- %s（%s）：%s\n", def.Name, access, def.Description)
				}
				return b.String(), nil
			},
		},
		{
			Name: "run_subagent",
			Description: "把一个任务交给子代理执行并取回结论。子代理有自己独立的模型与系统提示词，" +
				"不共享主会话历史；background 为真时立即返回任务 id。后台任务完成、失败或用户手动取消后会通知本会话，无需轮询或等待。",
			Policy: agent.PolicyRead,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"name": {"type": "string", "description": "子代理名称，取自 list_subagents"},
					"prompt": {"type": "string", "description": "交给子代理的完整任务描述"},
					"background": {"type": "boolean", "description": "为真则后台运行、立即返回任务 id"},
					"wait_seconds": {"type": "integer", "description": "前台等待秒数，默认 60、最多 300，超时自动转后台"}
				},
				"required": ["name", "prompt"]
			}`),
			Run: func(runCtx context.Context, arguments string) (string, error) {
				var in struct {
					Name        string `json:"name"`
					Prompt      string `json:"prompt"`
					Background  bool   `json:"background"`
					WaitSeconds int    `json:"wait_seconds"`
				}
				if err := decodeToolArgs(arguments, &in); err != nil {
					return "", err
				}
				def, err := findSubAgent(defs, in.Name)
				if err != nil {
					return "", err
				}
				prompt := strings.TrimSpace(in.Prompt)
				if prompt == "" {
					return "", fmt.Errorf("交给子代理的任务描述不能为空")
				}
				// 工具表按主模型请求固定，但系统提示词在子代理真正启动时读取，
				// 避免用户刚保存的提示词被本轮创建工具时的旧快照覆盖。
				runDef := def
				current, err := s.store.GetSubAgent(runCtx, runDef.ID)
				if err != nil {
					return "", fmt.Errorf("读取子代理%s设置失败：%w", quoteValue(runDef.Name), err)
				}
				runDef.Instruction = current.Instruction

				run := func(runnerCtx context.Context, progress *subagent.Progress) (string, error) {
					return s.runSubAgent(runnerCtx, runDef, workDir, shellID, prompt, settings, progress)
				}
				progress, result := s.subagents.Start(runCtx, subagent.Request{
					SessionID: target.sessionID, OriginID: target.originID, AgentName: def.Name, Prompt: prompt,
				}, run, s.emitSubagent)
				if s.closed.Load() || s.sessionHeld(target.sessionID) {
					if err := s.subagents.Stop(progress.ID()); err != nil {
						return "", fmt.Errorf("停止子代理失败：%w", err)
					}
					return "", context.Canceled
				}
				if !in.Background {
					wait := defaultSubAgentWait
					if in.WaitSeconds > 0 {
						wait = time.Duration(min(in.WaitSeconds, int(maxSubAgentWait/time.Second))) * time.Second
					}
					timer := time.NewTimer(wait)
					defer timer.Stop()
					select {
					case done := <-result:
						return formatSubAgentTask(done), nil
					case <-timer.C:
					case <-runCtx.Done():
					}
				}
				if agent.FinishToolCall(runCtx) {
					// 子代理脱离了父 context，必须显式停止。终态通道有缓冲，不订阅即不发通知。
					_ = s.subagents.Stop(progress.ID())
					return "", runCtx.Err()
				}
				// 显式后台、前台等待超时或父轮停止，都只由这个接收者投递一次。
				progress.Show()
				go func() { target.subagent(<-result) }()
				return fmt.Sprintf("子代理%s已在后台运行，任务 id：%s\n完成、失败或用户手动取消后会自动通知本会话。可以继续其他工作或结束本轮，不要轮询。",
					quoteValue(def.Name), progress.ID()), nil
			},
		},
		{
			Name:        "stop_subagent_task",
			Description: "终止当前会话中已转入后台的子代理任务。通过本工具停止不会另发取消通知。",
			Policy:      agent.PolicyWrite,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"id": {"type": "string", "description": "任务 id"}
				},
				"required": ["id"]
			}`),
			Run: func(_ context.Context, arguments string) (string, error) {
				var in struct {
					ID string `json:"id"`
				}
				if err := decodeToolArgs(arguments, &in); err != nil {
					return "", err
				}
				if err := s.stopBackgroundSubagent(target.sessionID, in.ID, false); err != nil {
					return "", err
				}
				return fmt.Sprintf("已请求终止子代理任务 %s", in.ID), nil
			},
		},
	}
}

// StopSubagentTask 只供用户手动取消。最终通知由后台任务原有的结果通道投递。
func (s *Service) StopSubagentTask(ctx context.Context, sessionID, taskID string) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return s.stopBackgroundSubagent(sessionID, taskID, true)
}

func (s *Service) stopBackgroundSubagent(sessionID, taskID string, manual bool) error {
	accepted, err := s.subagents.StopBackground(sessionID, strings.TrimSpace(taskID), manual)
	if err == subagent.ErrNotFound {
		return fmt.Errorf("当前会话中找不到这个后台子代理，请刷新任务列表")
	}
	if err != nil {
		return fmt.Errorf("无法取消子代理：%w", err)
	}
	if !accepted {
		return fmt.Errorf("这个子代理已经结束或正在取消，请刷新任务列表")
	}
	return nil
}

// SubagentRuns 仅供挂载时回填；后台子代理独立于主会话的 running 和队列版本。
func (s *Service) SubagentRuns(sessionID string) []events.Subagent {
	var views []events.Subagent
	for _, progress := range s.subagents.Runs(sessionID) {
		if view, visible := progress.Snapshot(); visible {
			views = append(views, view)
		}
	}
	return views
}

func (s *Service) emitSubagent(view events.Subagent) {
	if !s.closed.Load() {
		s.emitter.Emit(events.NameAgentSubagent, view)
	}
}

func (s *Service) discardRun(progress *subagent.Progress) {
	_ = s.subagents.Stop(progress.ID())
	progress.Remove()
}

func (s *Service) clearTaskRuns(sessionID string) {
	s.mu.Lock()
	delete(s.taskVersions, sessionID)
	commands := s.procs[sessionID]
	delete(s.procs, sessionID)
	s.mu.Unlock()
	if commands != nil {
		commands.StopAll()
	}
	for _, progress := range s.subagents.Runs(sessionID) {
		s.discardRun(progress)
	}
	for _, progress := range s.debugSubagents.Runs(sessionID) {
		_ = s.debugSubagents.Stop(progress.ID())
		progress.Remove()
	}
}

// 删除目标可以是轮内任一助手或工具消息。只检查当前会话已有任务的两个锚点，
// 不用 seq 反推，不影响没有被删除的并行任务。
func (s *Service) pruneSubagentRuns(ctx context.Context, sessionID string) {
	s.mu.Lock()
	commands := s.procs[sessionID]
	s.mu.Unlock()
	if commands != nil {
		for _, task := range commands.List() {
			if task.OriginID == "" || task.Status != "running" {
				continue
			}
			ok, err := s.store.HasMessage(ctx, sessionID, task.OriginID)
			if err != nil {
				s.emitError(sessionID, err)
				continue
			}
			if !ok {
				commands.StopOrigin(task.OriginID)
			}
		}
	}
	for _, progress := range s.subagents.Runs(sessionID) {
		origin, notice := progress.Anchors()
		for _, id := range []string{origin, notice} {
			if id == "" {
				continue
			}
			exists, err := s.store.HasMessage(ctx, sessionID, id)
			if err != nil {
				s.emitError(sessionID, fmt.Errorf("核对后台子代理的来源失败：%w", err))
				break
			}
			if !exists {
				s.discardRun(progress)
				break
			}
		}
	}
}

// enabledSubAgents 返回会话已启用的子代理定义。
func (s *Service) enabledSubAgents(ctx context.Context, sessionID string) ([]store.SubAgent, error) {
	ids, err := s.store.ListSessionSubAgents(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	all, err := s.store.ListSubAgents(ctx)
	if err != nil {
		return nil, err
	}
	enabled := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		enabled[id] = struct{}{}
	}
	out := make([]store.SubAgent, 0, len(ids))
	for _, def := range all {
		if _, ok := enabled[def.ID]; ok {
			out = append(out, def)
		}
	}
	return out, nil
}

// findSubAgent 按名称查找子代理；重复名称必须显式报错，不能误用旧定义的提示词。
func findSubAgent(defs []store.SubAgent, name string) (store.SubAgent, error) {
	want := strings.TrimSpace(name)
	var found store.SubAgent
	for _, def := range defs {
		if def.Name != want {
			continue
		}
		if found.ID != "" {
			return store.SubAgent{}, fmt.Errorf("子代理名称%s重复，请先分别重命名后再运行", quoteValue(want))
		}
		found = def
	}
	if found.ID == "" {
		return store.SubAgent{}, fmt.Errorf("没有名为%s的子代理，请先用 list_subagents 确认", quoteValue(want))
	}
	return found, nil
}

// runSubAgent 用子代理自己的供应商与模型跑一次任务，返回最终文本。
// 子代理默认只读；授权 Bash 后仍由 agent 的统一执行入口进行审批。
func (s *Service) runSubAgent(ctx context.Context, def store.SubAgent, workDir, shellID, prompt string, settings store.Settings, progress *subagent.Progress) (string, error) {
	return s.runSubAgentInput(ctx, def, workDir, shellID, prompt, settings, progress, nil)
}

func (s *Service) runSubAgentInput(ctx context.Context, def store.SubAgent, workDir, shellID, prompt string, settings store.Settings, progress *subagent.Progress, files []store.Attachment) (string, error) {
	if strings.TrimSpace(def.ProviderID) == "" || strings.TrimSpace(def.ModelID) == "" {
		return "", fmt.Errorf("子代理%s还没有配置供应商与模型", quoteValue(def.Name))
	}
	creds, model, err := s.credentials(ctx, def.ProviderID, def.ModelID, "")
	if err != nil {
		return "", err
	}
	inputMessage := schema.UserMessage(withAttachmentList(prompt, files))
	if creds.Protocol == config.ProtocolCodexCLI && len(files) != 0 {
		files, err = codexMediaFor(creds.Protocol).toolItems(files)
		if err != nil {
			return "", err
		}
		inputMessage.Content = attachmentList(prompt, files, codexIsolatedAttachments)
	}
	// 同一主会话可以并发运行多个子任务，不能用主会话 ID 共享续接链。
	if creds.Responses.Transport == config.TransportWS {
		creds.Sockets = &provider.ResponseSockets{}
		defer creds.Sockets.Close()
	}
	chatModel, err := s.newSessionModel(ctx, creds, progress.SessionID(), "subagent")
	if err != nil {
		return "", err
	}

	defer provider.CloseModel(chatModel)
	instruction := strings.TrimSpace(def.Instruction)
	if instruction == "" {
		instruction = fmt.Sprintf("你是%s，专注于完成交给你的单一任务，最后给出结论。", def.Name)
	}

	// 并行或后台子代理的重试不进入主会话抽屉，以免互相清空记录。
	policy := requestRetryPolicy(settings)
	policy.OnRetry = func(attempt, _ int, _ error, _ time.Duration) { progress.Retry(attempt) }
	policy.OnRecovered = func() { progress.Retry(0) }
	// 预览和正式流由同一迭代器按序处理，避免后一轮预览抢在前一轮正式流之前。
	policy.OnPreview = func(streamCtx context.Context, chunk *schema.Message) {
		_ = adk.SendEvent(streamCtx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: streamPreview{chunk: chunk}}})
	}
	chatModel, extraPromptTokens := conversationModel(chatModel, creds, policy, instruction)
	prefs, err := s.store.SessionPreferences(ctx, progress.SessionID())
	if err != nil {
		return "", err
	}
	opts := agent.Options{
		Model:             chatModel,
		SummaryModel:      s.subAgentSummaryModel(creds, progress.ID(), policy),
		ContextTokens:     effectiveContextTokens(settings.ContextTokens, creds.ContextWindow),
		Instruction:       instruction,
		ExtraPromptTokens: extraPromptTokens,
		MaxIterations:     settings.MaxIterations,
		Tools:             enabledSystemTools(subAgentBuiltins(workDir, shellID, def.AllowBash), prefs),
		Approver:          s.subAgentApprover(progress.SessionID(), def),
		OnToolStart: func(_ context.Context, call agent.ToolCallEvent) {
			progress.Tool(toolStartSnapshot(progress.SessionID(), 0, call))
		},
		OnToolEnd: func(_ context.Context, call agent.ToolCallEvent) {
			if call.Denied || call.Cancelled || call.Failed {
				provider.MarkToolFailed(chatModel, call.CallID)
			}
			progress.Tool(toolEndSnapshot(progress.SessionID(), 0, call))
		},
	}
	if len(files) > 0 {
		// 调试只能读取本次明确上传的媒体；不开通额外工作区、历史或联网能力。
		loader := media.NewLoader()
		attachments := &turnAttachments{files: s.files, items: files}
		input := media.Options{Loader: loader, Attachments: attachments}
		if creds.Protocol == config.ProtocolCodexCLI {
			input.Attachments = codexToolFiles{attachments}
			input.DeduplicateAttachments = true
		}
		opts.Tools = append(opts.Tools, modelMediaTools(creds, model.Capabilities, input, nil)...)
		opts.PendingMedia = loader.Peek
		opts.Middlewares = []adk.ChatModelAgentMiddleware{media.NewInjectionHandler(loader)}
	}
	a, err := agent.Build(ctx, opts)
	if err != nil {
		return "", err
	}

	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: a, EnableStreaming: true})
	iter := runner.Run(ctx, []*schema.Message{inputMessage})

	var answer strings.Builder
	for {
		event, ok := iter.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			return answer.String(), event.Err
		}
		if event.Action != nil {
			if preview, ok := event.Action.CustomizedAction.(streamPreview); ok {
				if preview.chunk == nil {
					progress.ResolvePreview(false)
				} else {
					progress.Append(preview.chunk.Content, preview.chunk.ReasoningContent, true)
				}
				continue
			}
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		if err := consumeSubagentMessage(event.Output.MessageOutput, progress, &answer); err != nil {
			return answer.String(), err
		}
	}

	result := strings.TrimSpace(answer.String())
	if result == "" {
		return "", fmt.Errorf("子代理%s没有返回任何内容", quoteValue(def.Name))
	}
	return result, nil
}

// 工具输出只进工具卡，不能拼进交回父会话的结论。正式流包含已预览的整段前缀，
// 写结论时保留它，更新观测时跳过它。关闭重试时没有预览，直接显示正式流。
func consumeSubagentMessage(variant *adk.MessageVariant, progress *subagent.Progress, answer *strings.Builder) error {
	previewed := 0
	if variant.Role == schema.Assistant {
		previewed = progress.ResolvePreview(true)
	}
	consume := func(chunk *schema.Message) {
		if chunk == nil || variant.Role != schema.Assistant {
			return
		}
		answer.WriteString(chunk.Content)
		if previewed > 0 {
			previewed -= len(chunk.Content) + len(chunk.ReasoningContent)
			return
		}
		progress.Append(chunk.Content, chunk.ReasoningContent, false)
	}
	if !variant.IsStreaming {
		consume(variant.Message)
		return nil
	}
	reader := variant.MessageStream
	if reader == nil {
		return fmt.Errorf("子代理的流式消息缺少输出流")
	}
	reader.SetAutomaticClose()
	defer reader.Close()
	for {
		chunk, err := reader.Recv()
		if err != nil {
			return endOfStream(err)
		}
		consume(chunk)
	}
}

// 后台任务可能跨回合。执行时取发起会话的审批模式，不能使用当前界面选中的会话。
func (s *Service) subAgentApprover(sessionID string, def store.SubAgent) agent.Approver {
	if !def.AllowBash {
		return nil
	}
	return func(ctx context.Context, req agent.ApprovalRequest) (agent.Decision, error) {
		session, err := s.store.GetSession(ctx, sessionID)
		if err != nil {
			return agent.Decision{}, fmt.Errorf("读取子代理审批模式失败: %w", err)
		}
		return s.approver.requestFor(ctx, sessionID, session.Approval, req, def.ID, def.Name)
	}
}

// 复用主会话的工作目录和命令方言；不以 PolicyExec 放行其它命令工具。
func subAgentBuiltins(workDir, shellID string, allowBash bool) []agent.Tool {
	all := tools.Builtin(tools.BuiltinOptions{WorkDir: workDir, ShellID: shellID})
	out := make([]agent.Tool, 0, len(all))
	for _, item := range all {
		if item.Policy == agent.PolicyRead || (allowBash && item.Name == "bash" && item.Policy == agent.PolicyExec) {
			out = append(out, item)
		}
	}
	return out
}

// formatSubAgentTask 把任务快照渲染成模型可读文本。
func formatSubAgentTask(task subagent.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "子代理%s\n状态：%s\n", task.AgentName, task.Status)
	switch task.Status {
	case subagent.StatusOK:
		b.WriteString("结论：\n")
		b.WriteString(task.Result)
	case subagent.StatusFailed:
		b.WriteString("失败原因：\n")
		b.WriteString(task.Error)
	case subagent.StatusStopped:
		b.WriteString("任务已停止。")
	}
	return b.String()
}
