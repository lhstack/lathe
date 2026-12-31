package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type Client struct {
	Provider Provider
	Model    Model
	Read     func(path string) ([]byte, error)
	// 默认拒绝绝对路径；仅由能独立校验目录边界的宿主提供。
	ReadAbsolute func(path string) ([]byte, error)
	Warn         func(error)
	CheckOutput  func() error
	pollInterval time.Duration
}

type File struct {
	Ext  string
	Data []byte `json:"-"`
}

func (c Client) Run(ctx context.Context, tool, raw string) ([]File, error) {
	if err := c.Provider.Validate(); err != nil {
		return nil, err
	}
	if err := c.Model.Validate(); err != nil {
		return nil, err
	}
	a, err := c.Model.parse(tool, raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	input, err := c.readInputs(ctx, a)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.CheckOutput != nil {
		if err := c.CheckOutput(); err != nil {
			return nil, fmt.Errorf("工作区生成目录不可写，未发起生成：%w", err)
		}
	}
	var data [][]byte
	switch c.Model.Protocol {
	case OpenAI:
		data, err = c.images(ctx, a, input)
	case Gemini, Omni:
		data, err = c.interact(ctx, a, input)
	case Speech, Sound:
		data, err = c.audio(ctx, a)
	default:
		return nil, errors.New("未知生成协议")
	}
	if err != nil {
		return nil, fmt.Errorf("请求未完成，请勿自动重复提交（可能已计费）：%w", err)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return c.outputs(a, data)
}

type mediaInput struct {
	kind, mime string
	data       []byte
}

func (c Client) readInputs(ctx context.Context, a arguments) ([]mediaInput, error) {
	var in []mediaInput
	total := 0
	read := func(kind string, value any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := value.(string)
		load := c.Read
		if filepath.IsAbs(path) {
			load = c.ReadAbsolute
		} else if !filepath.IsLocal(path) || strings.Contains(path, ":") || strings.HasPrefix(path, `\`) {
			return errors.New("参考文件不能使用外部路径、网址或内联数据")
		}
		if load == nil {
			return errors.New("请使用允许的工作区文件路径")
		}
		b, err := load(path)
		if err != nil {
			return fmt.Errorf("无法读取参考文件：%w", err)
		}
		total += len(b)
		if total > 48<<20 || len(b) > 32<<20 {
			return errors.New("参考文件合计不能超过 48 MiB，单个不超过 32 MiB")
		}
		mime := http.DetectContentType(b)
		if kind == "video" {
			if mime != "video/mp4" {
				return errors.New("视频编辑需要 MP4 文件")
			}
			if err := validateVideoDuration(b); err != nil {
				return err
			}
		} else if err := checkImage(b, mime); err != nil {
			return err
		}
		in = append(in, mediaInput{kind, mime, b})
		return nil
	}
	if v, ok := a["video"]; ok {
		if err := read("video", v); err != nil {
			return nil, err
		}
	}
	if refs, ok := a["images"].([]any); ok {
		for _, v := range refs {
			if err := read("image", v); err != nil {
				return nil, err
			}
		}
	}
	if v, ok := a["mask"]; ok {
		if err := read("mask", v); err != nil {
			return nil, err
		}
		if err := checkMask(in[0], in[len(in)-1]); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// No redirects, SDK retries or provider error bodies (which may echo credentials and media).
var httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (c Client) request(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Provider.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("生成接口地址无效")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	switch c.Model.Protocol {
	case Gemini, Omni:
		req.Header.Set("x-goog-api-key", c.Provider.Key)
		if strings.HasPrefix(path, interactionPath) {
			req.Header.Set("Api-Revision", "2026-05-20")
		}
	case Sound:
		req.Header.Set("xi-api-key", c.Provider.Key)
	default:
		if c.Provider.Key != "" {
			req.Header.Set("Authorization", "Bearer "+c.Provider.Key)
		}
	}
	return sendRequest(req)
}

func sendRequest(req *http.Request) ([]byte, error) {
	return sendLimitedRequest(req, 128<<20)
}

func sendLimitedRequest(req *http.Request, limit int64) ([]byte, error) {
	ctx := req.Context()
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("连接生成供应商失败，请检查地址和网络")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("供应商 HTTP %d，请检查地址、凭据、参数和配额", res.StatusCode)
	}
	if res.ContentLength > limit {
		return nil, fmt.Errorf("生成响应超过 %d MiB", limit>>20)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("读取生成响应失败：%w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("生成响应超过 %d MiB", limit>>20)
	}
	return data, nil
}

func (c Client) sendJSON(ctx context.Context, path string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodPost, path, b, "application/json")
}

func (c Client) outputs(a arguments, data [][]byte) ([]File, error) {
	count := 1
	if n, ok := a["n"].(float64); ok {
		count = int(n)
	}
	if len(data) != count {
		return nil, fmt.Errorf("供应商返回了 %d 个结果，预期 %d 个；请核对任务，请勿重复提交", len(data), count)
	}
	files := make([]File, 0, count)
	for _, b := range data {
		if len(b) == 0 || len(b) > 96<<20 {
			return nil, errors.New("生成结果为空或过大")
		}
		if c.Model.Kind == "image" && a["format"] == "svg" {
			if err := ValidateSVG(b); err != nil {
				return nil, err
			}
			files = append(files, File{Ext: "svg", Data: b})
			continue
		}
		mime := http.DetectContentType(b)
		if len(b) > 4 && b[0] == 0xff && b[1]&0xe6 == 0xe2 {
			mime = "audio/mpeg"
		}
		formats := map[string]string{"image/png": "png", "image/jpeg": "jpeg", "image/webp": "webp", "audio/mpeg": "mp3", "audio/wave": "wav", "audio/wav": "wav", "video/mp4": "mp4"}
		ext := formats[mime]
		if ext == "" || !strings.HasPrefix(mime, c.Model.Kind+"/") {
			return nil, errors.New("生成文件类型不正确或不支持")
		}
		if requested, ok := a["format"].(string); ok && strings.SplitN(requested, "_", 2)[0] != ext {
			return nil, errors.New("生成文件与请求格式不符")
		}
		if c.Model.Kind == "image" {
			if err := checkImage(b, mime); err != nil {
				return nil, err
			}
		}
		files = append(files, File{Ext: ext, Data: b})
	}
	return files, nil
}
