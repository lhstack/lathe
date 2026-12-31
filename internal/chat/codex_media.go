package chat

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/attachments"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/store"
)

// 引导跟随正在运行的模型；普通排队消息在实际发送时重新检查。
type codexMediaPolicy struct {
	native bool
	audio  bool
}

func codexMediaFor(protocol, capabilities string) codexMediaPolicy {
	if protocol != config.ProtocolCodexCLI {
		return codexMediaPolicy{}
	}
	return codexMediaPolicy{native: true, audio: config.HasCapability(capabilities, config.CapabilityAudio)}
}

func (m *turnModel) codexMedia() codexMediaPolicy {
	return codexMediaFor(m.creds.Protocol, m.model.Capabilities)
}

// 第一条 agent:user 回执发出时客户端已可引导，不应等 CLI 握手后才校验。
func (s *Service) setTurnMedia(sessionID string, policy codexMediaPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.sessions[sessionID]; run != nil {
		run.codexMedia = policy
	}
}

func (s *Service) selectedCodexMedia(ctx context.Context, providerID, modelID string) (codexMediaPolicy, error) {
	protocol, err := s.providerProtocol(ctx, providerID)
	if err != nil || protocol != config.ProtocolCodexCLI {
		return codexMediaPolicy{}, err
	}
	model, err := s.store.GetModel(ctx, modelID)
	if err != nil {
		return codexMediaPolicy{}, err
	}
	if model.ProviderID != providerID {
		return codexMediaPolicy{}, errors.New("请重新选择当前供应商的模型")
	}
	return codexMediaFor(protocol, model.Capabilities), nil
}

func (p codexMediaPolicy) validate(items []store.Attachment) error {
	if !p.native {
		return nil
	}
	for _, item := range items {
		mime := codexAttachmentMIME(item)
		switch attachments.KindOf(mime) {
		case config.CapabilityVideo:
			return fmt.Errorf("Codex CLI 不支持视频输入，请移除「%s」或切换模型", item.Name)
		case config.CapabilityAudio:
			if !p.audio {
				return fmt.Errorf("当前 Codex 模型不支持音频输入，请移除「%s」或切换模型", item.Name)
			}
			if _, err := codexAudioMIME(mime); err != nil {
				return fmt.Errorf("附件「%s」：%w", item.Name, err)
			}
			if item.Bytes > config.MaxAudioBytes {
				return fmt.Errorf("音频「%s」超过单文件 %d MiB 上限", item.Name, config.MaxAudioBytes>>20)
			}
		}
	}
	return nil
}

// 不同系统的 MIME 数据库并不一致。显式 audio/webm 等音频声明优先于扩展名。
func codexAttachmentMIME(item store.Attachment) string {
	ext := strings.ToLower(filepath.Ext(item.Name))
	// 部分系统对这些扩展名返回容器或编码名称，只在文件扩展名也匹配时转换。
	if ext == ".m4a" && item.MimeType == "audio/mp4a-latm" {
		return "audio/mp4"
	}
	if ext == ".ogg" && item.MimeType == "application/ogg" {
		return "audio/ogg"
	}
	if item.MimeType != "" && item.MimeType != "application/octet-stream" {
		return item.MimeType
	}
	switch ext {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".avi", ".mpg", ".mpeg", ".flv", ".wmv", ".3gp", ".ogv":
		return "video/unknown"
	case ".wav", ".mp3", ".m4a", ".ogg":
		return "audio/" + ext[1:]
	}
	return item.MimeType
}

func codexAudioMIME(mime string) (string, error) {
	switch mime {
	case "audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave":
		return "audio/wav", nil
	case "audio/mp3", "audio/mpeg":
		return "audio/mpeg", nil
	case "audio/m4a", "audio/x-m4a", "audio/mp4":
		return "audio/mp4", nil
	case "audio/webm", "audio/ogg":
		return mime, nil
	default:
		return "", errors.New("Codex 不支持此音频格式，请使用 WAV、MP3、M4A、WebM 或 Ogg")
	}
}

// 只在新输入、明确重做和本轮引导进入请求前调用。历史回放不读附件，
// 也不信任用户或工具可以改写的工作区副本。
func (s *Service) codexAudioParts(ctx context.Context, policy codexMediaPolicy, items []store.Attachment) ([]schema.MessageInputPart, error) {
	if !policy.native {
		return nil, nil
	}
	if err := policy.validate(items); err != nil {
		return nil, err
	}
	var parts []schema.MessageInputPart
	for _, item := range items {
		mime := codexAttachmentMIME(item)
		if attachments.KindOf(mime) != config.CapabilityAudio {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mime, err := codexAudioMIME(mime)
		if err != nil {
			return nil, err
		}
		data, err := s.files.Read(item)
		if err != nil {
			return nil, fmt.Errorf("读取音频附件「%s」失败：%w", item.Name, err)
		}
		if len(data) == 0 || int64(len(data)) != item.Bytes {
			return nil, fmt.Errorf("音频附件「%s」为空或已变化，请重新发送", item.Name)
		}
		part, err := media.DirectInput(media.KindAudio, mime, base64.StdEncoding.EncodeToString(data))
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}
