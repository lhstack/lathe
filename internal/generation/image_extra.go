package generation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 配置保留用户输入的 JSON 文本，避免浏览器往返时改变大整数或字段类型。
func imageDefaults(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 256<<10 || !json.Valid([]byte(raw)) {
		return nil, errors.New("请输入合法的 JSON 对象（不超过 256 KiB）")
	}
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.UseNumber()
	var params map[string]any
	if err := dec.Decode(&params); err != nil || params == nil {
		return nil, errors.New("扩展参数必须是 JSON 对象")
	}
	for key := range params {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n\x00") {
			return nil, errors.New("扩展参数名不能为空或包含换行、空字符")
		}
	}
	return params, nil
}

func (c Capabilities) validateImageDefaults(kind string) error {
	if kind != "image" && (c.GenerateExtra != "" || c.EditExtra != "") {
		return errors.New("仅图片模型支持图片扩展参数")
	}
	if _, err := imageDefaults(c.GenerateExtra); err != nil {
		return fmt.Errorf("图片生成扩展参数：%w", err)
	}
	if _, err := imageDefaults(c.EditExtra); err != nil {
		return fmt.Errorf("图片编辑扩展参数：%w", err)
	}
	return nil
}

func (m Model) addImageDefaults(body map[string]any, edit bool) error {
	raw := m.Caps.GenerateExtra
	if edit {
		raw = m.Caps.EditExtra
	}
	defaults, err := imageDefaults(raw)
	if err != nil {
		return fmt.Errorf("解析图片扩展参数失败：%w", err)
	}
	if edit && m.Protocol == OpenAI {
		// 文件部分由 multipart 写入器单独追加，不在普通字段表中。
		delete(defaults, "image")
		delete(defaults, "image[]")
		delete(defaults, "mask")
	}
	fillMissing(body, defaults)
	return nil
}

func fillMissing(body, defaults map[string]any) {
	for k, v := range defaults {
		current, exists := body[k]
		if !exists {
			body[k] = v
			continue
		}
		dst, isObject := current.(map[string]any)
		src, hasDefaults := v.(map[string]any)
		if isObject && hasDefaults {
			fillMissing(dst, src)
		}
	}
}
