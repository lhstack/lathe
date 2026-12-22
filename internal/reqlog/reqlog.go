// Package reqlog 记录「每一次模型请求」的用量与压缩判断依据。
//
// 存在的理由：压缩阈值失灵时，库里查不到任何请求痕迹——
// messages 只存了每轮落库的 token 汇总，中间件每次请求前的估算值、
// 供应商回报的真实 prompt、是否判定为「该压缩」全都没有记录。
// 于是「到底有没有发起过压缩请求」只能靠反推，而反推是推断、不是证据。
//
// 记录数值、判定与脱敏后的错误详情，不记请求正文、密钥或文件内容：
// 日志是排查用的旁路，不是对话历史的副本。
package reqlog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Kind 区分日志条目的来源，便于按种类过滤。
type Kind string

const (
	// KindEstimate 是中间件在请求前算出的估算值。它决定这一轮要不要压缩。
	KindEstimate Kind = "estimate"
	// KindUsage 是供应商回报的真实用量。与 KindEstimate 对照才能看出估算偏差。
	KindUsage Kind = "usage"
	// KindSummarize 是压缩真正开始/结束的记录。
	KindSummarize Kind = "summarize"
	// KindRun 是回合开始与结束，用来把上面几类归到同一轮。
	KindRun Kind = "run"
)

// ErrorDetail 仅接收已脱敏的诊断字段，不能直接序列化 SDK 错误、请求头或响应体。
type ErrorDetail struct {
	Status    int    `json:"status,omitempty"`
	Event     string `json:"event,omitempty"`
	Type      string `json:"type,omitempty"`
	Code      string `json:"code,omitempty"`
	Param     string `json:"param,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	Context   string `json:"context,omitempty"`
	Message   string `json:"message"`
}

// ResponsesConfig 是本次调用的配置快照。空 TTL 表示服务端默认策略，不记录缓存键。
type ResponsesConfig struct {
	SDKVersion  string `json:"sdkVersion"`
	Transport   string `json:"transport"`
	CacheTTL    string `json:"cacheTTL"`
	Diagnostics bool   `json:"diagnostics"`
}

// Entry 是一条日志记录。
//
// 字段全部可选（omitempty）：不同 Kind 关心的值不同，空值不进日志，
// 免得读日志时被一串 0 淹没。
type Entry struct {
	// Time 是写入时刻，毫秒精度足够对齐同一次请求。
	Time string `json:"time"`
	Kind Kind   `json:"kind"`
	// SessionID 让多会话并发时的记录不串。
	SessionID string `json:"sessionId,omitempty"`
	// Seq 是落库序号，用于与 messages 表对齐。
	Seq int64 `json:"seq,omitempty"`

	// ---- KindEstimate ----
	// Estimated 是中间件判断用的 token 数（决定是否触发压缩的那个值）。
	Estimated int `json:"estimated,omitempty"`
	// Threshold 是本次生效的压缩阈值。
	Threshold int `json:"threshold,omitempty"`
	// Triggered 表示这次请求前被判定为「该压缩」。
	Triggered *bool `json:"triggered,omitempty"`
	// Messages 是参与估算的消息条数。
	Messages int `json:"messages,omitempty"`
	// BaseTokens 是估算的起点：>0 表示拿到了真实用量基准，0 表示退化成全量估算。
	//
	// 这个字段是排查本问题的关键——它长期为 0 就说明基准没生效。
	BaseTokens int `json:"baseTokens,omitempty"`
	// Estimator 说明这次用的是哪套估算口径。
	Estimator string `json:"estimator,omitempty"`

	// ---- KindUsage ----
	PromptTokens     int64 `json:"promptTokens,omitempty"`
	CompletionTokens int64 `json:"completionTokens,omitempty"`
	// TotalTokens 是本次请求消耗的 token 总数。
	TotalTokens int64 `json:"totalTokens,omitempty"`

	// ---- KindSummarize / KindRun ----
	ProviderID          string           `json:"providerId,omitempty"`
	Reasoning           string           `json:"reasoning,omitempty"`
	Responses           *ResponsesConfig `json:"responses,omitempty"`
	Protocol            string           `json:"protocol,omitempty"`
	Model               string           `json:"model,omitempty"`
	Stream              *bool            `json:"stream,omitempty"`
	MaxTokens           int              `json:"maxTokens,omitempty"`
	ConfiguredMaxTokens int              `json:"configuredMaxTokens,omitempty"`
	Attempt             int              `json:"attempt,omitempty"`
	// Phase 是阶段描述：before / request / retry / after / failed / canceled / start / finish。
	Phase string `json:"phase,omitempty"`
	// Detail 是给排查者的补充说明，只放短文本与数值，不放正文。
	Detail string `json:"detail,omitempty"`
	// Err 保持原有分类，具体原因单独记录，避免破坏按错误码统计的工具。
	Err         string       `json:"err,omitempty"`
	ErrorDetail *ErrorDetail `json:"errorDetail,omitempty"`
}

// Logger 按天写 JSONL 到 <dir>/requests-YYYY-MM-DD.log。
//
// 未启用（dir 为空）时所有方法都是空操作：
// 让调用点不必到处判断「要不要记日志」。
//
// 刻意**不保持常开文件句柄**：每次写入都开-写-关。
// 常开句柄在 Windows 上会锁住文件，导致数据目录（或测试的临时目录）
// 无法被删除或搬迁——排查用的旁路不该有这种副作用。
// 每个请求只写几条记录，开销可以忽略。
type Logger struct {
	dir string
}

// New 构造日志记录器。dir 为空表示不记录任何东西。
func New(dir string) *Logger {
	return &Logger{dir: dir}
}

// Enabled 报告是否真的会写日志。
func (l *Logger) Enabled() bool {
	return l != nil && l.dir != ""
}

// Write 追加一条记录。
//
// 日志失败一律吞掉：它是排查旁路，绝不能因为磁盘满或权限问题
// 把正常的对话打断——那会让「加日志排查」变成「加日志制造故障」。
func (l *Logger) Write(entry Entry) {
	if !l.Enabled() {
		return
	}
	now := time.Now()
	entry.Time = now.Format("2006-01-02 15:04:05.000")

	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = l.append("requests", now, line, entry.ErrorDetail != nil)
}

// append 把一行写入当天的文件。
func (l *Logger) append(prefix string, now time.Time, line []byte, private bool) error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return fmt.Errorf("reqlog: create log dir: %w", err)
	}
	path := filepath.Join(l.dir, prefix+"-"+now.Format("2006-01-02")+".log")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("reqlog: open log file: %w", err)
	}
	// 显式关闭并检查错误：写入失败（磁盘满）也不上报，但句柄必须释放。
	defer file.Close()
	// 升级当天可能还在追加旧版创建的 0644 文件。
	if private {
		if err := file.Chmod(0o600); err != nil {
			return fmt.Errorf("reqlog: restrict log permissions: %w", err)
		}
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("reqlog: write log line: %w", err)
	}
	return nil
}

// Close 保留为接口的一部分，当前无需释放任何资源。
//
// 句柄是逐次开关的（见 Logger 的说明），因此没有收尾工作；
// 保留该方法让调用点的生命周期约定保持稳定。
func (l *Logger) Close() error {
	return nil
}
