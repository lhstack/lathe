package provider

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/store"
)

// 只回传工具链需要的密文和时钟记录，不把界面展示的推理摘要当作助手正文。
const responseReplayKey = "lathe_responses_replay"

func responseInput(msg *schema.Message, persistent bool) ([]responses.ResponseMediaInputItemUnionParam, error) {
	var items []responses.ResponseMediaInputItemUnionParam
	add := func(item responses.ResponseInputItemUnionParam) {
		items = append(items, responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &item})
	}
	switch msg.Role {
	case schema.System, schema.User:
		role := responses.EasyInputMessageRole(msg.Role)
		if len(msg.UserInputMultiContent) == 0 {
			add(responses.ResponseInputItemParamOfMessage(msg.Content, role))
			return items, nil
		}
		var parts responses.ResponseInputMessageContentListParam
		for _, part := range msg.UserInputMultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				parts = append(parts, responses.ResponseInputContentParamOfInputText(part.Text))
				continue
			}
			if part.Type == schema.ChatMessagePartTypeAudioURL && msg.Role == schema.User {
				audio, err := responseAudio(part.Audio)
				if err != nil {
					return nil, err
				}
				parts = append(parts, responses.ResponseInputContentUnionParam{OfInputAudio: &responses.ResponseReturnedInputAudioParam{AudioURL: param.NewOpt(audio)}})
				continue
			}
			url, err := responseImageURL(part)
			if err != nil {
				return nil, err
			}
			image := responses.ResponseInputContentParamOfInputImage("auto")
			image.OfInputImage.ImageURL = param.NewOpt(url)
			parts = append(parts, image)
		}
		add(responses.ResponseInputItemParamOfMessage(parts, role))
	case schema.Assistant:
		return responseAssistantInput(msg, persistent), nil
	case schema.Tool:
		item, err := responseToolResult(msg)
		if err != nil {
			return nil, err
		}
		add(item)
	default:
		return nil, fmt.Errorf("unsupported role %q", msg.Role)
	}
	return items, nil
}

// Eino 将各段助手正文拼成一个字符串。把记录的长度应用于当前正文，按原顺序
// 还原进度消息、时钟和密文，不把中途的 commentary 当成开启新时限的最终答复。
func responseAssistantInput(msg *schema.Message, persistent bool) []responses.ResponseMediaInputItemUnionParam {
	var items []responses.ResponseMediaInputItemUnionParam
	add := func(item responses.ResponseInputItemUnionParam) {
		items = append(items, responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &item})
	}
	text := msg.Content
	replay := func(records []store.ResponseReasoningItem) {
		for _, r := range records {
			switch r.Type {
			case "", "reasoning":
				add(responses.ResponseInputItemUnionParam{OfReasoning: &responses.ResponseReasoningItemParam{
					ID: r.ID, EncryptedContent: param.NewOpt(r.Encrypted), Summary: []responses.ResponseReasoningItemSummaryParam{},
				}})
			case "message":
				if !persistent || r.TextBytes <= 0 || r.TextBytes > len(text) || !utf8.ValidString(text[:r.TextBytes]) {
					continue
				}
				part := responses.ResponseInputItemParamOfMessage(text[:r.TextBytes], responses.EasyInputMessageRoleAssistant)
				part.OfMessage.Phase = responses.EasyInputMessagePhase(r.Phase)
				add(part)
				text = text[r.TextBytes:]
			default:
				if persistent {
					items = appendClockItem(items, r)
				}
			}
		}
	}
	for _, call := range msg.ToolCalls {
		meta, _ := call.Extra[responseReplayKey].(store.ToolReplay)
		if meta.Protocol != "" {
			meta = store.ToolReplay{}
		}
		replay(meta.Reasoning)
		item := responses.ResponseInputItemParamOfFunctionCall(call.Function.Arguments, call.ID, call.Function.Name)
		if meta.ResponseItemID != "" {
			item.OfFunctionCall.ID = param.NewOpt(meta.ResponseItemID)
		}
		add(item)
	}
	if persistent {
		replay(ResponseTail(msg))
	}
	if text != "" {
		// 旧记录和普通档位没有分段信息，沿用正文在工具前的回放顺序。
		item := responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant)
		if len(text) == len(msg.Content) {
			items = append([]responses.ResponseMediaInputItemUnionParam{{OfResponseInputItemUnion: &item}}, items...)
		} else {
			add(item)
		}
	}
	return items
}

func appendClockItem(items []responses.ResponseMediaInputItemUnionParam, r store.ResponseReasoningItem) []responses.ResponseMediaInputItemUnionParam {
	switch r.Type {
	case "configuration_update":
		return append(items, renewalItem(r.ID))
	case "clock_call":
		return append(items, responses.ResponseMediaInputItemParamOfClockCall(r.CallID, r.ID))
	case "clock_call_output":
		return append(items, responses.ResponseMediaInputItemParamOfClockCallOutput(r.CallID, r.ID, r.Time))
	case "reasoning_deadline":
		return append(items, responses.ResponseMediaInputItemParamOfReasoningDeadline(r.Time, r.ID, responses.ResponseReasoningDeadlineParamReason(r.Reason)))
	case "current_time_reminder":
		return append(items, responses.ResponseMediaInputItemUnionParam{OfCurrentTimeReminder: &responses.ResponseCurrentTimeReminderParam{ID: r.ID, CurrentTime: r.Time}})
	}
	return items
}

func responseToolResult(msg *schema.Message) (responses.ResponseInputItemUnionParam, error) {
	if len(msg.UserInputMultiContent) == 0 {
		result := responses.ResponseInputItemParamOfFunctionCallOutput(msg.Content)
		result.OfFunctionCallOutput.CallID = param.NewOpt(msg.ToolCallID)
		return result, nil
	}
	var output responses.ResponseFunctionCallOutputItemListParam
	for _, part := range msg.UserInputMultiContent {
		var item responses.ResponseFunctionCallOutputItemUnionParam
		if part.Type == schema.ChatMessagePartTypeText {
			item.OfInputText = &responses.ResponseInputTextContentParam{Text: part.Text}
		} else if part.Type == schema.ChatMessagePartTypeAudioURL {
			audio, err := responseAudio(part.Audio)
			if err != nil {
				return responses.ResponseInputItemUnionParam{}, err
			}
			item.OfInputAudio = &responses.ResponseToolAudioParam{AudioURL: param.NewOpt(audio)}
		} else {
			url, err := responseImageURL(part)
			if err != nil {
				return responses.ResponseInputItemUnionParam{}, err
			}
			item.OfInputImage = &responses.ResponseInputImageContentParam{ImageURL: param.NewOpt(url), Detail: "auto"}
		}
		output = append(output, item)
	}
	result := responses.ResponseInputItemParamOfFunctionCallOutput(output)
	result.OfFunctionCallOutput.CallID = param.NewOpt(msg.ToolCallID)
	return result, nil
}

func responseAudio(audio *schema.MessageInputAudio) (string, error) {
	if audio == nil || audio.Base64Data == nil || *audio.Base64Data == "" {
		return "", fmt.Errorf("Responses 音频缺少内联数据")
	}
	mime, err := responseAudioMIME(audio.MIMEType)
	if err != nil {
		return "", err
	}
	return "data:" + mime + ";base64," + *audio.Base64Data, nil
}

func ValidateResponseAudio(mime string) error { _, err := responseAudioMIME(mime); return err }

func responseAudioMIME(raw string) (string, error) {
	mime, _, _ := strings.Cut(raw, ";")
	mime = strings.ToLower(strings.TrimSpace(mime))
	switch mime {
	case "audio/x-wav":
		mime = "audio/wav"
	case "audio/m4a", "audio/x-m4a":
		mime = "audio/mp4"
	case "audio/mp3":
		mime = "audio/mpeg"
	case "audio/mpeg", "audio/wav", "audio/mp4", "audio/ogg", "audio/webm":
	default:
		return "", fmt.Errorf("Responses 不支持音频格式 %q，请使用 MP3、WAV、M4A、Ogg 或 WebM", mime)
	}
	return mime, nil
}

func responseImageURL(part schema.MessageInputPart) (string, error) {
	if part.Type == schema.ChatMessagePartTypeImageURL && part.Image != nil {
		if part.Image.URL != nil {
			return *part.Image.URL, nil
		}
		if part.Image.Base64Data != nil {
			return "data:" + part.Image.MIMEType + ";base64," + *part.Image.Base64Data, nil
		}
	}
	return "", fmt.Errorf("Responses 不支持该输入内容：%s", part.Type)
}

// 统一同步、SSE 和 WebSocket 的截断原因，不能把残缺输出当成已完成的回复。
var (
	ErrResponsesOutputLimit       = errors.New("provider: Responses response.incomplete: max_output_tokens")
	ErrResponsesReasoningDeadline = errors.New("provider: Responses response.incomplete: reasoning_deadline_exceeded")
)

func responseIncomplete(reason string) error {
	switch reason {
	case "max_output_tokens":
		return ErrResponsesOutputLimit
	case "reasoning_deadline_exceeded":
		return ErrResponsesReasoningDeadline
	default:
		return fmt.Errorf("provider: Responses incomplete: %s", reason)
	}
}

func responseMessage(result *responses.Response, persistent bool) (*schema.Message, error) {
	if result == nil {
		return nil, errors.New("provider: Responses 返回空响应")
	}
	if result.Status == "failed" || result.Error.Message != "" {
		cause := fmt.Errorf("provider: Responses failed: %s %s", result.Error.Code, result.Error.Message)
		return nil, responseEventError(cause, "response.failed", result.Error.RawJSON())
	}
	if result.Status == "incomplete" {
		return nil, responseIncomplete(result.IncompleteDetails.Reason)
	}
	msg := schema.AssistantMessage("", nil)
	var pending []store.ResponseReasoningItem
	var summaries []string
	for _, item := range result.Output {
		switch item.Type {
		case "message":
			start := len(msg.Content)
			for _, part := range item.Content {
				msg.Content += part.Text + part.Refusal
			}
			if persistent && len(msg.Content) > start {
				segment := store.ResponseReasoningItem{Type: "message", TextBytes: len(msg.Content) - start}
				if item.Phase == "commentary" || item.Phase == "final_answer" {
					segment.Phase = string(item.Phase)
				}
				pending = append(pending, segment)
			}
		case "reasoning":
			for _, summary := range item.Summary {
				summaries = append(summaries, summary.Text)
			}
			if item.EncryptedContent != "" {
				pending = append(pending, store.ResponseReasoningItem{ID: item.ID, Encrypted: item.EncryptedContent})
			}
		case "reasoning_deadline", "clock_call", "clock_call_output", "current_time_reminder":
			// clock 由服务端执行，不能转交 ADK 执行或在本地重算截止时间。
			r := store.ResponseReasoningItem{Type: item.Type, ID: item.ID, CallID: item.CallID}
			switch item.Type {
			case "reasoning_deadline":
				r.Time, r.Reason = item.Deadline, item.Reason
			case "clock_call_output":
				r.Time = item.Output.OfString
			case "current_time_reminder":
				r.Time = item.CurrentTime
			}
			pending = append(pending, r)
		case "function_call":
			if item.CallID == "" || item.Name == "" {
				return nil, fmt.Errorf("provider: Responses 工具调用缺少 call_id 或名称")
			}
			call := schema.ToolCall{ID: item.CallID, Type: "function", Function: schema.FunctionCall{Name: item.Name, Arguments: item.Arguments.OfString}}
			if item.ID != "" || len(pending) > 0 {
				call.Extra = map[string]any{responseReplayKey: store.ToolReplay{ResponseItemID: item.ID, Reasoning: pending}}
				pending = nil
			}
			msg.ToolCalls = append(msg.ToolCalls, call)
		}
	}
	msg.ReasoningContent = strings.Join(summaries, "\n")
	read, write := responseCache(result.Usage)
	msg.Extra = responseUsageExtra(result, read != nil, write)
	if persistent && len(pending) != 0 {
		msg.Extra[responseTailKey] = pending
	}
	usage := result.Usage
	msg.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: &schema.TokenUsage{
		PromptTokens: int(usage.InputTokens), CompletionTokens: int(usage.OutputTokens), TotalTokens: int(usage.TotalTokens),
		PromptTokenDetails:      promptDetails(read, write),
		CompletionTokensDetails: schema.CompletionTokensDetails{ReasoningTokens: int(usage.OutputTokensDetails.ReasoningTokens)},
	}}
	if len(msg.ToolCalls) > 0 {
		msg.ResponseMeta.FinishReason = "tool_calls"
	}
	return msg, nil
}
