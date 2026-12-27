package generation

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
)

func (c Client) audio(ctx context.Context, a arguments) ([][]byte, error) {
	if c.Model.Protocol == Sound {
		path := "/sound-generation"
		if f, ok := a["format"].(string); ok {
			path += "?output_format=" + url.QueryEscape(f)
		}
		body := a.subset("loop", "prompt_influence")
		body["text"] = a["prompt"]
		body["model_id"] = c.Model.Name
		if duration, ok := a["duration"]; ok {
			body["duration_seconds"] = duration
		}
		data, err := c.sendJSON(ctx, path, body)
		if err != nil {
			return nil, err
		}
		return [][]byte{data}, nil
	}
	voice := a.subset("speed", "pitch")
	voice["voice_id"] = a["voice"]
	body := map[string]any{"model": c.Model.Name, "text": a["prompt"], "stream": false, "voice_setting": voice, "output_format": "hex"}
	if format, ok := a["format"]; ok {
		body["audio_setting"] = map[string]any{"format": format}
	}
	data, err := c.sendJSON(ctx, "/t2a_v2", body)
	if err != nil {
		return nil, err
	}
	var result struct {
		Resp struct {
			Code *int `json:"status_code"`
		} `json:"base_resp"`
		Data struct {
			Audio string `json:"audio"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &result) != nil || result.Resp.Code == nil {
		return nil, errors.New("无法解析语音响应")
	}
	if *result.Resp.Code != 0 {
		return nil, fmt.Errorf("语音合成失败，供应商状态码 %d", *result.Resp.Code)
	}
	audio, err := hex.DecodeString(result.Data.Audio)
	if err != nil {
		return nil, errors.New("语音响应编码无效")
	}
	return [][]byte{audio}, nil
}
