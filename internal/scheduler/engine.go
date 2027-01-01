package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"lathe/internal/store"
)

// Runtime is implemented by chat, so neither store nor the timer knows Eino,
// assistant state, or how a destination handles in-flight user input.
type Runtime interface {
	ValidateSchedule(context.Context, store.ScheduledTask) error
	ExecuteScheduleLLM(context.Context, store.ScheduledTask, string) (store.ScheduleOutput, error)
	DeliverSchedule(context.Context, store.ScheduledTask, store.ScheduleDelivery) (string, error)
}

type Engine struct {
	db      *store.Store
	runtime Runtime
	owner   string
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	active  map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func Start(parent context.Context, db *store.Store, rt Runtime) *Engine {
	ctx, cancel := context.WithCancel(parent)
	e := &Engine{ctx: ctx, cancel: cancel, db: db, runtime: rt, owner: uuid.NewString(), active: make(map[string]context.CancelFunc)}
	e.wg.Add(1)
	go e.loop()
	return e
}

func (e *Engine) Close() {
	e.mu.Lock()
	e.cancel()
	e.mu.Unlock()
	e.wg.Wait()
}

func (e *Engine) loop() {
	defer e.wg.Done()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var renewed time.Time
	for {
		now := time.Now()
		if renewed.IsZero() || now.Sub(renewed) > 30*time.Second {
			if err := e.db.RenewScheduleRuns(e.ctx, e.owner, now.UnixMilli()); err != nil {
				e.report("恢复执行记录", err)
			} else {
				renewed = now
			}
		}
		due, err := e.db.DueSchedules(e.ctx, now.UnixMilli())
		if err != nil {
			e.report("读取到期任务", err)
		}
		for _, task := range due {
			if _, err := e.begin(task, "timer", now.UnixMilli()); err != nil && !errors.Is(err, store.ErrScheduleChanged) {
				e.report("启动任务 "+task.ID, err)
			}
		}
		select {
		case <-e.ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (e *Engine) report(step string, err error) {
	if !errors.Is(err, context.Canceled) {
		log.Printf("scheduler: %s: %v", step, err)
	}
}

func (e *Engine) Save(ctx context.Context, t store.ScheduledTask) (store.ScheduledTask, error) {
	t.Name = strings.TrimSpace(t.Name)
	now := time.Now().UnixMilli()
	if err := e.validate(ctx, t); err != nil {
		return t, err
	}
	next, err := Next(t.Config.Trigger, now)
	if err != nil {
		return t, err
	}
	t.NextAt = 0
	if t.Enabled {
		if next == 0 {
			return t, errors.New("没有未来的执行时间，请修改调度规则")
		}
		t.NextAt = next
	}
	return e.db.SaveSchedule(ctx, t, now)
}

func (e *Engine) Enable(ctx context.Context, id string, revision int64, enabled bool) (store.ScheduledTask, error) {
	t, err := e.db.Schedule(ctx, id)
	if err != nil {
		return t, err
	}
	if t.Revision != revision {
		return t, store.ErrScheduleChanged
	}
	t.Enabled = enabled
	if !enabled {
		t.NextAt = 0
		return e.db.SaveSchedule(ctx, t, time.Now().UnixMilli())
	}
	return e.Save(ctx, t)
}

func (e *Engine) Run(ctx context.Context, id string) (string, error) {
	t, err := e.db.Schedule(ctx, id)
	if err != nil {
		return "", err
	}
	return e.begin(t, "manual", time.Now().UnixMilli())
}

func (e *Engine) Test(ctx context.Context, t store.ScheduledTask) (string, error) {
	// A preview has its own ID and never grants a new destination access.
	t.Config.Condition = "never"
	t.Config.Targets = nil
	t.Enabled = false
	if t.ID == "" {
		t.ID = "preview-" + uuid.NewString()
	} else if current, err := e.db.Schedule(ctx, t.ID); err != nil {
		return "", err
	} else if current.Revision != t.Revision {
		return "", store.ErrScheduleChanged
	}
	if err := e.validate(ctx, t); err != nil {
		return "", err
	}
	return e.begin(t, "test", time.Now().UnixMilli())
}

func (e *Engine) Stop(runID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	cancel := e.active[runID]
	if cancel == nil {
		return errors.New("执行已结束或不属于本实例，请刷新日志")
	}
	cancel()
	return nil
}

var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)

func (e *Engine) validate(ctx context.Context, t store.ScheduledTask) error {
	c := t.Config
	if len(c.Tools) > 128 || len(c.Env) > 128 || len(c.Description) > 8192 || len(c.Trigger.Timezone) > 128 {
		return errors.New("任务配置过长")
	}
	if strings.TrimSpace(t.Name) == "" || utf8.RuneCountInString(t.Name) > 100 || strings.ContainsAny(t.Name, "\x00\r\n") {
		return errors.New("请输入 1 至 100 字的任务名称")
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 21600 {
		return errors.New("执行超时必须在 1 至 21600 秒之间")
	}
	if t.Type == "script" || c.WorkDir != "" {
		info, err := os.Stat(c.WorkDir)
		if err != nil || !filepath.IsAbs(c.WorkDir) || !info.IsDir() {
			return errors.New("请选择可访问的绝对工作目录")
		}
	}
	if c.BashAuthorized != slices.Contains(c.Tools, "bash") || c.BashAuthorized && (t.Type != "llm" || !c.Agent) {
		return errors.New("请明确选择 bash 并确认本任务的无人值守命令授权")
	}
	switch t.Type {
	case "script":
		if strings.TrimSpace(c.Script) == "" || strings.ContainsRune(c.Script, 0) || len(c.Script) > 1<<20 {
			return errors.New("请输入有效脚本，最大 1 MiB")
		}
		if _, err := interpreterPath(c.Interpreter); err != nil {
			return err
		}
		var envBytes int
		for k, v := range c.Env {
			envBytes += len(k) + len(v) + 2
			if envBytes > 64<<10 {
				return errors.New("环境变量超过 64 KiB")
			}
			if !envName.MatchString(k) || strings.HasPrefix(strings.ToUpper(k), "LATHE_") || strings.ContainsRune(v, 0) {
				return errors.New("环境变量名称或内容无效，LATHE_ 为保留前缀")
			}
		}
	case "llm":
		if c.ModelID == "" || c.ProviderID == "" || strings.TrimSpace(c.Requirement) == "" {
			return errors.New("请选择模型并填写执行需求")
		}
		if c.Agent && (c.MaxIterations < 1 || c.MaxIterations > 100) {
			return errors.New("Agent 轮数必须在 1 至 100 之间")
		}
		if !c.Agent && (len(c.Tools) > 0 || c.WebSearch) {
			return errors.New("纯模型模式不能注册工具")
		}
		if err := e.validateLegacyTools(ctx, t); err != nil {
			return err
		}
	default:
		return errors.New("未知任务类型")
	}
	switch c.Condition {
	case "never":
		if len(c.Targets) != 0 {
			return errors.New("仅记录时不能指定投递目标")
		}
	case "success", "always", "failure", "nonempty", "changed":
		if len(c.Targets) == 0 || len(c.Targets) > 20 {
			return errors.New("请选择 1 至 20 个投递目标")
		}
	default:
		return errors.New("请选择投递条件")
	}
	seen := map[string]bool{}
	for _, target := range c.Targets {
		if target.ID == "" || seen[target.ID] {
			return errors.New("投递目标缺失或重复")
		}
		seen[target.ID] = true
		if target.ID == "control" && c.ControlModelID == "" {
			return errors.New("请选择主控空闲时使用的模型")
		}
		if len(target.Template) > 32000 {
			return errors.New("目标投递模板过长")
		}
	}
	if len(c.Template) > 32000 || len(c.Instruction)+len(c.Requirement) > 256<<10 {
		return errors.New("输入或模板过长")
	}
	if err := validateTemplates(t); err != nil {
		return err
	}
	return e.runtime.ValidateSchedule(ctx, t)
}

// Only a previously saved read-only selection may be retained. A new task or
// a copy may not request these tools through a crafted editor payload.
func (e *Engine) validateLegacyTools(ctx context.Context, t store.ScheduledTask) error {
	var saved store.ScheduledTask
	for _, name := range t.Config.Tools {
		if name != "read" && name != "glob" && name != "grep" {
			continue
		}
		if saved.ID == "" && t.ID != "" {
			var err error
			saved, err = e.db.Schedule(ctx, t.ID)
			if err != nil {
				return err
			}
		}
		if !slices.Contains(saved.Config.Tools, name) || saved.Config.WorkDir != t.Config.WorkDir || t.Config.WorkDir == "" {
			return errors.New("旧版只读工具仅可在原任务的原目录中保留，请移除后重试")
		}
	}
	return nil
}

func (e *Engine) begin(t store.ScheduledTask, source string, now int64) (string, error) {
	var next int64
	var skip string
	if source == "timer" {
		trigger := t.Config.Trigger
		after := now
		if trigger.Kind == "interval" && trigger.Seconds > 0 {
			step := int64(trigger.Seconds) * 1000
			after = t.NextAt + (now-t.NextAt)/step*step
		}
		var err error
		next, err = Next(trigger, after)
		if err != nil {
			return "", err
		}
		if trigger.EndAt > 0 && now > trigger.EndAt || !trigger.CatchUp && now-t.NextAt >= 60000 {
			skip = "错过执行时间"
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ctx.Err(); err != nil {
		return "", err
	}
	r, err := e.db.ClaimSchedule(e.ctx, t, source, e.owner, now, next, skip)
	if err != nil {
		return "", err
	}
	if r.Run.Status == "skipped" {
		return r.Run.ID, nil
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.active[r.Run.ID] = cancel
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		if err := e.execute(ctx, t, r); err != nil {
			e.report("执行记录 "+r.Run.ID, err)
		}
	}()
	return r.Run.ID, nil
}

func (e *Engine) execute(parent context.Context, t store.ScheduledTask, r store.ScheduleRun) error {
	ctx, cancel := context.WithTimeout(parent, time.Duration(t.Config.TimeoutSeconds)*time.Second)
	defer cancel()
	prev, hasPrev, err := e.db.LastScheduleOutput(ctx, t.ID)
	var vars map[string]string
	if err == nil {
		vars, err = inputVariables(t, r.Run, prev)
	}
	if err == nil {
		r.Output, err = e.perform(ctx, t, r.Run, vars)
	}
	// Stop shares this boundary: after execution completes the result is fixed.
	// An outstanding destination receipt must not make a finished run stoppable.
	e.mu.Lock()
	delete(e.active, r.Run.ID)
	e.mu.Unlock()
	r.Run.FinishedAt = time.Now().UnixMilli()
	switch {
	case e.ctx.Err() != nil:
		r.Run.Status = "interrupted"
		r.Error = "应用退出，执行中断"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		r.Run.Status = "timeout"
		r.Error = "超过任务执行时限"
	case parent.Err() != nil:
		r.Run.Status = "cancelled"
		r.Error = "已主动停止"
	case err != nil:
		r.Run.Status = "failed"
		r.Error = err.Error()
	default:
		r.Run.Status = "succeeded"
	}
	if shouldDeliver(t.Config, r, prev, hasPrev) {
		r.Deliveries = prepareDeliveries(t, r, vars)
	}
	if err := e.db.FinishSchedule(context.WithoutCancel(parent), r); err != nil {
		failure := e.db.InterruptSchedule(context.WithoutCancel(parent), r.Run.ID, e.owner, r.Run.FinishedAt)
		return errors.Join(fmt.Errorf("结果保存失败，未投递：%w", err), failure)
	}
	var wg sync.WaitGroup
	for _, d := range r.Deliveries {
		if d.Status != "pending" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			deliveryCtx, cancelDelivery := context.WithTimeout(e.ctx, time.Minute)
			defer cancelDelivery()
			if err := e.deliver(deliveryCtx, t, d); err != nil {
				e.report("目标投递 "+d.ID, err)
			}
		}()
	}
	wg.Wait()
	return nil
}

func (e *Engine) perform(ctx context.Context, t store.ScheduledTask, r store.ScheduleRunSummary, vars map[string]string) (store.ScheduleOutput, error) {
	var out store.ScheduleOutput
	if t.Type == "script" {
		return runScript(ctx, t, r)
	}
	if t.Type != "llm" {
		return out, errors.New("不支持的任务类型")
	}
	var err error
	t.Config.Instruction, err = render(t.Config.Instruction, vars)
	if err != nil {
		return out, err
	}
	t.Config.Requirement, err = render(t.Config.Requirement, vars)
	if err != nil {
		return out, err
	}
	out, err = e.runtime.ExecuteScheduleLLM(ctx, t, r.ID)
	if len(out.Text) > outputLimit {
		out.Text = strings.ToValidUTF8(out.Text[:outputLimit], "�")
		out.Truncated = true
	}
	return out, err
}
