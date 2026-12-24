package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

// 一次 Send：写入 → 压缩 → 写入 → 压缩 → 未授权工具被拒 → 正常结束。
// 模拟网关检查实际模型输入；工具、审批和数据库均走生产入口。
func TestMidTurnSummaryResumesTwice(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	s.approver = newApprovalRequester(bus, db)
	const resume = "【当前回合恢复指令】"
	const stepOne = "进行中：已完成步骤1，继续下一项"
	fullBody := stepOne + strings.Repeat("界", 8192-utf8.RuneCountInString(stepOne))
	var chats, summaries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
			t.Errorf("invalid request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var instructions int
		for _, msg := range req.Messages {
			instructions += strings.Count(msg.Content, resume)
		}
		last := req.Messages[len(req.Messages)-1]
		if !req.Stream {
			n := summaries.Add(1)
			if n > 2 || chats.Load() != n || instructions != 0 || len(req.Messages) < 3 || !strings.Contains(last.Content, "执行状态") {
				t.Errorf("unexpected summary %d after chat %d, resume count=%d", n, chats.Load(), instructions)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			result := req.Messages[len(req.Messages)-2]
			if result.Role != "tool" || result.ToolCallID != fmt.Sprintf("step-%d", n) {
				t.Errorf("summary %d missing latest tool result", n)
			}
			body := fullBody
			if n == 2 {
				body = "进行中：已完成步骤2，继续下一项"
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, body)
			return
		}
		n := chats.Add(1)
		if n == 2 && !strings.Contains(last.Content, fullBody+"\n\n完整对话记录：") {
			t.Error("8192-rune handoff truncated or transcript reference dropped before resume")
		}
		if n == 2 || n == 3 {
			if instructions != 1 || last.Role != "user" || !strings.Contains(last.Content, fmt.Sprintf("已完成步骤%d", n-1)) || !strings.Contains(last.Content, resume) {
				t.Errorf("chat %d missing current handoff or repeated resume, count=%d", n, instructions)
			}
		} else if instructions != 0 {
			t.Errorf("resume leaked into ordinary request %d", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1, 2, 3:
			name, args, used := "write", fmt.Sprintf(`{"path":"step-%d.txt","content":"ok-%d"}`, n, n), 95000
			if n == 3 {
				name, args, used = "bash", `{"command":"echo approval-required"}`, 500
			}
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"step-%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":%d,"completion_tokens":10,"total_tokens":%d}}`+"\n\n", n, name, args, used-10, used)
		case 4:
			if last.Role != "tool" || last.ToolCallID != "step-3" || !strings.Contains(last.Content, "拒绝") {
				t.Error("denied tool result not returned to the model")
			}
			io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"写入已完成，未执行命令"},"finish_reason":"stop"}]}`+"\n\n")
		default:
			t.Errorf("unexpected extra main request %d", n)
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	settings.WorkDir, settings.ContextTokens, settings.RetryMax = dir, 100000, 0
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	session, err := s.CreateSession(ctx, "压缩续跑", dir)
	if err != nil {
		t.Fatal(err)
	}
	id := session.ID
	if err := s.SetSessionModel(ctx, id, "p1", modelID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionApproval(ctx, id, config.ApprovalSuggest); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionCompactionSync(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, db, id, "old-u", "user", "前情")
	appendMessage(t, db, id, "old-a", "assistant", "上轮已完成")
	s.approver.alwaysAllow[allowKey(id, "write")] = struct{}{}
	if err := s.Send(ctx, id, "分两步写入并验证", "", nil); err != nil {
		t.Fatal(err)
	}
	approval := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
	if err := s.ResolveApproval(ctx, approval.RequestID, false, false, "拒绝执行命令"); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	if approval.ToolName != "bash" || chats.Load() != 4 || summaries.Load() != 2 {
		t.Fatalf("approval=%s chat=%d compact=%d", approval.ToolName, chats.Load(), summaries.Load())
	}
	for _, name := range []string{events.NameAgentUser, events.NameAgentDone, events.NameAgentApproval} {
		var count int
		for _, emitted := range bus.names() {
			if emitted == name {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s emitted %d times", name, count)
		}
	}
	for i := 1; i <= 2; i++ {
		content, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("step-%d.txt", i)))
		if err != nil || string(content) != fmt.Sprintf("ok-%d", i) {
			t.Fatalf("step %d: %v, %q", i, err, content)
		}
	}
	doc, err := db.LoadSummary(ctx, id)
	if err != nil || doc.SummarizedUntil != 2 || doc.CoveredUntil() != 7 || !strings.Contains(doc.Summary, "已完成步骤2") || strings.Contains(doc.Summary, resume) {
		t.Fatalf("bad saved handoff: %v", err)
	}
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 10 || rows[2].Role != "user" || rows[9].Content != "写入已完成，未执行命令" {
		t.Fatalf("unexpected message history: rows=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		if strings.Contains(row.Content, resume) {
			t.Fatal("runtime instruction persisted as dialogue")
		}
	}
	history, err := s.loadHistory(ctx, id)
	if err != nil || len(history) != 4 || history[0].Role != "user" || history[0].Content != doc.Summary ||
		history[1].Role != "assistant" || len(history[1].ToolCalls) != 1 || history[1].ToolCalls[0].ID != "step-3" ||
		history[2].Role != "tool" || history[2].ToolCallID != "step-3" || history[3].Content != rows[9].Content {
		t.Fatalf("replayed covered steps or lost the later tool batch: len=%d err=%v", len(history), err)
	}
	branch, err := s.BranchSession(ctx, id, rows[9].Seq)
	if err != nil {
		t.Fatal(err)
	}
	branchHistory, err := s.loadHistory(ctx, branch.ID)
	want := strings.Replace(doc.Summary, s.transcriptPath(id), s.transcriptPath(branch.ID), 1)
	if err != nil || len(branchHistory) != len(history) || want == doc.Summary || branchHistory[0].Content != want {
		t.Fatalf("branch lost its handoff or still points at the source transcript: len=%d err=%v", len(branchHistory), err)
	}
	t.Logf("main=%d, compactions=%d, approvals=1, new user turns=1, final replies=1", chats.Load(), summaries.Load())
}

func TestHandoffCharacterBudget(t *testing.T) {
	for _, sync := range []bool{false, true} {
		for _, truncated := range []bool{false, true} {
			t.Run(fmt.Sprintf("sync=%t/truncated=%t", sync, truncated), func(t *testing.T) {
				ctx := t.Context()
				s, db, _, modelID := newTestService(t)
				id := newSession(t, db, modelID).ID
				complete := "完整交接" + strings.Repeat("界", 8192) + "末尾✅"
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Messages []struct{ Content string } `json:"messages"`
						Stream   bool                       `json:"stream"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) < 3 || body.Stream == sync {
						t.Errorf("bad request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					n := requests.Add(1)
					instruction := body.Messages[len(body.Messages)-1].Content
					targets := [...]string{"8192 个字符", "4096 个字符"}
					if strings.Contains(instruction, "<analysis>") || n > int32(len(targets)) || !strings.Contains(instruction, targets[n-1]) {
						t.Errorf("unexpected summary instruction on request %d", n)
					}
					if !strings.Contains(instruction, "执行状态") || !strings.Contains(instruction, "第一个可执行的具体步骤") || !strings.Contains(instruction, "授权") {
						t.Errorf("lost handoff requirements on attempt %d", n)
					}
					text, finish := complete, "stop"
					if truncated && n == 1 {
						text, finish = "残缺片段", "length"
					}
					if sync {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":%q}]}`, text, finish)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					for _, part := range []string{text[:3], text[3:]} {
						fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"content":%q}}]}`+"\n\n", part)
					}
					fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":%q}]}`+"\n\ndata: [DONE]\n\n", finish)
				}))
				defer server.Close()
				if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL}); err != nil {
					t.Fatal(err)
				}
				if err := s.SetSessionCompactionSync(ctx, id, sync); err != nil {
					t.Fatal(err)
				}
				cfg, err := s.Settings(ctx)
				if err != nil {
					t.Fatal(err)
				}
				cfg.RetryMax, cfg.RetryDelayMs, cfg.WorkDir = 1, 1, t.TempDir()
				if err := s.SaveSettings(ctx, cfg); err != nil {
					t.Fatal(err)
				}
				appendMessage(t, db, id, "u1", "user", "前情")
				appendMessage(t, db, id, "a1", "assistant", "完成")
				if _, err := db.MarkSummarized(ctx, id, "旧摘要"); err != nil {
					t.Fatal(err)
				}
				appendMessage(t, db, id, "u2", "user", "继续")
				appendMessage(t, db, id, "a2", "assistant", "新进展")
				_, compactErr := s.Compact(ctx, id)
				state, err := db.LoadSummary(ctx, id)
				want := int32(1)
				if truncated {
					want++
				}
				if err != nil || compactErr != nil || requests.Load() != want {
					t.Fatalf("requests=%d, want=%d, load=%v, compact=%v", requests.Load(), want, err, compactErr)
				}
				if state.SummarizedUntil != 4 || !strings.Contains(state.Summary, complete+"\n\n完整对话记录：") || strings.Contains(state.Summary, "残缺片段") || strings.Contains(state.Summary, "当前回合恢复指令") {
					t.Fatal("expected the complete long handoff without partial output or a resume instruction")
				}
			})
		}
	}
}
