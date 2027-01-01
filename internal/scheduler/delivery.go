package scheduler

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"lathe/internal/store"
)

// Templates are deliberately not a programming language. Expand once so a
// value returned by a script/model cannot inject new template expressions.
var placeholder = regexp.MustCompile(`\{\{([a-zA-Z_][a-zA-Z_0-9]*)\}\}`)

func render(text string, values map[string]string) (string, error) {
	var problem error
	remaining := 1 << 20
	result := placeholder.ReplaceAllStringFunc(text, func(m string) string {
		key := m[2 : len(m)-2]
		if problem != nil {
			return ""
		}
		v, ok := values[key]
		if !ok {
			problem = fmt.Errorf("变量 %s 不可用", m)
		}
		remaining -= len(v)
		if remaining < 0 {
			problem = errors.New("模板展开内容超过 1 MiB")
			return ""
		}
		return v
	})
	return result, problem
}

func inputVariables(t store.ScheduledTask, r store.ScheduleRunSummary, previous string) (map[string]string, error) {
	loc := time.Local
	if t.Config.Trigger.Timezone != "" {
		var err error
		loc, err = time.LoadLocation(t.Config.Trigger.Timezone)
		if err != nil {
			return nil, err
		}
	}
	at := time.UnixMilli(r.StartedAt).In(loc)
	vars := map[string]string{"task_name": t.Name, "task_id": t.ID, "run_id": r.ID, "date": at.Format(time.DateOnly), "time": at.Format(time.TimeOnly), "datetime": at.Format(time.DateTime), "scheduled_at": time.UnixMilli(r.ScheduledAt).In(loc).Format(time.DateTime)}
	// The initial run has no preceding result. The template contract defines
	// an empty value, while changed still distinguishes it from an empty success.
	vars["last_success_result"] = previous
	return vars, nil
}

func shouldDeliver(c store.ScheduleDefinition, r store.ScheduleRun, previous string, hasPrevious bool) bool {
	if r.Run.Source == "test" || r.Run.Status == "cancelled" || r.Run.Status == "interrupted" {
		return false
	}
	ok := r.Run.Status == "succeeded"
	switch c.Condition {
	case "always":
		return true
	case "success":
		return ok
	case "failure":
		return !ok
	case "nonempty":
		return ok && strings.TrimSpace(r.Output.Text) != ""
	case "changed":
		return ok && (!hasPrevious || previous != r.Output.Text)
	default:
		return false
	}
}

func prepareDeliveries(t store.ScheduledTask, r store.ScheduleRun, vars map[string]string) []store.ScheduleDelivery {
	if vars == nil {
		vars = map[string]string{}
	}
	vars["status"], vars["error"] = r.Run.Status, r.Error
	vars["duration"] = strconv.FormatInt(r.Run.FinishedAt-r.Run.StartedAt, 10) + "ms"
	vars["result"] = r.Output.Text
	if t.Type == "script" {
		vars["stdout"], vars["stderr"] = r.Output.Text, r.Output.Stderr
		if r.Output.ExitCode != nil {
			vars["exit_code"] = strconv.Itoa(*r.Output.ExitCode)
		}
	} else {
		vars["model"] = t.Config.ModelID
	}
	var deliveries []store.ScheduleDelivery
	for _, target := range t.Config.Targets {
		d := store.ScheduleDelivery{ID: uuid.NewString(), RunID: r.Run.ID, Target: target.ID, Status: "pending"}
		template := target.Template
		if template == "" {
			template = t.Config.Template
		}
		if template == "" {
			template = "{{result}}"
			if r.Run.Status != "succeeded" {
				template = "{{error}}"
			}
		}
		content, err := render(template, vars)
		switch {
		case err != nil:
			d.Error = err.Error()
		case strings.TrimSpace(content) == "":
			d.Error = "投递内容为空，请配置消息模板"
		case utf8.RuneCountInString(content) > 8000:
			d.Error = "消息超过 8000 字，请缩短输出或模板"
		case r.Output.Truncated:
			d.Error = "输出已截断，不自动发送不完整的结果"
		default:
			d.Content = content
		}
		if d.Error != "" {
			d.Status = "failed"
		}
		deliveries = append(deliveries, d)
	}
	return deliveries
}

// Only a receiver's explicit rejection can be retried. If acceptance is
// uncertain, do not replay the input or re-execute the original task.
func (e *Engine) deliver(ctx context.Context, t store.ScheduledTask, d store.ScheduleDelivery) error {
	if d.Content == "" {
		return errors.New("没有可重投的内容")
	}
	if err := e.db.SetScheduleDelivery(ctx, d.ID, d.Status, "sending", "", e.owner, time.Now().UnixMilli()); err != nil {
		return err
	}
	status, err := e.runtime.DeliverSchedule(ctx, t, d)
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	if status == "" {
		status = "unknown"
		if reason == "" {
			reason = "未收到投递回执"
		}
	}
	if saveErr := e.db.SetScheduleDelivery(context.WithoutCancel(ctx), d.ID, "sending", status, reason, e.owner, time.Now().UnixMilli()); saveErr != nil {
		// A fast receiver may have already confirmed consumption before the
		// hand-off returned. Its durable terminal receipt takes precedence.
		if status == "accepted" && errors.Is(saveErr, store.ErrScheduleChanged) {
			return err
		}
		return errors.Join(err, saveErr)
	}
	return err
}

func (e *Engine) Redeliver(ctx context.Context, runID, id string) error {
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.wg.Add(1)
	e.mu.Unlock()
	defer e.wg.Done()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	r, err := e.db.ScheduleRun(ctx, runID)
	if err != nil {
		return err
	}
	for _, d := range r.Deliveries {
		if d.ID == id && d.Status == "failed" {
			return e.deliver(ctx, r.Snapshot, d)
		}
	}
	return errors.New("只允许重新投递明确失败的记录")
}

func validateTemplates(t store.ScheduledTask) error {
	vars, err := inputVariables(t, store.ScheduleRunSummary{}, "")
	if err != nil {
		return fmt.Errorf("时区无效：%w", err)
	}
	if t.Type == "llm" {
		for _, input := range []string{t.Config.Instruction, t.Config.Requirement} {
			if _, err := render(input, vars); err != nil {
				return err
			}
		}
		vars["model"] = ""
	} else {
		vars["stdout"], vars["stderr"], vars["exit_code"] = "", "", ""
	}
	vars["result"], vars["error"], vars["status"], vars["duration"] = "", "", "", ""
	if _, err := render(t.Config.Template, vars); err != nil {
		return err
	}
	for _, target := range t.Config.Targets {
		if _, err := render(target.Template, vars); err != nil {
			return err
		}
	}
	return nil
}
