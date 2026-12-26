package tools

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino/compose"

	"lathe/internal/agent"
	"lathe/internal/process"
	"lathe/internal/shell"
)

// BackgroundTools 构造后台命令相关的工具。
//
// 与 bash 的区别：bash 会一直等到命令结束，构建或开发服务器
// 这类长跑命令会把整轮对话卡死。这里启动后立即返回任务 id，
// 命令结束后自动把结果交回原会话，也可以随时停止。
//
// shellID 与 bash 工具共用同一个配置：后台与前台必须是同一个方言，
// 否则模型得为同一条命令准备两套写法，而它只能看见其中一套。
func BackgroundTools(workDir, shellID string, manager *process.Manager, notify func(process.Task)) []agent.Tool {
	return BackgroundToolsForOrigin(workDir, shellID, manager, "", notify)
}

func BackgroundToolsForOrigin(workDir, shellID string, manager *process.Manager, origin string, notify func(process.Task)) []agent.Tool {
	return BackgroundToolsWithDiagnostics(workDir, shellID, manager, origin, notify, "", 0, nil)
}

func BackgroundToolsWithDiagnostics(workDir, shellID string, manager *process.Manager, origin string, notify func(process.Task), sessionID string, turnSeq int64, report func(context.Context, CommandDiagnostic)) []agent.Tool {
	if manager == nil {
		return nil
	}

	return []agent.Tool{
		{
			Name: "run_command_background",
			Description: "在后台启动一条 shell 命令并立即返回任务 id，不阻塞本轮对话。" +
				"适合构建、测试、开发服务器等长跑命令；短命令用 bash，拿不准时也优先 bash。" +
				"完成、失败或用户手动取消后会通知本会话，无需轮询或等待。可用 stop_background_task 终止。" +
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
				// 和子代理共用移交边界：已受理的单次取消不允许创建独立进程。
				if err := ctx.Err(); err != nil {
					return "", err
				}
				if agent.FinishToolCall(ctx) {
					return "", ctx.Err()
				}
				opts := process.StartOptions{Origin: origin, Notify: notify}
				if report != nil {
					// 后台任务可能活得比当前对话久，不在回调中持有本轮 context 或工具参数。
					callID := compose.GetToolCallID(ctx)
					opts.Report = func(d process.Diagnostic) {
						report(context.Background(), CommandDiagnostic{Background: true, RequestID: d.ID, ToolCallID: callID,
							SessionID: sessionID, TurnSeq: turnSeq, Phase: d.Phase, Outcome: d.Outcome, Duration: d.Duration,
							ExitCode: d.ExitCode, TreeAttached: d.TreeAttached, ErrorCode: d.ErrorCode})
					}
				}
				task, err := manager.StartWithOptions(ctx, workDir, shellID, in.Command, opts)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("已在后台启动，任务 id：%s\n完成、失败或用户手动取消后会自动通知本会话。可以继续其他工作或结束本轮，不要轮询。", task.ID), nil
			},
		},
		{
			Name:        "stop_background_task",
			Description: "终止当前会话的指定后台命令，不停止会话。通过本工具停止不会另发取消通知。任务已结束时正常返回，任务 ID 不存在时报错。",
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
					current, err := manager.Snapshot(in.ID)
					if err != nil {
						return "", err
					}
					if current.Status == process.StatusRunning {
						return "任务正在停止或收尾，无需重复停止", nil
					}
					return "任务已结束，无需停止", nil
				}
				return fmt.Sprintf("已请求终止任务 %s", in.ID), nil
			},
		},
	}
}
