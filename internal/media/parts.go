// 模态内容到请求部分的转换，以及工具调用 id 的取得方式。
package media

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// callIDFrom 返回当前这次工具调用的 id。
//
// 注入时按同一个 id 找回内容，因此 id 是「工具结果」与「模态内容」之间唯一的关联键。
// 不在工具调用上下文里时返回空串，调用方据此跳过记录而不是把内容挂到空键上。
func callIDFrom(ctx context.Context) string {
	return compose.GetToolCallID(ctx)
}

// DirectInput 将已编码的媒体包装为请求输入，供媒体工具和仅支持原生搜索的模型共用。
func DirectInput(kind Kind, mimeType, base64Data string) (schema.MessageInputPart, error) {
	if mimeType == "" {
		return schema.MessageInputPart{}, errors.New("缺少附件的 MIME 类型，无法发送")
	}
	common := schema.MessagePartCommon{
		Base64Data: &base64Data,
		MIMEType:   mimeType,
	}
	switch kind {
	case KindImage:
		return schema.MessageInputPart{
			Type:  schema.ChatMessagePartTypeImageURL,
			Image: &schema.MessageInputImage{MessagePartCommon: common},
		}, nil
	case KindVideo:
		return schema.MessageInputPart{
			Type:  schema.ChatMessagePartTypeVideoURL,
			Video: &schema.MessageInputVideo{MessagePartCommon: common},
		}, nil
	case KindAudio:
		return schema.MessageInputPart{
			Type:  schema.ChatMessagePartTypeAudioURL,
			Audio: &schema.MessageInputAudio{MessagePartCommon: common},
		}, nil
	default:
		return schema.MessageInputPart{}, fmt.Errorf("不支持的模态「%s」", kind)
	}
}
