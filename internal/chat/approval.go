package chat

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"

	"github.com/cloudwego/eino/compose"
	"github.com/google/uuid"
)

// maxAuditArguments 是写入审批审计的参数长度上限，避免超长命令撑大数据库。
const maxAuditArguments = 4000

// approvalRequester 向前端发起一次确认请求，并等待裁决。
//
// 实现在 Service 上，独立成文件是为了让审批的状态机集中在一处，
// 避免与对话编排的主流程混杂。
type approvalRequester struct {
	emitter Emitter
	store   *store.Store
	mu      sync.Mutex
	// pending 保存正在等待裁决的请求，key 为请求 ID。
	pending map[string]*pendingApproval
	// alwaysAllow 记录已被永久放行的工具，key 为 "会话ID\x00工具名"。
	//
	// 必须按会话隔离：用户在 A 会话点了「总是允许」，不应该让 B 会话静默跟进。
	alwaysAllow map[string]struct{}
}

// pendingApproval 是一次挂起请求的上下文，裁决后用于写审计记录。
type pendingApproval struct {
	sessionID string
	callID    string
	toolName  string
	policy    string
	arguments string
	reply     chan agent.Decision
}

// pendingApprovals 返回某个会话全部挂起中的审批请求，按发起顺序。
//
// 与 asker.list 同理：挂起态只在后端内存里，界面切回来必须能查回去，
// 否则会出现「回合还在阻塞，但界面上既没有审批卡也无法推进」。
func (r *approvalRequester) pendingApprovals(sessionID string) []events.Approval {
	r.mu.Lock()
	defer r.mu.Unlock()

	ids := make([]string, 0, len(r.pending))
	for id, entry := range r.pending {
		if entry.sessionID == sessionID {
			ids = append(ids, id)
		}
	}
	// 请求 id 是 "approval-" + uuid，常数前缀后按字典序即为 uuid 序，
	// 但真正需要的是稳定顺序而非精确时序：同一会话的挂起审批
	// 是串行产生的（工具阻塞等待），因此排序只为输出确定。
	sort.Strings(ids)

	out := make([]events.Approval, 0, len(ids))
	for _, id := range ids {
		entry := r.pending[id]
		out = append(out, events.Approval{
			SessionID: sessionID,
			RequestID: id,
			CallID:    entry.callID,
			ToolName:  entry.toolName,
			Arguments: entry.arguments,
			Policy:    entry.policy,
		})
	}
	return out
}

func newApprovalRequester(emitter Emitter, st *store.Store) *approvalRequester {
	return &approvalRequester{
		emitter:     emitter,
		store:       st,
		pending:     make(map[string]*pendingApproval),
		alwaysAllow: make(map[string]struct{}),
	}
}

// reset 清空会话内的放行记录与挂起请求。
func (r *approvalRequester) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.pending {
		close(entry.reply)
		delete(r.pending, id)
	}
	r.alwaysAllow = make(map[string]struct{})
}

// forgetSession 清空指定会话的放行记录。
//
// 删除会话时调用，只影响该会话，不干扰其他会话的裁决。
func (r *approvalRequester) forgetSession(sessionID string) {
	prefix := sessionID + "\x00"
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.alwaysAllow {
		if strings.HasPrefix(key, prefix) {
			delete(r.alwaysAllow, key)
		}
	}
}

// allowKey 组合会话与工具的放行键。
func allowKey(sessionID, toolName string) string {
	return sessionID + "\x00" + toolName
}

// shouldAsk 判断在给定审批模式下是否需要询问用户。
func shouldAsk(mode, policy string) bool {
	switch config.NormalizeApproval(mode) {
	case config.ApprovalFullAuto:
		return false
	case config.ApprovalAutoEdit:
		// 文件编辑放行，命令仍需确认。
		return policy == agent.PolicyExec
	default: // suggest
		return policy == agent.PolicyWrite || policy == agent.PolicyExec
	}
}

// request 发起一次审批并阻塞等待结果。
//
// 上下文取消时立刻返回错误并清理挂起状态，避免 goroutine 泄漏。
func (r *approvalRequester) request(
	ctx context.Context,
	sessionID, mode string,
	req agent.ApprovalRequest,
) (agent.Decision, error) {
	if !shouldAsk(mode, req.Policy) {
		return agent.Decision{Approved: true}, nil
	}

	r.mu.Lock()
	if _, ok := r.alwaysAllow[allowKey(sessionID, req.ToolName)]; ok {
		r.mu.Unlock()
		return agent.Decision{Approved: true}, nil
	}
	callID := compose.GetToolCallID(ctx)
	requestID := "approval-" + uuid.NewString()
	reply := make(chan agent.Decision, 1)
	r.pending[requestID] = &pendingApproval{
		sessionID: sessionID,
		callID:    callID,
		toolName:  req.ToolName,
		policy:    req.Policy,
		arguments: req.Arguments,
		reply:     reply,
	}
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		delete(r.pending, requestID)
		r.mu.Unlock()
	}()

	r.emitter.Emit(events.NameAgentApproval, events.Approval{
		SessionID: sessionID,
		RequestID: requestID,
		CallID:    callID,
		ToolName:  req.ToolName,
		Arguments: req.Arguments,
		Policy:    req.Policy,
	})

	select {
	case decision, ok := <-reply:
		if !ok {
			return agent.Decision{}, errors.New("chat: approval channel closed")
		}
		if decision.Approved && decision.AlwaysAllow {
			r.mu.Lock()
			r.alwaysAllow[allowKey(sessionID, req.ToolName)] = struct{}{}
			r.mu.Unlock()
		}
		return decision, nil
	case <-ctx.Done():
		return agent.Decision{}, ctx.Err()
	}
}

// resolve 把前端的裁决交给挂起的请求。
func (r *approvalRequester) resolve(ctx context.Context, requestID string, decision agent.Decision) error {
	r.mu.Lock()
	entry, ok := r.pending[requestID]
	if ok {
		// 先摘除再投递：重复裁决会在这里直接失败，不会写两条审计。
		delete(r.pending, requestID)
	}
	r.mu.Unlock()
	if !ok {
		// 直接进 UI 的文案：卡片可能是陈状态（这一轮刚被停止/结束）。
		// 不用内部诊断口吻（chat: ... not found），否则用户看到的是英文误差。
		return fmt.Errorf("这次审批已经失效了（本轮可能已被停止或已结束），请刷新后重试")
	}

	// 通道带缓冲且只写一次，不会阻塞。
	entry.reply <- decision

	record := store.ApprovalRecord{
		ID:          "appr-" + uuid.NewString(),
		SessionID:   entry.sessionID,
		RequestID:   requestID,
		ToolName:    entry.toolName,
		Policy:      entry.policy,
		Arguments:   truncateAudit(entry.arguments),
		Approved:    decision.Approved,
		AlwaysAllow: decision.AlwaysAllow,
		Reason:      strings.TrimSpace(decision.Reason),
	}
	if err := r.store.AppendApproval(ctx, record); err != nil {
		return fmt.Errorf("chat: record approval: %w", err)
	}
	return nil
}

// truncateAudit 限制审计参数长度。
func truncateAudit(arguments string) string {
	if len(arguments) <= maxAuditArguments {
		return arguments
	}
	return arguments[:maxAuditArguments] + "…(已截断)"
}
