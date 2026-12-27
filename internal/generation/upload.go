package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Google Files API: start the upload with metadata only, then send bytes to a
// same-origin upload session without forwarding the API key a second time.
func (c Client) uploadVideo(ctx context.Context, data []byte) (string, error) {
	base := c.Provider.BaseURL
	prefix, ok := strings.CutSuffix(base, "/v1beta")
	if !ok {
		return "", errors.New("视频编辑需要支持 Files API 的 /v1beta 根地址")
	}
	endpoint := prefix + "/upload/v1beta/files"
	start, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(`{"file":{"display_name":"reference.mp4"}}`))
	if err != nil {
		return "", errors.New("视频上传地址无效")
	}
	start.Header.Set("x-goog-api-key", c.Provider.Key)
	start.Header.Set("Content-Type", "application/json")
	start.Header.Set("X-Goog-Upload-Protocol", "resumable")
	start.Header.Set("X-Goog-Upload-Command", "start")
	start.Header.Set("X-Goog-Upload-Header-Content-Type", "video/mp4")
	start.Header.Set("X-Goog-Upload-Header-Content-Length", strconv.Itoa(len(data)))
	res, err := httpClient.Do(start)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("无法建立视频上传会话")
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("创建上传会话失败 HTTP %d", res.StatusCode)
	}
	target, err := url.Parse(res.Header.Get("X-Goog-Upload-URL"))
	if err != nil || target.User != nil || target.Scheme != start.URL.Scheme || target.Host != start.URL.Host || target.EscapedPath() != start.URL.EscapedPath() || target.Fragment != "" || target.RawQuery == "" {
		return "", errors.New("拒绝不可信的视频上传地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(data))
	if err != nil {
		return "", errors.New("上传会话无效")
	}
	req.Header.Set("Content-Type", "video/mp4")
	req.Header.Set("X-Goog-Upload-Offset", "0")
	req.Header.Set("X-Goog-Upload-Command", "upload, finalize")
	raw, err := sendRequest(req)
	if err != nil {
		return "", err
	}
	var result struct {
		File struct {
			URI string `json:"uri"`
		} `json:"file"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return "", errors.New("视频上传响应无效")
	}
	id, ok := strings.CutPrefix(result.File.URI, base+"/files/")
	if !ok || !videoFileID.MatchString(id) {
		return "", errors.New("视频上传响应中的文件地址无效")
	}
	if err = c.waitFile(ctx, id); err != nil {
		return "", err
	}
	return result.File.URI, nil
}
