package chat

import (
	"context"
	"errors"
	"fmt"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/process"
	"lathe/internal/store"
	"lathe/internal/tools"
)

func (t *controlDispatch) setupPersonalTools(ctx context.Context, opts *agent.Options, shell *tools.BuiltinOptions) error {
	p := t.personal
	dir, real, err := t.service.controlWorkDir(ctx)
	if err != nil {
		t.reply.Warnings = append(t.reply.Warnings, "主控默认工作目录不可用："+err.Error())
		return nil
	}
	if t.files != nil && t.files.shared {
		t.files.workDir, t.files.realWorkDir = dir, real
	}
	target, err := t.service.commandTargetForDir(ctx, real)
	if err != nil {
		t.reply.Warnings = append(t.reply.Warnings, "主控命令及生成工具不可用："+err.Error())
		return nil
	}
	p.shell = target
	if t.timed && p.desktop {
		// 一次启动至多产生一次终态。即使命令早于 sleep 完成或本轮已退出，
		// 也有空间容纳本轮全部回执，不阻塞回调，不把通知送到后续对话。
		t.backgroundDone = make(chan string, personalCallLimit)
	}
	shell.WorkDir, shell.ShellID = target.directory, target.shellID
	read := tools.NewBrowser(target.directory).ReadGenerationInput
	var readAbsolute func(string) ([]byte, error)
	if t.files != nil && t.files.shared {
		read, readAbsolute = t.files.readReference, t.files.readReference
	}
	// 空 session 是全局选择，绝不继承最近调度的项目模型。
	generated, err := t.service.assembleGeneration(ctx, "", target.directory, read, readAbsolute, func(e error) {
		t.reply.Warnings = append(t.reply.Warnings, e.Error())
	})
	if err != nil {
		return fmt.Errorf("读取全局生成配置失败：%w", err)
	}
	opts.Tools = append(opts.Tools, generated...)
	return nil
}

func (t *controlDispatch) background(ctx context.Context, name string, a controlArgs) (any, error) {
	if !t.personal.desktop {
		return nil, errControlAction
	}
	s := t.service
	mgr := s.personalProcs
	switch name {
	case "control_background_list":
		if a.TaskID != "" {
			task, err := mgr.Snapshot(a.TaskID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": task.ID, "status": task.Status, "exitCode": task.ExitCode, "output": controlBrief(task.Output, 6000)}, nil
		}
		items := []map[string]any{}
		for _, v := range mgr.List() {
			items = append(items, map[string]any{"taskId": v.ID, "startedAt": v.StartedAt, "status": v.Status})
		}
		return items, nil
	case "stop_background_task":
		accepted, err := mgr.StopByUser(a.TaskID)
		if err != nil {
			return nil, err
		}
		if !accepted {
			return nil, errors.New("后台命令已结束或正在停止")
		}
		return "已请求停止后台命令 " + a.TaskID, nil
	case "run_command_background":
		if s.closed.Load() {
			return nil, errors.New("主控正在退出")
		}
		target, err := s.bashTarget(ctx)
		if err != nil {
			return nil, err
		}
		if target != t.personal.shell {
			return nil, errors.New("主控工作目录或 Shell 已变化，请重新发起")
		}
		id, done := t.personal.id, t.backgroundDone
		if agent.FinishToolCall(ctx) {
			return nil, context.Canceled
		}
		task, err := mgr.StartForOrigin(ctx, target.directory, target.shellID, a.Command, id, func(item process.Task) {
			s.finishPersonalCommand(id, item, done)
		})
		if err != nil {
			return nil, err
		}
		if s.closed.Load() {
			mgr.StopAll()
		}
		return map[string]any{"taskId": task.ID, "status": task.Status, "shell": task.ShellID}, nil
	}
	return nil, errControlAction
}

func (s *Service) finishPersonalCommand(turnID string, task process.Task, done chan<- string) {
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return
	}
	s.memoryJobs.Add(1)
	s.mu.Unlock()
	r := store.ControlReceipt{TurnID: turnID, CallID: "background:" + task.ID, Target: task.ID, Name: "run_command_background", Status: task.Status, Summary: fmt.Sprintf("exitCode=%d", task.ExitCode)}
	ctx := context.Background()
	err := s.store.BeginControlAction(ctx, r)
	if err == nil {
		err = s.store.EndControlAction(ctx, r)
	}
	s.memoryJobs.Done()
	if err != nil {
		r.Summary += "；主控回执写入失败：" + err.Error()
	}
	if !s.closed.Load() {
		if done != nil {
			done <- fmt.Sprintf("taskId=%s status=%s exitCode=%d", task.ID, task.Status, task.ExitCode)
		}
		s.emitter.Emit(events.NameControlBackground, r)
	}
}
