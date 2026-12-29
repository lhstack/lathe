package chat

import (
	"context"
	"fmt"
	"slices"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/tools"
)

// 读取和执行仍由本轮附件、模型能力和窗口授权决定。CLI 主控不开放私密媒体。
func (t *controlDispatch) setupTools(ctx context.Context, creds provider.Credentials, capabilities string) ([]*schema.ToolInfo, error) {
	infos := controlTools()
	if t.timed {
		infos = append(infos, controlClockTools()...)
	}

	// dispatch 每次只向 ToolsNode 提交一次调用，开始和结束事件对应同一张卡。
	var current ControlTool
	opts := agent.Options{
		OnToolStart: func(_ context.Context, e agent.ToolCallEvent) {
			current = t.progress.startTool(e.Name, e.Arguments)
		},
		OnToolEnd: func(_ context.Context, e agent.ToolCallEvent) {
			if t.markFailed != nil && (e.Denied || e.Cancelled || e.Failed) {
				t.markFailed(e.CallID)
			}
			if e.Denied || (e.Name == media.ToolReadAudio && (t.files == nil || len(t.files.loader.Peek(e.CallID)) == 0)) {
				current.Status = "error"
			}
			t.progress.endTool(current, e.Output, e.Duration, e.Err, e.Stopped)
		},
	}
	files := t.files
	if files == nil {
		files = &controlFiles{loader: media.NewLoader()}
	}
	opts.Tools = append(opts.Tools, tools.ReadFiles(files.text))
	opts.Approver = t.service.controlBashApprover(t.bash)
	var shell tools.BuiltinOptions
	if t.bash != nil {
		shell.WorkDir, shell.ShellID = t.bash.target.directory, t.bash.target.shellID
		shell.OnCommandDiagnostic = func(_ context.Context, d tools.CommandDiagnostic) {
			// 非零退出与超时是可回传给模型的正常工具文本，界面仍标识失败。
			if d.Phase == "exit" && d.Outcome != "success" {
				current.Status = "error"
			}
		}
	}
	bash := tools.Bash(shell)
	if t.bash == nil {
		bash.Description = "本轮未授权执行命令，不可调用。必须由用户在桌面主控窗口单独授权。"
	}
	opts.Tools = append(opts.Tools, bash)
	opts.Tools = append(opts.Tools, controlMediaTools(files, creds, capabilities)...)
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

func controlMediaTools(files *controlFiles, creds provider.Credentials, capabilities string) []agent.Tool {
	if config.IsCLI(creds.Protocol) {
		return nil // 主控附件执行一次上传约束，不能为 CLI 声明不会交付的媒体。
	}
	opts := media.Options{Loader: files.loader, Attachments: files}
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
