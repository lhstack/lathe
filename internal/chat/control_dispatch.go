package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// 控制域只允许在此声明的命令。生成工具、help 和分发校验共用注册表。
// action 为空的是只读查询；非空只返回本地操作入口，不能执行 RPC。
type menuCommand struct {
	name, description, action, target string
}

type controlMenu struct {
	name, label, view string
	commands          []menuCommand
}

var controlMenus = []controlMenu{
	{"control", "主控中心", "control", []menuCommand{
		{"status", "查询运行会话、排队、后台任务、审批与待回答数量", "", ""},
		{"voice", "打开语音输入和播报选项", "voice", ""},
	}},
	{"chat", "对话", "chat", []menuCommand{
		{"list", "列出最近会话与运行状态，返回临时编号", "", ""},
		{"running", "只列运行中会话", "", ""},
		{"create", "选择工作目录后新建对话", "create", ""},
		{"switch", "切换到目标会话", "sessions", "session"},
		{"model", "为目标会话选择模型并确认", "model", "session"},
		{"tools", "管理目标会话的工具开关", "tools", "session"},
		{"delete", "查看删除影响，需用户确认", "delete", "session"},
	}},
	{"providers", "供应商", "providers", []menuCommand{{"status", "查询供应商和模型数量、音频能力统计", "", ""}}},
	{"model_catalog", "模型能力库", "model-catalog", []menuCommand{{"status", "统计能力预设与音频预设", "", ""}}},
	{"prompts", "提示词管理", "prompts", []menuCommand{{"status", "统计已保存的提示词，不读取正文", "", ""}}},
	{"mcp", "全局 MCP", "mcp", []menuCommand{{"status", "统计配置及启用数量，不发起连接", "", ""}}},
	{"skills", "全局技能", "skills", []menuCommand{{"status", "统计已安装和启用的技能", "", ""}}},
	{"tasks", "任务与审批", "tasks", []menuCommand{
		{"list", "查询运行中的后台任务及临时编号，按开始时间倒序", "", ""},
		{"stop", "选择并确认停止一个后台任务，不可猜测编号", "stop", "task"},
		{"pending", "查询待审批、待回答数量", "", ""},
		{"approvals", "打开待审批列表，由用户在主控中心核对并裁决", "approvals", ""},
		{"questions", "打开待回答列表，由用户在主控中心查看并回答", "questions", ""},
	}},
	{"usage", "用量", "usage", []menuCommand{{"totals", "查询全部会话的累计用量", "", ""}}},
	{"terminal", "终端", "terminal", []menuCommand{
		{"shell", "查询生效的 Shell 类型", "", ""},
		{"request", "打开命令申请表，由用户输入命令并逐次审批；不得传入命令", "command", "session"},
	}},
	{"files", "文件", "files", []menuCommand{{"workspaces", "统计已指定工作目录的会话数，不读取文件或路径", "", ""}}},
	{"settings", "设置", "settings", []menuCommand{{"status", "查询审批默认值、上下文及重试限制", "", ""}}},
}

func (m controlMenu) all() []menuCommand {
	return append([]menuCommand{{"help", "列出指令、参数与权限", "", ""}, {"open", "打开" + m.label, m.view, ""}}, m.commands...)
}

func controlTools() []*schema.ToolInfo {
	tools := make([]*schema.ToolInfo, 0, len(controlMenus))
	for _, menu := range controlMenus {
		var commands, notes []string
		params := map[string]*schema.ParameterInfo{}
		for _, cmd := range menu.all() {
			commands = append(commands, cmd.name)
			notes = append(notes, cmd.name+": "+cmd.description)
			if cmd.target != "" {
				params["ref"] = &schema.ParameterInfo{Type: schema.String, Desc: "仅用本轮已查询的目标编号；不确定时省略，由用户选择"}
			}
		}
		params["command"] = &schema.ParameterInfo{Type: schema.String, Required: true, Enum: commands}
		tools = append(tools, &schema.ToolInfo{Name: menu.name, Desc: menu.label + "。" + strings.Join(notes, "；"), ParamsOneOf: schema.NewParamsOneOfByParams(params)})
	}
	return tools
}

// 真实会话和任务标识只传给本地 UI，绝不作为函数结果发给模型。
type ControlReference struct {
	Ref       string       `json:"ref"`
	SessionID string       `json:"sessionId"`
	Task      *ControlTask `json:"task,omitempty"`
}

type controlDispatch struct {
	personal       *personalTurn
	backgroundDone chan string
	service        *Service
	reply          ControlReply
	seen           map[string]bool
	bash           *controlBashWindow
	node           *compose.ToolsNode
	registered     map[string]bool
	files          *controlFiles
	timed          bool
	progress       *controlProgress
	markFailed     func(string)
}

const personalCallLimit = 48

var errControlAction = errors.New("主控模型返回的操作无效，已拦截本次调用")

type controlCall struct {
	menu controlMenu
	cmd  menuCommand
	ref  string
}

func (t *controlDispatch) dispatch(ctx context.Context, calls []schema.ToolCall) ([]*schema.Message, error) {
	limit := 12
	if t.personal != nil {
		limit = personalCallLimit
	}
	if len(calls) == 0 || len(calls) > 4 || len(calls)+len(t.seen) > limit {
		return nil, errControlAction
	}
	if t.seen == nil {
		t.seen = make(map[string]bool)
	}
	// 时钟调用不与菜单、文件或命令混批，仍计入原有的调用上限。
	if len(calls) == 1 && t.timed && isControlClock(calls[0].Function.Name) {
		if t.seen[calls[0].ID] {
			return nil, errControlAction
		}
		t.seen[calls[0].ID] = true
		return t.trackControlTool(ctx, calls[0], func() ([]*schema.Message, error) {
			return runControlClock(ctx, calls[0], t.backgroundDone)
		})
	}
	batch := make([]controlCall, len(calls))
	for i, raw := range calls {
		if raw.Type != "function" || strings.TrimSpace(raw.ID) == "" || len(raw.ID) > 256 || t.seen[raw.ID] {
			return nil, errControlAction
		}
		t.seen[raw.ID] = true
		if t.registered[raw.Function.Name] {
			continue
		}
		if t.personal != nil {
			return nil, errControlAction
		}
		call, err := parseControlCall(raw)
		if err != nil || (call.cmd.action != "" && len(calls) != 1) {
			return nil, errControlAction
		}
		batch[i] = call
	}
	// 先校验整批，再按模型顺序执行，避免后续非法菜单导致前面的命令已执行。
	results := make([]*schema.Message, 0, len(calls))
	for i, call := range batch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw := calls[i]
		if t.registered[raw.Function.Name] {
			messages, err := t.invokePersonal(ctx, raw)
			if err != nil {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("主控工具调用已中止：%w", ctx.Err())
				}
				return nil, fmt.Errorf("主控工具调用未完成：%w", err)
			}
			results = append(results, messages...)
			continue
		}
		messages, err := t.trackControlTool(ctx, raw, func() ([]*schema.Message, error) {
			return t.dispatchMenu(ctx, call, raw.ID)
		})
		if err != nil {
			return nil, err
		}
		results = append(results, messages...)
	}
	return results, nil
}

func (t *controlDispatch) dispatchMenu(ctx context.Context, call controlCall, id string) ([]*schema.Message, error) {
	if call.cmd.action != "" {
		if call.ref != "" && !t.validTarget(call) {
			return nil, errors.New("主控目标未在本轮查询中出现，请重新查询或手动选择")
		}
		t.reply.Proposal, t.reply.TargetRef = call.cmd.action, call.ref
		return nil, nil
	}
	value, err := t.query(ctx, call)
	if err != nil {
		return nil, fmt.Errorf("查询%s失败，请在对应页面核对配置和状态", call.menu.label)
	}
	body, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("主控查询结果编码失败：%w", err)
	}
	t.reply.Queries = append(t.reply.Queries, call.menu.label+" · "+call.cmd.name)
	return []*schema.Message{schema.ToolMessage(string(body), id, schema.WithToolName(call.menu.name))}, nil
}

func parseControlCall(raw schema.ToolCall) (controlCall, error) {
	if len(raw.Function.Arguments) > 512 {
		return controlCall{}, errControlAction
	}
	// 不接受扩展参数、重复键、null 或第二个 JSON 对象。
	d := json.NewDecoder(strings.NewReader(raw.Function.Arguments))
	if delim, err := d.Token(); err != nil || delim != json.Delim('{') {
		return controlCall{}, errControlAction
	}
	args := map[string]string{}
	for d.More() {
		key, err := d.Token()
		if err != nil || (key != "command" && key != "ref") {
			return controlCall{}, errControlAction
		}
		value, err := d.Token()
		text, ok := value.(string)
		if err != nil || !ok || text == "" || args[key.(string)] != "" {
			return controlCall{}, errControlAction
		}
		args[key.(string)] = text
	}
	if delim, err := d.Token(); err != nil || delim != json.Delim('}') {
		return controlCall{}, errControlAction
	}
	if _, err := d.Token(); err != io.EOF {
		return controlCall{}, errControlAction
	}
	for _, menu := range controlMenus {
		if menu.name != raw.Function.Name {
			continue
		}
		for _, cmd := range menu.all() {
			if cmd.name == args["command"] && (cmd.target != "" || args["ref"] == "") {
				return controlCall{menu, cmd, args["ref"]}, nil
			}
		}
	}
	return controlCall{}, errControlAction
}

func (t *controlDispatch) validTarget(call controlCall) bool {
	for _, item := range t.reply.References {
		if item.Ref == call.ref {
			return (item.Task != nil) == (call.cmd.target == "task")
		}
	}
	return false
}
