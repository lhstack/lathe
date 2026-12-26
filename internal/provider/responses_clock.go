package provider

import (
	"fmt"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
)

// TurnTime 由主回合一次读时产生，避免刷新时提示的当前时间和截止点不一致。
type TurnTime struct {
	Current, Deadline time.Time
}

// PersistentClock 仅由持续推理的主客户端持有，时间预算由该执行轮计算。
type PersistentClock interface {
	Begin() (TurnTime, error)
	Complete(hasTools bool)
}

// 内部使用普通函数名接入 ADK 工具、审批、取消和回放，协议层才拆分命名空间。
const (
	ClockTimeTool  = "clock_curr_time"
	ClockSleepTool = "clock_sleep"
)

func (m *responsesModel) addTimeBudget(req *responses.ResponseNewParams) error {
	if m.effort != config.ReasoningPersistent || m.deepSeek {
		return fmt.Errorf("provider: 本地时钟只用于 OpenAI Responses 持续推理")
	}
	budget, err := m.clock.Begin()
	if err != nil {
		return fmt.Errorf("provider: 读取本轮时间预算失败: %w", err)
	}
	// 只加入当前请求副本，不写历史，不打断工具与结果的配对。
	text := budget.reminder()
	role := responses.EasyInputMessageRoleDeveloper
	if m.options.InstructionMode == config.InstructionCompat {
		text, role = InstructionPrefix+text, responses.EasyInputMessageRoleUser
	}
	item := responses.ResponseInputItemParamOfMessage(text, role)
	req.Input.OfMediaInputItemList = append(req.Input.OfMediaInputItemList, responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &item})
	return nil
}

const UTCClockFormat = "2006-01-02 15:04:05 UTC"

func (b TurnTime) reminder() string {
	return "The task deadline is " + b.Deadline.UTC().Format(UTCClockFormat) + ".\n<current_time_reminder>It is " + b.Current.UTC().Format(UTCClockFormat) + ".</current_time_reminder>"
}

// TimeReminderSample 供上下文预检估算固定格式的额外消息，不读时、不改变预算。
func TimeReminderSample() string {
	return TurnTime{}.reminder()
}

func clockWireName(name string) (string, bool) {
	switch name {
	case ClockTimeTool:
		return "curr_time", true
	case ClockSleepTool:
		return "sleep", true
	default:
		return name, false
	}
}

func clockFunction(name, description string, parameters map[string]any) responses.NamespaceToolToolUnionParam {
	fn := &responses.NamespaceToolToolFunctionParam{
		Name: name, Description: param.NewOpt(description), Strict: param.NewOpt(false), Parameters: parameters,
	}
	if name == "curr_time" {
		fn.OutputSchema = map[string]any{"type": "object", "required": []string{"current_time"}, "additionalProperties": false,
			"properties": map[string]any{"current_time": map[string]any{"type": "string", "description": "YYYY-MM-DD HH:MM:SS UTC"}}}
	}
	return responses.NamespaceToolToolUnionParam{OfFunction: fn}
}

func localFunctionName(namespace, name string, persistent bool) (string, error) {
	if namespace == "" {
		if _, reserved := clockWireName(name); reserved {
			return "", fmt.Errorf("provider: Responses 时钟调用缺少 clock 命名空间")
		}
		return name, nil
	}
	if namespace == "clock" && persistent {
		switch name {
		case "curr_time":
			return ClockTimeTool, nil
		case "sleep":
			return ClockSleepTool, nil
		}
	}
	// 不把未注册的命名空间剥掉后派发给同名本地工具。
	return "", fmt.Errorf("provider: Responses 未注册的命名空间工具 %q.%q", namespace, name)
}

func clockMessage(result *responses.Response, clock PersistentClock, streamed bool) (*schema.Message, error) {
	msg, err := responseMessage(result, clock != nil)
	if err != nil || clock == nil {
		return msg, err
	}
	// 兼容仅在 delta 里给出文字的响应；真正的空流仍属于同一请求的重试。
	if streamed || hasModelStreamOutput(msg) {
		clock.Complete(len(msg.ToolCalls) != 0)
	}
	return msg, nil
}
