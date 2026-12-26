package subagent

import (
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"lathe/internal/events"
)

const (
	maxTextRunes  = 16 * 1024
	maxTools      = 16
	flushInterval = 100 * time.Millisecond
)

// Progress 和执行任务同寿命。前台等待期间只记录，转后台时一次公布已有内容。
// 同一任务的工具回调可以并行；事件和切换会话查询都取不可变的累计快照。
type Progress struct {
	sessionID string
	publish   func(events.Subagent)
	mu        sync.Mutex
	view      events.Subagent
	visible   bool
	lastSent  time.Time
	timer     *time.Timer
	text      transcript
	before    transcript
	previewed int
}

type transcript struct {
	content, reasoning []rune
}

func newProgress(req Request, task Task, publish func(events.Subagent)) *Progress {
	return &Progress{
		sessionID: req.SessionID, publish: publish,
		view: events.Subagent{
			SessionID: req.SessionID, OriginID: req.OriginID, ID: task.ID,
			AgentID: req.AgentID,
			Name:    excerpt(task.AgentName, 1024), Prompt: excerpt(task.Prompt, 4096),
			Status: StatusRunning, StartedAt: task.StartedAt,
		},
	}
}

func (p *Progress) ID() string { return p.view.ID }

func (p *Progress) SessionID() string { return p.sessionID }

// Anchors 供整轮删除后按真实消息 ID 清理，不复制整个输出窗口。
func (p *Progress) Anchors() (originID, messageID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.view.OriginID, p.view.MessageID
}

// Show 与 finish 谁先发生都可以：极快的任务可以直接发布终态，不会回到运行中。
func (p *Progress) Show() {
	p.mu.Lock()
	p.visible = true
	p.changedLocked(true)
}

func (p *Progress) Snapshot() (events.Subagent, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.visible || p.view.Removed {
		return events.Subagent{}, false
	}
	return p.snapshotLocked(), true
}

func (p *Progress) snapshotLocked() events.Subagent {
	v := p.view
	v.Tools = slices.Clone(v.Tools)
	v.Content = string(p.text.content)
	v.Reasoning = string(p.text.reasoning)
	return v
}

// Append 只接受助手正文和模型公开的推理。保留预览前的窗口，撤回时即使本次
// 尝试超过窗口上限也不会丢掉前一个请求的正文或工具。
func (p *Progress) Append(content, reasoning string, preview bool) {
	if content == "" && reasoning == "" {
		return
	}
	p.mu.Lock()
	if p.view.Removed || p.view.Status != StatusRunning {
		p.mu.Unlock()
		return
	}
	if preview {
		if p.previewed == 0 {
			p.before = transcript{slices.Clone(p.text.content), slices.Clone(p.text.reasoning)}
		}
		p.previewed += len(content) + len(reasoning)
	}
	first := len(p.text.content)+len(p.text.reasoning) == 0
	p.text.content = appendTail(p.text.content, content)
	p.text.reasoning = appendTail(p.text.reasoning, reasoning)
	p.changedLocked(first)
}

// ResolvePreview 返回正式流中已显示的前缀字节数。只有失败后重试才撤回。
func (p *Progress) ResolvePreview(accept bool) int {
	p.mu.Lock()
	size := p.previewed
	if size > 0 && !accept {
		p.text = p.before
	}
	p.before = transcript{}
	p.previewed = 0
	if size > 0 && !accept {
		p.changedLocked(true)
	} else {
		p.mu.Unlock()
	}
	return size
}

func (p *Progress) Retry(attempt int) {
	p.mu.Lock()
	if p.view.Removed || p.view.Status != StatusRunning {
		p.mu.Unlock()
		return
	}
	p.view.Retry = attempt
	p.changedLocked(true)
}

// Tool 与主会话采用相同的调用 ID 配对；只保留最近的调用和有限的输出预览。
func (p *Progress) Tool(tool events.Tool) {
	tool.Arguments = excerpt(tool.Arguments, 1024)
	tool.Content = excerpt(tool.Content, 2048)
	tool.Error = excerpt(tool.Error, 1024)
	p.mu.Lock()
	if p.view.Removed || p.view.Status != StatusRunning {
		p.mu.Unlock()
		return
	}
	tools := p.view.Tools
	i := slices.IndexFunc(tools, func(old events.Tool) bool {
		if tool.CallID != "" {
			return old.CallID == tool.CallID
		}
		return old.Index == tool.Index
	})
	if i >= 0 {
		tools[i] = tool
	} else if tool.Status == events.ToolStatusRunning {
		pos, _ := slices.BinarySearchFunc(tools, tool.Index, func(t events.Tool, index int) int { return t.Index - index })
		tools = slices.Insert(tools, pos, tool)
		if len(tools) > maxTools {
			p.view.OmittedTools++
			tools = slices.Delete(tools, 0, 1)
		}
	}
	p.view.Tools = tools
	p.changedLocked(false)
}

func (p *Progress) finish(task Task) {
	p.mu.Lock()
	p.view.Status, p.view.FinishedAt = task.Status, task.FinishedAt
	p.view.Error = excerpt(task.Error, 2048)
	p.view.Retry = 0
	p.before = transcript{}
	for i, tool := range p.view.Tools {
		if tool.Status == events.ToolStatusRunning {
			p.view.Tools[i].Status = events.ToolStatusInterrupted
		}
	}
	p.changedLocked(true)
}

// Delivered 只标记历史锚点。实时界面的交接由 agent:task 完成，不能再触发一次通知。
func (p *Progress) Delivered(messageID string) {
	p.mu.Lock()
	p.view.MessageID = messageID
	p.view.Revision++
	p.mu.Unlock()
}

// 以已可见的终态为准，避免在任务写入结果但观测仍在运行时删除，也不复制正文。
func (p *Progress) checkFinished(sessionID, agentID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessionID != sessionID || p.view.AgentID != agentID || !p.visible || p.view.Removed {
		return ErrNotFound
	}
	if p.view.Status == StatusRunning {
		return ErrRunning
	}
	return nil
}

// Remove 只撤销观测，不改变执行和结果投递的语义。发出不带正文的删除标记，
// 避免晚到的旧事件或重挂载查询重新显示已删除的任务。
func (p *Progress) Remove() events.Subagent {
	p.mu.Lock()
	v := events.Subagent{ID: p.view.ID, SessionID: p.sessionID, OriginID: p.view.OriginID, Revision: p.view.Revision + 1, Removed: true}
	if p.view.Removed {
		p.mu.Unlock()
		return v
	}
	p.view.Removed = true
	p.stopTimerLocked()
	p.text, p.before = transcript{}, transcript{}
	p.previewed, p.view.Tools = 0, nil
	visible := p.visible
	p.mu.Unlock()
	if visible {
		p.publish(v)
	}
	return v
}

// changedLocked 接管并释放锁。限频只合并中间帧，最后一次变化一定有尾帧；
// 终态、撤回、首字不等计时器。桥接回调可以重入查询，不在锁内调用。
func (p *Progress) changedLocked(immediate bool) {
	p.view.Revision++
	if !p.visible || p.view.Removed {
		p.mu.Unlock()
		return
	}
	if delay := flushInterval - time.Since(p.lastSent); !immediate && delay > 0 {
		if p.timer == nil {
			p.timer = time.AfterFunc(delay, p.flush)
		}
		p.mu.Unlock()
		return
	}
	p.stopTimerLocked()
	p.lastSent = time.Now()
	v := p.snapshotLocked()
	p.mu.Unlock()
	p.publish(v)
}

func (p *Progress) flush() {
	p.mu.Lock()
	if p.timer == nil {
		p.mu.Unlock()
		return
	}
	p.changedLocked(true)
}

func (p *Progress) stopTimerLocked() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

func appendTail(dst []rune, chunk string) []rune {
	if len(chunk) > maxTextRunes*utf8.UTFMax {
		chunk = chunk[len(chunk)-maxTextRunes*utf8.UTFMax:]
	}
	dst = append(dst, []rune(chunk)...)
	if len(dst) <= maxTextRunes {
		return dst
	}
	dst = dst[len(dst)-maxTextRunes:]
	copy(dst, []rune("（较早输出已截断）\n"))
	return dst
}

func excerpt(text string, limit int) string {
	for i := range text {
		if limit == 0 {
			return strings.Clone(text[:i]) + "…（已截断）"
		}
		limit--
	}
	return text
}
