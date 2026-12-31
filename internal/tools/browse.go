package tools

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"lathe/internal/config"
	"lathe/internal/textfile"
)

// 只读浏览的上限，避免把超大文件或超长目录一次塞给界面。
const (
	maxBrowseEntries = 500
	maxBrowseBytes   = 200 * 1024
)

// Browser 提供只读的工作区浏览能力，供界面展示目录与文件内容。
//
// 与工具共用同一套路径边界校验：浏览同样不能越出工作区。
type Browser struct {
	workspace *workspace
}

// NewBrowser 以 workDir 为根创建浏览器。
func NewBrowser(workDir string) *Browser {
	return &Browser{workspace: &workspace{root: workDir}}
}

// DirEntry 是目录中的一条记录。
type DirEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	IsDir    bool   `json:"isDir"`
	Editable bool   `json:"editable"`
	Size     int64  `json:"size"`
	ModTime  int64  `json:"modTime"`
}

// DirListing 是一次目录浏览的结果。
type DirListing struct {
	// Path 是相对工作区的路径，根目录为 "."。
	Path    string     `json:"path"`
	Parent  string     `json:"parent"`
	Entries []DirEntry `json:"entries"`
	// Truncated 表示条目数超过上限，只返回了前 maxBrowseEntries 条。
	Truncated bool `json:"truncated"`
}

// FileContent 是一次文件读取的结果。
type FileContent struct {
	Path string `json:"path"`
	// Content 是文件文本内容；二进制文件返回空并置 Binary。
	Content  string `json:"content"`
	Size     int64  `json:"size"`
	Language string `json:"language"`
	Revision string `json:"revision"`
	Editable bool   `json:"editable"`
	// TotalLines 是内容总行数，供预览侧渲染行号列与校验行蛺。
	TotalLines int  `json:"totalLines"`
	Binary     bool `json:"binary"`
	Truncated  bool `json:"truncated"`
}

// List 列出目录内容。rawPath 为空表示工作区根目录。
func (b *Browser) List(rawPath string) (DirListing, error) {
	if rawPath == "" {
		rawPath = "."
	}
	abs, err := b.workspace.resolve(rawPath)
	if err != nil {
		return DirListing{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DirListing{}, err
	}
	if !info.IsDir() {
		return DirListing{}, fmt.Errorf("%s is not a directory", rawPath)
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		return DirListing{}, err
	}
	sort.SliceStable(entries, func(i, j int) bool {
		// 目录在前，其后按名称不区分大小写排序，与常见编辑器一致。
		if entries[i].IsDir() != entries[j].IsDir() {
			return entries[i].IsDir()
		}
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})

	rel, err := b.relOf(abs)
	if err != nil {
		return DirListing{}, err
	}

	listing := DirListing{
		Path:    rel,
		Parent:  parentOf(rel),
		Entries: make([]DirEntry, 0, len(entries)),
	}
	for index, entry := range entries {
		if index >= maxBrowseEntries {
			listing.Truncated = true
			break
		}
		item := DirEntry{
			Name:  entry.Name(),
			Path:  joinRel(rel, entry.Name()),
			IsDir: entry.IsDir(),
		}
		if info, err := entry.Info(); err == nil {
			item.Size = info.Size()
			item.ModTime = info.ModTime().UnixMilli()
			item.Editable = !item.IsDir && entry.Type()&os.ModeSymlink == 0 && textfile.IsEditableFile(filepath.Join(abs, entry.Name()), info.Mode(), info.Size())
		}
		listing.Entries = append(listing.Entries, item)
	}
	return listing, nil
}

// Read 读取一个文件用于**界面预览**：允许工作区之外的绝对路径。
//
// 边界的划分（重要）：
//   - 这里只读、只为显示、不进模型上下文，因此放开到任意存在的普通文件；
//   - Agent 工具（read/grep/write/edit）与目录浏览仍走 workspace.resolve，
//     越界一律拒绝。两条边界不得合并。
func (b *Browser) Read(rawPath string) (FileContent, error) {
	abs, err := b.resolvePreview(rawPath)
	if err != nil {
		return FileContent{}, err
	}
	info, err := statPreviewFile(abs, rawPath)
	if err != nil {
		return FileContent{}, err
	}

	out := FileContent{Path: b.displayPathOf(abs), Size: info.Size(), Language: languageOf(abs)}

	handle, err := os.Open(abs)
	if err != nil {
		return FileContent{}, err
	}
	defer handle.Close()

	buf, err := io.ReadAll(io.LimitReader(handle, maxBrowseBytes+1))
	if err != nil {
		return FileContent{}, err
	}
	n := len(buf)
	if n > maxBrowseBytes {
		n = maxBrowseBytes
		out.Truncated = true
	}
	chunk := buf[:n]
	// 含 NUL 字节基本可判定为二进制，不把乱码塞给界面。
	if index := indexByte(chunk, 0); index >= 0 {
		out.Binary = true
		return out, nil
	}
	if !utf8.Valid(chunk) {
		// 只允许读取上限切断最后一个字符，不能把非 UTF-8 文件误判为短文本。
		if out.Truncated {
			last := len(chunk) - 1
			for last > 0 && !utf8.RuneStart(chunk[last]) {
				last--
			}
			if !utf8.FullRune(chunk[last:]) {
				chunk = chunk[:last]
			}
		}
		if !utf8.Valid(chunk) {
			out.Binary = true
			return out, nil
		}
	}
	out.Content = string(chunk)
	out.TotalLines = countLines(out.Content)
	out.Editable = !out.Truncated && textfile.IsEditableFile(abs, info.Mode(), info.Size())
	if out.Editable {
		out.Revision = textfile.Revision(chunk)
	}
	return out, nil
}

// countLines 统计文本的行数。
//
// 以换行符分隔，末尾换行不额外算一行：与编辑器（包括行号列）的观感一致。
// 空文件算 0 行，预览侧就不会画一个孤零零的 `1`。
func countLines(content string) int {
	if content == "" {
		return 0
	}
	trimmed := strings.TrimSuffix(content, "\n")
	return len(strings.Split(trimmed, "\n"))
}

// relOf 把绝对路径转换为相对工作区的展示路径。
func (b *Browser) relOf(abs string) (string, error) {
	root, err := filepath.Abs(b.workspace.root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return ".", nil
	}
	return filepath.ToSlash(rel), nil
}

// parentOf 返回展示路径的上级目录，根目录没有上级。
func parentOf(rel string) string {
	if rel == "." || rel == "" {
		return ""
	}
	parent := filepath.ToSlash(filepath.Dir(rel))
	if parent == "." || parent == "/" {
		return "."
	}
	return parent
}

// joinRel 拼接展示路径。
func joinRel(parent, name string) string {
	if parent == "." || parent == "" {
		return name
	}
	return parent + "/" + name
}

// indexByte 查找字节出现的位置。
func indexByte(buf []byte, target byte) int {
	for index, value := range buf {
		if value == target {
			return index
		}
	}
	return -1
}

// languageOf 按扩展名猜测语法高亮语言，未知返回空。
func languageOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".ts", ".tsx":
		return "ts"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".json":
		return "json"
	case ".css", ".scss":
		return "css"
	case ".html", ".htm":
		return "html"
	case ".md", ".markdown":
		return "md"
	case ".sql":
		return "sql"
	case ".yml", ".yaml":
		return "yaml"
	case ".sh", ".ps1", ".bat":
		return "sh"
	case ".toml":
		return "toml"
	default:
		return ""
	}
}

// maxPreviewBytes 是二进制预览读取的上限。
//
// 比文本上限大得多：图片/视频/音频本来就不小，但也不能无限：
// base64 后体积再涨 4/3，经 Wails 桥传给 WebView 的部分必须可控。
const maxPreviewBytes = 24 * 1024 * 1024

// BinaryContent 是一次二进制预览的结果。
type BinaryContent struct {
	Version string `json:"version,omitempty"`
	Path    string `json:"path"`
	// DataURL 是可直接塞进 img/video/audio src 的 data URL。
	DataURL string `json:"dataUrl"`
	// MimeType 由扩展名推断，用于让浏览器选对解码器。
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
	// Truncated 表示文件超过上限，只读取了前面一部分。
	// 被截断的媒体通常无法正常解码，界面必须提示而不是黑屏。
	Truncated bool `json:"truncated"`
}

// ReadBinary 读取一个文件并编码为 data URL，供界面预览。
//
// 与 Read 同一套边界：允许工作区外的绝对路径，但只读、不进模型上下文。
// 不做 MIME 白名单：预览是只读展示，任何文件都能试。
func (b *Browser) ReadBinary(rawPath string) (BinaryContent, error) {
	abs, err := b.resolvePreview(rawPath)
	if err != nil {
		return BinaryContent{}, err
	}
	info, err := statPreviewFile(abs, rawPath)
	if err != nil {
		return BinaryContent{}, err
	}

	out := BinaryContent{
		Version:  previewVersion(info),
		Path:     b.displayPathOf(abs),
		MimeType: mimeOf(abs),
		Size:     info.Size(),
	}

	handle, err := os.Open(abs)
	if err != nil {
		return BinaryContent{}, err
	}
	defer handle.Close()

	// 小图片按实际内容分配，避免连续切换时为每张图预分配 24 MiB。
	buf, err := io.ReadAll(io.LimitReader(handle, maxPreviewBytes+1))
	if err != nil {
		return BinaryContent{}, fmt.Errorf("读取预览文件失败: %w", err)
	}
	n := len(buf)
	if n > maxPreviewBytes {
		n = maxPreviewBytes
		out.Truncated = true
	}
	out.DataURL = "data:" + out.MimeType + ";base64," + base64.StdEncoding.EncodeToString(buf[:n])
	return out, nil
}

// PreviewMediaType 只允许播放器支持的本地音视频扩展名进入分段预览。
func PreviewMediaType(path string) string {
	kind := mimeOf(path)
	if strings.HasPrefix(kind, "audio/") || strings.HasPrefix(kind, "video/") {
		return kind
	}
	return ""
}

// mimeOf 按扩展名推断 MIME，未知类型退回二进制流。
func mimeOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".svg":
		return "image/svg+xml"
	case ".avif":
		return "image/avif"
	case ".ico":
		return "image/x-icon"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mkv":
		return "video/x-matroska"
	case ".avi":
		return "video/x-msvideo"
	case ".ogv":
		return "video/ogg"
	case ".aac":
		return "audio/aac"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".ogg", ".oga", ".opus":
		return "audio/ogg"
	case ".m4a":
		return "audio/mp4"
	case ".flac":
		return "audio/flac"
	case ".weba":
		return "audio/webm"
	case ".pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

// RawFile 是一次原始字节读取的结果。
type RawFile struct {
	// Path 是相对工作区的展示路径。
	Path string `json:"path"`
	// MimeType 按扩展名推断，供调用方选择解码方式。
	MimeType string `json:"mimeType"`
	// Data 是文件原始字节（已按上限截断）。
	Data []byte `json:"-"`
	Size int64  `json:"size"`
	// Truncated 表示文件超过读取上限，只拿到了前面一部分。
	Truncated bool `json:"truncated"`
}

// ReadRaw 读取工作区内的任意文件并返回原始字节。
//
// 与 ReadBinary 的分工：后者给界面预览（编码成 data URL），
// 这个给 read_img/read_video/read_audio 用（它们要原始字节自己编码）。
// 两者共用同一套 workspace 边界，越界路径一律报错。
func (b *Browser) ReadRaw(rawPath string) (RawFile, error) {
	if rawPath == "" {
		return RawFile{}, errors.New("path is required")
	}
	abs, err := b.workspace.resolve(rawPath)
	if err != nil {
		return RawFile{}, err
	}
	rel, err := b.relOf(abs)
	if err != nil {
		return RawFile{}, err
	}
	root, err := os.OpenRoot(b.workspace.root)
	if err != nil {
		return RawFile{}, err
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(rel))
	if err != nil {
		return RawFile{}, err
	}
	if !info.Mode().IsRegular() {
		return RawFile{}, fmt.Errorf("%s 不是普通文件", rawPath)
	}
	out := RawFile{Path: rel, MimeType: mimeOf(abs), Size: info.Size()}

	handle, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return RawFile{}, err
	}
	defer handle.Close()

	// 模型工具可以读取完整的 32 MiB 视频，不能沿用界面预览的 24 MiB 截断点。
	limit := maxPreviewBytes
	if strings.HasPrefix(out.MimeType, "video/") {
		limit = config.MaxVideoBytes
	}
	buf, readErr := io.ReadAll(io.LimitReader(handle, int64(limit)+1))
	if readErr != nil {
		return RawFile{}, readErr
	}
	n := len(buf)
	if n > limit {
		n = limit
		out.Truncated = true
	}
	out.Data = buf[:n]
	return out, nil
}
