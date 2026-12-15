package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"lathe/internal/agent"
	"lathe/internal/process"
	"lathe/internal/shell"
)

// 单个后台任务一次回读的输出上限，避免长跑命令把上下文灌满。
const maxBackgroundOutputRunes = 16 * 1024

// BackgroundTools 构造后台命令相关的工具。
//
// 与 bash 的区别：bash 会一直等到命令结束，构建或开发服务器
// 这类长跑命令会把整轮对话卡死。这里启动后立即返回任务 id，
// 由模型按需回读输出，也可以随时停止。
//
// shellID 与 bash 工具共用同一个配置：后台与前台必须是同一个方言，
// 否则模型得为同一条命令准备两套写法，而它只能看见其中一套。
func BackgroundTools(workDir, shellID string, manager *process.Manager) []agent.Tool {
	if manager == nil {
		return nil
	}

	return []agent.Tool{
		{
			Name: "run_command_background",
			Description: "在后台启动一条 shell 命令并立即返回任务 id，不阻塞本轮对话。" +
				"适合构建、测试、开发服务器等长跑命令；短命令用 bash，拿不准时也优先 bash。" +
				"启动后用 check_background_task 回读输出，用 stop_background_task 终止。" +
				shell.Describe(shellID),
			Policy: agent.PolicyExec,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"command": {"type": "string", "description": "要执行的命令"}
				},
				"required": ["command"]
			}`),
			Run: func(ctx context.Context, arguments string) (string, error) {
				var in struct {
					Command string `json:"command"`
				}
				if err := decodeArgs(arguments, &in); err != nil {
					return "", err
				}
				task, err := manager.Start(ctx, workDir, shellID, in.Command)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("已在后台启动，任务 id：%s\n状态：%s\n用 check_background_task 回读输出。",
					task.ID, task.Status), nil
			},
		},
		{
			Name: "check_background_task",
			Description: "回读一条后台任务的当前状态与输出。" +
				"wait_seconds 大于 0 时最多等待这么多秒再返回（命令仍在跑也不算失败）。",
			Policy: agent.PolicyRead,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"id": {"type": "string", "description": "run_command_background 返回的任务 id"},
					"wait_seconds": {"type": "integer", "description": "最多等待秒数，默认 0 立即返回"}
				},
				"required": ["id"]
			}`),
			Run: func(ctx context.Context, arguments string) (string, error) {
				var in struct {
					ID          string `json:"id"`
					WaitSeconds int    `json:"wait_seconds"`
				}
				if err := decodeArgs(arguments, &in); err != nil {
					return "", err
				}
				if strings.TrimSpace(in.ID) == "" {
					return "", errors.New("id 不能为空：请传入 run_command_background 返回的任务 id")
				}
				wait := clampInt(in.WaitSeconds, 0, 60)
				task, err := manager.Wait(ctx, in.ID, time.Duration(wait)*time.Second)
				if err != nil {
					return "", err
				}
				return formatBackgroundTask(task), nil
			},
		},
		{
			Name:        "list_background_tasks",
			Description: "列出当前工作目录下全部后台任务及其状态。",
			Policy:      agent.PolicyRead,
			Params:      nil,
			Run: func(ctx context.Context, _ string) (string, error) {
				tasks := manager.List()
				if len(tasks) == 0 {
					return "还没有后台任务", nil
				}
				var b strings.Builder
				for _, task := range tasks {
					fmt.Fprintf(&b, "- %s [%s] %s\n", task.ID, task.Status, task.Command)
				}
				return b.String(), nil
			},
		},
		{
			Name:        "stop_background_task",
			Description: "终止指定的后台任务，不停止会话。任务已结束时正常返回，任务 ID 不存在时报错。",
			Policy:      agent.PolicyWrite,
			Params: mustSchema(`{
				"type": "object",
				"properties": {
					"id": {"type": "string", "description": "任务 id"}
				},
				"required": ["id"]
			}`),
			Run: func(ctx context.Context, arguments string) (string, error) {
				var in struct {
					ID string `json:"id"`
				}
				if err := decodeArgs(arguments, &in); err != nil {
					return "", err
				}
				requested, err := manager.RequestStop(in.ID)
				if err != nil {
					return "", err
				}
				if !requested {
					return "任务已结束，无需停止", nil
				}
				return fmt.Sprintf("已请求终止任务 %s", in.ID), nil
			},
		},
	}
}

// clampInt 把超出上下界的取值收敛回区间内。
func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// formatBackgroundTask 把任务快照渲染成模型可读的文本。
func formatBackgroundTask(task process.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "任务 %s\n状态：%s\n命令：%s\n", task.ID, task.Status, task.Command)
	if task.Status != process.StatusRunning {
		fmt.Fprintf(&b, "退出码：%d\n", task.ExitCode)
	}
	output := truncate(strings.TrimRight(task.Output, "\n"), maxBackgroundOutputRunes)
	if strings.TrimSpace(output) == "" {
		b.WriteString("（还没有输出）")
	} else {
		b.WriteString("输出：\n")
		b.WriteString(output)
	}
	return b.String()
}
