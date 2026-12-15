package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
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
// 两个工具的分工：
//   - list_subagents 只列本会话启用的子代理（界面上勾选的那些），
//     不让模型看到根本没启用的定义，避免它去调用一个用户明确没开的代理；
//   - run_subagent 支持前台与后台两种模式，后台模式立即返回任务 id，
//     与 run_command_background 的语义一致：不阻塞主会话。
func (s *Service) subAgentTools(ctx context.Context, session store.Session, workDir, shellID string, settings store.Settings) []agent.Tool {
	defs, err := s.enabledSubAgents(ctx, session.ID)
	if err != nil {
		// 列表读不出来不能静默当成「没有子代理」：那样模型会以为用户没配，
		// 而实际上只是读取失败。
		s.emitError(session.ID, err)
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
			Params:      nil,
			Run: func(_ context.Context, _ string) (string, error) {
				var b strings.Builder
				for _, def := range defs {
					fmt.Fprintf(&b, "- %s：%s\n", def.Name, def.Description)
				}
				return b.String(), nil
			},
		},
		{
			Name: "run_subagent",
			Description: "把一个任务交给子代理执行并取回结论。子代理有自己独立的模型与系统提示词，" +
				"不共享主会话历史；background 为真时立即返回任务 id，由 check_subagent_task 回读结果。",
			Policy: agent.PolicyRead,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"name": {"type": "string", "description": "子代理名称，取自 list_subagents"},
					"prompt": {"type": "string", "description": "交给子代理的完整任务描述"},
					"background": {"type": "boolean", "description": "为真则后台运行、立即返回任务 id"},
					"wait_seconds": {"type": "integer", "description": "前台模式最多等待秒数，默认 60"}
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
				def, ok := findSubAgent(defs, in.Name)
				if !ok {
					return "", fmt.Errorf("没有名为%s的子代理，请先用 list_subagents 确认", quoteValue(in.Name))
				}
				prompt := strings.TrimSpace(in.Prompt)
				if prompt == "" {
					return "", fmt.Errorf("交给子代理的任务描述不能为空")
				}

				run := func(runnerCtx context.Context) (string, error) {
					return s.runSubAgent(runnerCtx, def, workDir, shellID, prompt, settings)
				}
				task := s.subagents.Start(runCtx, def.Name, prompt, run)
				if in.Background {
					return fmt.Sprintf("子代理%s已在后台启动，任务 id：%s\n用 check_subagent_task 回读结果。",
						quoteValue(def.Name), task.ID), nil
				}

				wait := defaultSubAgentWait
				if in.WaitSeconds > 0 {
					wait = time.Duration(in.WaitSeconds) * time.Second
					if wait > maxSubAgentWait {
						wait = maxSubAgentWait
					}
				}
				done, err := s.subagents.Wait(runCtx, task.ID, wait)
				if err != nil {
					return "", err
				}
				if done.Status == subagent.StatusRunning {
					return fmt.Sprintf("子代理还在运行（任务 id：%s）。用 check_subagent_task 继续回读，"+
						"不要假设它已经有结论。", done.ID), nil
				}
				return formatSubAgentTask(done), nil
			},
		},
		{
			Name:        "check_subagent_task",
			Description: "回读一条子代理任务的状态与结论。wait_seconds 大于 0 时最多等待这么多秒。",
			Policy:      agent.PolicyRead,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"id": {"type": "string", "description": "run_subagent 返回的任务 id"},
					"wait_seconds": {"type": "integer", "description": "最多等待秒数，默认 0"}
				},
				"required": ["id"]
			}`),
			Run: func(runCtx context.Context, arguments string) (string, error) {
				var in struct {
					ID          string `json:"id"`
					WaitSeconds int    `json:"wait_seconds"`
				}
				if err := decodeToolArgs(arguments, &in); err != nil {
					return "", err
				}
				if strings.TrimSpace(in.ID) == "" {
					return "", fmt.Errorf("任务 id 不能为空")
				}
				wait := clampSeconds(in.WaitSeconds, 0, 60)
				done, err := s.subagents.Wait(runCtx, in.ID, wait)
				if err != nil {
					return "", err
				}
				return formatSubAgentTask(done), nil
			},
		},
		{
			Name:        "stop_subagent_task",
			Description: "终止一条子代理任务。",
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
				if err := s.subagents.Stop(in.ID); err != nil {
					return "", err
				}
				return fmt.Sprintf("已请求终止子代理任务 %s", in.ID), nil
			},
		},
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

// findSubAgent 按名称查找子代理（同名时取第一个）。
func findSubAgent(defs []store.SubAgent, name string) (store.SubAgent, bool) {
	want := strings.TrimSpace(name)
	for _, def := range defs {
		if def.Name == want {
			return def, true
		}
	}
	return store.SubAgent{}, false
}

// runSubAgent 用子代理自己的供应商与模型跑一次任务，返回最终文本。
//
// 工具集只给只读内置工具：子代理拿不到审批通道，给它写类工具只会
// 让它在没有人工确认的情况下改工作区。需要改文件时应当回到主会话。
func (s *Service) runSubAgent(ctx context.Context, def store.SubAgent, workDir, shellID, prompt string, settings store.Settings) (string, error) {
	if strings.TrimSpace(def.ProviderID) == "" || strings.TrimSpace(def.ModelID) == "" {
		return "", fmt.Errorf("子代理%s还没有配置供应商与模型", quoteValue(def.Name))
	}
	creds, _, err := s.credentials(ctx, def.ProviderID, def.ModelID, "")
	if err != nil {
		return "", err
	}
	chatModel, err := provider.NewChatModel(ctx, creds)
	if err != nil {
		return "", err
	}

	instruction := strings.TrimSpace(def.Instruction)
	if instruction == "" {
		instruction = fmt.Sprintf("你是%s，专注于完成交给你的单一任务，最后给出结论。", def.Name)
	}

	// 并行或后台子代理的重试不进入主会话抽屉，以免互相清空记录。
	a, err := agent.Build(ctx, agent.Options{
		Model:         provider.WithRetry(chatModel, requestRetryPolicy(settings)),
		Instruction:   instruction,
		MaxIterations: settings.MaxIterations,
		Tools:         readOnlyTools(workDir, shellID),
	})
	if err != nil {
		return "", err
	}

	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: a, EnableStreaming: true})
	iter := runner.Run(ctx, []*schema.Message{schema.UserMessage(prompt)})

	var answer strings.Builder
	for {
		event, ok := iter.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			return answer.String(), event.Err
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		variant := event.Output.MessageOutput
		if variant.IsStreaming {
			reader := variant.MessageStream
			if reader == nil {
				continue
			}
			reader.SetAutomaticClose()
			for {
				chunk, recvErr := reader.Recv()
				if recvErr != nil {
					reader.Close()
					if endErr := endOfStream(recvErr); endErr != nil {
						return answer.String(), endErr
					}
					break
				}
				if chunk != nil {
					answer.WriteString(chunk.Content)
				}
			}
			continue
		}
		if variant.Message != nil {
			answer.WriteString(variant.Message.Content)
		}
	}

	result := strings.TrimSpace(answer.String())
	if result == "" {
		return "", fmt.Errorf("子代理%s没有返回任何内容", quoteValue(def.Name))
	}
	return result, nil
}

// readOnlyTools 返回内置工具里的只读子集。
//
// shellID 必须一路传下来：子代理拿到的是与主会话同一套工具描述，
// 少传一个空串会让它按平台默认方言写命令，而主会话用的是另一套。
func readOnlyTools(workDir, shellID string) []agent.Tool {
	all := tools.Builtin(tools.BuiltinOptions{WorkDir: workDir, ShellID: shellID})
	out := make([]agent.Tool, 0, len(all))
	for _, item := range all {
		if item.Policy == agent.PolicyRead {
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
	default:
		b.WriteString("任务仍在运行，稍后再回读。")
	}
	return b.String()
}

// clampSeconds 把秒数收敛到区间内。
func clampSeconds(value, low, high int) time.Duration {
	if value < low {
		value = low
	}
	if value > high {
		value = high
	}
	return time.Duration(value) * time.Second
}
