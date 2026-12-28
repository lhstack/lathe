package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"

	_ "golang.org/x/image/webp"
)

func (c Client) images(ctx context.Context, a arguments, input []mediaInput) ([][]byte, error) {
	fields := a.subset("prompt", "n", "size", "quality", "background")
	fields["model"] = c.Model.Name
	if f, ok := a["format"]; ok {
		fields["output_format"] = f
		if f == "svg" {
			fields["n"] = 1
		}
	}
	if err := c.Model.addImageDefaults(fields, len(input) > 0); err != nil {
		return nil, err
	}
	var b []byte
	var err error
	if len(input) == 0 {
		b, err = c.sendJSON(ctx, "/images/generations", fields)
	} else {
		b, err = c.edit(ctx, fields, input)
	}
	if err != nil {
		return nil, err
	}
	var result struct {
		Data []struct {
			B64 []byte `json:"b64_json"`
		} `json:"data"`
	}
	if err = json.Unmarshal(b, &result); err != nil {
		return nil, errors.New("无法解析图片响应，请确认接口支持 GPT Image base64 输出")
	}
	var files [][]byte
	for _, item := range result.Data {
		files = append(files, item.B64)
	}
	return files, nil
}

func (c Client) edit(ctx context.Context, fields map[string]any, input []mediaInput) ([]byte, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for key, v := range fields {
		value, ok := v.(string)
		if !ok {
			encoded, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("编码图片编辑字段失败：%w", err)
			}
			value = string(encoded)
		}
		if err := w.WriteField(key, value); err != nil {
			return nil, err
		}
	}
	for i, ref := range input {
		field := "image[]"
		if ref.kind == "mask" {
			field = "mask"
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", ref.mime)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="input-%d.%s"`, field, i, strings.TrimPrefix(ref.mime, "image/")))
		part, err := w.CreatePart(h)
		if err != nil {
			return nil, err
		}
		if _, err = part.Write(ref.data); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodPost, "/images/edits", body.Bytes(), w.FormDataContentType())
}

func checkImage(data []byte, mime string) error {
	if mime != "image/jpeg" && mime != "image/webp" && mime != "image/png" {
		return errors.New("图片仅支持 PNG、JPEG 或 WebP")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 100_000_000 {
		return errors.New("图片损坏或像素数过大")
	}
	return nil
}

func checkMask(first, mask mediaInput) error {
	if mask.mime != "image/png" || len(mask.data) >= 4<<20 {
		return errors.New("蒙版需要小于 4 MiB 的透明 PNG")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(first.data))
	if err != nil {
		return err
	}
	m, err := png.DecodeConfig(bytes.NewReader(mask.data))
	if err != nil || m.Width != cfg.Width || m.Height != cfg.Height || m.Width*m.Height > 16_777_216 {
		return errors.New("蒙版与首图尺寸不一致或超过 16 MP")
	}
	img, err := png.Decode(bytes.NewReader(mask.data))
	if err != nil {
		return err
	}
	for y := 0; y < m.Height; y++ {
		for x := 0; x < m.Width; x++ {
			if _, _, _, alpha := img.At(x, y).RGBA(); alpha == 0 {
				return nil
			}
		}
	}
	return errors.New("蒙版必须包含完全透明的待编辑区域")
}
