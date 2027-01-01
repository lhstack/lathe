package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/shell"
	"lathe/internal/store"
)

func TestScheduleCalendarAndPreview(t *testing.T) {
	instant := func(v string) int64 {
		ts, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t.Fatal(err)
		}
		return ts.UnixMilli()
	}
	now := instant("2028-02-28T12:00:00Z")
	for _, tc := range []struct {
		rule  Trigger
		first string
	}{
		{Trigger{Kind: "daily", Timezone: "Asia/Shanghai", Time: "09:30"}, "2028-02-29T01:30:00Z"},
		{Trigger{Kind: "weekly", Timezone: "UTC", Time: "09:30", Days: []int{1, 3}}, "2028-03-01T09:30:00Z"},
		{Trigger{Kind: "monthly", Timezone: "UTC", Time: "09:30", Days: []int{31}}, "2028-03-31T09:30:00Z"},
		{Trigger{Kind: "cron", Timezone: "UTC", Cron: "*/15 0-23 29 2 *"}, "2028-02-29T00:00:00Z"},
		{Trigger{Kind: "interval", Seconds: 60, StartAt: now - 5000}, "2028-02-28T12:00:55Z"},
	} {
		list, err := Preview(tc.rule, now)
		if err != nil || len(list) != 5 || list[0] != instant(tc.first) {
			t.Fatalf("%+v: %v %v", tc, list, err)
		}
		for i := 1; i < len(list); i++ {
			if list[i] <= list[i-1] {
				t.Fatal("non-increasing preview")
			}
		}
	}
	once, err := Preview(Trigger{Kind: "once", At: now + 1}, now)
	if err != nil || len(once) != 1 {
		t.Fatal(once, err)
	}
	bounded, err := Preview(Trigger{Kind: "interval", Seconds: 60, StartAt: now + 1, EndAt: now + 61000}, now)
	if err != nil || len(bounded) != 2 {
		t.Fatal(bounded, err)
	}
	dst, err := Next(Trigger{Kind: "daily", Timezone: "America/New_York", Time: "02:30"}, instant("2026-03-08T05:00:00Z"))
	if err != nil || dst != instant("2026-03-09T06:30:00Z") {
		t.Fatal("nonexistent wall time", dst, err)
	}
	for _, invalid := range []Trigger{{Kind: "cron", Cron: "* * * *"}, {Kind: "cron", Cron: "*/0 * * * *"}, {Kind: "cron", Cron: "0 0 31 2 *"}, {Kind: "interval", Seconds: 0}, {Kind: "weekly", Time: "09:00"}, {Kind: "once", At: now + 1, Timezone: "Invalid/Zone"}} {
		if _, err := Next(invalid, now); err == nil {
			t.Fatalf("accepted %+v", invalid)
		}
	}
}

type mockRuntime struct {
	requests, posts atomic.Int32
	reject          atomic.Bool
	deliveryStarted chan struct{}
	resumeDelivery  chan struct{}
}

func (*mockRuntime) ValidateSchedule(context.Context, store.ScheduledTask) error { return nil }
func (m *mockRuntime) ExecuteScheduleLLM(_ context.Context, t store.ScheduledTask, _ string) (store.ScheduleOutput, error) {
	m.requests.Add(1)
	return store.ScheduleOutput{Text: t.Config.Requirement}, nil
}
func (m *mockRuntime) DeliverSchedule(_ context.Context, _ store.ScheduledTask, d store.ScheduleDelivery) (string, error) {
	m.posts.Add(1)
	if m.deliveryStarted != nil {
		close(m.deliveryStarted)
		<-m.resumeDelivery
	}
	if m.reject.Load() && d.Target == "two" {
		return "failed", errors.New("rejected")
	}
	return "started", nil
}
func testEngine(t *testing.T) (*Engine, *mockRuntime) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtime := &mockRuntime{}
	engine := Start(t.Context(), db, runtime)
	t.Cleanup(func() {
		engine.Close()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return engine, runtime
}
func waitRun(t *testing.T, e *Engine, id string) store.ScheduleRun {
	t.Helper()
	until := time.Now().Add(8 * time.Second)
	for {
		r, err := e.db.ScheduleRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Run.Status != "running" && r.Run.Pending == 0 {
			return r
		}
		if time.Now().After(until) {
			t.Fatalf("still pending: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func testTask() store.ScheduledTask {
	return store.ScheduledTask{Name: "report", Type: "llm", Config: store.ScheduleDefinition{Trigger: Trigger{Kind: "interval", Seconds: 60}, TimeoutSeconds: 5, ModelID: "m", ProviderID: "p", Requirement: "hello {{task_name}}", Condition: "success", Template: "shared {{result}}", Targets: []store.ScheduleTarget{{ID: "one"}, {ID: "two", Template: "custom {{result}}"}}}}
}

func TestScheduleFanoutRedeliveryAndTestIsolation(t *testing.T) {
	ctx := t.Context()
	e, rt := testEngine(t)
	rt.reject.Store(true)
	draft := testTask()
	task, err := e.Save(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.Run(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := waitRun(t, e, id)
	if r.Run.Status != "succeeded" || r.Run.Failed != 1 || r.Run.Deliveries != 2 || r.Deliveries[0].Content != "shared hello report" || r.Deliveries[1].Content != "custom hello report" || rt.requests.Load() != 1 || rt.posts.Load() != 2 {
		t.Fatalf("fanout: %+v", r)
	}
	rt.reject.Store(false)
	if err = e.Redeliver(ctx, id, r.Deliveries[1].ID); err != nil {
		t.Fatal(err)
	}
	if err = e.Redeliver(ctx, id, r.Deliveries[1].ID); err == nil {
		t.Fatal("replayed successful input")
	}
	if rr := waitRun(t, e, id); rr.Run.Failed != 0 || rt.requests.Load() != 1 || rt.posts.Load() != 3 {
		t.Fatalf("redelivery: %+v", rr)
	}
	id, err = e.Test(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if rr := waitRun(t, e, id); rr.Run.Source != "test" || rr.Run.Deliveries != 0 || rt.posts.Load() != 3 {
		t.Fatal(rr)
	}
	page, err := e.db.ListScheduleRuns(ctx, "", 1, 10)
	if err != nil || page.Total != 1 || page.Items[0].ID != id {
		t.Fatal(page, err)
	}
	task.Config.Condition = "changed"
	task, err = e.Save(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	id, err = e.Run(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rr := waitRun(t, e, id); rr.Run.Deliveries != 0 {
		t.Fatal("unchanged result delivered")
	}
	if _, err := render(strings.Repeat("{{result}}", 100), map[string]string{"result": strings.Repeat("A", outputLimit)}); err == nil {
		t.Fatal("unbounded template expansion")
	}
}

func TestScheduleStopEndsAtExecutionBoundary(t *testing.T) {
	ctx := t.Context()
	e, rt := testEngine(t)
	rt.deliveryStarted, rt.resumeDelivery = make(chan struct{}), make(chan struct{})
	defer close(rt.resumeDelivery)
	draft := testTask()
	draft.Config.Targets = draft.Config.Targets[:1]
	task, err := e.Save(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	stale := task
	task, err = e.Save(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Test(ctx, stale); !errors.Is(err, store.ErrScheduleChanged) {
		t.Fatalf("stale test accepted: %v", err)
	}
	id, err := e.Run(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-rt.deliveryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not start")
	}
	if err := e.Stop(id); err == nil {
		t.Fatal("a pending delivery kept a finished execution stoppable")
	}
	r, err := e.db.ScheduleRun(ctx, id)
	if err != nil || r.Run.Status != "succeeded" || r.Run.Pending != 1 || rt.requests.Load() != 1 {
		t.Fatalf("execution and delivery conflated: %+v %v", r, err)
	}
}

func TestScheduleInputInitializationFailure(t *testing.T) {
	ctx := t.Context()
	e, rt := testEngine(t)
	// Simulate a previously saved zone no longer available at run time.
	task := testTask()
	task.Config.Trigger.Timezone = "Missing/Zone"
	task.Config.Condition, task.Config.Template = "failure", "{{error}}"
	task.Config.Targets[1].Template = "{{datetime}}"
	task, err := e.db.SaveSchedule(ctx, task, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.Run(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := waitRun(t, e, id)
	if r.Run.Status != "failed" || r.Error == "" || rt.requests.Load() != 0 || rt.posts.Load() != 1 || len(r.Deliveries) != 2 || r.Deliveries[0].Content != r.Error || r.Deliveries[1].Status != "failed" || !strings.Contains(r.Deliveries[1].Error, "datetime") {
		t.Fatalf("unexpected failure delivery: %+v", r)
	}
}

func TestScheduleTimerAndMissedTick(t *testing.T) {
	ctx := t.Context()
	e, rt := testEngine(t)
	task := testTask()
	task.Enabled = true
	task.Config.Condition = "never"
	task.Config.Targets = nil
	task.Config.Trigger = Trigger{Kind: "once", At: time.Now().Add(200 * time.Millisecond).UnixMilli()}
	saved, err := e.Save(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(6 * time.Second)
	for {
		page, err := e.db.ListScheduleRuns(ctx, saved.ID, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		if page.Total > 0 {
			r := waitRun(t, e, page.Items[0].ID)
			if r.Run.Source != "timer" || r.Run.Status != "succeeded" {
				t.Fatal(r)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("timer did not run without UI")
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Advance the synthetic clock without racing the live timer in this test.
	now := time.Now().Add(time.Hour).UnixMilli()
	for _, catchUp := range []bool{false, true} {
		task.Config.Trigger = Trigger{Kind: "interval", Seconds: 30, CatchUp: catchUp}
		task.NextAt = now - 90000
		saved, err = e.db.SaveSchedule(ctx, task, now)
		if err != nil {
			t.Fatal(err)
		}
		id, err := e.begin(saved, "timer", now)
		if err != nil {
			t.Fatal(err)
		}
		r := waitRun(t, e, id)
		if (r.Run.Status == "skipped") == catchUp {
			t.Fatal(r)
		}
		got, err := e.db.Schedule(ctx, saved.ID)
		if err != nil || got.NextAt != now+30000 {
			t.Fatal(got, err)
		}
	}
	if rt.requests.Load() != 2 {
		t.Fatal("unexpected replay", rt.requests.Load())
	}
}

func TestScheduleScriptsStreamsTimeoutAndStop(t *testing.T) {
	if _, err := interpreterPath(shell.IDSh); err != nil {
		t.Skip(err)
	}
	e, _ := testEngine(t)
	ctx := t.Context()
	task := store.ScheduledTask{Name: "sample", Type: "script", Config: store.ScheduleDefinition{WorkDir: t.TempDir(), Interpreter: shell.IDSh, TimeoutSeconds: 4, Script: "printf '%s:%s' \"$DEMO\" \"$LATHE_TASK_NAME\"\nprintf warning >&2\nexit 7", Env: map[string]string{"DEMO": "hello"}}}
	id, err := e.Test(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	r := waitRun(t, e, id)
	if r.Run.Status != "failed" || r.Output.Text != "hello:sample" || r.Output.Stderr != "warning" || r.Output.ExitCode == nil || *r.Output.ExitCode != 7 || r.Snapshot.Config.Env != nil {
		t.Fatal(r)
	}
	task.Config.Script = "printf 'working'; sleep 30"
	task.Config.TimeoutSeconds = 1
	id, err = e.Test(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	r = waitRun(t, e, id)
	if r.Run.Status != "timeout" || r.Output.Text != "working" {
		t.Fatal(r)
	}
	id, err = e.Test(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Stop(id); err != nil {
		t.Fatal(err)
	}
	if r = waitRun(t, e, id); r.Run.Status != "cancelled" {
		t.Fatal(r)
	}
	var buf boundedBuffer
	if n, err := buf.Write([]byte(strings.Repeat("a", outputLimit+20))); n != outputLimit+20 || err != nil {
		t.Fatal(n, err)
	}
	if content, cut := buf.snapshot(); !cut || len(content) != outputLimit {
		t.Fatal("unbounded output")
	}
}

func TestScheduleBashConsentAndLegacySelection(t *testing.T) {
	ctx := t.Context()
	e, _ := testEngine(t)
	task := testTask()
	task.Config.Agent, task.Config.MaxIterations = true, 4
	for _, name := range []string{"bash", "read", "glob", "grep"} {
		task.Config.Tools = []string{name}
		if _, err := e.Save(ctx, task); err == nil {
			t.Fatal("accepted unconfirmed or legacy tool", name)
		}
	}
	task.Config.Tools = []string{"bash"}
	task.Config.BashAuthorized = true
	saved, err := e.Save(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	page, err := e.db.ListSchedules(ctx, "", "", 1, 10)
	if err != nil || len(page.Items) != 1 || !page.Items[0].BashAuthorized {
		t.Fatal(page, err)
	}
	saved.Config.Tools = nil
	if _, err := e.Test(ctx, saved); err == nil {
		t.Fatal("stale consent without bash")
	}
	task.Config.WorkDir = t.TempDir()
	task.Config.Tools, task.Config.BashAuthorized = []string{"read"}, false
	legacy, err := e.db.SaveSchedule(ctx, task, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	legacy, err = e.Save(ctx, legacy)
	if err != nil || legacy.Config.BashAuthorized || len(legacy.Config.Tools) != 1 || legacy.Config.Tools[0] != "read" {
		t.Fatal(legacy, err)
	}
	legacy.Config.Tools = []string{"grep"}
	if _, err := e.Save(ctx, legacy); err == nil {
		t.Fatal("expanded legacy grant")
	}
}
