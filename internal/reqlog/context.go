package reqlog

import (
	"encoding/json"
	"time"
)

// ContextEntry 是独立诊断文件的白名单。不要嵌入 Entry、SDK 对象、任意 Extra、
// 工具名、请求头或错误详情。RequestID 是本地生成的关联号，不是网关的响应 ID。
type ContextEntry struct {
	Time      string `json:"time"`
	SessionID string `json:"sessionId"`
	Phase     string `json:"phase"`
	Purpose   string `json:"purpose,omitempty"`
	Protocol  string `json:"protocol,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	Attempt   int    `json:"attempt,omitempty"`
	Stream    *bool  `json:"stream,omitempty"`
	Outcome   string `json:"outcome,omitempty"`

	Range        *ContextRange    `json:"range,omitempty"`
	Estimate     *ContextEstimate `json:"estimate,omitempty"`
	Input        *ContextInput    `json:"input,omitempty"`
	Usage        *ContextUsage    `json:"usage,omitempty"`
	NativeOutput *NativeOutput    `json:"nativeOutput,omitempty"`
}

type NativeOutput struct {
	Messages        int  `json:"messages"`
	WebItems        int  `json:"webItems"`
	ReadItems       int  `json:"readItems"`
	TextBytes       int  `json:"textBytes"`
	SupplementBytes int  `json:"supplementBytes"`
	EndsWithMessage bool `json:"endsWithMessage"`
}

type ContextRange struct {
	SummarizedUntil int64 `json:"summarizedUntil"`
	CoveredUntil    int64 `json:"coveredUntil"`
	SummaryBytes    int   `json:"summaryBytes"`
}

type ContextEstimate struct {
	BaseTokens int `json:"baseTokens"`
	Estimated  int `json:"estimated"`
	Threshold  int `json:"threshold,omitempty"`
	Messages   int `json:"messages"`
}

// 长度为适配器输入的 UTF-8 字节数，不代表 HTTP 包大小或计费 token。
type ContextInput struct {
	System             int `json:"system"`
	User               int `json:"user"`
	Assistant          int `json:"assistant"`
	Tool               int `json:"tool"`
	SystemBytes        int `json:"systemBytes"`
	UserBytes          int `json:"userBytes"`
	AssistantBytes     int `json:"assistantBytes"`
	ReasoningBytes     int `json:"reasoningBytes"`
	ReplayItems        int `json:"replayItems"`
	ReplayPayloadBytes int `json:"replayPayloadBytes"`
	ToolCalls          int `json:"toolCalls"`
	ToolArgumentsBytes int `json:"toolArgumentsBytes"`
	// FunctionTools 是本次尝试绑定的应用函数工具名，按请求声明顺序排列。
	// 不含供应商原生工具；参数、描述与 schema 均不记录。
	FunctionTools       []string `json:"functionTools,omitempty"`
	ToolResultBytes     int      `json:"toolResultBytes"`
	ToolDefinitions     int      `json:"toolDefinitions"`
	ToolDefinitionBytes int      `json:"toolDefinitionBytes"`
	MediaParts          int      `json:"mediaParts"`
}

type ContextUsage struct {
	Reported           bool `json:"reported"`
	PromptTokens       int  `json:"promptTokens"`
	CompletionTokens   int  `json:"completionTokens"`
	TotalTokens        int  `json:"totalTokens"`
	ReasoningTokens    int  `json:"reasoningTokens"`
	CachedTokens       int  `json:"cachedTokens"`
	CacheWriteTokens   int  `json:"cacheWriteTokens"`
	CachedReported     bool `json:"cachedReported"`
	CacheWriteReported bool `json:"cacheWriteReported"`
}

func (l *Logger) WriteContext(entry ContextEntry) {
	if !l.Enabled() {
		return
	}
	now := time.Now()
	entry.Time = now.Format("2006-01-02 15:04:05.000")
	if line, err := json.Marshal(entry); err == nil {
		_ = l.append(contextLog, now, line, false)
	}
}
