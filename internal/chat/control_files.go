package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/attachments"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/store"
)

const MaxControlFileBytes = 32 << 20

// 个人主控按路径读共享目录；临时建议窗口和直发录音只使用本次输入。
type controlFiles struct {
	service     *Service
	dir         string
	items       map[string]store.Attachment
	shared      bool
	workDir     string
	realWorkDir string
	private     bool
	readErr     error
	pending     *outgoingAttachments
	current     []store.Attachment
	usedAudio   map[string]bool
	recording   []byte
	media       []string
	progress    *controlProgress
	loader      *media.Loader
	native      bool
	caps        []string
}

func (s *Service) prepareControlInput(ctx context.Context, in ControlRequest, msg *schema.Message, creds *provider.Credentials, model store.Model) (*controlFiles, error) {
	if in.personal == nil && in.Audio == nil && len(in.Files) == 0 {
		return nil, nil
	}
	f := &controlFiles{service: s, shared: in.personal != nil, loader: media.NewLoader(), usedAudio: make(map[string]bool)}
	var err error
	if in.Audio != nil {
		if err := f.prepareRecording(in.Audio, msg, creds, model); err != nil {
			return nil, err
		}
	}
	f.native = creds.Protocol == config.ProtocolCodexCLI
	f.caps = narrowCapabilities(creds.Protocol, model.Capabilities)
	if !f.native && config.ValidateResponsesURL(creds.BaseURL) != nil && creds.ProviderName != provider.MockProviderName {
		f.readErr = errors.New("主控读取文件需要 HTTPS 或本机回环 HTTP 地址，不含凭据或查询参数")
		if len(in.Files) > 0 {
			return nil, f.readErr
		}
	}
	if creds.ProviderName == provider.MockProviderName {
		f.caps = nil
	}
	if len(in.Files) > 0 {
		files, err := f.validateUploads(in.Files)
		if err != nil {
			return nil, err
		}
		f.dir, err = s.controlAttachmentDir()
		if err != nil {
			return nil, err
		}
		if err = f.save(ctx, files, msg); err != nil {
			return nil, errors.Join(err, f.close())
		}
	} else if f.shared {
		f.dir, err = s.controlDirectory()
		if err != nil {
			return nil, err
		}
	}
	f.private = in.Audio != nil || len(in.Files) > 0
	if f.private {
		protectControlUpload(creds)
	}
	return f, nil
}

// 只在实际交付私密输入时关闭重试和请求记录，不影响没有读文件的纯文本请求。
func protectControlUpload(creds *provider.Credentials) {
	creds.Responses.CacheTTL = ""
	creds.Responses.Diagnostics = false
	creds.SingleUpload = !config.IsCLI(creds.Protocol)
}

// 录音直发不生成附件目录、索引或清单。
func (f *controlFiles) prepareRecording(audio *ControlAudio, msg *schema.Message, creds *provider.Credentials, model store.Model) error {
	if err := audio.validate(model, *creds); err != nil {
		return err
	}
	f.media = append(f.media, audio.Base64Data)
	if creds.Protocol == config.ProtocolCodexCLI {
		part, err := media.DirectInput(media.KindAudio, audio.MimeType, audio.Base64Data)
		if err != nil {
			return err
		}
		msg.UserInputMultiContent = []schema.MessageInputPart{part}
		return nil
	}
	f.recording = DecodeControlWAV(audio.Base64Data)
	f.items = map[string]store.Attachment{controlRecordingName: {Path: controlRecordingName, Name: controlRecordingName, MimeType: audio.MimeType, Bytes: int64(len(f.recording))}}
	return nil
}

const controlRecordingName = "recording.wav"

func (f *controlFiles) validateUploads(files []Attachment) ([]Attachment, error) {
	if len(files) > 12 {
		return nil, errors.New("主控单次最多发送 12 个附件")
	}
	normalized := slices.Clone(files)
	var total int
	for i, file := range files {
		if strings.TrimSpace(file.Name) == "" || file.Name == "." || file.Name == ".." || len(file.Name) > 512 || strings.ContainsAny(file.Name, "\r\n\x00/\\") {
			return nil, errors.New("附件名称无效，请重新选择")
		}
		mime := attachments.MimeType(file.Name, file.MimeType)
		if f.native {
			var err error
			mime, err = codexToolMIME(store.Attachment{Name: file.Name, MimeType: mime})
			if err != nil {
				return nil, err
			}
		}
		kind := attachments.KindOf(mime)
		limit := int(config.ModelMediaLimit(kind))
		if kind == "" {
			limit = 2 << 20
		} else if !f.native && !slices.Contains(f.caps, kind) {
			return nil, fmt.Errorf("主控模型不支持附件「%s」的 %s 输入，请换模型或移除附件", file.Name, kind)
		}
		raw := strings.TrimSpace(file.Base64Data)
		if strings.HasPrefix(raw, "data:") {
			_, raw, _ = strings.Cut(raw, ";base64,")
		}
		if len(raw) > base64.StdEncoding.EncodedLen(limit) {
			return nil, fmt.Errorf("附件「%s」超过主控读取上限 %d MiB", file.Name, limit>>20)
		}
		data, err := base64.StdEncoding.Strict().DecodeString(raw)
		if err != nil || len(data) == 0 || len(data) > limit {
			return nil, fmt.Errorf("附件「%s」内容为空、损坏或超限", file.Name)
		}
		total += len(data)
		if total > MaxControlFileBytes {
			return nil, errors.New("主控单次附件总量不能超过 32 MiB")
		}
		if kind == "" {
			if mime == "application/pdf" || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				return nil, fmt.Errorf("附件「%s」不是可读取的 UTF-8 文本，请先转换格式", file.Name)
			}
		} else {
			f.media = append(f.media, raw)
		}
		normalized[i].MimeType = mime
		normalized[i].Base64Data = raw
	}
	return normalized, nil
}

func (f *controlFiles) AttachmentByPath(path string) (store.Attachment, bool) {
	item, ok := f.items[path]
	return item, ok && attachments.KindOf(item.MimeType) != ""
}

func (f *controlFiles) readText(path string) ([]byte, error) {
	if f.shared {
		return f.readWorkspaceText(path)
	}
	item, ok := f.items[path]
	if !ok || attachments.KindOf(item.MimeType) != "" {
		return nil, errors.New("只能读取本轮上传的文本文件，请核对绝对路径")
	}
	return f.original(item)
}

func (f *controlFiles) ReadAttachmentBytes(item store.Attachment) ([]byte, error) {
	audio := attachments.KindOf(item.MimeType) == config.CapabilityAudio
	if audio && f.usedAudio[item.Path] {
		return nil, errors.New("本轮音频已读取，不重复发送")
	}
	if item.Path == controlRecordingName && f.recording != nil {
		f.usedAudio[item.Path] = true
		return f.recording, nil
	}
	data, err := f.original(item)
	if err != nil {
		return nil, err
	}
	if audio {
		f.usedAudio[item.Path] = true
	}
	return data, nil
}

// 只在工具实际交付文件时保护回显，不预读历史文件，也不把媒体写入回执。
func (f *controlFiles) protectWorkspaceMedia(path, mime, raw string) error {
	if f.recording != nil && path == controlRecordingName {
		return nil // 直发录音已经在本地预读时登记。
	}
	if attachments.KindOf(mime) == config.CapabilityAudio {
		if f.usedAudio[path] {
			return errors.New("本轮音频已读取，不重复发送")
		}
		f.usedAudio[path] = true
	}
	f.private = true
	if !slices.Contains(f.media, raw) {
		f.media = append(f.media, raw)
		if f.progress != nil {
			f.progress.mu.Lock()
			f.progress.protectMedia(raw)
			f.progress.mu.Unlock()
		}
	}
	return nil
}

// 只改本次请求的副本，下一步历史仍为原始工具状态，不重复发送已读媒体。
func (f *controlFiles) requestMessages(input []*schema.Message) []*schema.Message {
	messages := slices.Clone(input)
	for i := len(messages) - 1; i >= 0 && messages[i].Role == schema.Tool; i-- {
		copy := *messages[i]
		messages[i] = &copy
	}
	f.loader.Inject(messages)
	f.loader.Reset()
	return messages
}

func (f *controlFiles) echoed(msg *schema.Message) bool {
	for _, raw := range f.media {
		if controlEchoedMedia(msg, raw) {
			return true
		}
	}
	return false
}

func controlEchoedMedia(msg *schema.Message, raw string) bool {
	if strings.Contains(msg.Content, raw) || strings.Contains(msg.ReasoningContent, raw) {
		return true
	}
	for _, call := range msg.ToolCalls {
		if strings.Contains(call.Function.Arguments, raw) || strings.Contains(call.ID, raw) || strings.Contains(call.Function.Name, raw) {
			return true
		}
	}
	return false
}
