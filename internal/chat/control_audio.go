package chat

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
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

func (a *ControlAudio) prepare(msg *schema.Message, m store.Model, creds *provider.Credentials) error {
	if a.ProviderID != m.ProviderID || a.ProviderName != creds.ProviderName || a.ModelName != creds.ModelName ||
		a.BaseURL != creds.BaseURL || a.Protocol != creds.Protocol {
		return errors.New("录音接收方已变更，未上传，请重新选择模型并录音")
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
	part, err := media.DirectInput(media.KindAudio, a.MimeType, a.Base64Data)
	if err != nil {
		return err
	}
	if strings.TrimSpace(msg.Content) != "" {
		msg.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: msg.Content}}
	}
	msg.Content = ""
	msg.UserInputMultiContent = append(msg.UserInputMultiContent, part)
	creds.SingleUpload = true
	creds.Responses.CacheTTL = ""
	creds.Responses.Diagnostics = false
	return nil
}

func validControlWAV(data string) bool {
	if len(data) > base64.StdEncoding.EncodedLen(MaxControlAudioBytes) || strings.ContainsAny(data, "\r\n") {
		return false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(b) <= 44 || len(b) > MaxControlAudioBytes || len(b)%2 != 0 {
		return false
	}
	le := binary.LittleEndian
	return string(b[:4]) == "RIFF" && le.Uint32(b[4:]) == uint32(len(b)-8) &&
		string(b[8:16]) == "WAVEfmt " && le.Uint32(b[16:]) == 16 &&
		le.Uint16(b[20:]) == 1 && le.Uint16(b[22:]) == 1 && le.Uint32(b[24:]) == 16000 &&
		le.Uint32(b[28:]) == 32000 && le.Uint16(b[32:]) == 2 && le.Uint16(b[34:]) == 16 &&
		string(b[36:40]) == "data" && le.Uint32(b[40:]) == uint32(len(b)-44)
}
