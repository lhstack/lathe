// Package generation defines media generation contracts independent of chat input modalities.
package generation

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	OpenAI     = "openai-images"
	Gemini     = "gemini-image"
	Speech     = "minimax-speech"
	Sound      = "elevenlabs-sound"
	Omni       = "gemini-omni"
	ImageTool  = "generate_image"
	ImageEdit  = "edit_image"
	SpeechTool = "generate_speech"
	SoundTool  = "generate_sound"
	VideoTool  = "generate_video"
	VideoEdit  = "edit_video"
)

var Kinds = []string{"image", "audio", "video"}

type Provider struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"baseURL"`
	Key     string `json:"-"`
}

// A model with no provider is a template. Instances own a copy, never a live reference.
type Model struct {
	ID         string       `json:"id"`
	ProviderID string       `json:"providerId"`
	Name       string       `json:"name"`
	Label      string       `json:"label"`
	Aliases    string       `json:"aliases,omitempty"`
	Protocol   string       `json:"protocol"`
	Kind       string       `json:"kind"`
	Caps       Capabilities `json:"caps"`
}

type Capabilities struct {
	GenerateExtra string   `json:"generateExtra,omitempty"`
	EditExtra     string   `json:"editExtra,omitempty"`
	Tools         []string `json:"tools"`
	References    int      `json:"references"`
	Count         int      `json:"count"`
	Mask          bool     `json:"mask"`
	Sizes         []string `json:"sizes"`
	Quality       []string `json:"quality"`
	Formats       []string `json:"formats"`
	Backgrounds   []string `json:"backgrounds"`
	Ratios        []string `json:"ratios"`
	Resolutions   []string `json:"resolutions"`
	Voices        []string `json:"voices"`
	Speed         bool     `json:"speed"`
	Pitch         bool     `json:"pitch"`
	Duration      int      `json:"duration"`
	Loop          bool     `json:"loop"`
	Influence     bool     `json:"influence"`
	Async         bool     `json:"async"`
	Keyframes     bool     `json:"keyframes"`
}

// Presets supplies factory defaults and immutable validation limits, never the live catalog.
func Presets() []Model {
	var out []Model
	add := func(protocol, kind, name, label string, c Capabilities) {
		out = append(out, Model{ID: "builtin:" + name, Name: name, Label: label, Protocol: protocol, Kind: kind, Caps: c})
	}
	bg := []string{"auto", "opaque", "transparent"}
	gpt := Capabilities{Tools: []string{ImageTool, ImageEdit}, References: 16, Count: 10, Mask: true,
		Sizes: []string{"auto", "1024x1024", "1536x1024", "1024x1536", "1536x864", "864x1536", "2048x2048"}, Quality: []string{"auto", "low", "medium", "high", "xhigh", "max"}, Formats: []string{"png", "jpeg", "webp"}, Backgrounds: bg}
	gpt.Formats = append(gpt.Formats, "svg")
	add(OpenAI, "image", "gpt-image-2.6-flare", "GPT Image 2.6 Flare", gpt)
	add(OpenAI, "image", "gpt-image-2.6-sunburst", "GPT Image 2.6 Sunburst", gpt)
	add(OpenAI, "image", "gpt-image-2.5-flare", "GPT Image 2.5 Flare", gpt)
	add(OpenAI, "image", "gpt-image-2.5-sunburst", "GPT Image 2.5 Sunburst", gpt)
	gpt.Quality = gpt.Quality[:4]
	gpt.Formats = gpt.Formats[:3]
	gpt.Backgrounds = []string{"auto", "opaque"}
	add(OpenAI, "image", "gpt-image-2", "GPT Image 2", gpt)
	nano := Capabilities{Tools: []string{ImageTool, ImageEdit}, References: 14, Count: 1, Formats: []string{"png", "jpeg"}, Backgrounds: bg,
		Ratios: strings.Fields("1:1 2:3 3:2 3:4 4:3 4:5 5:4 9:16 16:9 21:9 1:4 4:1 1:8 8:1"), Resolutions: []string{"1K", "2K", "4K", "8K"}}
	add(Gemini, "image", "gemini-nano-banana-3", "Nano Banana 3", nano)
	nano.Backgrounds = nil
	nano.Resolutions = []string{"1K", "2K", "4K"}
	add(Gemini, "image", "gemini-nano-banana-2.1", "Nano Banana 2.1", nano)
	nano.Resolutions = []string{"512", "1K", "2K", "4K"}
	add(Gemini, "image", "gemini-3.1-flash-image", "Gemini 3.1 Flash Image", nano)
	speech := Capabilities{Tools: []string{SpeechTool}, Voices: []string{"English_expressive_narrator", "male-qn-qingse"}, Formats: []string{"mp3", "wav"}, Speed: true, Pitch: true}
	add(Speech, "audio", "speech-2.8-hd", "MiniMax Speech 2.8 HD", speech)
	add(Speech, "audio", "speech-2.8-turbo", "MiniMax Speech 2.8 Turbo", speech)
	sound := Capabilities{Tools: []string{SoundTool}, Formats: []string{"mp3_44100_128", "mp3_44100_192", "wav_48000"}, Duration: 30, Loop: true, Influence: true}
	add(Sound, "audio", "eleven_text_to_sound_v3", "ElevenLabs Sound Effects v3", sound)
	add(Sound, "audio", "eleven_text_to_sound_v2", "ElevenLabs Sound Effects v2", sound)
	add(Omni, "video", "gemini-omni-1.2-flash", "Gemini Omni 1.2 Flash", Capabilities{Tools: []string{VideoTool, VideoEdit}, References: 6, Ratios: []string{"16:9", "9:16"}, Resolutions: []string{"360p", "720p", "1080p", "4k"}, Duration: 15, Async: true, Keyframes: true})
	return out
}

func (p Provider) Validate() error {
	if !validText(p.Name, 100) {
		return errors.New("请填写生成供应商名称（最多 100 字）")
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(p.BaseURL, "#?\\") || len(p.BaseURL) > 1024 {
		return errors.New("请填写不含凭据、查询参数和片段的 API 根地址")
	}
	local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return errors.New("生成接口必须使用 HTTPS（本机回环地址除外）")
	}
	if len(p.Key) > 8192 || strings.ContainsAny(p.Key, "\r\n\x00") {
		return errors.New("API Key 格式无效")
	}
	return nil
}

// Official hosts only accept their own adapters. Custom gateways explicitly
// select one protocol per model instead of inferring it from a model alias.
func (p Provider) Protocols() []string {
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return []string{}
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.openai.com":
		return []string{OpenAI}
	case "generativelanguage.googleapis.com":
		return []string{Gemini, Omni}
	case "api.minimax.io", "api.minimaxi.com":
		return []string{Speech}
	case "api.elevenlabs.io":
		return []string{Sound}
	default:
		return []string{OpenAI, Gemini, Speech, Sound, Omni}
	}
}

func (p Provider) CheckModel(m Model) error {
	if !slices.Contains(p.Protocols(), m.Protocol) {
		return errors.New("生成模型协议与供应商地址不匹配")
	}
	if slices.Contains(m.Caps.Tools, VideoEdit) && !strings.HasSuffix(p.BaseURL, "/v1beta") {
		return errors.New("视频编辑需要支持 Files API 的 /v1beta 根地址")
	}
	return nil
}

func (m Model) Validate() error {
	if !validText(m.Name, 160) || (m.Label != "" && !validText(m.Label, 100)) {
		return errors.New("模型 ID 或显示名无效")
	}
	if m.Aliases != "" {
		if m.ProviderID != "" || len(m.Aliases) > 2048 {
			return errors.New("别名仅用于生成预设，最多 2048 字节")
		}
		seen := map[string]bool{strings.ToLower(m.Name): true}
		for _, alias := range strings.Split(m.Aliases, ",") {
			key := strings.ToLower(strings.TrimSpace(alias))
			if !validText(key, 160) || seen[key] {
				return errors.New("生成预设别名为空、重复或格式无效")
			}
			seen[key] = true
		}
	}
	var limit Model
	for _, p := range Presets() {
		if strings.EqualFold(m.Name, p.Name) {
			if p.Protocol != m.Protocol {
				return errors.New("模型与生成协议不匹配")
			}
			limit = p
			break
		}
		if limit.Protocol == "" && m.Protocol == p.Protocol {
			limit = p
		}
	}
	if limit.Protocol == "" || m.Kind != limit.Kind {
		return errors.New("不支持的生成协议或媒体类型")
	}
	if err := m.Caps.validateImageDefaults(m.Kind); err != nil {
		return err
	}
	return m.Caps.validate(m.Kind, limit.Caps)
}

func (c Capabilities) validate(kind string, max Capabilities) error {
	if len(c.Tools) == 0 || c.References < 0 || c.References > max.References || c.Count < 0 || c.Count > max.Count || (kind == "image" && c.Count == 0) {
		return errors.New("请检查生成操作、参考图上限及单次生成数量")
	}
	if kind == "image" && (slices.Contains(c.Tools, ImageEdit) != (c.References > 0) || (c.Mask && c.References == 0)) {
		return errors.New("图片编辑需要至少一张参考图，蒙版仅用于编辑")
	}
	if c.Keyframes && (!max.Keyframes || c.References < 2 || !slices.Contains(c.Tools, VideoTool)) {
		return errors.New("首尾帧插值需要启用视频生成和至少两张参考图")
	}
	if kind == "video" && (c.Duration == 0 || len(c.Resolutions) == 0) {
		return errors.New("请选择视频时长上限和至少一个分辨率")
	}
	if slices.Contains(c.Backgrounds, "transparent") && !slices.Contains(c.Formats, "png") && !slices.Contains(c.Formats, "webp") && !slices.Contains(c.Formats, "svg") {
		return errors.New("启用透明背景时请选择支持透明的输出格式")
	}

	if (c.Mask && !max.Mask) || (c.Speed && !max.Speed) || (c.Pitch && !max.Pitch) || (c.Loop && !max.Loop) || (c.Influence && !max.Influence) || (c.Async && !max.Async) {
		return errors.New("启用了协议不支持的能力")
	}
	if c.Duration < 0 || c.Duration > max.Duration || (kind == "video" && c.Duration > 0 && c.Duration < 3) {
		return errors.New("时长超出协议范围")
	}
	if len(max.Voices) > 0 && len(c.Voices) == 0 {
		return errors.New("至少填写一个音色 ID")
	}
	for _, field := range []struct {
		name            string
		values, allowed []string
	}{
		{"操作", c.Tools, max.Tools}, {"尺寸", c.Sizes, max.Sizes}, {"质量", c.Quality, max.Quality}, {"格式", c.Formats, max.Formats}, {"背景", c.Backgrounds, max.Backgrounds}, {"宽高比", c.Ratios, max.Ratios}, {"分辨率", c.Resolutions, max.Resolutions}, {"音色", c.Voices, max.Voices},
	} {
		if len(field.values) > 64 {
			return fmt.Errorf("%s最多 64 项", field.name)
		}
		for i, v := range field.values {
			allowed := slices.Contains(field.allowed, v)
			if len(field.allowed) > 0 && field.name == "尺寸" {
				allowed = v == "auto" || validSize(v)
			}
			if len(field.allowed) > 0 && field.name == "音色" {
				allowed = validText(v, 128)
			}
			if !allowed || slices.Contains(field.values[:i], v) {
				return fmt.Errorf("%s值无效、重复或不受支持：%s", field.name, v)
			}
		}
	}
	return nil
}

func validText(s string, n int) bool {
	return s != "" && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\x00") && utf8.RuneCountInString(s) <= n
}

var sizePattern = regexp.MustCompile(`^([1-9][0-9]{2,3})x([1-9][0-9]{2,3})$`)

func validSize(size string) bool {
	parts := sizePattern.FindStringSubmatch(size)
	if parts == nil {
		return false
	}
	w, _ := strconv.Atoi(parts[1])
	h, _ := strconv.Atoi(parts[2])
	return w%16 == 0 && h%16 == 0 && w <= 3840 && h <= 3840 && w <= 3*h && h <= 3*w && w*h >= 655360 && w*h <= 8294400
}
