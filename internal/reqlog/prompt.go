package reqlog

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// PromptEntry 记录一次真正发给模型供应商的请求正文。
//
// 它与 requests-*.log 分开：requests 日志只保留用量和阶段，prompts 日志才包含
// 指令、对话、工具参数和模型请求体，便于排查「界面上看到的提示词」与「实际发出
// 的内容」是否一致。请求头、API key 和响应正文不在此结构中。
type PromptEntry struct {
	Time      string          `json:"time"`
	SessionID string          `json:"sessionId,omitempty"`
	Purpose   string          `json:"purpose,omitempty"`
	RequestID string          `json:"requestId,omitempty"`
	Attempt   int             `json:"attempt,omitempty"`
	Provider  string          `json:"provider,omitempty"`
	Protocol  string          `json:"protocol,omitempty"`
	Model     string          `json:"model,omitempty"`
	Transport string          `json:"transport,omitempty"`
	Method    string          `json:"method,omitempty"`
	URL       string          `json:"url,omitempty"`
	Body      json.RawMessage `json:"body,omitempty"`
}

// WritePrompt 追加一条模型请求日志。正文中的 data URL/base64 媒体会被替换成
// 尺寸占位符，保留文本提示词与消息结构但不把附件二进制复制进日志。
func (l *Logger) WritePrompt(entry PromptEntry, body []byte) {
	if !l.Enabled() {
		return
	}
	now := time.Now()
	entry.Time = now.Format("2006-01-02 15:04:05.000")
	entry.Body = sanitizePromptBody(body)
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = l.append(promptLog, now, line, true)
}

func sanitizePromptBody(raw []byte) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		quoted, _ := json.Marshal(string(raw))
		return quoted
	}
	value = sanitizePromptValue("", value)
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}

func sanitizePromptValue(key string, value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for name, child := range typed {
			typed[name] = sanitizePromptValue(name, child)
		}
		return typed
	case []any:
		for index, child := range typed {
			typed[index] = sanitizePromptValue(key, child)
		}
		return typed
	case string:
		return sanitizePromptString(key, typed)
	default:
		return value
	}
}

func sanitizePromptString(key, value string) string {
	lower := strings.ToLower(value)
	if strings.HasPrefix(strings.TrimSpace(lower), "data:") {
		if marker := strings.Index(lower, ";base64,"); marker >= 0 {
			end := marker + len(";base64,")
			return value[:end] + fmt.Sprintf("<redacted %d base64 chars>", len(value)-end)
		}
	}

	field := strings.ToLower(strings.TrimSpace(key))
	if field != "data" && !strings.Contains(field, "base64") {
		return value
	}
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		default:
			return r
		}
	}, value)
	if len(compact) <= 256 || !looksLikeBase64(compact) {
		return value
	}
	return fmt.Sprintf("<redacted base64 %d chars>", len(compact))
}

func looksLikeBase64(value string) bool {
	if value == "" || len(value)%4 == 1 {
		return false
	}
	if _, err := base64.StdEncoding.DecodeString(value); err == nil {
		return true
	}
	if _, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return true
	}
	if _, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return true
	}
	return false
}
