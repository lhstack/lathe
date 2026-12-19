package agent

import (
	"strings"

	"github.com/cloudwego/eino/schema"
)

// summaryTextInput 只给摘要供应商发送文字。工具调用和结果仍然配对，
// 不修改主模型持有的消息，也不把已经注入的图片带到另一个供应商。
func summaryTextInput(input []*schema.Message) []*schema.Message {
	out := make([]*schema.Message, len(input))
	for i, msg := range input {
		out[i] = msg
		if msg == nil || (len(msg.UserInputMultiContent) == 0 && len(msg.AssistantGenMultiContent) == 0 && len(msg.MultiContent) == 0) {
			continue
		}
		var text strings.Builder
		text.WriteString(msg.Content)
		for _, part := range msg.UserInputMultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				text.WriteString(part.Text)
			}
		}
		for _, part := range msg.AssistantGenMultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				text.WriteString(part.Text)
			}
		}
		for _, part := range msg.MultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				text.WriteString(part.Text)
			}
		}
		plain := *msg
		plain.UserInputMultiContent, plain.AssistantGenMultiContent, plain.MultiContent = nil, nil, nil
		plain.Content = text.String()
		if plain.Content == "" && len(plain.ToolCalls) == 0 {
			plain.Content = "[已省略媒体内容]"
		}
		out[i] = &plain
	}
	shortenSummaryTools(out)
	return out
}
