package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"lathe/internal/attachments"
	"lathe/internal/config"
	"lathe/internal/store"
)

// 引导跟随正在运行的协议。Lathe 校验附件格式和大小，模型是否支持由 Codex 判断。
type codexMediaPolicy struct {
	native bool
}

func codexMediaFor(protocol string) codexMediaPolicy {
	return codexMediaPolicy{native: protocol == config.ProtocolCodexCLI}
}

func (m *turnModel) codexMedia() codexMediaPolicy {
	return codexMediaFor(m.creds.Protocol)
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
	return codexMediaFor(protocol), nil
}

func (p codexMediaPolicy) validate(items []store.Attachment) error {
	if !p.native {
		return nil
	}
	for _, item := range items {
		if _, err := codexToolMIME(item); err != nil {
			return err
		}
	}
	return nil
}

// 只规范工具视图的 MIME，不改写持久化元数据或提前读取音频。
func (p codexMediaPolicy) toolItems(items []store.Attachment) ([]store.Attachment, error) {
	if !p.native {
		return items, nil
	}
	out := slices.Clone(items)
	for i, item := range items {
		mime, err := codexToolMIME(item)
		if err != nil {
			return nil, err
		}
		out[i].MimeType = mime
	}
	return out, nil
}

func codexToolMIME(item store.Attachment) (string, error) {
	mime := codexAttachmentMIME(item)
	switch attachments.KindOf(mime) {
	case config.CapabilityVideo:
		return "", fmt.Errorf("Codex CLI 不支持视频输入，请移除「%s」或切换模型", item.Name)
	case config.CapabilityAudio:
		normalized, err := codexAudioMIME(mime)
		if err != nil {
			return "", fmt.Errorf("附件「%s」：%w", item.Name, err)
		}
		if item.Bytes > config.MaxAudioBytes {
			return "", fmt.Errorf("音频「%s」超过单文件 %d MiB 上限", item.Name, config.MaxAudioBytes>>20)
		}
		return normalized, nil
	default:
		return mime, nil
	}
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

func validateCodexAudio(mime string) error {
	_, err := codexAudioMIME(mime)
	return err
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

// 重做删除原回复前仍须确认原件可用。这里只查路径和状态，不加载内容。
func (s *Service) checkCodexAudioReplay(items []store.Attachment) error {
	files, err := codexMediaFor(config.ProtocolCodexCLI).toolItems(items)
	if err != nil {
		return err
	}
	for _, item := range files {
		if attachments.KindOf(item.MimeType) != config.CapabilityAudio {
			continue
		}
		path, err := s.files.AbsolutePath(item.Path)
		if err != nil {
			return fmt.Errorf("读取音频附件「%s」失败：%w", item.Name, err)
		}
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("检查音频附件「%s」失败：%w", item.Name, err)
		}
		if !info.Mode().IsRegular() || item.Bytes <= 0 || info.Size() != item.Bytes {
			return fmt.Errorf("音频附件「%s」为空或已变化，请重新发送", item.Name)
		}
	}
	return nil
}

// codexToolFiles 只负责匹配本轮原件。普通会话的工作区寻址由媒体工具独立处理。
type codexToolFiles struct{ *turnAttachments }

func (f codexToolFiles) AttachmentByPath(path string) (store.Attachment, bool) {
	item, ok := f.turnAttachments.AttachmentByPath(path)
	// 只用精确的音频附件路径选中原件，不让同名附件遮住工作区文件。
	if !ok || attachments.KindOf(item.MimeType) == config.CapabilityAudio && (item.WorkspacePath == "" || path != item.WorkspacePath) {
		return store.Attachment{}, false
	}
	return item, true
}

func (f codexToolFiles) ReadAttachmentBytes(item store.Attachment) ([]byte, error) {
	if _, err := f.files.AbsolutePath(item.Path); err != nil {
		return nil, fmt.Errorf("附件「%s」不可用：%w", item.Name, err)
	}
	data, err := f.files.Read(item)
	if err != nil {
		return nil, fmt.Errorf("读取附件「%s」失败：%w", item.Name, err)
	}
	if len(data) == 0 || int64(len(data)) != item.Bytes {
		return nil, fmt.Errorf("附件「%s」为空或已变化，请重新发送", item.Name)
	}
	return data, nil
}
