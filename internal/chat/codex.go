package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/cli"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/skills"
	"lathe/internal/store"
	"lathe/internal/tools"
)

type CodexSandboxState struct {
	ProviderID string `json:"providerId"`
	Enabled    bool   `json:"enabled"`
}

// SetCodexSandbox changes the next native session binding, not a running process.
func (s *Service) SetCodexSandbox(ctx context.Context, sessionID, providerID string, enabled bool) error {
	if sessionID == "" || providerID == "" {
		return errors.New("请选择使用 Codex CLI 的会话")
	}
	err := s.store.SetCodexSandbox(ctx, sessionID, providerID, enabled)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("当前会话未使用该 Codex CLI 供应商，请刷新后重试")
	}
	return err
}

// The protocol reader owns all fields except the atomic display watermark.
// CloseModel joins it before the ADK consumer calls finish.
type codexProgress struct {
	service     *Service
	ctx         context.Context
	input       store.Message
	binding     store.CodexBinding
	scope       string
	modelID     string
	cards       []events.Tool
	contextUsed atomic.Int64
	charges     events.CodexTokens
	manual      bool
	run         *runningSession
}

func (s *Service) bindCodex(ctx context.Context, session store.Session, input store.Message, work string, policy extensionPolicy, model *turnModel, searches *searchTurn, delivery *steeringDelivery) (*codexProgress, error) {
	p, client, err := s.codexSession(ctx, session, input, work, policy, model.creds, false)
	if err != nil {
		return nil, err
	}
	enabled, err := s.store.CodexSandboxEnabled(ctx, session.ID, session.ProviderID)
	if err != nil {
		return nil, fmt.Errorf("读取 Codex 沙箱设置失败：%w", err)
	}
	client.DisableSandbox = !enabled
	client.SearchItem = func(record events.SearchRecord) {
		p.trackControl(record.ID, record.Codex)
		searches.observe(record)
	}
	client.Cancels = make(cli.CodexCancels)
	wake := make(chan struct{}, 1)
	s.mu.Lock()
	if run := s.sessions[session.ID]; run != nil {
		run.codexSteer = wake
		run.codexMedia = delivery.codexMedia
		s.wakeCodexLocked(session.ID)
		p.run = run
		run.codexCancels = client.Cancels
		run.codexCards = make(map[string]events.CodexControl)
		run.codexTools = []events.Tool{}
	}
	s.mu.Unlock()
	client.SteerReady = wake
	client.NextSteer = func() (cli.CodexSteer, error) {
		batch := s.takeSteering(session.ID, input.Seq, false, false)
		if len(batch) == 0 {
			// 与原生 taskDelivery 使用同一预算，原生线程自行管理历史压缩。
			return p.nextTask(ctx, delivery.limit-1)
		}
		// Only invoked between dynamic calls. Use a separate delivery cursor:
		// the ADK consumer owns its assistant buffers and batch offsets.
		d := steeringDelivery{codexMedia: delivery.codexMedia, service: s, id: session.ID, searches: searches, files: delivery.files}
		messages, err := d.appendInputs(ctx, input.Seq, batch)
		return cli.CodexSteer{Messages: messages}, err
	}
	if err := provider.BindCodex(model.client, client); err != nil {
		return nil, err
	}
	return p, nil
}

// Only the live CLI reader can reserve a batch, between dynamic tool calls.
// A missing receipt must not let finishRun blindly repeat the input.
func (p *codexProgress) nextTask(ctx context.Context, budget int) (cli.CodexSteer, error) {
	s, id, seq := p.service, p.input.SessionID, p.input.Seq
	batch, err := s.prepareTaskBatch(ctx, id, seq, nil, budget)
	if err != nil || batch == nil {
		return cli.CodexSteer{}, err
	}
	if !p.reserveTasks(batch.rows) {
		return cli.CodexSteer{}, nil
	}

	return cli.CodexSteer{
		Messages: []*schema.Message{batch.input},
		ResolveTask: func(accepted bool) error {
			if !accepted {
				// Definitely not submitted: leave the original FIFO for the normal handoff.
				p.releaseTasks()
				return nil
			}
			// An acknowledgement can race Stop. It still belongs to this execution
			// and must be committed before the model is closed and the slot released.
			_, err := s.commitTaskBatch(ctx, id, seq, batch)
			return err
		},
	}, nil
}

func (p *codexProgress) reserveTasks(rows []store.Message) bool {
	s, id := p.service, p.input.SessionID
	s.mu.Lock()
	defer s.mu.Unlock()
	run, q := s.sessions[id], s.queue[id]
	if _, held := s.held[id]; held {
		return false
	}
	if run == nil || run != p.run || run.activeUserSeq != p.input.Seq || run.stopped || run.sealed || run.ended ||
		run.finalizing || run.deferredTask != nil || len(q) < len(rows) {
		return false
	}
	// A guide can take priority while the source checks are reading SQLite.
	for i, row := range rows {
		if q[i].task != row.Task || !q[i].readyTask() {
			return false
		}
	}
	for i := range rows {
		q[i].codexTaskSeq = p.input.Seq
	}
	run.deferredTask = q[0].task
	return true
}

func (p *codexProgress) releaseTasks() {
	s := p.service
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queue[p.input.SessionID]
	for i := range q {
		if q[i].codexTaskSeq == p.input.Seq {
			q[i].codexTaskSeq = 0
		}
	}
	p.run.deferredTask = nil
}

func (s *Service) compactCodex(ctx context.Context, session store.Session) (CompactResult, error) {
	input, err := s.store.CodexInput(ctx, session.ID)
	if err != nil {
		return CompactResult{}, err
	}
	if input.ID == "" {
		return CompactResult{}, errors.New("请先发送一条消息，建立 Codex 线程")
	}
	work, err := s.effectiveWorkDir(ctx, session.ID)
	if err != nil {
		return CompactResult{}, err
	}
	policy, err := s.extensionPolicy(ctx, work)
	if err != nil {
		return CompactResult{}, err
	}
	creds, _, err := s.credentials(ctx, session.ProviderID, session.ModelID, session.Reasoning)
	if err != nil {
		return CompactResult{}, err
	}
	p, client, err := s.codexSession(ctx, session, input, work, policy, creds, true)
	if err != nil {
		return CompactResult{}, err
	}
	prefs, err := s.sessionPreferences(ctx, session.ID)
	if err != nil {
		return CompactResult{}, err
	}
	sections, err := s.chatInstructions(ctx, session.ID, work, prefs, nil, false, creds)
	if err != nil {
		return CompactResult{}, err
	}
	run, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err = cli.CompactCodex(run, creds.CLIOptions(), client, sections.text())
	err = errors.Join(err, p.finish(&turnUsage{}, err != nil))
	if err != nil {
		return CompactResult{}, err
	}
	// The protocol provides an item ID, not a textual Lathe summary or a
	// message boundary. Keep the visible history and Lathe summary intact.
	return CompactResult{Native: true}, nil
}

func (s *Service) codexSession(ctx context.Context, session store.Session, input store.Message, work string, policy extensionPolicy, creds provider.Credentials, manual bool) (*codexProgress, *cli.CodexSession, error) {
	b, err := s.store.CodexCheckpoint(ctx, input, false)
	if err != nil {
		return nil, nil, err
	}
	if !manual && b.ThreadID == "" {
		b, err = s.store.CodexCheckpoint(ctx, input, true)
		if err != nil {
			return nil, nil, err
		}
	}
	cards, err := s.store.CodexCards(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	options := creds.CLIOptions()
	identity := strings.Join([]string{work, session.ProviderID, session.ModelID, options.Source, options.BaseURL, options.Model}, "\x00")
	if options.CodexAccountID != "" {
		identity += "\x00" + options.CodexAccountID + "\x00" + options.CodexProfile.Generation
	}
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	if b.Scope != scope {
		if manual {
			return nil, nil, errors.New("当前账号、模型或工作区还没有可压缩的 Codex 线程，请先发送消息")
		}
		b = store.CodexBinding{}
	}
	p := &codexProgress{service: s, ctx: context.WithoutCancel(ctx), input: input, binding: b, scope: scope, modelID: session.ModelID, manual: manual, cards: cards}
	p.contextUsed.Store(b.Context)
	warn := func(err error) {
		// An unavailable extension does not terminate the live assistant bubble.
		s.emitter.Emit(events.NameGenerationWarning, events.Error{SessionID: session.ID, Message: err.Error()})
	}
	items, errs := s.loadSkills(work, policy)
	for _, err := range errs {
		warn(err)
	}
	active := make(map[string]bool, len(items))
	for _, item := range items {
		active[cli.SkillPath(item.Path)] = true
	}
	approve := s.approverFor(session)
	client := &cli.CodexSession{
		WorkDir: work, Home: filepath.Join(s.cfg.DataDir, "codex", scope), ProviderID: session.ProviderID,
		ThreadID: b.ThreadID, Fingerprint: b.Fingerprint, ForkThrough: b.ForkThrough, ForkBefore: b.ForkBefore,
		Approval: session.Approval, Search: creds.WebSearch,
		SkillRoots: []string{skills.ProjectDir(work), skills.GlobalDir(s.cfg.DataDir)}, ActiveSkills: active,
		Bind: p.bind, Usage: p.account, Tool: p.tool, Plan: p.plan,
		Warning: warn,
		Reconnecting: func(attempt, limit int, reason error) {
			// Codex already owns this attempt. Do not resubmit or log the raw notification.
			s.emitRetry(session.ID, attempt, limit, reason, 0)
		},
		Compaction: func(done bool) {
			if done {
				if !manual {
					s.finishCompaction(session.ID)
				}
				return
			}
			s.reportCompaction(events.Compacting{SessionID: session.ID, Model: creds.ModelName, Manual: manual, Native: true, StartedAt: time.Now().UnixMilli()})
		},
		Approve: func(callCtx context.Context, name, args string) (bool, error) {
			policy := agent.PolicyExec
			if name == "codex_patch" {
				policy = agent.PolicyWrite
			}
			decision, err := approve(callCtx, agent.ApprovalRequest{ToolName: name, Arguments: args, Policy: policy, Once: true})
			return decision.Approved, err
		},
	}
	return p, client, nil
}

func (p *codexProgress) bind(thread, turn, fingerprint string, fresh bool) error {
	b := p.binding
	if fresh {
		b = store.CodexBinding{Reasoning: b.Reasoning}
	}
	if b.FirstTurnID == "" || b.ForkBefore != "" {
		b.FirstTurnID = turn
		b.Before = b.Total
	}
	b.Scope, b.ThreadID, b.TurnID, b.Fingerprint = p.scope, thread, turn, fingerprint
	b.ModelID = p.modelID
	b.ForkBefore, b.ForkThrough = "", ""
	if err := p.service.store.BindCodexTurn(p.ctx, p.input, b); err != nil {
		return fmt.Errorf("保存 Codex 线程失败：%w", err)
	}
	p.binding = b
	p.contextUsed.Store(b.Context)
	return nil
}

func (p *codexProgress) account(u cli.CodexUsage) error {
	b, d, err := p.service.store.SettleCodex(p.ctx, p.input, p.binding, u.Total, u.Last.Total, u.Window)
	if err != nil {
		return fmt.Errorf("保存 Codex 用量失败：%w", err)
	}
	if b == p.binding {
		return nil
	}
	p.binding = b
	p.contextUsed.Store(b.Context)
	p.charges.Input += d.Input
	p.charges.Output += d.Output
	p.charges.Cached += d.Cached
	p.service.publishUsage(p.ctx, p.input.SessionID, turnUsage{native: p, prompt: p.charges.Input, completion: p.charges.Output, cached: p.charges.Cached, context: b.Context})
	return nil
}

func (p *codexProgress) tool(card events.Tool) error {
	card.SessionID, card.UserSeq = p.input.SessionID, p.input.Seq
	// Item IDs such as "diff" are scoped to a Codex turn, not to a chat.
	card.CallID = "codex:" + p.binding.TurnID + ":" + strings.TrimPrefix(card.CallID, "codex:")
	i := slices.IndexFunc(p.cards, func(c events.Tool) bool { return c.CallID == card.CallID })
	if i < 0 {
		i = len(p.cards)
		p.cards = append(p.cards, events.Tool{})
	}
	card.Index = i
	previous := p.cards[i]
	persist := previous.CallID == "" || card.Status != events.ToolStatusRunning ||
		(previous.Codex == nil) != (card.Codex == nil) ||
		(previous.Codex != nil && card.Codex != nil && *previous.Codex != *card.Codex)
	p.cards[i] = card
	p.trackControl(card.CallID, card.Codex)
	if persist {
		if err := p.service.store.SaveCodexCards(p.ctx, p.input, p.cards); err != nil {
			return fmt.Errorf("保存 Codex 工具记录失败：%w", err)
		}
	}
	// A manual compaction owns a separate execution slot. Its progress is
	// reported by agent:compacting, not a new assistant stream.
	if !p.manual {
		p.service.emitRunTool(card)
	}
	return nil
}

// Native commands and Lathe dynamic tools share the visible timeline. Retain
// the latest emitted state while the turn runs, without writing every delta
// to SQLite or granting controls from a replayed history row.
func (s *Service) emitRunTool(card events.Tool) {
	s.mu.Lock()
	run := s.sessions[card.SessionID]
	if run != nil && run.activeTools != nil && !run.ended && run.activeUserSeq == card.UserSeq && card.CallID != "" {
		if card.Status == events.ToolStatusRunning {
			run.activeTools[card.CallID] = card
		} else {
			delete(run.activeTools, card.CallID)
		}
	}
	if run != nil && run.codexTools != nil && !run.ended && run.activeUserSeq == card.UserSeq && card.CallID != "" {
		i := slices.IndexFunc(run.codexTools, func(t events.Tool) bool { return t.CallID == card.CallID })
		if i < 0 {
			run.codexTools = append(run.codexTools, card)
		} else {
			run.codexTools[i] = card
		}
	}
	s.mu.Unlock()
	s.emitter.Emit(events.NameAgentTool, card)
}

// 只从本轮协议回调登记操作，历史卡片不能授予取消或停止权限。
func (p *codexProgress) trackControl(callID string, control *events.CodexControl) {
	if p.run == nil {
		return
	}
	p.service.mu.Lock()
	defer p.service.mu.Unlock()
	if control == nil {
		delete(p.run.codexCards, callID)
		return
	}
	p.run.codexCards[callID] = *control
}

func (p *codexProgress) plan(items []events.TodoItem) error {
	list, err := p.service.sessionTodoList(p.ctx, p.input.SessionID)
	if err != nil {
		return err
	}
	next := make([]tools.TodoItem, 0, len(items))
	for _, item := range items {
		next = append(next, tools.TodoItem(item))
	}
	if err = list.Replace(next); err != nil {
		return err
	}
	p.service.emitTodos(p.input.SessionID, next)
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return p.tool(events.Tool{CallID: "codex:steps", ToolName: "codex_plan", Status: events.ToolStatusOK, Content: string(raw)})
}

func (p *codexProgress) finish(u *turnUsage, failed bool) error {
	u.context = p.contextUsed.Load()
	u.prompt, u.completion, u.cached = p.charges.Input, p.charges.Output, p.charges.Cached
	if !p.manual {
		p.service.mu.Lock()
		unresolved := p.run != nil && p.run.deferredTask != nil
		if p.run != nil {
			p.run.codexCards = nil
			p.run.codexCancels = nil
		}
		p.service.mu.Unlock()
		if unresolved {
			p.service.emitter.Emit(events.NameGenerationWarning, events.Error{SessionID: p.input.SessionID,
				Message: "Codex 后台结果交付未能完整确认。结果已保留，后续只补记到会话，不会自动重发。"})
		}
		p.service.finishCompaction(p.input.SessionID)
	}
	changed := false
	for i, card := range p.cards {
		if card.Status != events.ToolStatusRunning {
			continue
		}
		card.Status = events.ToolStatusInterrupted
		card.Codex = nil
		if !failed {
			card.Status = events.ToolStatusError
			card.Error = "Codex 未报告终态"
		}
		p.cards[i] = card
		if !p.manual {
			p.service.emitRunTool(card)
		}
		changed = true
	}
	if changed {
		return p.service.store.SaveCodexCards(p.ctx, p.input, p.cards)
	}
	return nil
}

// A restored ask ends in tool results. New user messages, queued task batches
// and steering are marked before the ADK appends additional pending input.
func markCodexInputs(history []*schema.Message, count int) {
	for _, m := range history {
		if m != nil && m.Role == schema.User {
			useCodexAttachments(m)
		}
	}
	if len(history) == 0 {
		return
	}
	start := len(history) - count
	if start < 0 {
		return
	}
	if history[start].Role == schema.Tool {
		for start > 0 && history[start-1].Role == schema.Tool {
			start--
		}
	}
	cli.MarkCodexInput(history[start])
}

func useCodexAttachments(m *schema.Message) {
	if content, ok := m.Extra["lathe.nativeAttachments"].(string); ok {
		m.Content = content
	}
}
