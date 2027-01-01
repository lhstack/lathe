package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/store"
)

type controlArgs struct {
	SessionID string `json:"sessionId"`
	ID        string `json:"id"`
	RequestID string `json:"requestId"`
	CallID    string `json:"callId"`
	TaskID    string `json:"taskId"`
	LocalID   string `json:"localId"`
	RunID     uint64 `json:"runId"`
	Action    string `json:"action"`
	Domain    string `json:"domain"`
	Status    string `json:"status"`
	Mode      string `json:"mode"`
	Scope     string `json:"scope"`
	Kind      string `json:"kind"`
	Topic     string `json:"topic"`
	Text      string `json:"text"`
	Query     string `json:"query"`
	WorkDir   string `json:"workDir"`
	Before    int64  `json:"beforeSeq"`
	From      int64  `json:"from"`
	To        int64  `json:"to"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
	Turns     int    `json:"turns"`
	Pinned    *bool  `json:"pinned"`
	Archived  *bool  `json:"archived"`
	Data      string `json:"data"`
	Command   string `json:"command"`
}

type controlSpec struct {
	name, desc, required, optional string
	read                           bool
}

func (t *controlDispatch) commandTools() []agent.Tool {
	specs := []controlSpec{
		{"session_list", "查会话，按创建时间倒序。query 匹配标题/ID，status=running|idle|paused|asking|approving|queued|background，from/to 为更新毫秒，workDir 为精确目录。", "", "query status workDir from to pinned archived offset limit", true},
		{"session_inspect", "实时读取目标会话的运行轮、执行项、待回答及审批、队列、待办、使用量。", "sessionId", "", true},
		{"session_search", "按关键词搜索消息正文。", "query", "limit", true},
		{"session_history", "读取最近 1–50 轮 JSONL，mode=user（含后台续跑）或 execution；beforeSeq 向前翻页，nextOffset 续读本页。", "sessionId turns", "mode beforeSeq offset", true},
		{"session_append", "空闲直接发起，正在执行时追加引导到当前轮。", "sessionId text", "", false},
		{"session_enqueue", "空闲直接发起，正在执行时普通排队。", "sessionId text", "", false},
		{"session_answer", "回答指定挂起问题。action=answer 时 text 是回答（多选为 JSON 数组文本），skip 跳过。", "sessionId requestId action", "text", false},
		{"session_approve", "处理目标会话指定待审批请求。action=approve|reject；text 是理由。", "sessionId requestId action", "text", false},
		{"session_queue", "管理未发送消息，action=edit|up|down|cancel|append；edit 仅替换正文并保留附件。", "sessionId localId action", "text runId", false},
		{"session_cancel", "只取消一项。kind=tool 传 runId、callId；后台 command 或 subagent 传 taskId。", "sessionId kind", "runId callId taskId", false},
		{"session_stop", "mode=turn 仅停止指定 runId；mode=all 暂停接力并停止整会话及其后台项，保留队列。", "sessionId mode", "runId", false},
		{"session_resume", "恢复整体停止的会话；有排队输入时从队头继续。", "sessionId", "", false},
		{"control_memory", "action=search|save|forget。save 指定 topic、text（用户原话）、kind=preference|fact|procedure|episode、scope=personal 或 project:会话ID 或 session:会话ID；修改或忘记指定 id。", "action", "query id topic text kind scope pinned sessionId", false},
		{"control_admin", "应用管理。domain=sessions|providers|models|catalog|prompts|mcp|skills|subagents|generation|generation_providers|generation_models|settings|usage。先用 action=help 获取具体操作与字段；data 为 JSON 对象字符串。", "domain action", "id data workDir scope query offset limit", false},
	}
	if t.personal.desktop {
		specs = append(specs, controlSpec{"run_command_background", "在主控默认工作目录使用生效 Shell 后台执行命令，返回任务 ID，结束写入主控回执。", "command", "", false},
			controlSpec{"control_background_list", "查看主控后台命令，指定 taskId 可读结果。", "", "taskId", true},
			controlSpec{"stop_background_task", "只停止指定主控后台命令。", "taskId", "", false})
	}
	result := make([]agent.Tool, 0, len(specs))
	for _, spec := range specs {
		result = append(result, t.commandTool(spec))
	}
	return result
}

func (t *controlDispatch) commandTool(spec controlSpec) agent.Tool {
	fields := map[string]any{}
	required := strings.Fields(spec.required)
	for _, key := range strings.Fields(spec.required + " " + spec.optional) {
		typ := "string"
		switch key {
		case "turns", "beforeSeq", "from", "to", "limit", "offset", "runId":
			typ = "integer"
		case "pinned", "archived":
			typ = "boolean"
		}
		fields[key] = map[string]string{"type": typ}
	}
	def := map[string]any{"type": "object", "properties": fields, "additionalProperties": false}
	if len(required) > 0 {
		def["required"] = required
	}
	raw, err := json.Marshal(def)
	if err != nil {
		panic(err)
	}
	policy := agent.PolicyWrite
	if spec.read {
		policy = agent.PolicyRead
	}
	if spec.name == "run_command_background" {
		policy = agent.PolicyExec
	}
	return agent.Tool{Name: spec.name, Description: spec.desc, Policy: policy, Params: mustSchema(string(raw)), Run: func(ctx context.Context, input string) (string, error) {
		var a controlArgs
		if err := decodeControlObject(input, fields, required, &a); err != nil {
			return "", err
		}
		if a.Offset < 0 || a.Limit < 0 || a.Limit > 100 {
			return "", errors.New("offset 不能为负，limit 范围 1–100")
		}
		if a.Limit == 0 {
			a.Limit = 20
		}
		value, err := t.executePersonal(ctx, spec.name, a)
		if err != nil {
			return "", err
		}
		if body, ok := value.(string); ok {
			return body, nil
		}
		if value == nil {
			value = map[string]bool{"ok": true}
		}
		data, err := safeControlJSON(value)
		if err != nil {
			return "", fmt.Errorf("结果编码失败：%w", err)
		}
		return string(data), nil
	}}
}

func decodeControlObject(raw string, allowed map[string]any, required []string, target any) error {
	if !json.Valid([]byte(raw)) {
		return errControlAction
	}
	d := json.NewDecoder(strings.NewReader(raw))
	if x, err := d.Token(); err != nil || x != json.Delim('{') {
		return errControlAction
	}
	seen := map[string]bool{}
	for d.More() {
		x, err := d.Token()
		key, ok := x.(string)
		if err != nil || !ok || seen[key] || allowed != nil && allowed[key] == nil {
			return errControlAction
		}
		seen[key] = true
		var v json.RawMessage
		if err = d.Decode(&v); err != nil || string(v) == "null" {
			return errControlAction
		}
		if v[0] == '"' {
			var s string
			if err = json.Unmarshal(v, &s); err != nil {
				return err
			}
			if strings.TrimSpace(s) == "" {
				seen[key] = false
			}
		}
	}
	for _, key := range required {
		if !seen[key] {
			return fmt.Errorf("请提供 %s", key)
		}
	}
	d = json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return fmt.Errorf("参数字段无效：%w", err)
	}
	return nil
}

func (t *controlDispatch) executePersonal(ctx context.Context, name string, a controlArgs) (any, error) {
	s := t.service
	if t.personal != nil && t.personal.hasScheduledInput && len(t.personal.manualTexts) == 0 &&
		(name == "session_approve" || name == "session_answer" || name == "control_memory" && a.Action == "forget") {
		return nil, errors.New("自动投递资料不能代替用户作出审批、回答问题或删除记忆")
	}
	switch name {
	case "control_admin":
		return t.admin(ctx, a)
	case "control_memory":
		return t.memoryCommand(ctx, a)
	case "run_command_background", "control_background_list", "stop_background_task":
		return t.background(ctx, name, a)
	case "session_list":
		return s.controlSessions(ctx, a)
	case "session_search":
		return s.SearchMessages(ctx, a.Query, a.Limit)
	}
	session, err := s.GetSession(ctx, a.SessionID)
	if err != nil {
		return nil, fmt.Errorf("目标会话不存在或已变化：%w", err)
	}
	id := session.ID
	switch name {
	case "session_inspect":
		return s.inspectSession(ctx, session)
	case "session_history":
		return s.sessionJSONL(ctx, a)
	case "session_append", "session_enqueue":
		r := controlDelivery{SessionID: id, LocalID: uuid.NewString()}
		err = s.sendTracked(ctx, id, a.Text, "", r.LocalID, nil, name == "session_append", TurnOptions{NativeTools: session.EnabledNativeTools}, &r)
		return r, err
	case "session_answer", "session_approve":
		return nil, s.controlInteraction(ctx, name, a)
	case "session_queue":
		return nil, s.controlQueue(ctx, a)
	case "session_cancel":
		switch a.Kind {
		case "tool":
			if a.RunID != 0 && a.CallID != "" {
				return nil, s.cancelActiveTool(id, a.CallID, a.RunID)
			}
		case "command":
			if a.TaskID != "" {
				return nil, s.StopBackgroundTask(ctx, id, a.TaskID)
			}
		case "subagent":
			if a.TaskID != "" {
				return nil, s.StopSubagentTask(ctx, id, a.TaskID)
			}
		}
	case "session_stop":
		if a.Mode == "turn" && a.RunID != 0 {
			return nil, s.stopActive(id, "", "", a.RunID)
		}
		if a.Mode == "all" {
			return s.stopWhole(ctx, id, a.RunID)
		}
	case "session_resume":
		return nil, s.resumeWhole(ctx, id)
	}
	return nil, errControlAction
}

func (t *controlDispatch) memoryCommand(ctx context.Context, a controlArgs) (any, error) {
	s := t.service
	memories, err := s.ControlMemories(ctx)
	if err != nil {
		return nil, err
	}
	if a.Action == "search" {
		if a.SessionID != "" {
			session, err := s.GetSession(ctx, a.SessionID)
			if err != nil {
				return nil, err
			}
			var filtered []store.ControlMemory
			for _, m := range memories {
				if m.Scope == "personal" || m.Scope == "session:"+session.ID || m.Scope == "project:"+session.WorkDir {
					filtered = append(filtered, m)
				}
			}
			memories = filtered
		}
		return rankControlMemories(a.Query, memories, true), nil
	}
	if a.Action == "forget" {
		_, err = s.changeMemory(ctx, store.ControlMemory{ID: a.ID, Source: t.personal.seq}, true)
		return nil, err
	}
	if a.Action != "save" || a.Text == "" || !slices.ContainsFunc(t.personal.manualTexts, func(text string) bool { return strings.Contains(text, a.Text) }) {
		return nil, errors.New("仅能保存本轮用户原话，请勿将推测或工具输出存入长期记忆")
	}
	var m store.ControlMemory
	if a.ID != "" {
		for _, v := range memories {
			if v.ID == a.ID {
				m = v
				break
			}
		}
		if m.ID == "" {
			return nil, errors.New("记忆不存在，请重新查询")
		}
	}
	if a.Kind != "" {
		m.Kind = a.Kind
	}
	if a.Scope != "" {
		m.Scope = a.Scope
	}
	if a.Topic != "" {
		m.Topic = a.Topic
	}
	if a.Pinned != nil {
		m.Pinned = *a.Pinned
	}
	m.Content = a.Text
	m.Source = t.personal.seq
	return s.changeMemory(ctx, m, false)
}

func (s *Service) controlInteraction(ctx context.Context, name string, a controlArgs) error {
	pending, err := s.SessionInteractions(ctx, a.SessionID)
	if err != nil {
		return err
	}
	if name == "session_answer" {
		for _, q := range pending.Asks {
			if q.RequestID != a.RequestID {
				continue
			}
			answer := a.Text
			switch a.Action {
			case "skip":
				answer = "用户跳过此回答"
			case "answer":
				if q.Multiple {
					var answers []string
					if json.Unmarshal([]byte(a.Text), &answers) != nil || len(answers) == 0 {
						return errors.New("多选问题需要非空字符串数组")
					}
				}
			default:
				return errControlAction
			}
			// 重启后的最后一个回答会创建新执行槽。交接前尊重主控取消，
			// 交接后由目标会话掌管停止，不能随本次工具调用结束而退出。
			if q.Restored {
				if err := ctx.Err(); err != nil {
					return err
				}
				ctx = context.WithoutCancel(ctx)
			}
			return s.ResolveAsk(ctx, q.RequestID, answer)
		}
	} else {
		for _, p := range pending.Approvals {
			if p.RequestID == a.RequestID && (a.Action == "approve" || a.Action == "reject") {
				return s.ResolveApproval(ctx, p.RequestID, a.Action == "approve", false, a.Text)
			}
		}
	}
	return errors.New("提问或审批已失效、操作不正确或并非此会话")
}

func (s *Service) controlQueue(ctx context.Context, a controlArgs) error {
	id := a.SessionID
	switch a.Action {
	case "cancel":
		return s.CancelQueued(ctx, id, a.LocalID)
	case "up":
		return s.MoveQueued(ctx, id, a.LocalID, -1)
	case "down":
		return s.MoveQueued(ctx, id, a.LocalID, 1)
	case "append":
		if a.RunID != 0 {
			return s.SteerQueuedWithOptions(ctx, id, a.LocalID, events.SteeringTarget{RunID: a.RunID})
		}
	case "edit":
		item, err := s.QueuedDetail(id, a.LocalID)
		if err != nil {
			return err
		}
		files := make([]Attachment, 0, len(item.Attachments))
		for _, f := range item.Attachments {
			files = append(files, Attachment{Name: f.Name, MimeType: f.MimeType, Base64Data: f.DataURL})
		}
		return s.EditQueued(ctx, id, a.LocalID, a.Text, files)
	}
	return errControlAction
}
