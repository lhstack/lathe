package chat

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/tools"
)

// 菜单与时钟使用主控自己的分发规则。其余只注册本轮实际可调用的普通工具。
func (t *controlDispatch) setupTools(ctx context.Context, creds provider.Credentials, capabilities string) ([]*schema.ToolInfo, error) {
	infos := controlTools()
	if t.timed {
		infos = append(infos, controlClockTools()...)
	}
	if t.files == nil && t.bash == nil {
		return infos, nil
	}

	// dispatch 每次只向 ToolsNode 提交一次调用，开始和结束事件对应同一张卡。
	var current ControlTool
	opts := agent.Options{
		OnToolStart: func(_ context.Context, e agent.ToolCallEvent) {
			current = t.progress.startTool(e.Name, e.Arguments)
		},
		OnToolEnd: func(_ context.Context, e agent.ToolCallEvent) {
			t.progress.endTool(current, e.Output, e.Duration, e.Err, e.Stopped)
		},
	}
	if files := t.files; files != nil {
		if len(files.text) != 0 {
			opts.Tools = append(opts.Tools, tools.ReadFiles(files.text))
		}
		if len(files.media) != 0 {
			mediaOpts := media.Options{Loader: files.loader, Attachments: files}
			opts.Tools = append(opts.Tools, modelMediaTools(creds, capabilities, mediaOpts, nil)...)
		}
	}
	if t.bash != nil {
		target := t.bash.target
		opts.Approver = t.service.controlBashApprover(t.bash)
		opts.Tools = append(opts.Tools, tools.Bash(tools.BuiltinOptions{
			WorkDir: target.directory, ShellID: target.shellID,
			OnCommandDiagnostic: func(_ context.Context, d tools.CommandDiagnostic) {
				// 非零退出与超时是可回传给模型的正常工具文本，界面仍标识失败。
				if d.Phase == "exit" && d.Outcome != "success" {
					current.Status = "error"
				}
			},
		}))
	}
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
