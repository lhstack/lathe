// Package clipboard 负责桌面文件复制和 WebView 缺少图片文件时的系统位图读取。
package clipboard

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
	"io"

	"golang.org/x/image/bmp"

	"lathe/internal/config"
)

// ImageURL 只读取剪贴板本身携带的位图。没有可用格式时返回空串。
func ImageURL() (string, error) {
	dib, err := readBitmap()
	if err != nil || len(dib) == 0 {
		return "", err
	}
	return bitmapURL(dib)
}

// Windows 提供的 DIB 不带 BMP 文件头。先检查尺寸再解码，避免根据不可信的
// 宽高直接分配像素缓冲区；PNG 编码在关闭剪贴板后进行。
func bitmapURL(dib []byte) (string, error) {
	reader, err := bitmapReader(dib)
	if err != nil {
		return "", err
	}
	img, err := bmp.Decode(reader)
	if err != nil {
		return "", fmt.Errorf("解码剪贴板位图失败: %w", err)
	}
	var encoded limitedPNG
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&encoded, img); err != nil {
		return "", fmt.Errorf("转换剪贴板图片失败: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes()), nil
}

type limitedPNG struct{ bytes.Buffer }

func (out *limitedPNG) Write(p []byte) (int, error) {
	if len(p) > config.MaxAttachmentBytes-out.Len() {
		return 0, fmt.Errorf("剪贴板图片超过 %d MB", config.MaxAttachmentBytes>>20)
	}
	return out.Buffer.Write(p)
}

func bitmapReader(dib []byte) (io.Reader, error) {
	le := binary.LittleEndian
	if len(dib) < 40 {
		return nil, errors.New("剪贴板位图头不完整")
	}
	header := int(le.Uint32(dib))
	if (header != 40 && header != 108 && header != 124) || header > len(dib) {
		return nil, errors.New("不支持的剪贴板位图头")
	}
	width := int64(int32(le.Uint32(dib[4:])))
	height := int64(int32(le.Uint32(dib[8:])))
	if height < 0 {
		height = -height
	}
	if width <= 0 || height == 0 || width*height > 32<<20 {
		return nil, errors.New("剪贴板位图尺寸无效或过大")
	}
	depth := le.Uint16(dib[14:])
	palette := le.Uint32(dib[32:])
	if depth <= 8 && palette == 0 {
		palette = 1 << depth
	}
	if palette > 256 {
		return nil, errors.New("剪贴板位图调色板无效")
	}
	payloadStart := header
	// V4/V5 若没有 alpha 掩码，第四个字节是填充，不应解码成全透明。
	// 兼容常见的 BGRX 位域格式（老式 40 字节头的掩码紧随头部）。
	if depth == 32 && (header == 40 || le.Uint32(dib[52:]) == 0) {
		compression := le.Uint32(dib[16:])
		if compression == 3 && len(dib) >= 52 && le.Uint32(dib[40:]) == 0xff0000 &&
			le.Uint32(dib[44:]) == 0xff00 && le.Uint32(dib[48:]) == 0xff {
			if header == 40 {
				payloadStart += 12
			}
			le.PutUint32(dib[16:], 0)
		}
		header = 40
		le.PutUint32(dib, 40)
	}
	paletteBytes := 4 * int(palette)
	stride := ((width*int64(depth) + 31) / 32) * 4
	if stride*height > int64(len(dib)-payloadStart-paletteBytes) {
		return nil, errors.New("剪贴板位图像素不完整")
	}
	var file [14]byte
	copy(file[:], "BM")
	payload := dib[payloadStart:]
	le.PutUint32(file[2:], uint32(len(file)+header+len(payload)))
	le.PutUint32(file[10:], uint32(len(file)+header+paletteBytes))
	return io.MultiReader(bytes.NewReader(file[:]), bytes.NewReader(dib[:header]), bytes.NewReader(payload)), nil
}
