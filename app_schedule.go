package main

import (
	"context"
	"errors"
	"time"

	"lathe/internal/chat"
	"lathe/internal/scheduler"
	"lathe/internal/store"
)

var errSchedulerOffline = errors.New("定时任务服务尚未启动")

func (a *App) ListSchedules(keyword, kind string, page, size int) (store.SchedulePage, error) {
	return a.store.ListSchedules(a.ctx, keyword, kind, page, size)
}

func (a *App) GetSchedule(id string) (store.ScheduledTask, error) {
	return scheduleForEditor(a.store.Schedule(a.ctx, id))
}

func (a *App) SaveSchedule(t store.ScheduledTask) (store.ScheduledTask, error) {
	if a.schedules == nil {
		return store.ScheduledTask{}, errSchedulerOffline
	}
	return scheduleForEditor(a.schedules.Save(a.ctx, t))
}
func (a *App) EnableSchedule(id string, revision int64, enabled bool) (store.ScheduledTask, error) {
	if a.schedules == nil {
		return store.ScheduledTask{}, errSchedulerOffline
	}
	return scheduleForEditor(a.schedules.Enable(a.ctx, id, revision, enabled))
}

// The editor binds these fields to multi-selects. Both an absent selection
// and an explicitly cleared one are represented by an empty JSON array.
func scheduleForEditor(t store.ScheduledTask, err error) (store.ScheduledTask, error) {
	if err != nil {
		return store.ScheduledTask{}, err
	}
	if t.Config.Tools == nil {
		t.Config.Tools = []string{}
	}
	if t.Config.Targets == nil {
		t.Config.Targets = []store.ScheduleTarget{}
	}
	if t.Config.Trigger.Days == nil {
		t.Config.Trigger.Days = []int{}
	}
	return t, nil
}

func (a *App) DeleteSchedule(id string, revision int64) error {
	return a.store.ArchiveSchedule(a.ctx, id, revision)
}
func (a *App) RunSchedule(id string) (string, error) {
	if a.schedules == nil {
		return "", errSchedulerOffline
	}
	return a.schedules.Run(a.ctx, id)
}
func (a *App) TestSchedule(t store.ScheduledTask) (string, error) {
	if a.schedules == nil {
		return "", errSchedulerOffline
	}
	return a.schedules.Test(a.ctx, t)
}
func (a *App) StopSchedule(runID string) error {
	if a.schedules == nil {
		return errSchedulerOffline
	}
	return a.schedules.Stop(runID)
}
func (a *App) SchedulePreview(rule store.ScheduleTrigger) ([]int64, error) {
	return scheduler.Preview(rule, time.Now().UnixMilli())
}
func (a *App) ScheduleInterpreters() []scheduler.Interpreter { return scheduler.Interpreters() }
func (a *App) ScheduleToolOptions(dir, providerID, modelID, kind string) ([]chat.ScheduleToolOption, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	return s.ScheduleToolOptions(ctx, dir, providerID, modelID, kind)
}
func (a *App) ListScheduleRuns(taskID string, page, size int) (store.ScheduleRunPage, error) {
	return a.store.ListScheduleRuns(a.ctx, taskID, page, size)
}
func (a *App) GetScheduleRun(id string) (store.ScheduleRun, error) {
	return a.store.ScheduleRun(a.ctx, id)
}
func (a *App) RedeliverSchedule(runID, id string) error {
	if a.schedules == nil {
		return errSchedulerOffline
	}
	return a.schedules.Redeliver(a.ctx, runID, id)
}
func (a *App) AppendControl(id, text string) error { return a.appendControl(a.ctx, id, text, true) }
func (a *App) appendControl(ctx context.Context, id, text string, desktop bool) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.AppendControl(ctx, id, text, desktop)
}
