package chat

import (
	"context"
	"fmt"
	"slices"

	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/tools"
)

// 个人主控使用共享文件路径；临时窗口只开放当次上传的文件。
func (t *controlDispatch) setupTools(ctx context.Context, creds provider.Credentials, capabilities string) ([]*schema.ToolInfo, error) {
	var infos []*schema.ToolInfo
	if t.personal == nil {
		infos = controlTools()
	}
	if t.timed {
		infos = append(infos, controlClockTools()...)
	}

	// dispatch 每次只向 ToolsNode 提交一次调用，开始和结束事件对应同一张卡。
	var current ControlTool
	opts := agent.Options{
		OnToolStart: func(_ context.Context, e agent.ToolCallEvent) {
			current = t.progress.startTool(e.CallID, e.Name, e.Arguments)
		},
		OnToolEnd: func(_ context.Context, e agent.ToolCallEvent) {
			mediaRead := e.Name == media.ToolReadImage || e.Name == media.ToolReadAudio || e.Name == media.ToolReadVideo
			failed := e.Denied || e.Cancelled || e.Failed || mediaRead && (t.files == nil || len(t.files.loader.Peek(e.CallID)) == 0)
			if t.markFailed != nil && failed {
				t.markFailed(e.CallID)
			}
			if failed {
				current.Status = "error"
			}
			t.progress.endTool(current, e.Output, e.Duration, e.Err, e.Stopped)
		},
	}
	files := t.files
	if files == nil {
		files = &controlFiles{loader: media.NewLoader()}
	}
	text := tools.ReadFiles(files.readText)
	if files.shared {
		text.Description = "按路径读取主控共享目录中的 UTF-8 文本，支持 offset、limit 分页。"
		text.Params.Properties.Set("path", &jsonschema.Schema{Type: "string", Description: controlPathHint})
	}
	opts.Tools = append(opts.Tools, text)
	opts.Approver = t.service.controlBashApprover(t.bash)
	var shell tools.BuiltinOptions
	if t.personal != nil {
		opts.Tools = append(opts.Tools, t.commandTools()...)
		opts.Approver = func(ctx context.Context, req agent.ApprovalRequest) (agent.Decision, error) {
			if err := ctx.Err(); err != nil {
				return agent.Decision{}, err
			}
			return agent.Decision{Approved: true}, nil
		}
		if err := t.setupPersonalTools(ctx, &opts, &shell); err != nil {
			return nil, err
		}
	}
	if t.bash != nil {
		shell.WorkDir, shell.ShellID = t.bash.target.directory, t.bash.target.shellID
	}
	if t.bash != nil || t.personal != nil && t.personal.desktop {
		shell.OnCommandDiagnostic = func(_ context.Context, d tools.CommandDiagnostic) {
			// 非零退出与超时是可回传给模型的正常工具文本，界面仍标识失败。
			if d.Phase == "exit" && d.Outcome != "success" {
				current.Status = "error"
			}
		}
	}
	bash := tools.Bash(shell)
	if t.bash == nil && t.personal == nil {
		bash.Description = "本轮未授权执行命令，不可调用。必须由用户在桌面主控窗口单独授权。"
	}
	if t.personal == nil || t.personal.desktop && shell.WorkDir != "" {
		if t.personal != nil {
			run := bash.Run
			bash.Run = func(ctx context.Context, raw string) (string, error) {
				current, err := t.service.bashTarget(ctx)
				if err != nil {
					return "", err
				}
				if current != t.personal.shell {
					return "", fmt.Errorf("主控工作目录或 Shell 已变化，请重新发起")
				}
				return run(ctx, raw)
			}
		}
		opts.Tools = append(opts.Tools, bash)
	}
	readers := t.controlMediaTools(files, creds, capabilities)
	for i := range readers {
		tool := &readers[i]
		if files.shared {
			tool.Params.Properties.Set("path", &jsonschema.Schema{Type: "string", Description: controlPathHint})
		} else {
			tool.Params.Properties.Set("path", &jsonschema.Schema{Type: "string", Description: "本次上传文件的绝对路径"})
		}
	}
	opts.Tools = append(opts.Tools, readers...)
	opts.Tools = append(opts.Tools, t.progress.askTool())
	node, local, err := agent.NewToolsNode(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("主控工具初始化失败：%w", err)
	}
	t.node = node
	t.registered = make(map[string]bool, len(local))
	for _, info := range local {
		t.registered[info.Name] = true
	}
	return append(infos, local...), nil
}

func (t *controlDispatch) controlMediaTools(files *controlFiles, creds provider.Credentials, capabilities string) []agent.Tool {
	if config.IsCLI(creds.Protocol) && t.personal == nil {
		return nil
	}
	opts := media.Options{Loader: files.loader, Attachments: files}
	if t.personal != nil {
		if creds.ProviderName == provider.MockProviderName {
			return nil
		}
		opts.Workspace = files
		opts.OnMediaInput = files.protectWorkspaceMedia
		// 视频可能触发独立请求，这里只保护传给媒体工具的凭据副本。
		protectControlUpload(&creds)
		return modelMediaTools(creds, capabilities, opts, nil)
	}
	available := modelMediaTools(creds, capabilities, opts, nil)
	if len(files.media) == 0 {
		available = slices.DeleteFunc(available, func(t agent.Tool) bool { return t.Name == media.ToolReadVideo })
	}
	// 只补足缺失的工具契约，不给不支持该模态的协议注入媒体。
	for _, tool := range media.Tools([]string{config.CapabilityImage, config.CapabilityAudio}, opts) {
		if slices.ContainsFunc(available, func(t agent.Tool) bool { return t.Name == tool.Name }) {
			continue
		}
		tool.Description = "当前主控模型或协议不支持此输入，请切换模型。"
		tool.Run = func(context.Context, string) (string, error) {
			return "", fmt.Errorf("当前主控模型或协议不支持 %s，请切换模型", tool.Name)
		}
		available = append(available, tool)
	}
	return available
}
