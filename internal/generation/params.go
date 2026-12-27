package generation

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type Schema struct {
	Type       string           `json:"type"`
	Properties map[string]Field `json:"properties"`
	Required   []string         `json:"required"`
	Additional bool             `json:"additionalProperties"`
}

type Field struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Min         *float64 `json:"minimum,omitempty"`
	Max         *float64 `json:"maximum,omitempty"`
	MaxLength   int      `json:"maxLength,omitempty"`
	Items       *Field   `json:"items,omitempty"`
	MinItems    int      `json:"minItems,omitempty"`
	MaxItems    int      `json:"maxItems,omitempty"`
}

// Parameters is the single source of truth for the tool schema and server-side validation.
func (m Model) Parameters(tool string) Schema {
	c := m.Caps
	fields := map[string]Field{}
	schema := Schema{Type: "object", Properties: fields, Required: []string{"prompt"}}
	limit := 32000
	switch m.Protocol {
	case Speech:
		limit = 9999
	case Sound:
		limit = 450
	case Omni:
		limit = 4000
	}
	fields["prompt"] = Field{Type: "string", Description: "生成或编辑指令；语音合成时为需朗读的正文", MaxLength: limit}
	path := Field{Type: "string", Description: "本轮附件路径或工作区相对路径；禁止网址和内联数据", MaxLength: 1024}
	if tool == ImageEdit || (m.Kind == "video" && c.References > 0) {
		fields["images"] = Field{Type: "array", Items: &path, MinItems: 1, MaxItems: c.References, Description: "按顺序传入参考图，第一张为编辑目标"}
		if tool == ImageEdit {
			schema.Required = append(schema.Required, "images")
		}
	}
	if tool == VideoTool && c.Keyframes {
		fields["keyframes"] = Field{Type: "boolean", Description: "首尾帧插值时为 true，须按顺序传入恰好两张图，时长最多 10 秒"}
	}
	if tool == ImageEdit && c.Mask {
		fields["mask"] = Field{Type: "string", Description: "与首图同尺寸、含透明区域的 PNG 蒙版路径", MaxLength: 1024}
	}
	if tool == VideoEdit {
		fields["video"] = path
		schema.Required = append(schema.Required, "video")
	}
	for name, values := range map[string][]string{"size": c.Sizes, "quality": c.Quality, "format": c.Formats, "background": c.Backgrounds, "aspect_ratio": c.Ratios, "resolution": c.Resolutions, "voice": c.Voices} {
		if len(values) > 0 {
			fields[name] = Field{Type: "string", Enum: values}
		}
	}
	if slices.Contains(c.Formats, "svg") {
		f := fields["format"]
		f.Description = "SVG 每次仅输出一张；编辑时输入仍须为 PNG、JPEG 或 WebP"
		fields["format"] = f
		if len(c.Formats) == 1 {
			schema.Required = append(schema.Required, "format")
		}
	}
	if m.Protocol == Speech {
		schema.Required = append(schema.Required, "voice")
	}
	if c.Count > 1 && !(len(c.Formats) == 1 && c.Formats[0] == "svg") {
		fields["n"] = number("integer", 1, float64(c.Count))
	}
	if c.Speed {
		fields["speed"] = number("number", 0.5, 2)
	}
	if c.Pitch {
		fields["pitch"] = number("integer", -12, 12)
	}
	if c.Duration > 0 {
		if m.Kind == "video" {
			fields["duration"] = number("integer", 3, float64(c.Duration))
			schema.Required = append(schema.Required, "duration", "resolution")
		} else {
			fields["duration"] = number("number", 0.5, float64(c.Duration))
		}
	}
	if c.Loop {
		fields["loop"] = Field{Type: "boolean"}
	}
	if c.Influence {
		fields["prompt_influence"] = number("number", 0, 1)
	}
	return schema
}

func number(kind string, minVal, maxVal float64) Field {
	return Field{Type: kind, Min: &minVal, Max: &maxVal}
}

type arguments map[string]any

func (m Model) parse(tool, raw string) (arguments, error) {
	if !slices.Contains(m.Caps.Tools, tool) {
		return nil, errors.New("模型未启用此生成操作")
	}
	var a arguments
	if len(raw) > 256<<10 || json.Unmarshal([]byte(raw), &a) != nil || a == nil {
		return nil, errors.New("生成参数必须是合法的 JSON 对象（不超过 256 KiB）")
	}
	schema := m.Parameters(tool)
	for _, key := range schema.Required {
		if a[key] == nil {
			return nil, fmt.Errorf("缺少必填参数 %s", key)
		}
	}
	for key, v := range a {
		field, ok := schema.Properties[key]
		if !ok {
			return nil, fmt.Errorf("模型不支持参数 %.60s", key)
		}
		if !field.accepts(v) {
			return nil, fmt.Errorf("参数 %s 不满足模型约束，请按工具定义重新填写", key)
		}
	}
	if a["format"] == "svg" && a["n"] != nil && a["n"] != float64(1) {
		return nil, errors.New("SVG 单次仅支持生成一张图片")
	}
	if a["loop"] == true && a["format"] == "wav_48000" {
		return nil, errors.New("循环音效仅支持 MP3")
	}
	if a["background"] == "transparent" && a["format"] == "jpeg" {
		return nil, errors.New("透明背景不支持 JPEG 格式")
	}
	if a["keyframes"] == true {
		images, _ := a["images"].([]any)
		seconds, _ := a["duration"].(float64)
		if len(images) != 2 || seconds > 10 {
			return nil, errors.New("首尾帧插值需要两张图片，时长不能超过 10 秒")
		}
	}
	return a, nil
}

func (f Field) accepts(v any) bool {
	switch val := v.(type) {
	case string:
		return f.Type == "string" && strings.TrimSpace(val) != "" && !strings.ContainsRune(val, 0) && (f.MaxLength == 0 || utf8.RuneCountInString(val) <= f.MaxLength) && (len(f.Enum) == 0 || slices.Contains(f.Enum, val))
	case bool:
		return f.Type == "boolean"
	case float64:
		return (f.Type == "number" || f.Type == "integer" && val == float64(int(val))) && val >= *f.Min && val <= *f.Max
	case []any:
		if f.Type != "array" || len(val) < f.MinItems || len(val) > f.MaxItems {
			return false
		}
		for _, x := range val {
			if !f.Items.accepts(x) {
				return false
			}
		}
		return true
	}
	return false
}

func (a arguments) subset(names ...string) map[string]any {
	out := map[string]any{}
	for _, k := range names {
		if v, ok := a[k]; ok {
			out[k] = v
		}
	}
	return out
}
