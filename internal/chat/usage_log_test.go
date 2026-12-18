package chat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

// TestFlushAssistantPersistsIncrementalTokens 守住「累计 token 不再重复计算」。
//
// 一个回合里 ReAct 循环会走多次模型，每次落一条助手消息。旧实现每行写的是
// 「本轮累计值」，SUM() 把这些中间态再加一遍：实测把 1980 万夸成 3.3 亿（16.7 倍）。
// 现在每行只写「自上次落库以来的增量」，各行互不重叠，
// 于是 SUM(prompt_tokens) 等于本轮真实请求总量。
func TestFlushAssistantPersistsIncrementalTokens(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)
	ctx := context.Background()

	usage := &turnUsage{}

	// 第 1 次模型调用：输入 1000、输出 10。
	turn := &assistantTurn{}
	turn.add(schema.AssistantMessage("第一步", nil))
	usage.collect(&schema.ResponseMeta{Usage: &schema.TokenUsage{
		PromptTokens: 1000, CompletionTokens: 10,
	}})
	if _, err := service.flushAssistant(ctx, "s1", turn, usage, false); err != nil {
		t.Fatalf("flush 第 1 行: %v", err)
	}

	// 第 2 次模型调用：本次输入 2000、输出 20。
	// 旧代码会把它累加成 3000 写进这一行，于是两行之和变成 4000（重复计入）。
	turn = &assistantTurn{}
	turn.add(schema.AssistantMessage("第二步", nil))
	usage.collect(&schema.ResponseMeta{Usage: &schema.TokenUsage{
		PromptTokens: 2000, CompletionTokens: 20,
	}})
	if _, err := service.flushAssistant(ctx, "s1", turn, usage, false); err != nil {
		t.Fatalf("flush 第 2 行: %v", err)
	}

	messages, err := st.ListMessages(ctx, "s1")
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}

	var promptSum, completionSum int64
	var assistantRows int
	for _, msg := range messages {
		if msg.Role != string(schema.Assistant) {
			continue
		}
		assistantRows++
		promptSum += msg.PromptTokens
		completionSum += msg.CompletionTokens
	}
	if assistantRows != 2 {
		t.Fatalf("应有 2 条助手消息，got=%d", assistantRows)
	}
	if promptSum != 3000 {
		t.Fatalf("prompt_tokens 之和应为 3000（1000+2000），got=%d", promptSum)
	}
	if completionSum != 30 {
		t.Fatalf("completion_tokens 之和应为 30（10+20），got=%d", completionSum)
	}

	// UsageTotals 与逐行求和必须一致：界面「累计 token」直接读它。
	totals, err := st.UsageTotals(ctx, "s1")
	if err != nil {
		t.Fatalf("usage totals: %v", err)
	}
	if totals.PromptTokens != 3000 {
		t.Fatalf("UsageTotals.PromptTokens 应为 3000，got=%d", totals.PromptTokens)
	}
}

// TestTurnUsageTakePendingResets 直接钉住 takePending 的游标推进语义。
func TestTurnUsageTakePendingResets(t *testing.T) {
	usage := &turnUsage{}

	usage.collect(&schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 100, CompletionTokens: 5, PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 40}}})
	prompt, completion, cached := usage.takePending()
	if prompt != 100 || completion != 5 || cached != 40 {
		t.Fatalf("首次应取出 100/5/40，got=%d/%d/%d", prompt, completion, cached)
	}

	// 没有新用量时不应再吐一遍旧值，否则同一批 token 会被写两次。
	prompt, completion, cached = usage.takePending()
	if prompt != 0 || completion != 0 || cached != 0 {
		t.Fatalf("无新增时应取出 0/0/0，got=%d/%d/%d", prompt, completion, cached)
	}

	usage.collect(&schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 200, CompletionTokens: 7, PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 80}}})
	prompt, completion, cached = usage.takePending()
	if prompt != 200 || completion != 7 || cached != 80 {
		t.Fatalf("第二次应只取出新增的 200/7/80，got=%d/%d/%d", prompt, completion, cached)
	}
}

// logEntry 是测试用到的日志字段子集。
type logEntry struct {
	Kind             string `json:"kind"`
	SessionID        string `json:"sessionId"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	Estimated        int    `json:"estimated"`
	Threshold        int    `json:"threshold"`
	BaseTokens       int    `json:"baseTokens"`
}

// TestEmitUsageWritesRequestLog 守住真实用量会写进请求日志。
//
// 这是排查「为什么没压缩」的唯一运行时证据来源。
func TestEmitUsageWritesRequestLog(t *testing.T) {
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	service.logUsage("s1",
		turnUsage{prompt: 1234, completion: 56, context: 1234})

	entries := readRequestLog(t, service)
	var found bool
	for _, entry := range entries {
		if entry.Kind != "usage" || entry.SessionID != "s1" {
			continue
		}
		found = true
		if entry.PromptTokens != 1234 || entry.CompletionTokens != 56 {
			t.Fatalf("日志用量不符: %+v", entry)
		}
	}
	if !found {
		t.Fatalf("应写入一条 usage 日志，实际条目: %+v", entries)
	}
}

// readRequestLog 解析数据目录下的请求日志。
func readRequestLog(t *testing.T, service *Service) []logEntry {
	t.Helper()

	matches, err := filepath.Glob(filepath.Join(service.cfg.DataDir, "logs", "requests-*.log"))
	if err != nil {
		t.Fatalf("glob log: %v", err)
	}
	if len(matches) == 0 {
		t.Fatalf("数据目录 %s 下没有日志文件", service.cfg.DataDir)
	}

	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read log: %v", err)
	}

	var out []logEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry logEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("日志行不是合法 JSON: %v (%s)", err, line)
		}
		out = append(out, entry)
	}
	return out
}
