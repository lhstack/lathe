package chat

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/store"

	"github.com/cloudwego/eino/compose"
	"github.com/google/uuid"
)

// maxAskOptions 是一条提问最多允许的选项数。
//
// 界面上是一个卡片，选项过多会把 composer 压下去，
// 同时也逼着模型把自己的问题收敛成可裁决的几个方向。
const maxAskOptions = 6

// askRequest 是一次挂起中的提问，裁决后释放。
type askRequest struct {
	persist   bool
	sessionID string
	callID    string
	question  string
	options   []string
	multiple  bool
	reply     chan string
	// seq 是创建顺序，用于跨切换稳定地列出多个挂起提问。
	seq int64
}

// asker 向前端发起一次带选项的提问并等待用户回答。
//
// 与审批的区别：审批问的是「这个工具能不能执行」，结论三态；
// 这里问的是业务问题，答案是用户选中的文本或自由输入，
// 因此不能复用审批的通路。
type asker struct {
	store   *store.Store
	closing bool
	emitter Emitter
	mu      sync.Mutex
	pending map[string]*askRequest
	// nextSeq 递增分配创建序，只用于把挂起提问排成稳定顺序。
	nextSeq int64
}

func newSessionAsker(emitter Emitter, st *store.Store) *asker {
	a := newAsker(emitter)
	a.store = st
	return a
}

func (a *asker) shutdown() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.closing = true
	a.mu.Unlock()
}

func newAsker(emitter Emitter) *asker {
	return &asker{emitter: emitter, pending: make(map[string]*askRequest)}
}

// reset 清空全部挂起提问。
func (a *asker) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, entry := range a.pending {
		close(entry.reply)
		delete(a.pending, id)
	}
}

// forgetSession 清空某个会话的挂起提问。
func (a *asker) forgetSession(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, entry := range a.pending {
		if entry.sessionID == sessionID {
			close(entry.reply)
			delete(a.pending, id)
		}
	}
}

// ask 发起一次提问并阻塞等待回答。
func (a *asker) ask(ctx context.Context, sessionID, question string, options []string) (string, error) {
	return a.askWithMode(ctx, context.Background(), sessionID, store.SessionAsk{}, question, options, false)
}

func (a *asker) askWithMode(ctx, runCtx context.Context, sessionID string, turn store.SessionAsk, question string, options []string, multiple bool) (result string, err error) {
	callID := compose.GetToolCallID(ctx)
	requestID := "ask-" + uuid.NewString()
	reply := make(chan string, 1)
	a.mu.Lock()
	if a.closing || ctx.Err() != nil {
		a.mu.Unlock()
		return "", context.Canceled
	}
	persist := turn.InputID != "" && callID != "" && a.store != nil
	if persist {
		turn.RequestID, turn.CallID = requestID, callID
		turn.Question, turn.Options, turn.Multiple = question, options, multiple
		if err := a.addPending(ctx, sessionID, turn); err != nil {
			a.mu.Unlock()
			return "", err
		}
	}
	a.nextSeq++
	a.pending[requestID] = &askRequest{
		persist:   persist,
		sessionID: sessionID,
		callID:    callID,
		question:  question,
		options:   options,
		multiple:  multiple,
		reply:     reply,
		seq:       a.nextSeq,
	}
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		// Web 宿主退出时整轮上下文可能比 Close 更早取消。此处只清理单工具取消；
		// 用户显式停止由 Stop 清空整组，关闭应用则保留快照。
		if entry := a.pending[requestID]; entry != nil && entry.persist && !a.closing && runCtx.Err() == nil {
			if e := a.finishPending(context.WithoutCancel(ctx), sessionID, requestID, ""); e != nil {
				err = errors.Join(err, e)
			}
		}
		delete(a.pending, requestID)
		a.mu.Unlock()
	}()

	a.emitter.Emit(events.NameAgentAsk, events.Ask{
		SessionID: sessionID,
		RequestID: requestID,
		CallID:    callID,
		Question:  question,
		Options:   options,
		Multiple:  multiple,
	})

	select {
	case answer, ok := <-reply:
		if !ok {
			return "", errors.New("chat: ask channel closed")
		}
		return answer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// list 返回某个会话全部挂起中的提问，按创建序排列。
//
// 这里只返回仍有接收通道的提问。重启后的快照由 SessionInteractions 读取。
func (a *asker) list(sessionID string) []events.Ask {
	a.mu.Lock()
	defer a.mu.Unlock()

	// pending 是 map，遍历顺序不定，因此按创建序排序后再输出。
	type entry struct {
		seq     int64
		request events.Ask
	}
	entries := make([]entry, 0, len(a.pending))
	for id, pending := range a.pending {
		if pending.sessionID != sessionID {
			continue
		}
		entries = append(entries, entry{seq: pending.seq, request: events.Ask{
			SessionID: sessionID,
			RequestID: id,
			CallID:    pending.callID,
			Question:  pending.question,
			Options:   pending.options,
			Multiple:  pending.multiple,
		}})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].seq < entries[j].seq })
	out := make([]events.Ask, 0, len(entries))
	for _, item := range entries {
		out = append(out, item.request)
	}
	return out
}

// resolve 把用户的选择交给挂起的提问。
func (a *asker) resolve(ctx context.Context, requestID, answer string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		return true, errors.New("服务正在关闭")
	}
	entry, ok := a.pending[requestID]
	if !ok {
		return false, nil
	}
	if entry.persist {
		if err := a.finishPending(ctx, entry.sessionID, requestID, answer); err != nil {
			return true, err
		}
	}
	delete(a.pending, requestID)
	entry.reply <- answer
	return true, nil
}

// askTool 构造问答选项式的 function calling 工具。
//
// 用户可选预设选项、自由输入或提交内置跳过答案，三者都按普通回答处理。
func askTool(asker *asker, sessionID string) agent.Tool {
	return sessionAskTool(context.Background(), asker, sessionID, store.SessionAsk{})
}

func sessionAskTool(runCtx context.Context, asker *asker, sessionID string, turn store.SessionAsk) agent.Tool {
	return agent.Tool{
		Name: "ask_user",
		Description: "向用户提一个问题，可提供选项。用户也可以自填答案或跳过。" +
			"适合在多个可行方向之间需要用户拍板时使用；不要在能自行判断的地方滥用。" +
			"跳过表示未提供答案，不代表同意或授权，不要重复询问同一问题。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"question": {"type": "string", "description": "要问用户的问题"},
				"multiple": {"type":"boolean", "description":"默认单选。设为 true 允许多选，回答为按选项顺序排列的 JSON 数组，自填内容附在末尾，跳过仍返回跳过提示。"},
				"options": {
					"type": "array",
					"description": "建议选项，最多 6 个；界面始终提供自定义输入和跳过，不必重复列出",
					"items": {"type": "string"}
				}
			},
			"required": ["question"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Question string   `json:"question"`
				Options  []string `json:"options"`
				Multiple bool     `json:"multiple"`
			}
			if err := decodeToolArgs(arguments, &in); err != nil {
				return "", err
			}
			question := strings.TrimSpace(in.Question)
			if question == "" {
				return "", errors.New("question is required")
			}
			options := normalizeOptions(in.Options)
			answer, err := asker.askWithMode(ctx, runCtx, sessionID, turn, question, options, in.Multiple)
			if err != nil {
				return "", err
			}
			return "用户的回答：" + answer, nil
		},
	}
}

// normalizeOptions 去重、去空并限制数量。
func normalizeOptions(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
		if len(out) == maxAskOptions {
			break
		}
	}
	return out
}
