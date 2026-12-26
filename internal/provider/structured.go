package provider

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/eino-contrib/jsonschema"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"
	"google.golang.org/genai"
)

// OutputSchema 是一次独立生成的原生输出约束，不注册同名工具。
type OutputSchema struct {
	Name   string
	Schema *jsonschema.Schema
}

func (f *OutputSchema) asMap() (map[string]any, error) {
	data, err := json.Marshal(f.Schema)
	if err != nil {
		return nil, err
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// OutputSchemaUnsupported 仅接受接口对结构化输出能力的明确拒绝。不能因超时、
// 鉴权、限流、模型返回的正文或 schema 本身无效重新发送草稿和附件。
func OutputSchemaUnsupported(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var chat *openai.APIError
	var resp *responses.Error
	var event *ResponsesEventError
	var claude *anthropic.Error
	var gemini genai.APIError
	var geminiPtr *genai.APIError
	switch {
	case errors.As(err, &chat):
		var param string
		if chat.Param != nil {
			param = *chat.Param
		}
		code, _ := chat.Code.(string)
		return rejectsFormat(chat.HTTPStatusCode, code, param, chat.Message)
	case errors.As(err, &resp):
		return rejectsFormat(resp.StatusCode, resp.Code, resp.Param, resp.Message)
	case errors.As(err, &event):
		if event.Type == "authentication_error" || event.Type == "rate_limit_error" || event.Code == "rate_limit_exceeded" {
			return false
		}
		return rejectsFormat(event.Status, event.Code, event.Param, event.Message)
	case errors.As(err, &claude):
		return rejectsFormat(claude.StatusCode, "", "", gjson.Get(claude.RawJSON(), "error.message").String())
	case errors.As(err, &gemini):
		return rejectsFormat(gemini.Code, "", "", gemini.Message)
	case errors.As(err, &geminiPtr):
		return rejectsFormat(geminiPtr.Code, "", "", geminiPtr.Message)
	}
	return false
}

const formatField = `(?:response_format(?:\.type)?|text\.format(?:\.type)?|output_config\.format|response_?json_?schema|response_?schema|json_schema|structured outputs?|结构化输出)`

// 只接受拒绝词指向格式本身的消息，不把请求回显中恰好同时出现的两个单词关联起来。
var unsupportedFormat = regexp.MustCompile(`(?i)(?:unsupported(?: parameter| field| value)?|unknown parameter|unknown name|unrecognized request argument(?: supplied)?|does not support|不支持)\s*:?\s*["'\x60]?` + formatField + `(?:["'\x60\s,.:]|$)|` +
	formatField + `["'\x60]?\s*:?\s*(?:is )?(?:not supported|unsupported|not available|extra inputs are not permitted|不支持)`)

func rejectsFormat(status int, code, param, message string) bool {
	if status != 0 && status != 400 && status != 422 && status != 501 {
		return false
	}
	text := strings.ToLower(message)
	if code == "invalid_json_schema" || strings.Contains(text, "invalid schema") || strings.Contains(text, "invalid json schema") {
		return false
	}
	switch strings.ToLower(param) {
	case "response_format", "response_format.type", "text.format", "text.format.type", "output_config.format", "responsejsonschema", "generationconfig.responsejsonschema", "response_json_schema", "response_schema", "json_schema":
		switch code {
		case "unsupported_parameter", "unsupported_value", "unknown_parameter":
			return true
		}
		if text == "unsupported" || text == "not supported" {
			return true
		}
	}
	return unsupportedFormat.MatchString(message)
}
