package media

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeWorkspace 是 WorkspaceReader 的假实现。
type fakeWorkspace struct {
	// files 以工作区相对路径为键。
	files map[string]RawFile
}

func (f *fakeWorkspace) ReadRaw(path string) (RawFile, error) {
	if file, ok := f.files[path]; ok {
		return file, nil
	}
	return RawFile{}, errors.New("no such file")
}

// pngBytes 是一个最小可辨认的 PNG 头。
var pngBytes = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

// TestReadImageReadsWorkspaceFile 验证 read_img 能读工作区里的图片。
//
// 这是「相对路径识别不了」的根因测试：工具原先只查本轮附件，
// 而附件路径是相对**数据目录**的存储路径，与工作区完全两个空间，
// 所以模型给出工作区相对路径时永远命中不了。
func TestReadImageReadsWorkspaceFile(t *testing.T) {
	workspace := &fakeWorkspace{files: map[string]RawFile{
		"screenshots/preview.png": {
			Path: "screenshots/preview.png", MimeType: "image/png",
			Data: pngBytes, Size: int64(len(pngBytes)),
		},
	}}
	loader := NewLoader()
	tool := imageTool(Options{Loader: loader, Workspace: workspace})

	out, err := tool.Run(context.Background(), `{"path":"screenshots/preview.png"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// 找不到就是纯文本说明，不应当是宿主错误。
	if !strings.Contains(out, "已读取") {
		t.Fatalf("out = %q, want 已读取状态", out)
	}
	if strings.Contains(out, "base64") || strings.Contains(out, "iVBOR") {
		t.Fatalf("output leaked payload: %q", out)
	}
}

// TestReadImagePrefersAttachmentOverWorkspace 验证同名时附件优先。
//
// 附件是用户本轮明确挑出来的东西；工作区里可能有同名旧文件，
// 拿错会看到一张与用户所指完全不同的图。
func TestReadImagePrefersAttachmentOverWorkspace(t *testing.T) {
	loader := NewLoader()
	workspace := &fakeWorkspace{files: map[string]RawFile{
		// 同名但内容不同：若工具拿错，状态里的体积会不一样。
		"shot.png": {Path: "shot.png", MimeType: "image/png", Data: make([]byte, 999), Size: 999},
	}}
	tool := imageTool(Options{Loader: loader, Attachments: newFakeAttachments(), Workspace: workspace})

	out, err := tool.Run(context.Background(), `{"path":"shot.png"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "已读取") {
		t.Fatalf("out = %q, want 已读取状态", out)
	}
	// 附件是 4 字节；若读成工作区文件会显示接近 1KB。
	if strings.Contains(out, "0.0 KB") {
		return
	}
	t.Fatalf("out = %q, 应当读的是 4 字节的附件而不是工作区同名文件", out)
}

// TestReadImageReportsMissingPathWithBothHints 验证找不到路径时的提示。
//
// 只说「找不到附件」会让模型以为必须让用户重发文件，
// 而它真正想读的是工作区里本来就在的文件。
func TestReadImageReportsMissingPathWithBothHints(t *testing.T) {
	tool := imageTool(Options{Loader: NewLoader(), Workspace: &fakeWorkspace{}})

	out, err := tool.Run(context.Background(), `{"path":"nope.png"}`)
	if err != nil {
		t.Fatalf("err = %v, 找不到文件不应当作宿主错误", err)
	}
	if !strings.Contains(out, "工作区") {
		t.Fatalf("out = %q, 应当提示可以用工作区路径", out)
	}
	if !strings.Contains(out, "附件") {
		t.Fatalf("out = %q, 应当提示也可能是附件", out)
	}
}

// TestReadImageReportsTruncatedWorkspaceFile 验证超限文件被明确拒绝。
//
// 拿着截断的字节去解码图片只会得到一张坏图，
// 与其让模型对着破图瞎猜，不如直接说「文件太大」。
func TestReadImageReportsTruncatedWorkspaceFile(t *testing.T) {
	workspace := &fakeWorkspace{files: map[string]RawFile{
		"huge.png": {
			Path: "huge.png", MimeType: "image/png",
			Data: pngBytes, Size: 99 << 20, Truncated: true,
		},
	}}
	tool := imageTool(Options{Loader: NewLoader(), Workspace: workspace})

	out, err := tool.Run(context.Background(), `{"path":"huge.png"}`)
	if err != nil {
		t.Fatalf("err = %v, 超限不应当作宿主错误", err)
	}
	if !strings.Contains(out, "超过") {
		t.Fatalf("out = %q, want 体积上限提示", out)
	}
}

// TestReadImageReportsWrongModalityFromWorkspace 验证工作区路径也做模态校验。
func TestReadImageReportsWrongModalityFromWorkspace(t *testing.T) {
	workspace := &fakeWorkspace{files: map[string]RawFile{
		"clip.mp4": {Path: "clip.mp4", MimeType: "video/mp4", Data: []byte{0, 0, 0, 1}, Size: 4},
	}}
	tool := imageTool(Options{Loader: NewLoader(), Workspace: workspace})

	out, err := tool.Run(context.Background(), `{"path":"clip.mp4"}`)
	if err != nil {
		t.Fatalf("err = %v, 模态不匹配不应当作宿主错误", err)
	}
	if !strings.Contains(out, "不能用 read_img") {
		t.Fatalf("out = %q, want 模态不匹配提示", out)
	}
}
