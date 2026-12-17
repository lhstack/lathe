package provider

import (
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"

	"lathe/internal/store"
)

// 只回传工具链需要的加密推理项，不把界面展示的推理摘要当作助手正文。
const responseReplayKey = "lathe_responses_replay"

func responseInput(msg *schema.Message) (responses.ResponseInputParam, error) {
	var items responses.ResponseInputParam
	switch msg.Role {
	case schema.System, schema.User:
		role := responses.EasyInputMessageRole(msg.Role)
		if len(msg.UserInputMultiContent) == 0 {
			return append(items, responses.ResponseInputItemParamOfMessage(msg.Content, role)), nil
		}
		var parts responses.ResponseInputMessageContentListParam
		for _, part := range msg.UserInputMultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				parts = append(parts, responses.ResponseInputContentParamOfInputText(part.Text))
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
		items = append(items, responses.ResponseInputItemParamOfMessage(parts, role))
	case schema.Assistant:
		if msg.Content != "" {
			items = append(items, responses.ResponseInputItemParamOfMessage(msg.Content, responses.EasyInputMessageRoleAssistant))
		}
		for _, call := range msg.ToolCalls {
			replay, _ := call.Extra[responseReplayKey].(store.ToolReplay)
			for _, r := range replay.Reasoning {
				items = append(items, responses.ResponseInputItemUnionParam{OfReasoning: &responses.ResponseReasoningItemParam{
					ID: r.ID, EncryptedContent: param.NewOpt(r.Encrypted), Summary: []responses.ResponseReasoningItemSummaryParam{},
				}})
			}
			item := responses.ResponseInputItemParamOfFunctionCall(call.Function.Arguments, call.ID, call.Function.Name)
			if replay.ResponseItemID != "" {
				item.OfFunctionCall.ID = param.NewOpt(replay.ResponseItemID)
			}
			items = append(items, item)
		}
	case schema.Tool:
		item, err := responseToolResult(msg)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	default:
		return nil, fmt.Errorf("unsupported role %q", msg.Role)
	}
	return items, nil
}

func responseToolResult(msg *schema.Message) (responses.ResponseInputItemUnionParam, error) {
	if len(msg.UserInputMultiContent) == 0 {
		return responses.ResponseInputItemParamOfFunctionCallOutput(msg.ToolCallID, msg.Content), nil
	}
	var output responses.ResponseFunctionCallOutputItemListParam
	for _, part := range msg.UserInputMultiContent {
		var item responses.ResponseFunctionCallOutputItemUnionParam
		if part.Type == schema.ChatMessagePartTypeText {
			item.OfInputText = &responses.ResponseInputTextContentParam{Text: part.Text}
		} else {
			url, err := responseImageURL(part)
			if err != nil {
				return responses.ResponseInputItemUnionParam{}, err
			}
			item.OfInputImage = &responses.ResponseInputImageContentParam{ImageURL: param.NewOpt(url), Detail: "auto"}
		}
		output = append(output, item)
	}
	return responses.ResponseInputItemParamOfFunctionCallOutput(msg.ToolCallID, output), nil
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

func responseMessage(result *responses.Response) (*schema.Message, error) {
	if result.Status == "failed" || result.Error.Message != "" {
		return nil, fmt.Errorf("provider: Responses failed: %s %s", result.Error.Code, result.Error.Message)
	}
	if result.Status == "incomplete" {
		return nil, fmt.Errorf("provider: Responses incomplete: %s", result.IncompleteDetails.Reason)
	}
	msg := schema.AssistantMessage("", nil)
	var pending []store.EncryptedReasoning
	var summaries []string
	for _, item := range result.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				msg.Content += part.Text + part.Refusal
			}
		case "reasoning":
			for _, summary := range item.Summary {
				summaries = append(summaries, summary.Text)
			}
			if item.EncryptedContent != "" {
				pending = append(pending, store.EncryptedReasoning{ID: item.ID, Encrypted: item.EncryptedContent})
			}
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
	usage := result.Usage
	msg.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: &schema.TokenUsage{
		PromptTokens: int(usage.InputTokens), CompletionTokens: int(usage.OutputTokens), TotalTokens: int(usage.TotalTokens),
		PromptTokenDetails:      schema.PromptTokenDetails{CachedTokens: int(usage.InputTokensDetails.CachedTokens)},
		CompletionTokensDetails: schema.CompletionTokensDetails{ReasoningTokens: int(usage.OutputTokensDetails.ReasoningTokens)},
	}}
	if len(msg.ToolCalls) > 0 {
		msg.ResponseMeta.FinishReason = "tool_calls"
	}
	return msg, nil
}
