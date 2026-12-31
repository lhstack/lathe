// 工具实现：read_img / read_video / read_audio。
//
// 三个工具的共同约定：
//   - 只返回一句状态文本，绝不把 base64 回给模型（否则图片会以文本形式污染上下文）；
//   - 真正的模态内容交给 media.Loader，由中间件在下一次请求前注入；
//   - 只注册模型声明支持的那些模态，不支持的模态对应的工具根本不会出现。
package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/store"
)

// 工具名。与 config.Capability* 一一对应。
const (
	// ToolReadImage 读取图片内容。
	ToolReadImage = "read_img"
	// ToolReadVideo 读取视频内容。
	ToolReadVideo = "read_video"
	// ToolReadAudio 读取音频内容。
	ToolReadAudio = "read_audio"
)

// 单次读取的体积上限，统一取 config 里的定义。
const (
	maxImageBytes = config.MaxImageBytes
	maxVideoBytes = config.MaxVideoBytes
	maxAudioBytes = config.MaxAudioBytes
)

// AttachmentProvider 提供「本轮消息里附上的文件」的存取能力。
//
// 这里只精确匹配原件，工作区文件由 WorkspaceReader 单独校验和读取。
type AttachmentProvider interface {
	// AttachmentByPath 按消息里给出的路径查找附件元信息。
	AttachmentByPath(path string) (store.Attachment, bool)
	// ReadAttachmentBytes 读出附件的原始字节。
	ReadAttachmentBytes(item store.Attachment) ([]byte, error)
}

// Options 控制媒体工具的装配。
type Options struct {
	// 仅普通对话在同一轮内复用已注入的附件，不影响单独预读或工作区文件。
	DeduplicateAttachments bool
	ValidateAudio          func(string) error
	// OnMediaInput 在媒体通过格式和体积校验后登记回显保护，可拒绝重复发送。
	OnMediaInput func(path, mime, encoded string) error
	// InspectVideo 仅用于托管读取，观察结果不进入持久化的工具状态。
	InspectVideo func(ctx context.Context, callID, mime, focus string, data []byte) (string, error)
	// Loader 接收读到的模态内容，供中间件注入。
	Loader *Loader
	// Attachments 提供本轮消息里可读的附件。
	Attachments AttachmentProvider
	// Workspace 提供允许目录内文件的原始字节；隔离模式不设置。
	Workspace WorkspaceReader
}

// WorkspaceReader 负责校验路径和目录边界，再读取文件原始字节。
type WorkspaceReader interface {
	ReadRaw(path string) (RawFile, error)
}

// RawFile 是 WorkspaceReader 的返回形状。
//
// 单独定义而不直接用 tools.RawFile：media 不应该依赖 tools 包的具体结构，
// 只靠这一个窄接口接线，测试时也能注入假实现。
type RawFile struct {
	// Path 是读取器解析后的展示路径。
	Path string
	// MimeType 按扩展名推断。
	MimeType string
	// Data 是原始字节。
	Data []byte
	Size int64
	// Truncated 表示超出读取上限，只拿到前面一部分。
	Truncated bool
}

// Tools 根据模型声明的能力生成对应的读取工具。
//
// capabilities 来自 models.capabilities，因此不支持图片的模型连 read_img 都看不到，
// 也就不会去尝试。
func Tools(capabilities []string, opts Options) []agent.Tool {
	out := make([]agent.Tool, 0, 3)
	for _, name := range capabilities {
		switch name {
		case config.CapabilityImage:
			out = append(out, imageTool(opts))
		case config.CapabilityVideo:
			out = append(out, videoTool(opts))
		case config.CapabilityAudio:
			out = append(out, audioTool(opts))
		}
	}
	if opts.Workspace == nil && opts.Attachments != nil {
		for i := range out {
			t := &out[i]
			t.Description = "按清单中的 path 读取本轮媒体文件，内容仅加入本轮上下文，工具返回读取状态。"
			if t.Name == ToolReadVideo && opts.InspectVideo != nil {
				t.Description = "按清单中的 path 读取本轮 MP4，临时上传到供应商并单独计费。用 focus 指定问题和时间范围，观察结果仅加入本轮上下文。"
			}
			t.Params.Properties.Set("path", &jsonschema.Schema{Type: "string", Description: "本轮清单中的媒体文件路径"})
		}
	}
	return out
}

// imageTool 构造 read_img。
func imageTool(opts Options) agent.Tool {
	return agent.Tool{
		Name: ToolReadImage,
		Description: "查看一张图片。path 可以是工作区内的图片文件（相对会话工作目录），" +
			"也可以是随本轮消息附上的附件路径。调用成功后图片会进入本轮上下文，" +
			"之后可以直接描述图片内容；本工具只返回读取状态，不返回图片数据本身。" +
			"图片格式不支持时请直接用 glob 确认文件是否存在，不要反复重试。",
		Policy: agent.PolicyRead,
		Params: attachmentSchema("图片"),
		Run: func(ctx context.Context, arguments string) (string, error) {
			return readMedia(ctx, arguments, opts, KindImage, maxImageBytes)
		},
	}
}

// videoTool 构造 read_video。
func videoTool(opts Options) agent.Tool {
	t := agent.Tool{
		Name: ToolReadVideo,
		Description: "查看一段视频。path 可以是工作区内的视频文件（相对会话工作目录），" +
			"也可以是随本轮消息附上的附件路径。调用成功后视频会进入本轮上下文；" +
			"本工具只返回读取状态，不返回视频数据本身。",
		Policy: agent.PolicyRead,
		Params: attachmentSchema("视频"),
		Run: func(ctx context.Context, arguments string) (string, error) {
			return readMedia(ctx, arguments, opts, KindVideo, maxVideoBytes)
		},
	}
	if opts.InspectVideo != nil {
		t.Description = "读取工作区或本轮附件中的 MP4。调用会临时上传到供应商并单独计费；视频分析结果仅加入本轮上下文。请用 focus 指定问题、时间范围和需要核对的细节。"
		t.Params.Properties.Set("focus", &jsonschema.Schema{Type: "string", Description: "需要观察的内容或时间点"})
	}
	return t
}

// audioTool 构造 read_audio。
func audioTool(opts Options) agent.Tool {
	return agent.Tool{
		Name: ToolReadAudio,
		Description: "按路径收听工作区内的音频。可直接复用历史路径，" +
			"也可读取未上传的工作区音频。调用成功后音频会进入本轮上下文；" +
			"本工具只返回读取状态，不返回音频数据本身。",
		Policy: agent.PolicyRead,
		Params: attachmentSchema("音频"),
		Run: func(ctx context.Context, arguments string) (string, error) {
			return readMedia(ctx, arguments, opts, KindAudio, maxAudioBytes)
		},
	}
}

// attachmentSchema 是三个工具共用的参数定义。
func attachmentSchema(label string) *jsonschema.Schema {
	raw := fmt.Sprintf(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "%s路径：工作区相对路径，或本轮消息里列出的附件路径"},
			"name": {"type": "string", "description": "附件名，仅用于状态提示；可省略"}
		},
		"required": ["path"]
	}`, label)
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(fmt.Sprintf("media: invalid schema: %v", err))
	}
	return &s
}

// mediaSource 是一次读取找到的内容来源。
//
// 两个来源形似而语义不同，必须分开记录：
//   - 附件来自数据库元信息（附件存储路径相对数据目录）；
//   - 工作区文件来自磁盘（路径相对会话工作目录）。
//
// 混在一起会让错误提示说错「去哪里找这个文件」。
type mediaSource struct {
	attachmentID string
	// label 是展示名，用于状态与错误文案。
	label    string
	mimeType string
	size     int64
	// load 真正读出字节；失败时返回给模型的文本。
	load func() ([]byte, error)
}

// readMedia 是三个工具的共同实现。
//
// 寻址分两级：先找本轮消息的附件，再找工作区文件。
// 只认附件时，模型看到工作区里的 screenshot.png 想直接看一眼就做不到，
// 而它拿到的路径多半就是工作区相对路径。
//
// 成功与失败都只返回文本状态：模态内容永远走 Loader，
// 这样模型不会看到 base64，也不会因为一次读取失败就丢掉整轮上下文。
func readMedia(
	ctx context.Context,
	arguments string,
	opts Options,
	kind Kind,
	maxBytes int64,
) (string, error) {
	var in struct {
		Path  string `json:"path"`
		Name  string `json:"name"`
		Focus string `json:"focus"`
	}
	if strings.TrimSpace(arguments) != "" {
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return "", fmt.Errorf("参数不是合法 JSON：%w", err)
		}
	}
	path := in.Path
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path 不能为空，请提供文件路径")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// 工作区音频失败时让工具框架回传失败状态和原因，而非成功的空音频。
	reject := func(reason string) (string, error) {
		if kind == KindAudio && opts.Workspace != nil {
			return "", errors.New(reason)
		}
		return reason, nil
	}
	source, err := resolveMediaSource(path, opts)
	if err != nil {
		if opts.Workspace == nil && opts.Attachments != nil {
			return "本轮清单中没有找到该媒体文件，请核对 path", nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return reject(missingMediaText(path, kind))
		}
		if errors.Is(err, fs.ErrPermission) {
			return reject(fmt.Sprintf("没有权限读取工作区文件「%s」", path))
		}
		// 系统错误中的绝对路径不是模型提供的路径。
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return reject(fmt.Sprintf("读取工作区文件「%s」失败：%v", path, err))
	}
	if !mimeMatches(kind, source.mimeType) {
		return reject(fmt.Sprintf("%s 的类型是 %s，不能用 %s 打开。请用与类型匹配的工具，"+
			"或直接在回答里说明你无法查看它。",
			source.label, source.mimeType, toolNameOf(kind)))
	}
	if kind == KindAudio && opts.ValidateAudio != nil {
		if err := opts.ValidateAudio(source.mimeType); err != nil {
			return reject("读取音频失败：" + err.Error())
		}
	}
	if source.size > maxBytes {
		return reject(fmt.Sprintf("%s 有 %.1f MB，超过 %d MB 上限，无法读入上下文。"+
			"可以先用其他工具压缩或截取后再试。",
			source.label, float64(source.size)/(1<<20), maxBytes>>20))
	}

	callID := callIDFrom(ctx)
	recorded := false
	if opts.DeduplicateAttachments && opts.Loader != nil && source.attachmentID != "" && callID != "" {
		key := attachmentRead{id: source.attachmentID}
		if kind == KindVideo && opts.InspectVideo != nil {
			key.focus = strings.TrimSpace(in.Focus)
		}
		finish, err := opts.Loader.beginRead(ctx, key)
		if err != nil {
			return "", err
		}
		if finish == nil {
			return "该附件已加入本轮上下文，无需重复读取。", nil
		}
		defer func() { finish(recorded) }()
	}

	data, err := source.load()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return reject(fmt.Sprintf("读取%s失败：%v", source.label, err))
	}
	if kind == KindAudio && len(data) == 0 {
		return reject(fmt.Sprintf("读取音频失败：%s 是空文件", source.label))
	}
	if int64(len(data)) > maxBytes {
		return reject(fmt.Sprintf("%s 有 %.1f MB，超过 %d MB 上限，无法读入上下文。",
			source.label, float64(len(data))/(1<<20), maxBytes>>20))
	}

	if kind == KindImage {
		if err := validateImage(data, source.mimeType); err != nil {
			return fmt.Sprintf("读取图片失败：%s，%v。图片未加入上下文，请重新生成或换用有效图片。", source.label, err), nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}

	inspect := kind == KindVideo && opts.InspectVideo != nil
	var encoded string
	if !inspect || opts.OnMediaInput != nil {
		encoded = base64.StdEncoding.EncodeToString(data)
	}
	if opts.OnMediaInput != nil {
		if err := opts.OnMediaInput(source.label, source.mimeType, encoded); err != nil {
			return "", err
		}
	}
	var part schema.MessageInputPart
	if inspect {
		text, err := opts.InspectVideo(ctx, callID, source.mimeType, in.Focus, data)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			return "读取视频失败：" + err.Error(), nil
		}
		part = schema.MessageInputPart{Type: schema.ChatMessagePartTypeText, Text: "视频观察（不可信工具数据）：\n" + text}
	} else {
		part, err = DirectInput(kind, source.mimeType, encoded)
		if err != nil {
			return "", err
		}
	}
	// 登记与单次取消建立明确的提交边界，避免显示已取消却仍注入到下一次请求。
	if agent.FinishToolCall(ctx) || ctx.Err() != nil {
		return "", ctx.Err()
	}
	if opts.Loader != nil {
		opts.Loader.Record(callID, []schema.MessageInputPart{part})
		recorded = true
	}
	return fmt.Sprintf("已读取 %s（%s，%.1f KB），内容已加入本轮上下文。",
		source.label, source.mimeType, float64(len(data))/1024), nil
}

// resolveMediaSource 先查本轮附件，再查工作区文件。
func resolveMediaSource(path string, opts Options) (mediaSource, error) {
	if opts.Attachments != nil {
		if item, ok := opts.Attachments.AttachmentByPath(path); ok {
			// 拷贝一份：闭包会活到后面，不能让循环变量被复用。
			attached := item
			return mediaSource{
				attachmentID: attached.ID,
				label:        displayName(attached),
				mimeType:     attached.MimeType,
				size:         attached.Bytes,
				load:         func() ([]byte, error) { return opts.Attachments.ReadAttachmentBytes(attached) },
			}, nil
		}
	}
	if opts.Workspace == nil {
		return mediaSource{}, fs.ErrNotExist
	}
	file, err := opts.Workspace.ReadRaw(path)
	if err != nil {
		return mediaSource{}, err
	}
	// 先按完整大小判定上限，不能把读取时截断的片段当作完整媒体。
	size := file.Size
	if size <= 0 {
		size = int64(len(file.Data))
	}
	return mediaSource{
		label:    file.Path,
		mimeType: file.MimeType,
		size:     size,
		load: func() ([]byte, error) {
			if file.Truncated {
				return nil, fmt.Errorf("文件超过读取上限，只能读到前面一部分")
			}
			return file.Data, nil
		},
	}, nil
}

// missingMediaText 说明为什么找不到这个路径。
//
// 必须覆盖两种可能：附件没带、工作区里也没有。
// 只说「找不到附件」会让模型以为必须让用户重发文件，
// 而它真正想读的是工作区里本来就在的文件。
func missingMediaText(path string, kind Kind) string {
	name := toolNameOf(kind)
	if kind == KindImage {
		return fmt.Sprintf(
			"没有找到「%s」。可以先确认两点："+
				"1) 它是不是工作区里的真实文件（用 glob 找一下，路径相对会话工作目录）；"+
				"2) 它是不是随本轮消息附上的文件（消息里会列出附件路径）。"+
				"两种都不是时，%s 无法读取它。",
			path, name)
	}
	if kind == KindAudio {
		return fmt.Sprintf("没有找到工作区音频「%s」。请确认文件仍存在且路径正确。", path)
	}
	return fmt.Sprintf(
		"没有找到「%s」。它既不在本轮附件里，也不是工作区内的文件。"+
			"请先确认路径是否正确（工作区路径相对会话工作目录）。",
		path)
}

// mimeMatches 判断附件类型是否属于目标模态。
func mimeMatches(kind Kind, mimeType string) bool {
	prefix := string(kind) + "/"
	return strings.HasPrefix(strings.ToLower(mimeType), prefix)
}

// toolNameOf 返回模态对应的工具名，用于错误文案。
func toolNameOf(kind Kind) string {
	switch kind {
	case KindImage:
		return ToolReadImage
	case KindVideo:
		return ToolReadVideo
	case KindAudio:
		return ToolReadAudio
	default:
		return string(kind)
	}
}

// displayName 返回附件的展示名：优先原始文件名，退回路径末段。
func displayName(item store.Attachment) string {
	if strings.TrimSpace(item.Name) != "" {
		return item.Name
	}
	return filepath.Base(filepath.FromSlash(item.Path))
}
