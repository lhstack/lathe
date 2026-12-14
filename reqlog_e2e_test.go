package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// TestRequestLogCapturesEstimateAndUsage 是请求日志的端到端验收。
//
// 走真实链路：App.CreateMockProvider → chat.Service.Send → 离线 Mock 模型 → 工具调用，
// 然后检查数据目录下的日志文件里同时有：
//   - estimate：压缩判断用的估算值与阈值（回答「为什么不压缩」）
//   - usage：供应商回报的真实用量（回答「真实占了多少」）
//   - run：回合边界（把上面两类归到同一轮）
//
// 这三类缺任何一类，界面卡住时都无法归因——那正是加日志的原因。
func TestRequestLogCapturesEstimateAndUsage(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	cfg := &config.Config{DataDir: dir, WorkDir: dir}
	app := NewApp(cfg, st)
	app.ctx = context.Background()
	// 用真实目录做工作区，让 read 工具能列出内容。
	service := chat.NewService(st, silentEmitter{}, cfg)
	app.AttachService(service)
	t.Cleanup(service.Close)

	// 「添加离线 Mock 供应商」：无需 API Key，同时登记全部内置模型。
	if _, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat); err != nil {
		t.Fatalf("create mock provider: %v", err)
	}

	session, err := service.CreateSession(context.Background(), "日志验证", dir)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// mock-echo 会调用 read 工具，因此产生一次 ReAct 循环（多次模型调用）。
	if err := service.Send(context.Background(), session.ID, "请读一下当前目录", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}

	waitForRunToFinish(t, service, session.ID)

	entries := readRequestLogEntries(t, dir)
	if len(entries) == 0 {
		t.Fatal("没有产生任何请求日志")
	}
	// 把真实日志打出来，便于人工核对字段含义（日志就是给人看的）。
	for _, entry := range entries {
		t.Logf("log: kind=%-9s session=%.8s est=%d thr=%d base=%d est'=%s trig=%v prompt=%d",
			entry.Kind, entry.SessionID, entry.Estimated, entry.Threshold,
			entry.BaseTokens, entry.Estimator, boolOrNil(entry.Triggered), entry.PromptTokens)
	}

	kinds := make(map[string]int)
	for _, entry := range entries {
		kinds[entry.Kind]++
	}
	for _, want := range []string{"estimate", "usage", "run"} {
		if kinds[want] == 0 {
			t.Fatalf("日志缺少 %s 条目，实际统计=%v；完整内容=%+v", want, kinds, entries)
		}
	}

	// 估算条目必须带阈值与基准说明，否则看到数字也无法解释它代表什么。
	for _, entry := range entries {
		if entry.Kind != "estimate" {
			continue
		}
		if entry.Threshold <= 0 {
			t.Fatalf("estimate 条目必须带阈值: %+v", entry)
		}
		if entry.Estimator == "" {
			t.Fatalf("estimate 条目必须说明估算口径: %+v", entry)
		}
		if entry.Triggered == nil {
			t.Fatalf("estimate 条目必须给出是否触发压缩: %+v", entry)
		}
	}

	// 真实用量条目必须非零：Mock 会回报 usage，0 说明采集链路断了。
	var sawUsage bool
	for _, entry := range entries {
		if entry.Kind == "usage" && entry.PromptTokens > 0 {
			sawUsage = true
		}
	}
	if !sawUsage {
		t.Fatalf("usage 条目没有记录到真实 prompt token: %+v", entries)
	}
}

// waitForRunToFinish 等待回合结束。
func waitForRunToFinish(t *testing.T, service *chat.Service, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if !service.IsRunning(sessionID) {
			// 日志写入在收尾阶段，给它一点时间落盘。
			time.Sleep(300 * time.Millisecond)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("回合在 60 秒内没有结束")
}

// silentEmitter 是一个什么都不做的 Emitter。
//
// 本用例只验证日志落盘，不验证事件推送：真实的 App.Emit 会调 Wails runtime，
// 而它要求生命周期上下文，单测里拿不到。
type silentEmitter struct{}

func (silentEmitter) Emit(string, any) {}

// boolOrNil 把可能为 nil 的布尔值转成可读文本。
func boolOrNil(v *bool) string {
	if v == nil {
		return "nil"
	}
	if *v {
		return "true"
	}
	return "false"
}

// logEntry 是验收用到的最小日志字段集。
type logEntry struct {
	Kind         string `json:"kind"`
	SessionID    string `json:"sessionId"`
	Estimated    int    `json:"estimated"`
	Threshold    int    `json:"threshold"`
	BaseTokens   int    `json:"baseTokens"`
	Estimator    string `json:"estimator"`
	Triggered    *bool  `json:"triggered"`
	PromptTokens int64  `json:"promptTokens"`
}

// readRequestLogEntries 解析数据目录下的请求日志。
func readRequestLogEntries(t *testing.T, dir string) []logEntry {
	t.Helper()

	matches, err := filepath.Glob(filepath.Join(dir, "logs", "requests-*.log"))
	if err != nil {
		t.Fatalf("glob log: %v", err)
	}
	if len(matches) == 0 {
		return nil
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
