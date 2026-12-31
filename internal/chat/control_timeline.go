package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"lathe/internal/events"
	"lathe/internal/store"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// 在真实发射点记录离散事件。正文来自消息表；不另存 delta、推理、附件或审批参数。
type controlTimeline struct {
	store    *store.Store
	next     Emitter
	heads    sync.Map
	failures sync.Map
}

func (t *controlTimeline) Emit(name string, payload any) {
	if t.store != nil {
		switch name {
		case events.NameAgentUser, events.NameAgentTask, events.NameAgentTool, events.NameAgentDone,
			events.NameAgentAsk, events.NameAgentApproval, events.NameAgentApprovalClosed, events.NameAgentRetry, events.NameAgentRetryOK,
			events.NameAgentCommand, events.NameAgentSubagent, events.NameAgentSearch, events.NameAgentError, events.NameAgentCompacting:
			t.capture(name, payload)
		}
	}
	t.next.Emit(name, payload)
}

func (t *controlTimeline) capture(name string, payload any) {
	// 只从事件结构复制稳定关联键和状态，避免序列化命令输出、附件和搜索全文。
	var meta struct {
		Session  string `json:"sessionId"`
		Seq      int64  `json:"seq,omitempty"`
		Head     int64  `json:"userSeq,omitempty"`
		InTurn   int64  `json:"inTurnSeq,omitempty"`
		ID       string `json:"id,omitempty"`
		Message  string `json:"messageId,omitempty"`
		Call     string `json:"callId,omitempty"`
		Request  string `json:"requestId,omitempty"`
		Local    string `json:"localId,omitempty"`
		Tool     string `json:"toolName,omitempty"`
		Status   string `json:"status,omitempty"`
		Stopped  bool   `json:"stopped,omitempty"`
		Duration int64  `json:"durationMs,omitempty"`
		Origin   string `json:"originId,omitempty"`
		Attempt  int    `json:"attempt,omitempty"`
	}
	var headID string
	switch e := payload.(type) {
	case events.Command:
		if e.Status == "" || e.Status == "running" || e.OriginID == "" {
			return
		}
		meta.Session, meta.ID, meta.Status, meta.Origin = e.SessionID, e.ID, e.Status, e.OriginID
		headID = e.OriginID
	case events.Subagent:
		if e.Removed || e.Status == "" || e.Status == "running" || e.OriginID == "" {
			return
		}
		meta.Session, meta.ID, meta.Status, meta.Origin = e.SessionID, e.ID, e.Status, e.OriginID
		headID = e.OriginID
	case events.Tool:
		meta.Session, meta.Head, meta.Call, meta.Tool, meta.Status, meta.Duration = e.SessionID, e.UserSeq, e.CallID, e.ToolName, e.Status, e.DurationMs
	case events.Search:
		if e.Search.Status == "running" {
			return
		}
		meta.Session, meta.Head, meta.ID, meta.Status = e.SessionID, e.UserSeq, e.Search.ID, e.Search.Status
	case events.User:
		meta.Session, meta.Message, meta.Seq, meta.InTurn, meta.Local = e.SessionID, e.MessageID, e.Seq, e.InTurnSeq, e.LocalID
	case events.Task:
		meta.Session, meta.Message, meta.Seq, meta.InTurn = e.SessionID, e.MessageID, e.Seq, e.InTurnSeq
		meta.Origin, meta.Status, meta.ID = e.Task.OriginID, e.Task.Status, e.Task.ID
	case events.Done:
		meta.Session, meta.Head, meta.Seq, meta.Message, meta.Stopped = e.SessionID, e.UserSeq, e.Seq, e.MessageID, e.Stopped
		switch {
		case e.Stopped:
			meta.Status = "stopped"
		case e.Error != "":
			meta.Status = "error"
		default:
			meta.Status = "ok"
		}
	case events.Ask:
		meta.Session, meta.Request, meta.Call = e.SessionID, e.RequestID, e.CallID
	case events.Approval:
		meta.Session, meta.Request, meta.Call, meta.Tool = e.SessionID, e.RequestID, e.CallID, e.ToolName
	case events.ApprovalClosed:
		meta.Session, meta.Request = e.SessionID, e.RequestID
	case events.Retry:
		meta.Session, meta.Attempt = e.SessionID, e.Attempt
	case events.RetryOK:
		meta.Session = e.SessionID
	case events.Error:
		meta.Session, meta.Local = e.SessionID, e.LocalID
	case events.Compacting:
		if !e.Finished {
			return
		}
		meta.Session, meta.Attempt = e.SessionID, e.Attempt
	default:
		return
	}
	if meta.Session == "" {
		return
	}
	if meta.Head == 0 && (name == events.NameAgentUser || name == events.NameAgentTask) {
		meta.Head = meta.InTurn
		if meta.Head == 0 {
			meta.Head = meta.Seq
		}
	}
	if meta.Head == 0 && headID == "" {
		head, ok := t.heads.Load(meta.Session)
		if !ok {
			return
		}
		meta.Head = head.(int64)
	}
	if name == events.NameAgentDone {
		t.heads.CompareAndDelete(meta.Session, meta.Head)
	}
	body, err := json.Marshal(meta)
	if err == nil {
		err = t.store.AddControlEvent(context.Background(), meta.Session, meta.Head, headID, name, body)
	}
	if err != nil {
		t.failures.Store(meta.Session, err)
	}
}

func (s *Service) sessionJSONL(ctx context.Context, a controlArgs) (string, error) {
	if a.Turns <= 0 || a.Turns > 50 || a.Before < 0 || a.Offset < 0 {
		return "", errors.New("请指定 1–50 轮和非负游标")
	}
	var page store.MessagePage
	var err error
	switch a.Mode {
	case "", "user":
		page, err = s.ListMessagesPage(ctx, a.SessionID, a.Before, a.Turns)
	case "execution":
		page, err = s.store.ExecutionPage(ctx, a.SessionID, a.Before, a.Turns)
	default:
		return "", errors.New("轮次模式必须为 user 或 execution")
	}
	if err != nil {
		return "", err
	}
	bySeq := map[int64][]store.ControlEvent{}
	if n := len(page.Messages); n > 0 {
		es, e := s.store.ControlEvents(ctx, a.SessionID, page.Messages[0].Seq, page.Messages[n-1].Seq)
		if e != nil {
			return "", e
		}
		for _, v := range es {
			bySeq[v.Seq] = append(bySeq[v.Seq], v)
		}
	}
	var b strings.Builder
	var index int
	const maxBytes = 32000
	line := func(v any) error {
		raw, e := json.Marshal(v)
		if e != nil {
			return e
		}
		index++
		if index <= a.Offset {
			return nil
		}
		if b.Len() > 0 && b.Len()+len(raw) > maxBytes {
			return errControlPage
		}
		b.Write(raw)
		b.WriteByte('\n')
		return nil
	}
	_, failed := s.timeline.failures.Load(a.SessionID)
	meta := map[string]any{"type": "page", "sessionId": a.SessionID, "beforeSeq": page.NextBeforeSeq, "hasMore": page.HasMore, "events": "已记录的离散事件，不包含逐字流；旧记录可能缺失", "recordingError": failed}
	if err := s.prepareControlSessionPaths(ctx, a.SessionID, page.Messages); err != nil {
		return "", err
	}
	// 每个轮首后跟本轮离散事件，按 ordinal 排序；消息按真实 seq 排序。
	write := func() error {
		for _, m := range page.Messages {
			if m.Role == "user" || m.Role == store.RoleTask {
				if len(bySeq[m.Seq]) == 0 {
					if e := line(map[string]any{"type": "coverage", "turnSeq": m.Seq, "events": "unavailable"}); e != nil {
						return e
					}
				}
			}
			row := map[string]any{"type": "message", "id": m.ID, "seq": m.Seq, "createdAt": m.CreatedAt, "role": m.Role, "content": controlSafe(m.Content), "callId": m.ToolCallID, "name": m.ToolName, "calls": m.ToolCalls, "native": m.NativeItems, "attachments": m.Attachments, "task": m.Task, "searches": m.Searches, "stopped": m.Stopped, "error": controlSafe(m.Error)}
			// 超长消息分段传输，每段都是合法 JSONL；不截断 JSON 字节或猜测日志。
			raw, e := safeControlJSON(row)
			if e != nil {
				return e
			}
			if len(raw) < 12000 {
				if e = line(json.RawMessage(raw)); e != nil {
					return e
				}
			} else {
				parts := []rune(string(raw))
				for i := 0; i < len(parts); i += 3000 {
					if e = line(map[string]any{"type": "messagePart", "id": m.ID, "seq": m.Seq, "part": i / 3000, "last": i+3000 >= len(parts), "json": string(parts[i:min(i+3000, len(parts))])}); e != nil {
						return e
					}
				}
			}
			for _, v := range bySeq[m.Seq] {
				if e := line(v); e != nil {
					return e
				}
			}
		}
		return nil
	}
	if err = write(); errors.Is(err, errControlPage) {
		meta["nextOffset"] = index - 1
	} else if err != nil {
		return "", err
	}
	header, err := json.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("时间线编码失败：%w", err)
	}
	return string(header) + "\n" + b.String(), nil
}

var errControlPage = errors.New("本页已满")

// 只转换本次查询的消息副本；session_history 不改变主控的文件读取范围。
func (s *Service) prepareControlSessionPaths(ctx context.Context, id string, messages []store.Message) error {
	var dir string
	for i, m := range messages {
		if len(m.Attachments) == 0 {
			continue
		}
		files := slices.Clone(m.Attachments)
		for j, item := range files {
			// 没有工作区副本的旧消息不暴露原件的存储标识。
			files[j].Path, files[j].WorkspacePath = "", ""
			if item.WorkspacePath == "" {
				continue
			}
			if dir == "" {
				work, err := s.effectiveWorkDir(ctx, id)
				if err != nil {
					return fmt.Errorf("获取目标会话工作目录失败：%w", err)
				}
				if work == "" {
					return errors.New("目标会话没有附件工作目录")
				}
				dir, err = filepath.Abs(work)
				if err != nil {
					return fmt.Errorf("解析目标会话工作目录失败：%w", err)
				}
			}
			path, err := controlFileAddress(dir, item.WorkspacePath)
			if err != nil {
				return err
			}
			files[j].Path, files[j].WorkspacePath = path, path
		}
		messages[i].Attachments = files
	}
	return nil
}
