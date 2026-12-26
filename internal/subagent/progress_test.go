package subagent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"lathe/internal/events"
)

func TestProgressPromotionRollbackAndRemoval(t *testing.T) {
	var frames []events.Subagent
	var mu sync.Mutex
	p := newProgress(Request{SessionID: "s", OriginID: "u"}, Task{ID: "job", Status: StatusRunning}, func(frame events.Subagent) {
		mu.Lock()
		defer mu.Unlock()
		frames = append(frames, frame)
	})
	p.Append("前台内容", "思考", false)
	if _, visible := p.Snapshot(); visible || len(frames) != 0 {
		t.Fatal("foreground task surfaced before promotion")
	}
	p.Show()
	p.Append(strings.Repeat("文", maxTextRunes+10), "重试前", true)
	large, _ := p.Snapshot()
	if utf8.RuneCountInString(large.Content) != maxTextRunes || !strings.HasPrefix(large.Content, "（较早输出已截断）") {
		t.Fatal("output is not bounded or truncation not visible")
	}
	p.ResolvePreview(false)
	p.Append("正式内容", "", true)
	if got := p.ResolvePreview(true); got != len("正式内容") {
		t.Fatalf("preview bytes = %d", got)
	}
	p.finish(Task{Status: StatusFailed, Error: "请求失败", FinishedAt: 123})
	last, ok := p.Snapshot()
	if !ok || last.Status != StatusFailed || last.Content != "前台内容正式内容" || last.Reasoning != "思考" || last.Error != "请求失败" {
		t.Fatalf("failed run lost its valid prefix: %+v", last)
	}
	p.Remove()
	p.Append("late", "", true)
	if _, visible := p.Snapshot(); visible {
		t.Fatal("removed run reappeared")
	}
	mu.Lock()
	defer mu.Unlock()
	if frames[0].Content != "前台内容" || frames[0].OriginID != "u" || frames[0].SessionID != "s" {
		t.Fatalf("missing accumulated prefix: %+v", frames[0])
	}
	removed := frames[len(frames)-1]
	if !removed.Removed || removed.Revision <= last.Revision || removed.Content != "" || removed.Prompt != "" {
		t.Fatalf("invalid tombstone: %+v", removed)
	}
}

func TestProgressConcurrentToolSnapshots(t *testing.T) {
	p := newProgress(Request{SessionID: "s"}, Task{ID: "task", Status: StatusRunning}, func(events.Subagent) {})
	p.Show()
	p.Tool(events.Tool{Index: 0, CallID: "first", Status: events.ToolStatusRunning})
	first, _ := p.Snapshot()
	p.Tool(events.Tool{Index: 0, CallID: "first", Status: events.ToolStatusOK})
	if first.Tools[0].Status != events.ToolStatusRunning {
		t.Fatal("snapshot aliases mutable tools")
	}
	var group sync.WaitGroup
	for i := 1; i <= maxTools+5; i++ {
		group.Go(func() {
			tool := events.Tool{Index: i, CallID: fmt.Sprint(i), Status: events.ToolStatusRunning}
			p.Tool(tool)
			tool.Status = events.ToolStatusOK
			tool.Content = strings.Repeat("结果", 3000)
			p.Tool(tool)
		})
	}
	group.Wait()
	p.finish(Task{Status: StatusOK})
	snapshot, _ := p.Snapshot()
	if len(snapshot.Tools) != maxTools || snapshot.OmittedTools != 6 {
		t.Fatalf("unexpected tool window: %d omitted %d", len(snapshot.Tools), snapshot.OmittedTools)
	}
	for i, tool := range snapshot.Tools {
		if tool.Index != i+6 || tool.Status != events.ToolStatusOK || !strings.HasSuffix(tool.Content, "（已截断）") {
			t.Fatalf("invalid tool at %d: index=%d status=%s", i, tool.Index, tool.Status)
		}
	}
}

func TestProgressTrailingFrameAndStop(t *testing.T) {
	m := NewManager()
	frames := make(chan events.Subagent, 10)
	start := make(chan struct{})
	p, done := m.Start(t.Context(), Request{SessionID: "source", OriginID: "u"}, func(ctx context.Context, p *Progress) (string, error) {
		<-start
		p.Append("首", "", false)
		p.Append("尾", "", false)
		<-ctx.Done()
		return "", ctx.Err()
	}, func(frame events.Subagent) {
		// 回调可重入。不能在管理器或观测锁内发事件。
		for _, run := range m.Runs(frame.SessionID) {
			run.Snapshot()
		}
		frames <- frame
	})
	defer m.StopAll()
	p.Show()
	close(start)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case frame := <-frames:
			if frame.Content != "首尾" {
				continue
			}
			if err := m.Stop(p.ID()); err != nil {
				t.Fatal(err)
			}
			if (<-done).Status != StatusStopped {
				t.Fatal("task not stopped")
			}
			v, _ := p.Snapshot()
			if v.Status != StatusStopped || v.Content != "首尾" || len(m.Runs("other")) > 0 {
				t.Fatalf("stop or isolation failed: %+v", v)
			}
			return
		case <-deadline:
			t.Fatal("trailing output was not sent before completion")
		}
	}
}

func TestDeleteFinishedDebugRuns(t *testing.T) {
	m := NewManager()
	defer m.StopAll()
	var sent []events.Subagent
	publish := func(frame events.Subagent) {
		if frame.Removed {
			// 删除回调可重入，首个回调就应查不到整批任务。
			if len(m.Runs(frame.SessionID)) != 2 {
				t.Error("removal was not atomic")
			}
			sent = append(sent, frame)
		}
	}
	finish := func(session, agent string, result error) *Progress {
		t.Helper()
		p, done := m.Start(t.Context(), Request{SessionID: session, AgentID: agent, Prompt: "private"},
			func(_ context.Context, p *Progress) (string, error) {
				p.Append("answer", "reasoning", false)
				return "", result
			}, publish)
		<-done
		p.Show()
		return p
	}
	first := finish("s", "a", nil)
	otherAgent := finish("s", "b", nil)
	failed := finish("s", "a", errors.New("test error"))
	otherSession := finish("other", "a", nil)
	running, done := m.Start(t.Context(), Request{SessionID: "s", AgentID: "a"}, func(ctx context.Context, _ *Progress) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, publish)
	running.Show()
	for _, ids := range [][]string{nil, {first.ID(), first.ID()}, {first.ID(), "unknown"}, {first.ID(), otherAgent.ID()},
		{first.ID(), otherSession.ID()}, {first.ID(), running.ID()}} {
		if _, err := m.DeleteFinishedRuns("s", "a", ids); err == nil || len(sent) != 0 || len(m.List()) != 5 {
			t.Fatalf("invalid batch %v affected history: %v", ids, err)
		}
	}
	ids := []string{failed.ID(), first.ID()}
	removed, err := m.DeleteFinishedRuns("s", "a", ids)
	if err != nil || len(removed) != 2 || len(sent) != 2 {
		t.Fatalf("delete history: %+v, %v", removed, err)
	}
	for i, v := range removed {
		if v.ID != ids[i] || !v.Removed || v.SessionID != "s" || v.Revision != sent[i].Revision || v.ID != sent[i].ID ||
			v.Content != "" || v.Reasoning != "" || v.Prompt != "" || v.Error != "" {
			t.Fatalf("invalid deletion receipt: %+v", v)
		}
		if _, err := m.Snapshot(v.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("removed task still available: %v", err)
		}
	}
	if _, visible := first.Snapshot(); visible {
		t.Fatal("previously obtained progress still visible after deletion")
	}
	if left := m.List(); len(left) != 3 || left[0].ID != otherAgent.ID() || left[1].ID != otherSession.ID() || left[2].Status != StatusRunning {
		t.Fatalf("unselected tasks changed: %+v", left)
	}
	if _, err := m.DeleteFinishedRuns("s", "a", ids); !errors.Is(err, ErrNotFound) || len(sent) != 2 {
		t.Fatalf("duplicate deletion: %v", err)
	}
	if err := m.Stop(running.ID()); err != nil {
		t.Fatal(err)
	}
	<-done
}
