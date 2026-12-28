package reqlog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// DiagnosticEntry 是模型请求、命令执行和原生麦克风的安全诊断白名单。
//
// 这里只允许关联标识、阶段、状态、耗时和错误分类等短字段，禁止放入
// 命令正文、命令输出、请求/响应正文、工具参数或附件内容。
type DiagnosticEntry struct {
	Time       string `json:"time"`
	Kind       string `json:"kind"`
	Phase      string `json:"phase"`
	SessionID  string `json:"sessionId,omitempty"`
	TurnSeq    int64  `json:"turnSeq,omitempty"`
	Background bool   `json:"background,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	RequestID  string `json:"requestId,omitempty"`
	// 同一次润色可以包含两种输出方式和多次请求，不记录正文或供应商返回的错误原文。
	OperationID     string `json:"operationId,omitempty"`
	OutputMode      string `json:"outputMode,omitempty"`
	Stage           string `json:"stage,omitempty"`
	HTTPStatus      int    `json:"httpStatus,omitempty"`
	ResponseBytes   *int   `json:"responseBytes,omitempty"` // 0 表示有响应但正文和函数参数为空。
	FinishReason    string `json:"finishReason,omitempty"`
	JSONErrorOffset int64  `json:"jsonErrorOffset,omitempty"` // 相对于原始正文或参数的字节位置，从 1 开始。

	Attempt    int    `json:"attempt,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	TimeoutMs  int64  `json:"timeoutMs,omitempty"`

	TreeAttached *bool  `json:"treeAttached,omitempty"`
	ErrorCode    string `json:"errorCode,omitempty"`

	CaptureMode string            `json:"captureMode,omitempty"`
	SystemCode  int64             `json:"systemCode,omitempty"`
	InputFormat *MicrophoneFormat `json:"inputFormat,omitempty"`
}

// 格式未就绪时 0 也是诊断依据；不包含设备名称和标识。
type MicrophoneFormat struct {
	HardwareHz       float64 `json:"hardwareHz"`
	HardwareChannels uint32  `json:"hardwareChannels"`
	EngineHz         float64 `json:"engineHz"`
	EngineChannels   uint32  `json:"engineChannels"`
}

// WriteDiagnostic 追加一条脱敏后的执行诊断记录。
//
// 日志是旁路：写入失败不能影响对话或命令执行。文件仍按日志目录的
// owner-only 权限写入，避免诊断中的关联信息被其他用户读取。
func (l *Logger) WriteDiagnostic(entry DiagnosticEntry) {
	if !l.Enabled() {
		return
	}
	// 供应商生成的工具调用 ID 是不可信文本，只写可跨阶段匹配的指纹。
	if entry.ToolCallID != "" {
		sum := sha256.Sum256([]byte(entry.ToolCallID))
		entry.ToolCallID = hex.EncodeToString(sum[:12])
	}
	now := time.Now()
	entry.Time = now.Format("2006-01-02 15:04:05.000")
	if line, err := json.Marshal(entry); err == nil {
		_ = l.append(diagnosticsLog, now, line, true)
	}
}
