// 运行期辅助：参数解析、结果格式化、JSON Schema 转换与带鉴权头的 HTTP 客户端。
package mcps

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/eino-contrib/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxResultRunes 限制单次工具结果的字符数，避免把整份文件塞进上下文。
const maxResultRunes = 60 * 1024

// 只接受 JSON 对象。保留各字段原文，避免把调试输入中的长整数 ID 转成 float64。
func decodeArguments(raw string) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("工具参数不是合法的 JSON 对象：%w", err)
	}
	if out == nil {
		return nil, errors.New("工具参数是空值")
	}
	return out, nil
}

func formatToolResult(result *mcp.CallToolResult) (ToolResult, error) {
	items := result.Content
	// 同时提供正文和结构化结果时沿用正文，不重复显示同一份数据。
	if len(items) == 0 && result.StructuredContent != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return ToolResult{}, fmt.Errorf("格式化 MCP 结构化结果失败：%w", err)
		}
		items = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
	}
	return ToolResult{Content: formatContent(items), IsError: result.IsError}, nil
}

// formatContent 把 MCP 返回的内容块拼成一段文本。
//
// 非文本内容不丢弃，而是用可读占位标明类型与大小：
// 模型至少能知道服务器返回了图片或资源，不会以为调用没有结果。
func formatContent(items []mcp.Content) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		switch content := item.(type) {
		case *mcp.TextContent:
			parts = append(parts, content.Text)
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[图片 %s，%d 字节]", content.MIMEType, len(content.Data)))
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[音频 %s，%d 字节]", content.MIMEType, len(content.Data)))
		case *mcp.EmbeddedResource:
			if content.Resource != nil && strings.TrimSpace(content.Resource.Text) != "" {
				parts = append(parts, content.Resource.Text)
				continue
			}
			uri := ""
			if content.Resource != nil {
				uri = content.Resource.URI
			}
			parts = append(parts, fmt.Sprintf("[资源 %s]", uri))
		case *mcp.ResourceLink:
			parts = append(parts, fmt.Sprintf("[资源链接 %s]", content.URI))
		default:
			parts = append(parts, "[不支持的内容类型]")
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		return "（服务器返回了空结果）"
	}
	runes := []rune(text)
	if len(runes) > maxResultRunes {
		return string(runes[:maxResultRunes]) + "\n\n[结果过长，已截断]"
	}
	return text
}

// schemaOf 把服务器给出的 JSON Schema 转成内核使用的结构。
//
// 转不出来时返回 nil（等同无参数）：宁可让模型少看到一层约束，
// 也不要因为某个服务器的 schema 方言差异让整轮对话失败。
func schemaOf(info ToolInfo) *jsonschema.Schema {
	if len(info.InputSchema) == 0 {
		return nil
	}
	raw, err := json.Marshal(info.InputSchema)
	if err != nil {
		return nil
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil
	}
	return &schema
}

// httpClientWithHeaders 返回一个会给每个请求附加固定请求头的客户端。
//
// 鉴权头必须走这里而不是 URL 参数：日志与错误信息里都可能带出 URL。
func httpClientWithHeaders(headers map[string]string) *http.Client {
	if len(headers) == 0 {
		return http.DefaultClient
	}
	keys := make([]string, 0, len(headers))
	for key := range headers {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	return &http.Client{
		Transport: &headerTransport{base: http.DefaultTransport, headers: headers, keys: keys},
	}
}

// headerTransport 给请求附加固定请求头。
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	keys    []string
}

// RoundTrip 在发请求前补齐配置里的请求头。
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// 不修改调用方的请求对象：它可能被重试逻辑复用。
	clone := req.Clone(req.Context())
	for _, key := range t.keys {
		clone.Header.Set(key, t.headers[key])
	}
	return t.base.RoundTrip(clone)
}
