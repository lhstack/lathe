package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lathe/internal/events"
	"lathe/internal/process"
	"lathe/internal/store"
)

type controlDelivery struct {
	scheduleID string
	persisted  bool
	SessionID  string `json:"sessionId"`
	LocalID    string `json:"localId"`
	Delivery   string `json:"delivery"`
	RunID      uint64 `json:"runId,omitempty"`
}

type controlSessionRow struct {
	ID         string `json:"sessionId"`
	Title      string `json:"title"`
	WorkDir    string `json:"workDir"`
	Created    int64  `json:"createdAt"`
	Updated    int64  `json:"updatedAt"`
	LastReply  int64  `json:"lastReplyAt"`
	Running    bool   `json:"running"`
	Paused     bool   `json:"paused"`
	Pinned     bool   `json:"pinned"`
	Archived   bool   `json:"archived"`
	Queued     int    `json:"queued"`
	Asking     int    `json:"asking"`
	Approving  int    `json:"approving"`
	Background int    `json:"background"`
}

func (s *Service) controlSessions(ctx context.Context, a controlArgs) (any, error) {
	if a.From < 0 || a.To < 0 || a.To > 0 && a.To < a.From {
		return nil, errors.New("会话更新时间范围无效")
	}
	switch a.Status {
	case "", "running", "idle", "queued", "asking", "approving", "background", "paused":
	default:
		return nil, errors.New("会话状态过滤条件无效")
	}
	items, err := s.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := []controlSessionRow{}
	total := 0
	for _, item := range items {
		if a.Query != "" && !strings.Contains(strings.ToLower(item.Title+" "+item.ID), strings.ToLower(a.Query)) {
			continue
		}
		if a.WorkDir != "" && a.WorkDir != item.WorkDir || a.From > item.UpdatedAt || a.To > 0 && a.To < item.UpdatedAt || a.Pinned != nil && *a.Pinned != item.Pinned || a.Archived != nil && *a.Archived != item.Archived {
			continue
		}
		s.mu.Lock()
		_, held := s.held[item.ID]
		q := len(s.queue[item.ID])
		mgr := s.procs[item.ID]
		s.mu.Unlock()
		row := controlSessionRow{ID: item.ID, Title: item.Title, WorkDir: item.WorkDir, Created: item.CreatedAt, Updated: item.UpdatedAt, LastReply: item.LastReplyAt, Running: item.Running, Paused: held, Pinned: item.Pinned, Archived: item.Archived, Queued: q}
		interactions, e := s.SessionInteractions(ctx, item.ID)
		if e != nil {
			return nil, e
		}
		row.Asking = len(interactions.Asks)
		row.Approving = len(interactions.Approvals)
		if mgr != nil {
			for _, v := range mgr.List() {
				if v.Status == process.StatusRunning {
					row.Background++
				}
			}
		}
		for _, p := range s.subagents.Runs(item.ID) {
			if task, visible := p.Snapshot(); visible && task.Status == "running" {
				row.Background++
			}
		}
		matches := map[string]bool{"": true, "running": row.Running, "idle": !row.Running && !held && q == 0, "asking": row.Asking > 0, "approving": row.Approving > 0, "paused": held, "queued": q > 0, "background": row.Background > 0}
		if !matches[a.Status] {
			continue
		}
		if total >= a.Offset && len(out) < a.Limit {
			out = append(out, row)
		}
		total++
	}
	return map[string]any{"sessions": out, "total": total}, nil
}

func (s *Service) inspectSession(ctx context.Context, session store.Session) (any, error) {
	id := session.ID
	pending, err := s.SessionInteractions(ctx, id)
	if err != nil {
		return nil, err
	}
	todos, err := s.SessionTodos(ctx, id)
	if err != nil {
		return nil, err
	}
	usage, err := s.Usage(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	q := s.queueSnapshotLocked(id)
	_, held := s.held[id]
	var active []map[string]any
	var runID uint64
	if run := s.sessions[id]; run != nil {
		runID = run.target.RunID
		for _, tool := range run.activeTools {
			cancelable := !strings.HasPrefix(tool.CallID, "codex:") || run.codexCards[tool.CallID].Action == events.CodexCancel
			active = append(active, map[string]any{"callId": tool.CallID, "name": tool.ToolName, "kind": "tool", "cancelable": cancelable})
		}
	}
	mgr := s.procs[id]
	s.mu.Unlock()
	if mgr != nil {
		for _, v := range mgr.List() {
			if v.Status == process.StatusRunning {
				active = append(active, map[string]any{"taskId": v.ID, "kind": "command", "startedAt": v.StartedAt})
			}
		}
	}
	for _, p := range s.subagents.Runs(id) {
		if task, visible := p.Snapshot(); visible && task.Status == "running" {
			active = append(active, map[string]any{"taskId": task.ID, "kind": "subagent", "startedAt": task.StartedAt})
		}
	}
	for i := range pending.Approvals {
		pending.Approvals[i].Arguments = controlBrief(pending.Approvals[i].Arguments, 600)
	}
	return map[string]any{"session": session, "runId": runID, "paused": held, "queue": q, "pending": pending, "active": active, "todos": todos, "usage": usage}, nil
}

// 先冻结接力；用户草稿和晚到的后台通知保留，恢复前绝不自动开始另一轮。
func (s *Service) stopWhole(ctx context.Context, id string, expected uint64) (any, error) {
	s.mu.Lock()
	run := s.sessions[id]
	if expected != 0 && (run == nil || run.target.RunID != expected) {
		s.mu.Unlock()
		return nil, errSteeringTurnChanged
	}
	if s.held[id] || s.closed.Load() || run != nil && run.deleting {
		s.mu.Unlock()
		return nil, errors.New("会话正在停止、删除或关闭")
	}
	s.held[id] = true
	mgr := s.procs[id]
	rejected := s.detachScheduledLocked(id)
	for i := range s.queue[id] {
		s.queue[id][i].Steer = false
	}
	s.queueRevision++
	s.mu.Unlock()
	s.rejectScheduled(rejected, "会话已停止，未追加")
	defer func() { s.mu.Lock(); s.held[id] = false; s.mu.Unlock(); s.emitQueue(id, false) }()
	var failures []error
	if run != nil {
		if err := s.Stop(id); err != nil && s.IsRunning(id) {
			failures = append(failures, err)
		}
	} else if _, err := s.store.CancelSessionAsks(ctx, id); err != nil {
		failures = append(failures, err)
	}
	if mgr != nil {
		for _, task := range mgr.List() {
			if task.Status != process.StatusRunning {
				continue
			}
			if _, err := mgr.RequestStop(task.ID); err != nil {
				failures = append(failures, err)
			}
		}
	}
	for _, p := range s.subagents.Runs(id) {
		if err := s.subagents.Stop(p.ID()); err != nil {
			failures = append(failures, err)
		}
	}
	if err := errors.Join(failures...); err != nil {
		return nil, fmt.Errorf("接力已暂停，部分停止请求失败：%w", err)
	}
	return map[string]any{"sessionId": id, "paused": true, "status": "stop_requested", "queued": s.PendingMessages(id)}, nil
}

func (s *Service) sessionHeld(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, held := s.held[id]
	return held
}

func (s *Service) resumeWhole(ctx context.Context, id string) error {
	s.mu.Lock()
	stopping, held := s.held[id]
	if !held || stopping || s.sessions[id] != nil || s.closed.Load() {
		s.mu.Unlock()
		return errors.New("会话未暂停、尚未停止或正在退出")
	}
	delete(s.held, id)
	kick := len(s.queue[id]) > 0
	if kick {
		s.claimRunLocked(context.WithoutCancel(ctx), id, nil, nil)
	}
	s.queueRevision++
	s.mu.Unlock()
	if kick {
		s.finishRun(id, context.WithoutCancel(ctx))
	} else {
		s.emitQueue(id, false)
	}
	return nil
}
