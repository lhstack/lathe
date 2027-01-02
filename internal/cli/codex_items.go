package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

// A Codex item is an observation, not an Eino tool call. Only item/tool/call
// can enter the host's dispatcher. Correlate snapshots by id, not output order.
type codexItems struct {
	t           *turn
	cards       map[string]events.Tool
	last        map[string]time.Time
	patches     map[string]json.RawMessage // complete snapshots only; never approve display text
	text        map[string]string
	finished    map[string]bool
	lastSummary string
	compacted   bool
	terminals   *codexTerminals
}

func newCodexItems(t *turn) *codexItems {
	return &codexItems{t: t, cards: make(map[string]events.Tool), last: make(map[string]time.Time), patches: make(map[string]json.RawMessage), text: make(map[string]string), finished: make(map[string]bool)}
}

func (c *codexItems) observe(method string, v gjson.Result) error {
	s := c.t.native
	if s == nil {
		return errIsolation
	}
	switch method {
	case "turn/plan/updated":
		if !v.Get("plan").IsArray() {
			return errProtocol
		}
		var todos []events.TodoItem
		for i, step := range v.Get("plan").Array() {
			status := step.Get("status").String()
			switch status {
			case "inProgress":
				status = "in_progress"
			case "pending", "completed":
			default:
				return errProtocol
			}
			content := step.Get("step").String()
			todos = append(todos, events.TodoItem{ID: strconv.Itoa(i + 1), Content: content, ActiveForm: content, Status: status})
		}
		if err := s.Plan(todos); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(todos, "", "  ")
		if err != nil {
			return err
		}
		return c.publish("steps", events.Tool{CallID: "codex:steps", ToolName: "codex_plan", Status: events.ToolStatusOK, Content: string(raw)})
	case "turn/diff/updated":
		return c.card("diff", "codex_diff", "", v.Get("diff").String(), events.ToolStatusOK, 0)
	case "item/commandExecution/terminalInteraction":
		id := v.Get("itemId").String()
		if c.cards[id].ToolName == "codex_command" {
			return c.terminals.observe(id, v.Get("processId"))
		}
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta", "item/fileChange/patchUpdated":
		return c.update(v, method == "item/fileChange/patchUpdated")
	case "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "item/reasoning/summaryPartAdded":
		if s.manual {
			return nil
		}
		id := v.Get("itemId").String()
		if id == "" {
			return errProtocol
		}
		if c.finished[id] {
			return nil
		}
		if method == "item/agentMessage/delta" {
			c.append(id, v.Get("delta").String(), false)
			return nil
		}
		i := v.Get("summaryIndex")
		if i.Type != gjson.Number || i.Int() < 0 {
			return errProtocol
		}
		c.append(summaryKey(id, i.Int()), v.Get("delta").String(), true)
		return nil
	case "item/started", "item/completed":
		item := v.Get("item")
		id := item.Get("id").String()
		if id == "" || len(id) > 512 {
			return errProtocol
		}
		if item.Get("type").Str == "webSearch" && !s.searchEnabled() {
			// An added Responses item without an action maps to this exact
			// placeholder in Codex. It grants nothing and publishes no card.
			// Recheck every subsequent snapshot, including the completion.
			if !s.manual && method == "item/started" && emptySearchStart(item) {
				return nil
			}
			return errIsolation
		}
		if c.finished[id] {
			return nil
		}
		completed := method == "item/completed"
		if completed {
			c.finished[id] = true
		}
		return c.item(id, item, completed)
	}
	return nil
}

func emptySearchStart(item gjson.Result) bool {
	action := item.Get("action")
	if completed := item.Get("completedAtMs"); completed.Exists() && completed.Type != gjson.Null {
		return false
	}
	if item.Get("query").Raw != `""` || action.Get("type").Str != "other" || len(action.Map()) != 1 || item.Get("results").Raw != "null" {
		return false
	}
	for field := range item.Map() {
		switch field {
		case "id", "type", "query", "action", "results", "startedAtMs", "completedAtMs":
		default:
			return false
		}
	}
	return true
}

func codexItemStatus(item gjson.Result, completed bool) string {
	if !completed {
		return events.ToolStatusRunning
	}
	switch item.Get("status").String() {
	case "failed", "error":
		return events.ToolStatusError
	case "declined", "denied":
		return events.ToolStatusDenied
	case "cancelled", "interrupted":
		return events.ToolStatusInterrupted
	default:
		return events.ToolStatusOK
	}
}

func (c *codexItems) item(id string, item gjson.Result, completed bool) error {
	s := c.t.native
	kind := item.Get("type").String()
	status := codexItemStatus(item, completed)
	switch kind {
	case "dynamicToolCall": // the ADK callback owns both live and stored cards
		return nil
	case "mcpToolCall":
		return codexIsolation("检测到 Codex 自带 MCP 调用，本轮只允许已注册的 Lathe MCP")
	case "imageGeneration":
		return codexIsolation("检测到未授权的 Codex 原生图片生成")
	case "collabToolCall", "collabAgentToolCall", "subAgentActivity":
		return codexIsolation("检测到未授权的 Codex 原生子代理活动")
	case "agentMessage":
		if completed && !s.manual {
			c.complete(id, item.Get("text").String(), false)
		}
	case "reasoning":
		if completed && !s.manual {
			// Deliberately do not read `content` (private reasoning).
			for i, part := range item.Get("summary").Array() {
				c.complete(summaryKey(id, int64(i)), part.String(), true)
			}
		}
	case "contextCompaction":
		c.compacted = completed
		s.Compaction(completed)
		return c.card(id, "codex_compact", "", "", status, 0)
	case "webSearch":
		search := codexSearch(id, item, status)
		if !completed {
			search.Codex = c.terminals.control(id)
		}
		s.SearchItem(search)
	case "commandExecution":
		if !completed {
			if err := c.terminals.observe(id, item.Get("processId")); err != nil {
				return err
			}
		} else if item.Get("exitCode").Int() != 0 && status == events.ToolStatusOK {
			status = events.ToolStatusError
		}
		args := encodeArgs(fields{"command": item.Get("command").String(), "cwd": item.Get("cwd").String()})
		card, err := c.snapshot(id, "codex_command", args, item.Get("aggregatedOutput").String(), status, item.Get("durationMs").Int())
		if err != nil {
			return err
		}
		if completed && c.terminals != nil {
			return c.terminals.completed(id, card, item.Get("processId"))
		}
		return c.publish(id, card)
	case "fileChange":
		if completed {
			delete(c.patches, id)
		} else {
			c.recordPatch(id, item.Get("changes"))
		}
		return c.card(id, "codex_patch", "", patchText(item), status, 0)
	case "imageView":
		return c.card(id, "codex_view_image", encodeArgs(fields{"path": item.Get("path").String()}), "", status, 0)
	case "plan":
		return c.card(id, "codex_plan", "", item.Get("text").String(), status, 0)
	case "sleep":
		return c.card(id, "codex_wait", "", "", status, 0)
	}
	return nil
}

func summaryKey(id string, i int64) string { return id + "\x00" + strconv.FormatInt(i, 10) }
func (c *codexItems) append(key, text string, summary bool) {
	if text == "" {
		return
	}
	c.text[key] += text
	if summary {
		if c.lastSummary != "" && c.lastSummary != key {
			text = "\n\n" + text
		}
		c.lastSummary = key
	}
	c.t.emitText(text, summary)
}

func (c *codexItems) complete(key, full string, summary bool) {
	if rest, ok := strings.CutPrefix(full, c.text[key]); ok {
		c.append(key, rest, summary)
	}
	delete(c.text, key)
}

func (c *codexItems) card(id, name, args, output, status string, duration int64) error {
	card, err := c.snapshot(id, name, args, output, status, duration)
	if err != nil {
		return err
	}
	return c.publish(id, card)
}

func (c *codexItems) snapshot(id, name, args, output, status string, duration int64) (events.Tool, error) {
	card, exists := c.cards[id]
	if !exists {
		card = events.Tool{CallID: "codex:" + id, ToolName: name}
	}
	if card.ToolName != name {
		return events.Tool{}, errPair
	}
	card.Status, card.DurationMs = status, duration
	card.Codex = nil
	if status == events.ToolStatusRunning {
		card.Codex = c.terminals.control(id)
	}
	if args != "" {
		card.Arguments = clipped(args)
	}
	if output != "" {
		card.Content = clipped(output)
	}
	if status == events.ToolStatusError {
		card.Error = "Codex 执行失败"
	}
	return card, nil
}

func (c *codexItems) publish(id string, card events.Tool) error {
	// 原生卡片与动态调用共用首次出现的顺序，后续更新不能移动分段。
	if previous, ok := c.cards[id]; ok {
		card.Index = previous.Index
	} else {
		card.Index = c.t.native.emitted.Tools
		c.t.native.emitted.Tools++
	}
	c.cards[id] = card
	c.last[id] = time.Now()
	return c.t.native.Tool(card)
}

func (c *codexItems) update(v gjson.Result, patch bool) error {
	id := v.Get("itemId").String()
	card, ok := c.cards[id]
	if !ok || c.finished[id] {
		return nil
	}
	if patch {
		changes := v.Get("changes")
		if card.ToolName != "codex_patch" {
			return errPair
		}
		c.recordPatch(id, changes)
		card.Content = patchText(v)
	} else if len(card.Content) < maxCardBytes {
		card.Content = clipped(card.Content + v.Get("delta").String())
	}
	c.cards[id] = card
	if time.Since(c.last[id]) < 80*time.Millisecond {
		return nil
	}
	c.last[id] = time.Now()
	return c.t.native.Tool(card)
}

// A patchUpdated notification replaces the entire proposal. An incomplete or
// oversized revision must invalidate even a previously reviewable snapshot.
func (c *codexItems) recordPatch(id string, changes gjson.Result) {
	delete(c.patches, id)
	if !changes.IsArray() || len(changes.Raw) > maxCardBytes || len(changes.Array()) == 0 {
		return
	}
	for _, change := range changes.Array() {
		if change.Get("path").String() == "" || change.Get("diff").Type != gjson.String {
			return
		}
		switch change.Get("kind.type").String() {
		case "add", "update", "delete":
		default:
			return
		}
	}
	c.patches[id] = json.RawMessage(changes.Raw)
}

func patchText(v gjson.Result) string {
	var b strings.Builder
	for _, change := range v.Get("changes").Array() {
		fmt.Fprintf(&b, "%s %s", change.Get("kind.type").String(), change.Get("path").String())
		if move := change.Get("kind.move_path").String(); move != "" {
			fmt.Fprintf(&b, " → %s", move)
		}
		fmt.Fprintf(&b, "\n%s\n", change.Get("diff").String())
		if b.Len() > maxCardBytes {
			break
		}
	}
	return clipped(b.String())
}

const maxCardBytes = 64 << 10

func clipped(text string) string {
	if len(text) <= maxCardBytes {
		return text
	}
	n := maxCardBytes
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "\n…（展示内容已截断）"
}

func encodeArgs(args fields) string {
	// Only JSON strings and scalars from validated frames are passed here.
	raw, _ := json.Marshal(args)
	return string(raw)
}

func codexSearch(id string, item gjson.Result, status string) events.SearchRecord {
	r := events.SearchRecord{ID: "codex:" + id, Status: status, Revision: 1}
	if status != events.ToolStatusRunning {
		r.Revision = 2
		// Codex may send only a completion notification (even with no results).
		// Absence of results is not evidence that the gateway rejected the call.
		diagnostic := item.Get("error")
		if status == events.ToolStatusError || status == events.ToolStatusDenied || (status == events.ToolStatusOK && diagnostic.Type != gjson.Null) {
			r.Status = events.ToolStatusError
			r.Error = codexSearchDiagnosis(diagnostic.Raw)
		}
	}
	a := item.Get("action")
	switch a.Get("type").String() {
	case "openPage":
		r.Steps = []events.SearchStep{{Kind: "open_page", URL: a.Get("url").String()}}
	case "findInPage":
		r.Steps = []events.SearchStep{{Kind: "find_in_page", URL: a.Get("url").String(), Query: a.Get("pattern").String()}}
	default:
		for _, q := range a.Get("queries").Array() {
			r.Steps = append(r.Steps, events.SearchStep{Kind: "search", Query: q.String()})
		}
		if len(r.Steps) == 0 {
			q := a.Get("query").String()
			if q == "" {
				q = item.Get("query").String()
			}
			if q != "" {
				r.Steps = []events.SearchStep{{Kind: "search", Query: q}}
			}
		}
	}
	return r
}

// Only explicit per-request grants are returned. Never create persistent policy
// amendments or transform a command approval into session-wide permission.
func (c *codexItems) approval(ctx context.Context, method string, v gjson.Result) (fields, error) {
	if c.t.native.manual || c.t.native.Approve == nil || v.Get("itemId").String() == "" {
		return nil, codexIsolation("审批请求缺少可核验的工具编号或审批通道")
	}
	var name string
	deny := "decline"
	switch method {
	case "item/commandExecution/requestApproval":
		name = "codex_command"
		if choices := v.Get("availableDecisions"); choices.Exists() && choices.Type != gjson.Null {
			if !choices.IsArray() {
				return nil, errProtocol
			}
			allowed := map[string]bool{}
			for _, choice := range choices.Array() {
				if choice.Type == gjson.String {
					allowed[choice.String()] = true
				}
			}
			if !allowed["decline"] {
				if !allowed["cancel"] {
					return nil, errors.New("Codex 未提供可用的拒绝选项")
				}
				deny = "cancel"
			}
			if !allowed["accept"] {
				return fields{"decision": deny}, nil
			}
		}
	case "item/fileChange/requestApproval":
		name = "codex_patch"
	case "item/permissions/requestApproval":
		name = "codex_permissions"
	default:
		return nil, codexIsolation("收到不在允许清单中的服务端请求")
	}
	// Never show a truncated command for an approval decision.
	args := fields{}
	for _, key := range []string{"command", "cwd", "reason", "grantRoot", "kind", "networkApprovalContext", "additionalPermissions", "permissions"} {
		if val := v.Get(key); val.Exists() && val.Type != gjson.Null {
			args[key] = json.RawMessage(val.Raw)
		}
	}
	if name == "codex_patch" {
		patch := c.patches[v.Get("itemId").String()]
		if len(patch) == 0 {
			return nil, errors.New("文件变更不完整或超出审批展示上限，请拆分变更后重试")
		}
		if args["grantRoot"] != nil {
			return fields{"decision": "decline"}, nil
		}
		args["changes"] = patch
	}
	if name == "codex_command" && strings.TrimSpace(v.Get("command").String()) == "" && v.Get("networkApprovalContext.host").String() == "" {
		return nil, errors.New("Codex 未提供待审批的命令或网络请求")
	}
	if len(args) == 0 {
		return nil, errors.New("Codex 未提供可供审核的操作详情")
	}
	ok, err := c.t.native.Approve(ctx, name, encodeArgs(args))
	if err != nil {
		return nil, err
	}
	if name == "codex_permissions" {
		grants := fields{}
		if ok {
			for _, key := range []string{"network", "fileSystem"} {
				if grant := v.Get("permissions." + key); grant.IsObject() {
					grants[key] = json.RawMessage(grant.Raw)
				}
			}
		}
		return fields{"permissions": grants, "scope": "turn"}, nil
	}
	decision := deny
	if ok {
		decision = "accept"
	}
	return fields{"decision": decision}, nil
}
