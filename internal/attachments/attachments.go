// Package attachments 负责多模态附件的落盘与回读。
//
// 附件二进制不进数据库：库里只存文件名、MIME、大小与相对路径，
// 原始字节写在 <dataDir>/attachments/<id>.<ext>，
// 这样数据库读写不会被几 MB 的 base64 拖慢，数据目录整体搬迁也不会失效。
//
// 关键约定：本包只负责「存得住、读得回」，不负责把内容拼进请求。
// 正文永不内联 base64，请求侧的模态内容由 media 包配合中间件注入。
package attachments

import (
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"lathe/internal/config"
	"lathe/internal/store"
)

// Kind 是从 MIME 类型推断出的模态，取值与 config.Capability* 一致。
//
// 仍然返回 string 而不是自定义类型：它要直接和 config.HasCapability 比较。
func KindOf(mimeType string) string {
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return config.CapabilityImage
	case strings.HasPrefix(mimeType, "video/"):
		return config.CapabilityVideo
	case strings.HasPrefix(mimeType, "audio/"):
		return config.CapabilityAudio
	default:
		return ""
	}
}

// Store 是附件的落盘门面。
type Store struct {
	dataDir string
}

// NewStore 构造附件存储。dataDir 与应用数据目录一致。
func NewStore(dataDir string) *Store {
	return &Store{dataDir: dataDir}
}

// Input 是一次待落盘的附件。
type Input struct {
	// Name 是用户附上时的原始文件名，可为空（粘贴图片常常没有名字）。
	Name string `json:"name"`
	// MimeType 是浏览器读到的真实类型。
	MimeType string `json:"mimeType"`
	// Base64Data 允许带 data URL 前缀，前端直接用 FileReader 的结果即可。
	Base64Data string `json:"base64Data"`
}

// Save 把一份附件写入数据目录并返回它的元信息。
//
// MIME 必须是受支持的模态；不做格式转换，也不猜测类型：
// 前端读到的原始类型就是唯一可信来源，猜错会让上游解码失败。
func (s *Store) Save(item Input) (store.Attachment, error) {
	mimeType := normalizeMime(item.MimeType)
	kind := KindOf(mimeType)
	if kind == "" {
		return store.Attachment{}, fmt.Errorf("不支持的文件类型「%s」，只能附上图片、视频或音频", mimeType)
	}
	ext, err := extensionOf(mimeType)
	if err != nil {
		return store.Attachment{}, err
	}

	data, err := decodeBase64(item.Base64Data)
	if err != nil {
		return store.Attachment{}, err
	}
	if len(data) == 0 {
		return store.Attachment{}, errors.New("文件内容为空")
	}
	limit := config.AttachmentLimit(kind)
	if int64(len(data)) > limit {
		return store.Attachment{}, fmt.Errorf(
			"单个文件不能超过 %d MB，当前 %.1f MB", limit>>20, float64(len(data))/(1<<20))
	}

	id := uuid.NewString()
	rel := filepath.ToSlash(filepath.Join("attachments", id+ext))
	abs := filepath.Join(s.dataDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return store.Attachment{}, fmt.Errorf("attachments: create dir: %w", err)
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		return store.Attachment{}, fmt.Errorf("attachments: write file: %w", err)
	}
	return store.Attachment{
		ID:       id,
		Name:     displayName(item.Name, mimeType),
		MimeType: mimeType,
		Path:     rel,
		Bytes:    int64(len(data)),
	}, nil
}

// Read 读回附件的原始字节。
func (s *Store) Read(item store.Attachment) ([]byte, error) {
	abs, err := s.absPath(item.Path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("attachments: read %s: %w", item.Path, err)
	}
	return data, nil
}

// DataURL 把附件读成 data URL，仅用于界面缩略图与本地预览。
//
// 注意用途：这是「给界面看」的出口，不是「给模型看」的出口。
// 请求侧只注入 MIME + base64 部分，绝不把 data URL 当文本塞进正文。
func (s *Store) DataURL(item store.Attachment) (string, error) {
	data, err := s.Read(item)
	if err != nil {
		return "", err
	}
	return "data:" + item.MimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// Remove 删除一个附件的文件。文件已不存在不算错误：删除消息时允许重复清理。
func (s *Store) Remove(item store.Attachment) error {
	abs, err := s.absPath(item.Path)
	if err != nil {
		return err
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("attachments: remove %s: %w", item.Path, err)
	}
	return nil
}

// absPath 把相对路径解析到数据目录内，并拒绝越界路径。
// AbsolutePath 返回附件在磁盘上的绝对路径。
//
// 与 absPath 的区别是公开且会校验路径仍指向真实文件：
// 界面用它做「复制路径」与「在系统中打开」，指向不存在的路径没有意义。
func (s *Store) AbsolutePath(rel string) (string, error) {
	abs, err := s.absPath(rel)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("attachments: stat %s: %w", rel, err)
	}
	return abs, nil
}

// absPath 把相对路径解析成数据目录下的绝对路径，并拒绝越界。
func (s *Store) absPath(rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", errors.New("attachments: empty path")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("attachments: path %q escapes data dir", rel)
	}
	return filepath.Join(s.dataDir, clean), nil
}

// decodeBase64 解码附件内容：兼容带 data URL 前缀的写法。
func decodeBase64(raw string) ([]byte, error) {
	text := strings.TrimSpace(raw)
	if idx := strings.Index(text, ";base64,"); idx >= 0 {
		text = text[idx+len(";base64,"):]
	}
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, fmt.Errorf("文件数据不是合法的 base64：%w", err)
	}
	return data, nil
}

// normalizeMime 统一 MIME 写法：小写，且把 image/jpg 归到 image/jpeg。
func normalizeMime(raw string) string {
	mimeType := strings.ToLower(strings.TrimSpace(raw))
	if mimeType == "image/jpg" {
		return "image/jpeg"
	}
	return mimeType
}

// extensionOf 校验 MIME 类型并返回落盘扩展名。
//
// 白名单而不是「任意 image/*」：模型侧要按 MIME 拼 data URL，
// 编错格式只会在上游换回一个难懂的 400。
func extensionOf(mimeType string) (string, error) {
	switch mimeType {
	case "image/png":
		return ".png", nil
	case "image/jpeg":
		return ".jpg", nil
	case "image/gif":
		return ".gif", nil
	case "image/webp":
		return ".webp", nil
	case "video/mp4":
		return ".mp4", nil
	case "video/webm":
		return ".webm", nil
	case "video/quicktime":
		return ".mov", nil
	case "audio/mpeg":
		return ".mp3", nil
	case "audio/wav", "audio/x-wav":
		return ".wav", nil
	case "audio/ogg":
		return ".ogg", nil
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return ".m4a", nil
	case "audio/webm":
		return ".weba", nil
	default:
		return "", fmt.Errorf("不支持的文件格式「%s」，支持 png / jpeg / gif / webp、"+
			"mp4 / webm / mov、mp3 / wav / ogg / m4a", mimeType)
	}
}

// displayName 生成附件的展示名。
//
// 粘贴来的图片没有文件名，用 MIME 推断扩展名补一个，
// 这样模型在消息里看到的「附件：xxx」不会是一串空白。
func displayName(raw, mimeType string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		ext := ""
		if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
			ext = exts[0]
		}
		if ext == "" {
			ext = ".bin"
		}
		return "粘贴的文件" + ext
	}
	// 只保留末段，避免前端把整条本地路径当文件名传上来。
	return path.Base(filepath.ToSlash(name))
}
