package generation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const interactionPath = "/interactions"

// Gemini Interactions: accept inline media or a validated file ID, not arbitrary URLs.
func (c Client) interact(ctx context.Context, a arguments, input []mediaInput) ([][]byte, error) {
	var parts []map[string]any
	for _, ref := range input {
		if ref.kind == "video" {
			uri, err := c.uploadVideo(ctx, ref.data)
			if err != nil {
				return nil, err
			}
			parts = append(parts, map[string]any{"type": "video", "mime_type": ref.mime, "uri": uri})
			continue
		}
		parts = append(parts, map[string]any{"type": ref.kind, "mime_type": ref.mime, "data": ref.data})
	}
	prompt := a["prompt"].(string)
	if a["keyframes"] == true {
		prompt = "Use the first image as the first frame and the second image as the last frame. " + prompt
	}
	parts = append(parts, map[string]any{"type": "text", "text": prompt})
	format := a.subset("aspect_ratio", "background")
	format["type"] = c.Model.Kind
	if c.Model.Kind == "image" {
		if size, ok := a["resolution"]; ok {
			format["image_size"] = size
		}
		if f, ok := a["format"].(string); ok {
			format["mime_type"] = "image/" + f
		}
	} else {
		if c.Model.Caps.Async {
			format["delivery"] = "uri"
		}
		if size, ok := a["resolution"]; ok {
			format["resolution"] = size
		}
		if n, ok := a["duration"]; ok {
			format["duration"] = fmt.Sprintf("%vs", n)
		}
	}
	async := c.Model.Caps.Async
	body := map[string]any{"model": c.Model.Name, "input": parts, "response_format": format, "store": async}
	if async {
		body["background"] = true
	}
	if c.Model.Kind == "image" {
		if err := c.Model.addImageDefaults(body, len(input) > 0); err != nil {
			return nil, err
		}
	}
	data, err := c.sendJSON(ctx, interactionPath, body)
	if err != nil {
		return nil, err
	}
	var result interaction
	if err = json.Unmarshal(data, &result); err != nil {
		return nil, errors.New("生成任务响应无效")
	}
	if result.pending() {
		if !async || !interactionID.MatchString(result.ID) {
			return nil, errors.New("生成任务标识无效或未启用异步模式")
		}
		result, err = c.wait(ctx, result.ID)
		if err != nil {
			return nil, err
		}
	}
	if result.Status != "completed" {
		return nil, errors.New("生成任务失败或被供应商取消，请核查任务状态与内容限制")
	}
	var files [][]byte
	for _, step := range result.Steps {
		if step.Type != "model_output" {
			continue
		}
		for _, part := range step.Content {
			if part.Type == c.Model.Kind && len(part.Data) > 0 {
				files = append(files, part.Data)
			} else if part.Type == "video" && c.Model.Kind == "video" && part.URI != "" {
				if len(files) != 0 {
					return nil, errors.New("返回视频数量超过请求")
				}
				video, err := c.fetchVideo(ctx, part.URI)
				if err != nil {
					return nil, err
				}
				files = append(files, video)
			}
		}
	}
	if len(files) == 0 {
		return nil, errors.New("供应商未返回内联媒体，请检查模型限制和内容策略")
	}
	return files, nil
}

var interactionID = regexp.MustCompile(`^[a-zA-Z0-9_=-]{1,512}$`)

type interaction struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Steps  []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Data []byte `json:"data"`
			URI  string `json:"uri"`
		} `json:"content"`
	} `json:"steps"`
}

func (r interaction) pending() bool { return r.Status == "in_progress" || r.Status == "queued" }

func (c Client) wait(ctx context.Context, id string) (result interaction, err error) {
	path := interactionPath + "/" + id
	interval := c.pollInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	defer func() {
		if err == nil {
			return
		}
		cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		response, cancelErr := c.request(cancelCtx, http.MethodPost, path+"/cancel", nil, "")
		var stopped interaction
		if cancelErr != nil || json.Unmarshal(response, &stopped) != nil || stopped.Status != "cancelled" {
			warning := fmt.Errorf("未能确认远端任务 %s 已取消，可能继续计费，请在供应商处核查", id)
			if c.Warn != nil {
				c.Warn(warning)
			}
			err = errors.Join(err, warning)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-tick.C:
		}
		data, e := c.request(ctx, http.MethodGet, path, nil, "")
		if e != nil {
			return result, fmt.Errorf("查询任务 %s：%w", id, e)
		}
		result = interaction{}
		if json.Unmarshal(data, &result) != nil || result.ID != id {
			return result, errors.New("查询任务返回了无效响应或不匹配的 ID")
		}
		if !result.pending() {
			return result, nil
		}
	}
}

var videoFileID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (c Client) fetchVideo(ctx context.Context, uri string) ([]byte, error) {
	id, ok := strings.CutPrefix(uri, c.Provider.BaseURL+"/files/")
	if !ok {
		id, ok = strings.CutPrefix(uri, "files/")
	}
	id = strings.TrimSuffix(id, ":download?alt=media")
	if !ok || !videoFileID.MatchString(id) {
		return nil, errors.New("视频下载地址不属于当前生成服务或文件标识无效")
	}
	if err := c.waitFile(ctx, id); err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodGet, "/files/"+id+":download?alt=media", nil, "")
}

func (c Client) waitFile(ctx context.Context, id string) error {
	path := "/files/" + id
	for {
		data, err := c.request(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return err
		}
		var file struct {
			State string `json:"state"`
		}
		if err = json.Unmarshal(data, &file); err != nil {
			return errors.New("视频文件状态无效")
		}
		switch file.State {
		case "ACTIVE":
			return nil
		case "PROCESSING":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		default:
			return errors.New("视频文件处理失败或状态不可用")
		}
	}
}
