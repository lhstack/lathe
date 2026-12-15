package media

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
)

// 压缩后的字节数不能约束解码内存，分配像素缓冲区前另限总像素数。
const maxImagePixels = 16 * 1024 * 1024

// validateImage 只验证，不转码。文件头可读并不代表像素数据能解压。
func validateImage(encoded []byte, mimeType string) error {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("图片头损坏或格式不支持：%w", err)
	}
	if !strings.EqualFold(mimeType, "image/"+format) {
		return fmt.Errorf("图片实际格式为 %s，与标注的 %s 不符", format, mimeType)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImagePixels/cfg.Height {
		return fmt.Errorf("图片尺寸 %d×%d 无效或超过 %d 像素上限，请先缩小图片", cfg.Width, cfg.Height, maxImagePixels)
	}
	if _, _, err := image.Decode(bytes.NewReader(encoded)); err != nil {
		return fmt.Errorf("图片无法完整解码：%w", err)
	}
	return nil
}
