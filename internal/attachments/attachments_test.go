package attachments

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

// tinyPNG 是 1x1 透明 PNG 的 base64，用来验证落盘与回读往返。
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func TestSaveAndReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)

	item, err := st.Save(Input{Name: "shot.png", MimeType: "image/png", Base64Data: tinyPNG})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if item.MimeType != "image/png" {
		t.Fatalf("mime = %q", item.MimeType)
	}
	if item.Name != "shot.png" {
		t.Fatalf("name = %q, want shot.png", item.Name)
	}
	if !strings.HasSuffix(item.Path, ".png") {
		t.Fatalf("path = %q, want .png suffix", item.Path)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(item.Path))); err != nil {
		t.Fatalf("file missing: %v", err)
	}

	back, err := st.Read(item)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if base64.StdEncoding.EncodeToString(back) != tinyPNG {
		t.Fatal("round trip mismatch")
	}
}

// TestSaveAcceptsDataURL 验证前端直接传 FileReader 结果（带 data URL 前缀）也能用。
func TestSaveAcceptsDataURL(t *testing.T) {
	st := NewStore(t.TempDir())
	item, err := st.Save(Input{MimeType: "image/jpeg", Base64Data: "data:image/jpeg;base64," + tinyPNG})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !strings.HasSuffix(item.Path, ".jpg") {
		t.Fatalf("path = %q, want .jpg suffix", item.Path)
	}
	// 没有文件名时用 MIME 补一个，模型侧需要有可辨认的名字。
	if !strings.HasPrefix(item.Name, "粘贴的文件") {
		t.Fatalf("name = %q, want 粘贴的文件*", item.Name)
	}
}

func TestSaveOrdinaryAttachments(t *testing.T) {
	st := NewStore(t.TempDir())
	for _, in := range []Input{
		{Name: "sample.pdf", MimeType: "application/pdf", Base64Data: tinyPNG},
		{Name: "scan.tiff", MimeType: "image/tiff", Base64Data: tinyPNG},
		{Name: "notes.txt", Base64Data: tinyPNG},
		{Name: "unknown", Base64Data: tinyPNG},
	} {
		item, err := st.Save(in)
		if err != nil || item.Name != in.Name || !strings.HasSuffix(item.Path, ".bin") || item.MimeType == "" {
			t.Fatalf("metadata=%+v error=%v", item, err)
		}
		data, err := st.Read(item)
		if err != nil || base64.StdEncoding.EncodeToString(data) != tinyPNG {
			t.Fatalf("file roundtrip: %v", err)
		}
	}
}

func TestSaveRejectsInvalidBase64(t *testing.T) {
	st := NewStore(t.TempDir())
	if _, err := st.Save(Input{MimeType: "image/png", Base64Data: "not-base64!!"}); err == nil {
		t.Fatal("want error for invalid base64")
	}
}

// TestReadRejectsEscapingPath 验证路径越界被拒绝：附件路径来自数据库，
// 一旦被写坏不能让它读到数据目录之外。
func TestReadRejectsEscapingPath(t *testing.T) {
	st := NewStore(t.TempDir())
	if _, err := st.Read(store.Attachment{Path: "../../etc/passwd"}); err == nil {
		t.Fatal("want error for escaping path")
	}
}

func TestRemoveIsIdempotent(t *testing.T) {
	st := NewStore(t.TempDir())
	item, err := st.Save(Input{MimeType: "image/png", Base64Data: tinyPNG})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := st.Remove(item); err != nil {
		t.Fatalf("remove: %v", err)
	}
	// 重复删除不算错误：删除消息时允许重复清理。
	if err := st.Remove(item); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

// TestSaveRejectsOversize 验证落盘上限与 media 工具的读取上限一致。
func TestSaveRejectsOversize(t *testing.T) {
	st := NewStore(t.TempDir())
	big := base64.StdEncoding.EncodeToString(make([]byte, config.MaxImageBytes+1))
	if _, err := st.Save(Input{MimeType: "image/png", Base64Data: big}); err == nil ||
		!strings.Contains(err.Error(), "不能超过") {
		t.Fatalf("err = %v, want oversize rejection", err)
	}
}

// TestKindOf 按 MIME 前缀判断模态，未知类型必须返回空串。
func TestKindOf(t *testing.T) {
	cases := map[string]string{
		"image/png":     config.CapabilityImage,
		"video/mp4":     config.CapabilityVideo,
		"audio/mpeg":    config.CapabilityAudio,
		"application/x": "",
		"text/plain":    "",
		"":              "",
	}
	for mimeType, want := range cases {
		if got := KindOf(mimeType); got != want {
			t.Fatalf("KindOf(%q) = %q, want %q", mimeType, got, want)
		}
	}
}

// TestDisplayNameStripsDirectories 确认前端传来的完整路径只保留文件名。
func TestDisplayNameStripsDirectories(t *testing.T) {
	if got := displayName(`C:\Users\me\shot.PNG`, "image/png"); got != "shot.PNG" {
		t.Fatalf("displayName = %q", got)
	}
}
