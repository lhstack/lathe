package cli

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

// CodexCancels belongs to one chat run. Only codexEvents reads it or touches
// the terminal registry and App Server pipe. Never queue work past a timeout.
type CodexCancels chan codexCancel

type codexCancel struct {
	callID string
	result chan error
}

func (c CodexCancels) Cancel(callID string, done <-chan struct{}) error {
	req := codexCancel{callID: callID, result: make(chan error, 1)}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case c <- req:
	case <-done:
		return errCodexCallEnded
	case <-timer.C:
		return errors.New("Codex 正忙，未发送取消请求，请稍后重试")
	}
	// Once accepted, the reader resolves the request on completion, timeout
	// or exit. A buffered result also works if the RPC caller has gone away.
	return <-req.result
}

var (
	errCodexCallEnded = errors.New("这次 Codex 命令已结束或已失效，无法取消")
	errCodexTerminal  = errors.New("无法确认这次 Codex 命令的活动终端，未发送终止请求")
)

const terminalRPCPrefix = "lathe:terminal:"

// A processId is an opaque App Server handle, NOT an OS PID. An item may
// survive several stdin polls. A new item must never inherit its control.
type codexTerminals struct {
	items        *codexItems
	p            *process
	thread, turn string
	commands     map[string]*codexCommand
	serial       uint64
	timer        *time.Timer
}

type codexCommand struct {
	item, process        string
	action               string
	rpc                  string
	deadline             time.Time
	cursors              map[string]bool
	matched              bool
	awaitingRegistration bool // only a clean discovery miss may be retried on a matching stdin poll
	result               chan error
	terminating          bool
	confirmed            bool
	end                  *events.Tool // item/completed can race the terminate response
}

func (b *codexTerminals) control(item string) *events.CodexControl {
	if b == nil {
		return nil
	}
	action := events.CodexStopTurn
	if cmd := b.commands[item]; cmd != nil {
		action = cmd.action
		if action == "" { // still checking; don't briefly offer a different action
			return nil
		}
	}
	return &events.CodexControl{TurnID: b.turn, Action: action}
}

func (b *codexTerminals) observe(item string, process gjson.Result) error {
	if b == nil || b.items.finished[item] || process.Type != gjson.String {
		return nil
	}
	id := process.String()
	n, err := strconv.ParseInt(id, 10, 32)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return nil
	}
	if old := b.commands[item]; old != nil {
		if old.process != id {
			return b.resolve(old, errCodexTerminal)
		}
		if old.awaitingRegistration {
			old.awaitingRegistration = false
			return b.list(old)
		}
		return nil
	}
	for _, old := range b.commands {
		if old.process == id && !b.items.finished[old.item] {
			if err := b.resolve(old, errCodexTerminal); err != nil {
				return err
			}
		}
	}
	// The startup notification can precede registration in unified_exec.
	// Skip short-lived commands and let the terminal become visible first.
	b.commands[item] = &codexCommand{item: item, process: id, deadline: time.Now().Add(150 * time.Millisecond)}
	return nil
}

func (b *codexTerminals) cancel(req codexCancel) error {
	item, ok := strings.CutPrefix(req.callID, "codex:"+b.turn+":")
	cmd := b.commands[item]
	if !ok || cmd == nil || b.items.finished[item] || cmd.action != events.CodexCancel || b.items.t.ctx.Err() != nil {
		req.result <- errCodexCallEnded
		return nil
	}
	cmd.result, cmd.action = req.result, events.CodexCancelling
	if err := b.publish(cmd); err != nil {
		return err
	}
	// A positive discovery is a UI hint only. Always re-list on click.
	return b.list(cmd)
}

func (b *codexTerminals) list(cmd *codexCommand) error {
	cmd.cursors, cmd.matched = make(map[string]bool), false
	cmd.deadline = time.Now().Add(3 * time.Second)
	return b.request(cmd, "list", fields{"limit": 100})
}

func (b *codexTerminals) request(cmd *codexCommand, operation string, params fields) error {
	b.serial++
	cmd.rpc = terminalRPCPrefix + strconv.FormatUint(b.serial, 10)
	params["threadId"] = b.thread
	return b.p.send(fields{"id": cmd.rpc, "method": "thread/backgroundTerminals/" + operation, "params": params})
}

func (b *codexTerminals) response(msg gjson.Result) error {
	id := msg.Get("id").String()
	for _, cmd := range b.commands {
		if cmd.rpc != id {
			continue
		}
		cmd.rpc = ""
		if !time.Now().Before(cmd.deadline) {
			return b.timeout(cmd)
		}
		r := msg.Get("result")
		if msg.Get("error").Exists() || !r.IsObject() {
			return b.resolve(cmd, errors.New("Codex 未能处理单独取消请求，本轮未停止"))
		}
		if !cmd.terminating {
			return b.page(cmd, r)
		}
		if r.Get("terminated").Type != gjson.True {
			return b.resolve(cmd, errors.New("Codex 未确认终止该命令，本轮未停止"))
		}
		cmd.confirmed = true
		if cmd.end != nil {
			return b.resolve(cmd, nil)
		}
		cmd.deadline = time.Now().Add(5 * time.Second)
		return nil
	}
	return nil // a late or duplicate response cannot revive an old request
}

func (b *codexTerminals) page(cmd *codexCommand, r gjson.Result) error {
	if !r.Get("data").IsArray() {
		return b.resolve(cmd, errCodexTerminal)
	}
	for _, row := range r.Get("data").Array() {
		item, process := row.Get("itemId"), row.Get("processId")
		if item.Type != gjson.String || process.Type != gjson.String {
			return b.resolve(cmd, errCodexTerminal)
		}
		if item.String() != cmd.item && process.String() != cmd.process {
			continue
		}
		if cmd.matched || item.String() != cmd.item || process.String() != cmd.process {
			return b.resolve(cmd, errCodexTerminal)
		}
		cmd.matched = true
	}
	cursor := r.Get("nextCursor")
	if cursor.Type != gjson.Null {
		key := cursor.String()
		if cursor.Type != gjson.String || key == "" || cmd.cursors[key] || len(cmd.cursors) >= 31 {
			return b.resolve(cmd, errCodexTerminal)
		}
		cmd.cursors[key] = true
		return b.request(cmd, "list", fields{"limit": 100, "cursor": key})
	}
	if !cmd.matched && cmd.action == "" {
		cmd.awaitingRegistration = true
	}
	if !cmd.matched || b.items.finished[cmd.item] || b.items.t.ctx.Err() != nil {
		return b.resolve(cmd, errCodexTerminal)
	}
	if cmd.result == nil {
		cmd.action, cmd.deadline = events.CodexCancel, time.Time{}
		return b.publish(cmd)
	}
	cmd.terminating = true
	cmd.deadline = time.Now().Add(5 * time.Second)
	return b.request(cmd, "terminate", fields{"processId": cmd.process})
}

func (b *codexTerminals) completed(item string, card events.Tool, process gjson.Result) error {
	cmd := b.commands[item]
	if cmd == nil {
		return b.items.publish(item, card)
	}
	cmd.end = &card
	if !cmd.terminating || (process.Type != gjson.Null && (process.Type != gjson.String || process.String() != cmd.process)) ||
		(card.Status != events.ToolStatusError && card.Status != events.ToolStatusInterrupted) {
		return b.resolve(cmd, errCodexCallEnded)
	}
	if cmd.confirmed {
		return b.resolve(cmd, nil)
	}
	return nil
}

// Only a positive terminate response AND a matching unsuccessful command end
// count as cancellation. Never change the actual output delivered by Codex.
func (b *codexTerminals) resolve(cmd *codexCommand, cause error) error {
	var err error
	if cmd.end != nil {
		delete(b.commands, cmd.item)
		if cause == nil {
			cmd.end.Status, cmd.end.Error = events.ToolStatusCancelled, ""
		}
		err = b.items.publish(cmd.item, *cmd.end)
	} else {
		if cmd.action != "" {
			cmd.awaitingRegistration = false
		}
		cmd.rpc, cmd.action, cmd.deadline = "", events.CodexStopTurn, time.Time{}
		cmd.terminating, cmd.confirmed = false, false
		err = b.publish(cmd)
	}
	if cmd.result != nil {
		cmd.result <- errors.Join(cause, err)
		cmd.result = nil
	}
	return err
}

func (b *codexTerminals) publish(cmd *codexCommand) error {
	card := b.items.cards[cmd.item]
	card.Codex = b.control(cmd.item)
	return b.items.publish(cmd.item, card)
}

func (b *codexTerminals) wake() <-chan time.Time {
	if b == nil {
		return nil
	}
	var next time.Time
	for _, cmd := range b.commands {
		if !cmd.deadline.IsZero() && (next.IsZero() || cmd.deadline.Before(next)) {
			next = cmd.deadline
		}
	}
	if next.IsZero() {
		return nil
	}
	if b.timer == nil {
		b.timer = time.NewTimer(time.Until(next))
	} else {
		b.timer.Reset(time.Until(next))
	}
	return b.timer.C
}

func (b *codexTerminals) tick() error {
	for _, cmd := range b.commands {
		if cmd.deadline.IsZero() || time.Now().Before(cmd.deadline) {
			continue
		}
		if cmd.action == "" && cmd.rpc == "" {
			if err := b.list(cmd); err != nil {
				return err
			}
		} else if err := b.timeout(cmd); err != nil {
			return err
		}
	}
	return nil
}

func (b *codexTerminals) timeout(cmd *codexCommand) error {
	return b.resolve(cmd, errors.New("等待 Codex 确认取消超时，请检查命令的实际结果"))
}

// A terminal acknowledgment may follow turn/completed. Only finish already
// observed command ends; never start another list or terminate after the turn.
func (b *codexTerminals) waitingForAck() bool {
	waiting := false
	for _, cmd := range b.commands {
		if cmd.end != nil {
			waiting = true
		} else {
			cmd.deadline, cmd.rpc = time.Time{}, ""
		}
	}
	return waiting
}

func (b *codexTerminals) close() error {
	if b.timer != nil {
		b.timer.Stop()
	}
	var err error
	for _, cmd := range b.commands {
		if cmd.end != nil {
			err = errors.Join(err, b.resolve(cmd, errCodexCallEnded))
		} else if cmd.result != nil {
			cmd.result <- errCodexCallEnded
		}
	}
	return err
}
