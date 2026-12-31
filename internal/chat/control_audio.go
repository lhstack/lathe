package chat

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// ControlAudio 只存在于本次请求。目标字段用于核对录音时的选择，绝不用于构造连接。
type ControlAudio struct {
	ProviderID   string `json:"providerId"`
	ProviderName string `json:"providerName"`
	ModelName    string `json:"modelName"`
	Protocol     string `json:"protocol"`
	BaseURL      string `json:"baseURL"`
	MimeType     string `json:"mimeType"`
	Base64Data   string `json:"base64Data"`
}

// 仅接收设备端规范化的 16 kHz 单声道 PCM16 WAV，最多 60 秒。
const MaxControlAudioBytes = 44 + 16000*2*60

func (a *ControlAudio) validate(m store.Model, creds provider.Credentials) error {
	if a.ProviderID != m.ProviderID || a.ProviderName != creds.ProviderName || a.ModelName != creds.ModelName ||
		a.BaseURL != creds.BaseURL || a.Protocol != creds.Protocol {
		return errors.New("录音接收方已变更，未上传，请重新选择模型并录音")
	}
	if creds.Protocol == config.ProtocolCodexCLI {
		if a.MimeType != "audio/wav" || !validControlWAV(a.Base64Data) {
			return errors.New("录音无效或超过 60 秒，请重新录制单声道 WAV")
		}
		return nil
	}
	if strings.TrimSpace(creds.BaseURL) == "" || config.ValidateResponsesURL(creds.BaseURL) != nil {
		return errors.New("音频直发需要不含凭据和参数的 HTTPS 或本机回环 HTTP 供应商地址")
	}
	if !slices.Contains(narrowCapabilities(creds.Protocol, m.Capabilities), config.CapabilityAudio) || creds.ProviderName == provider.MockProviderName {
		return errors.New("所选主控模型或协议不支持音频输入，请切换模型或手动选择听写")
	}
	switch creds.Protocol {
	case config.ProtocolOpenAIChat, config.ProtocolGemini:
	case config.ProtocolOpenAIResponses:
		if provider.ValidateResponseAudio(a.MimeType) != nil {
			return errors.New("Responses 不支持此录音格式，请重新录音")
		}
	default:
		return errors.New("当前协议不支持音频直发")
	}
	if a.MimeType != "audio/wav" || !validControlWAV(a.Base64Data) {
		return errors.New("录音无效或超过 60 秒，请重新录制单声道 WAV")
	}
	return nil
}

// 首个请求前在本地走与模型调用相同的 ToolsNode，既能展示真实进度，又不要求模型
// 猜测纯录音中的意图。只把成功读取的音频放入首个用户消息，不构造模型调用历史。
func (t *controlDispatch) readInitialAudio(ctx context.Context, msg *schema.Message) error {
	files := t.files
	defer files.loader.Reset()
	if strings.TrimSpace(msg.Content) != "" {
		msg.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: msg.Content}}
	}
	msg.Content = ""
	args, err := json.Marshal(map[string]string{"path": controlRecordingName})
	if err != nil {
		return fmt.Errorf("准备主控录音路径失败：%w", err)
	}
	call := schema.ToolCall{ID: "initial-audio-0", Type: "function",
		Function: schema.FunctionCall{Name: media.ToolReadAudio, Arguments: string(args)}}
	results, err := t.node.Invoke(ctx, schema.AssistantMessage("", []schema.ToolCall{call}))
	if err != nil {
		return fmt.Errorf("主控读取录音失败：%w", err)
	}
	parts := files.loader.Peek(call.ID)
	if len(parts) != 1 || parts[0].Type != schema.ChatMessagePartTypeAudioURL {
		if len(results) == 1 && results[0] != nil {
			return fmt.Errorf("主控未发送录音：%s", results[0].Content)
		}
		return errors.New("主控未读取到录音，请检查格式和模型能力")
	}
	msg.UserInputMultiContent = append(msg.UserInputMultiContent, parts[0])
	return nil
}

func validControlWAV(data string) bool {
	return DecodeControlWAV(data) != nil
}

// DecodeControlWAV 供直发与桌面离线听写共用相同的格式、长度边界。非法输入返回 nil。
func DecodeControlWAV(data string) []byte {
	if len(data) > base64.StdEncoding.EncodedLen(MaxControlAudioBytes) || strings.ContainsAny(data, "\r\n") {
		return nil
	}
	b, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(b) <= 44 || len(b) > MaxControlAudioBytes || len(b)%2 != 0 {
		return nil
	}
	le := binary.LittleEndian
	valid := string(b[:4]) == "RIFF" && le.Uint32(b[4:]) == uint32(len(b)-8) &&
		string(b[8:16]) == "WAVEfmt " && le.Uint32(b[16:]) == 16 &&
		le.Uint16(b[20:]) == 1 && le.Uint16(b[22:]) == 1 && le.Uint32(b[24:]) == 16000 &&
		le.Uint32(b[28:]) == 32000 && le.Uint16(b[32:]) == 2 && le.Uint16(b[34:]) == 16 &&
		string(b[36:40]) == "data" && le.Uint32(b[40:]) == uint32(len(b)-44)
	if !valid {
		return nil
	}
	return b
}
