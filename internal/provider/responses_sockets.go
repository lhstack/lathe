package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
)

// ResponseSockets 由宿主持有，跨回合重建模型时仍能取回同一条连接。
// 每会话至多缓存一条。锁只保护所有权交接，握手、收发和关闭均在锁外。
type ResponseSockets struct {
	mu     sync.Mutex
	slots  map[string]*socketSlot
	closed bool
}

const (
	socketIdleTimeout = 5 * time.Minute
	socketMaxAge      = 55 * time.Minute // 为 60 分钟连接上限留出本次生成的时间
	maxIdleSockets    = 16
)

// 活跃时 stop 取消本次等待；空闲时 stop 释放 SDK 连接及定时器。
type socketSlot struct {
	stop      func()
	idle      *socketLink
	idleTimer *time.Timer
}

type socketLink struct {
	conn         *responses.ResponseConnection
	opened       time.Time
	identity     [32]byte
	model        string
	instructions [32]byte
	history      socketHistory
	id           string
}

type socketScope struct {
	pool     *ResponseSockets
	session  string
	identity [32]byte
}

// Drop 在清空、删轮、重做和压缩提交后忘记旧链。正在收尾的调用不能再归还旧连接。
func (p *ResponseSockets) Drop(session string) {
	p.mu.Lock()
	old := p.slots[session]
	delete(p.slots, session)
	p.mu.Unlock()
	if old != nil {
		old.stop()
	}
}

// Close 中断尚未结束的等待，拒绝新的借用，并释放所有空闲连接。
func (p *ResponseSockets) Close() {
	p.mu.Lock()
	p.closed = true
	slots := p.slots
	p.slots = nil
	p.mu.Unlock()
	for _, slot := range slots {
		slot.stop()
	}
}

func newSocketScope(c Credentials) socketScope {
	if c.Responses.Transport != config.TransportWS || c.Compaction || c.OutputSchema != nil ||
		(c.PromptPurpose != "" && c.PromptPurpose != "chat" && c.PromptPurpose != "subagent") {
		return socketScope{}
	}
	pool := c.Sockets
	if pool == nil || c.PromptSessionID == "" {
		// 独立使用的模型只在自身及其 WithTools 副本之间共享。
		pool = &ResponseSockets{}
	}
	identity := sha256.Sum256([]byte(strings.Join([]string{c.Protocol, c.ProviderName, c.BaseURL, c.APIKey, c.ModelName, c.Reasoning,
		c.PromptPurpose, c.PromptCacheKey, c.Responses.InstructionMode, c.Responses.CacheTTL}, "\x00")))
	return socketScope{pool: pool, session: c.PromptSessionID, identity: identity}
}

// 同一会话若出现重叠请求，额外的请求单独建连，不争用对方的读队列。
func (s socketScope) take(ctx context.Context) (context.Context, *socketSlot, *socketLink) {
	p := s.pool
	if p == nil {
		return ctx, nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.slots[s.session]
	if p.closed {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		return stopped, nil, nil
	}
	if old != nil && old.idle == nil {
		return ctx, nil, nil
	}
	if p.slots == nil {
		p.slots = make(map[string]*socketSlot)
	}
	work, cancel := context.WithCancel(ctx)
	slot := &socketSlot{stop: cancel}
	p.slots[s.session] = slot
	if old == nil {
		return work, slot, nil
	}
	old.idleTimer.Stop()
	return work, slot, old.idle
}

// 定时器用槽位身份校验，避免到期回调误关已经借出或更新的连接。
func (s socketScope) release(slot *socketSlot, link *socketLink) {
	p := s.pool
	if slot == nil {
		return
	}
	slot.stop()
	p.mu.Lock()
	if p.slots[s.session] != slot {
		p.mu.Unlock()
		if link != nil {
			link.conn.Abort()
		}
		return
	}
	delete(p.slots, s.session)
	if link == nil {
		p.mu.Unlock()
		return
	}
	var oldest *socketSlot
	var key string
	count := 0
	for id, entry := range p.slots {
		if entry.idle == nil {
			continue
		}
		count++
		if oldest == nil || entry.idle.opened.Before(oldest.idle.opened) {
			oldest, key = entry, id
		}
	}
	if count >= maxIdleSockets {
		delete(p.slots, key)
	}
	idle := &socketSlot{idle: link}
	idle.idleTimer = time.AfterFunc(socketIdleTimeout, func() {
		p.mu.Lock()
		expired := p.slots[s.session] == idle
		if expired {
			delete(p.slots, s.session)
		}
		p.mu.Unlock()
		if expired {
			link.conn.Abort()
		}
	})
	idle.stop = func() { idle.idleTimer.Stop(); link.conn.Abort() }
	p.slots[s.session] = idle
	p.mu.Unlock()
	if count >= maxIdleSockets {
		oldest.stop()
	}
}

// 只保留各输入项的摘要，不让完整历史、工具参数和媒体常驻连接池。
type socketHistory [][32]byte

func (h *socketHistory) appendItems(items []responses.ResponseMediaInputItemUnionParam) error {
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		*h = append(*h, sha256.Sum256(data))
	}
	return nil
}

// 实时工具结果与 SQLite 回放顺序可能不同。只对紧跟同一条助手消息的完整批次，
// 将每个结果的指纹按调用顺序对齐；ID 不唯一或配不齐时沿用严格的逐项比较。
func (h socketHistory) alignToolResults(messages []*schema.Message) {
	start := len(messages)
	for start > 0 && messages[start-1].Role == schema.Tool {
		start--
	}
	results := messages[start:]
	if len(results) < 2 || start == 0 || messages[start-1].Role != schema.Assistant {
		return
	}
	calls := messages[start-1].ToolCalls
	if len(calls) != len(results) || len(h) < len(results) {
		return
	}
	// responseInput 每条工具消息恰好生成一项，包括含多段媒体的结果。
	tail := h[len(h)-len(results):]
	byID := make(map[string][32]byte, len(results))
	for i, result := range results {
		id := result.ToolCallID
		if _, duplicate := byID[id]; duplicate || id == "" {
			return
		}
		byID[id] = tail[i]
	}
	aligned := make(socketHistory, len(calls))
	for i, call := range calls {
		fingerprint, ok := byID[call.ID]
		if !ok {
			return
		}
		aligned[i] = fingerprint
		delete(byID, call.ID)
	}
	copy(tail, aligned)
}

func (l *socketLink) continues(scope socketScope, req responseRequest) bool {
	n := len(l.history)
	return l.identity == scope.identity && l.model == req.Model && time.Since(l.opened) < socketMaxAge &&
		l.instructions == sha256.Sum256([]byte(req.Instructions.Value)) &&
		n > 0 && len(req.history) > n && slices.Equal(l.history, req.history[:n])
}
