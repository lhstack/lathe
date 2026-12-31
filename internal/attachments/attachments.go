// Package attachments 负责消息附件的落盘与回读。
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
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"lathe/internal/config"
	"lathe/internal/fileops"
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

// Validate 在入队或打断当前回合前执行与落盘一致的检查。
func Validate(item Input) error {
	_, err := ValidatedSize(item)
	return err
}

// ValidatedSize 返回校验时实际解码的字节数，不信任前端大小或 base64 长度估算。
func ValidatedSize(item Input) (int64, error) {
	return decodeBase64To(io.Discard, item.Base64Data)
}

// Save 校验附件后按原始字节保存。
func (s *Store) Save(item Input) (store.Attachment, error) {
	mimeType := MimeType(item.Name, item.MimeType)
	ext := extensionOf(mimeType)
	if ext == "" {
		ext = ".bin"
	}
	name := displayName(item.Name, mimeType)
	id := uuid.NewString()
	rel := filepath.ToSlash(filepath.Join("attachments", id+ext))
	abs := filepath.Join(s.dataDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return store.Attachment{}, fmt.Errorf("attachments: create dir: %w", err)
	}
	file, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return store.Attachment{}, fmt.Errorf("attachments: create file: %w", err)
	}
	size, err := decodeBase64To(file, item.Base64Data)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(abs)
		if err != nil {
			return store.Attachment{}, err
		}
		return store.Attachment{}, fmt.Errorf("attachments: close file: %w", closeErr)
	}
	return store.Attachment{
		ID:       id,
		Name:     name,
		MimeType: mimeType,
		Path:     rel,
		Bytes:    size,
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

// PlanDownload 历史附件从存储路径流式复制，只有草稿和待发送附件才从 data URL 解码。
func (s *Store) PlanDownload(name, rel, dataURL string) (fileops.Download, error) {
	if rel == "" {
		return fileops.StreamDownload(name, "application/octet-stream", func(out io.Writer) error {
			_, err := decodeBase64To(out, dataURL)
			return err
		}), nil
	}
	if dataURL != "" {
		return fileops.Download{}, errors.New("附件路径无效")
	}
	abs, err := s.AbsolutePath(rel)
	if err != nil {
		return fileops.Download{}, err
	}
	return fileops.NamedFileDownload(name, abs, config.MaxAttachmentBytes), nil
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

// AbsolutePath 为定位、复制和另存为解析原件。只接受附件目录直属的普通文件，
// 不能让调用方借附件目录或文件的符号链接指向其他位置。
func (s *Store) AbsolutePath(rel string) (string, error) {
	abs, err := s.absPath(rel)
	if err != nil || filepath.FromSlash(rel) != filepath.Join("attachments", filepath.Base(abs)) {
		return "", errors.New("附件路径无效")
	}
	dir, err := os.Lstat(filepath.Dir(abs))
	if err != nil || !dir.IsDir() {
		return "", errors.New("附件目录不可用")
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("附件文件不可用")
	}
	return filepath.Abs(abs)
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

// decodeBase64To 流式验证并解码到目标，避免再为大附件分配一份完整字节。
func decodeBase64To(dst io.Writer, raw string) (int64, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, errors.New("缺少附件数据")
	}
	if idx := strings.Index(text, ";base64,"); strings.HasPrefix(text, "data:") && idx >= 0 {
		text = text[idx+len(";base64,"):]
	}
	// 流式解码器的分块边界不能变成接受中途填充的理由。
	if strings.Contains(strings.TrimRight(text, "=\r\n"), "=") {
		return 0, errors.New("文件数据不是合法的 base64")
	}
	const limit = config.MaxAttachmentBytes
	if len(text) > base64.StdEncoding.EncodedLen(limit) &&
		len(text)-strings.Count(text, "\n")-strings.Count(text, "\r") > base64.StdEncoding.EncodedLen(limit) {
		return 0, fmt.Errorf("单个文件不能超过 %d MB", limit>>20)
	}
	n, err := io.CopyN(dst, base64.NewDecoder(base64.StdEncoding, strings.NewReader(text)), limit+1)
	if n > limit {
		return 0, fmt.Errorf("单个文件不能超过 %d MB", limit>>20)
	}
	if err != io.EOF {
		var corrupt base64.CorruptInputError
		if errors.As(err, &corrupt) || errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, fmt.Errorf("文件数据不是合法的 base64：%w", err)
		}
		return 0, fmt.Errorf("attachments: write file: %w", err)
	}
	if n == 0 {
		return 0, errors.New("文件内容为空")
	}
	return n, nil
}

// MimeType 兼容系统剪贴板未提供类型的文件。只用扩展名推断，不解析文件正文。
func MimeType(name, raw string) string {
	kind, _, err := mime.ParseMediaType(raw)
	if err != nil || !strings.Contains(kind, "/") || kind == "application/octet-stream" {
		kind, _, _ = mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(name)))
	}
	switch kind {
	case "":
		return "application/octet-stream"
	case "image/jpg":
		return "image/jpeg"
	default:
		return kind
	}
}

// extensionOf 只返回模型支持的媒体格式对应的扩展名。
func extensionOf(mimeType string) string {
	switch mimeType {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/ogg":
		return ".ogg"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return ".m4a"
	case "audio/webm":
		return ".weba"
	default:
		return ""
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
	return path.Base(strings.ReplaceAll(name, `\`, "/"))
}
