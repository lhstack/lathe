package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"lathe/internal/events"
)

// Keep changes to the definition separate from run history. Archiving a task
// never removes the snapshots or delivery receipts of an earlier execution.
const scheduleSchema = `
CREATE TABLE IF NOT EXISTS schedule_tasks (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, definition TEXT NOT NULL,
 enabled INTEGER NOT NULL, next_at INTEGER NOT NULL, revision INTEGER NOT NULL,
 created_at INTEGER NOT NULL, archived INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS schedule_due ON schedule_tasks(next_at) WHERE enabled=1 AND archived=0;
CREATE INDEX IF NOT EXISTS schedule_list ON schedule_tasks(archived,created_at DESC,id DESC);
CREATE TABLE IF NOT EXISTS schedule_runs (
 id TEXT PRIMARY KEY, task_id TEXT NOT NULL, source TEXT NOT NULL,
 scheduled_at INTEGER NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0,
 status TEXT NOT NULL, snapshot TEXT NOT NULL, result TEXT NOT NULL DEFAULT '{}',
 error TEXT NOT NULL DEFAULT '', owner TEXT NOT NULL, lease_until INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS schedule_history ON schedule_runs(task_id,started_at DESC,id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS schedule_tick ON schedule_runs(task_id,scheduled_at) WHERE source='timer';
CREATE UNIQUE INDEX IF NOT EXISTS schedule_active ON schedule_runs(task_id) WHERE status='running';
CREATE TABLE IF NOT EXISTS schedule_deliveries (
 id TEXT PRIMARY KEY, run_id TEXT NOT NULL, target TEXT NOT NULL, status TEXT NOT NULL,
 content TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL,
 owner TEXT NOT NULL DEFAULT '',
 UNIQUE (run_id,target)
);
CREATE INDEX IF NOT EXISTS schedule_unsettled ON schedule_deliveries(status,updated_at) WHERE status IN ('pending','sending','accepted');
`

type ScheduleTrigger struct {
	Kind     string `json:"kind"`
	At       int64  `json:"at"`
	Seconds  int    `json:"seconds"`
	Time     string `json:"time"`
	Days     []int  `json:"days"`
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
	CatchUp  bool   `json:"catchUp"`
	StartAt  int64  `json:"startAt"`
	EndAt    int64  `json:"endAt"`
}

type ScheduleTarget struct {
	// "control" or a stable session ID. Display names are never routing keys.
	ID       string `json:"id"`
	Template string `json:"template"`
}

type ScheduleDefinition struct {
	Description    string            `json:"description"`
	Trigger        ScheduleTrigger   `json:"trigger"`
	WorkDir        string            `json:"workDir"`
	TimeoutSeconds int               `json:"timeoutSeconds"`
	Interpreter    string            `json:"interpreter"`
	Script         string            `json:"script"`
	Env            map[string]string `json:"env"`
	ModelID        string            `json:"modelId"`
	ProviderID     string            `json:"providerId"`
	Reasoning      string            `json:"reasoning"`
	Instruction    string            `json:"instruction"`
	Requirement    string            `json:"requirement"`
	Agent          bool              `json:"agent"`
	Tools          []string          `json:"tools"`
	BashAuthorized bool              `json:"bashAuthorized"`
	MaxIterations  int               `json:"maxIterations"`
	WebSearch      bool              `json:"webSearch"`
	Condition      string            `json:"condition"`
	Template       string            `json:"template"`
	Targets        []ScheduleTarget  `json:"targets"`
	ControlModelID string            `json:"controlModelId"`
}

type ScheduledTask struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Type     string             `json:"type"`
	Enabled  bool               `json:"enabled"`
	Revision int64              `json:"revision"`
	NextAt   int64              `json:"nextAt"`
	Config   ScheduleDefinition `json:"config"`
}

type ScheduleSummary struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Type           string          `json:"type"`
	Enabled        bool            `json:"enabled"`
	Revision       int64           `json:"revision"`
	NextAt         int64           `json:"nextAt"`
	Trigger        ScheduleTrigger `json:"trigger"`
	TargetCount    int             `json:"targetCount"`
	BashAuthorized bool            `json:"bashAuthorized"`
	ActiveRunID    string          `json:"activeRunId"`
	LastStatus     string          `json:"lastStatus"`
}

type SchedulePage struct {
	Items []ScheduleSummary `json:"items"`
	Total int               `json:"total"`
}

type ScheduleOutput struct {
	Text             string   `json:"text"`
	Stderr           string   `json:"stderr"`
	ExitCode         *int     `json:"exitCode"`
	Truncated        bool     `json:"truncated"`
	Tools            []string `json:"tools"`
	PromptTokens     int      `json:"promptTokens"`
	CompletionTokens int      `json:"completionTokens"`
}

type ScheduleDelivery struct {
	RunID     string `json:"runId"`
	ID        string `json:"id"`
	Target    string `json:"target"`
	Content   string `json:"content"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	UpdatedAt int64  `json:"updatedAt"`
}

type ScheduleRunSummary struct {
	ID          string `json:"id"`
	TaskID      string `json:"taskId"`
	Source      string `json:"source"`
	ScheduledAt int64  `json:"scheduledAt"`
	StartedAt   int64  `json:"startedAt"`
	FinishedAt  int64  `json:"finishedAt"`
	Status      string `json:"status"`
	Deliveries  int    `json:"deliveries"`
	Failed      int    `json:"failed"`
	Pending     int    `json:"pending"`
}

type ScheduleRun struct {
	Run        ScheduleRunSummary `json:"run"`
	Snapshot   ScheduledTask      `json:"snapshot"`
	Output     ScheduleOutput     `json:"output"`
	Error      string             `json:"error"`
	Deliveries []ScheduleDelivery `json:"deliveries"`
}

type ScheduleRunPage struct {
	Items []ScheduleRunSummary `json:"items"`
	Total int                  `json:"total"`
}

var ErrScheduleChanged = errors.New("任务已变更或删除，请刷新后重试")
var ErrScheduleRunning = errors.New("该任务正在执行，请先停止或等待完成")

func (s *Store) SaveSchedule(ctx context.Context, task ScheduledTask, now int64) (ScheduledTask, error) {
	cfg, err := json.Marshal(task.Config)
	if err != nil {
		return task, err
	}
	if task.ID == "" {
		task.ID, task.Revision = uuid.NewString(), 1
		_, err = s.db.ExecContext(ctx, `INSERT INTO schedule_tasks(id,name,kind,definition,enabled,next_at,revision,created_at) VALUES(?,?,?,?,?,?,1,?)`, task.ID, task.Name, task.Type, string(cfg), task.Enabled, task.NextAt, now)
		return task, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE schedule_tasks SET name=?,kind=?,definition=?,enabled=?,next_at=?,revision=revision+1 WHERE id=? AND revision=? AND archived=0`, task.Name, task.Type, string(cfg), task.Enabled, task.NextAt, task.ID, task.Revision)
	if err = expectScheduleRow(res, err); err != nil {
		return task, err
	}
	task.Revision++
	return task, nil
}

func expectScheduleRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrScheduleChanged
	}
	return nil
}

func (s *Store) ArchiveSchedule(ctx context.Context, id string, revision int64) error {
	return expectScheduleRow(s.db.ExecContext(ctx, `UPDATE schedule_tasks SET archived=1, enabled=0, next_at=0, revision=revision+1 WHERE id=? AND revision=? AND archived=0 AND NOT EXISTS (SELECT 1 FROM schedule_runs WHERE task_id=? AND status='running')`, id, revision, id))
}

const taskSelect = `SELECT id,name,kind,enabled,next_at,revision,definition FROM schedule_tasks WHERE archived=0`

func (s *Store) Schedule(ctx context.Context, id string) (ScheduledTask, error) {
	return scanSchedule(s.db.QueryRowContext(ctx, taskSelect+` AND id=?`, id))
}

func scanSchedule(row interface{ Scan(...any) error }) (ScheduledTask, error) {
	var t ScheduledTask
	var data string
	err := row.Scan(&t.ID, &t.Name, &t.Type, &t.Enabled, &t.NextAt, &t.Revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal([]byte(data), &t.Config); err != nil {
		return t, fmt.Errorf("读取定时任务配置：%w", err)
	}
	return t, nil
}

func scheduleOffset(page, size int) (int, error) {
	if page < 1 || page > 10000000 || size < 1 || size > 100 {
		return 0, errors.New("分页参数无效，每页最多 100 条")
	}
	return (page - 1) * size, nil
}

func (s *Store) ListSchedules(ctx context.Context, keyword, kind string, page, size int) (SchedulePage, error) {
	out := SchedulePage{Items: []ScheduleSummary{}}
	offset, err := scheduleOffset(page, size)
	if err != nil {
		return out, err
	}
	const filter = ` FROM schedule_tasks t WHERE archived=0 AND instr(lower(t.name),lower(?))>0 AND (?='' OR t.kind=?)`
	keyword = strings.TrimSpace(keyword)
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+filter, keyword, kind, kind).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,kind,enabled,next_at,revision,json_extract(definition,'$.trigger'),coalesce(json_array_length(definition,'$.targets'),0),
	 coalesce(json_extract(definition,'$.bashAuthorized'),0),
	 coalesce((SELECT id FROM schedule_runs WHERE task_id=t.id AND status='running'),''),
	 coalesce((SELECT status FROM schedule_runs WHERE task_id=t.id ORDER BY started_at DESC,id DESC LIMIT 1),'')`+filter+` ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?`, keyword, kind, kind, size, offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ScheduleSummary
		var trigger string
		if err := rows.Scan(&item.ID, &item.Name, &item.Type, &item.Enabled, &item.NextAt, &item.Revision, &trigger, &item.TargetCount, &item.BashAuthorized, &item.ActiveRunID, &item.LastStatus); err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(trigger), &item.Trigger); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

func (s *Store) DueSchedules(ctx context.Context, now int64) ([]ScheduledTask, error) {
	rows, err := s.db.QueryContext(ctx, taskSelect+` AND enabled=1 AND next_at>0 AND next_at<=? ORDER BY next_at,id LIMIT 32`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []ScheduledTask
	for rows.Next() {
		t, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// Claim and advance a timer in the same immediate transaction. A stale tick
// can neither start another run nor overwrite an edited schedule.
func (s *Store) ClaimSchedule(ctx context.Context, t ScheduledTask, source, owner string, now, next int64, skip string) (ScheduleRun, error) {
	r := ScheduleRun{Run: ScheduleRunSummary{ID: uuid.NewString(), TaskID: t.ID, Source: source, ScheduledAt: now, StartedAt: now, Status: "running"}, Snapshot: t}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if source == "timer" {
		r.Run.ScheduledAt = t.NextAt
		err = expectScheduleRow(tx.ExecContext(ctx, `UPDATE schedule_tasks SET next_at=?,enabled=? WHERE id=? AND next_at=? AND revision=? AND enabled=1 AND archived=0`, next, next > 0, t.ID, t.NextAt, t.Revision))
		if err != nil {
			return r, err
		}
	} else if source != "test" || !strings.HasPrefix(t.ID, "preview-") {
		var revision int64
		if err = tx.QueryRowContext(ctx, `SELECT revision FROM schedule_tasks WHERE id=? AND archived=0`, t.ID).Scan(&revision); err != nil {
			return r, err
		}
		if revision != t.Revision {
			return r, ErrScheduleChanged
		}
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schedule_runs WHERE task_id=? AND status='running')`, t.ID).Scan(&busy); err != nil {
		return r, err
	}
	if busy {
		if source != "timer" {
			return r, ErrScheduleRunning
		}
		skip = "上次执行尚未结束"
	}
	if skip != "" {
		r.Run.Status = "skipped"
		r.Run.FinishedAt = now
		r.Error = skip
	}
	// Never copy environment values into historical snapshots.
	r.Snapshot.Config.Env = nil
	snapshot, err := json.Marshal(r.Snapshot)
	if err != nil {
		return r, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO schedule_runs(id,task_id,source,scheduled_at,started_at,finished_at,status,snapshot,error,owner,lease_until) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, r.Run.ID, t.ID, source, r.Run.ScheduledAt, now, r.Run.FinishedAt, r.Run.Status, string(snapshot), skip, owner, now+120000)
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}

// InterruptSchedule releases a failed final write without replaying a task
// which may already have performed external operations.
func (s *Store) InterruptSchedule(ctx context.Context, id, owner string, at int64) error {
	return expectScheduleRow(s.db.ExecContext(ctx, `UPDATE schedule_runs SET status='interrupted',finished_at=?,error='执行结果写入失败，未进行投递，请核对实际操作' WHERE id=? AND owner=? AND status='running'`, at, id, owner))
}

func (s *Store) RenewScheduleRuns(ctx context.Context, owner string, now int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE schedule_runs SET lease_until=? WHERE owner=? AND status='running'`, now+120000, owner); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE schedule_runs SET status='interrupted',finished_at=?,error='执行实例已离线，未自动重跑' WHERE status='running' AND lease_until<? AND owner<>?`, now, now, owner)
	if err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE schedule_deliveries SET updated_at=? WHERE owner=? AND status IN ('pending','sending','accepted')`, now, owner); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE schedule_deliveries SET status=CASE WHEN status='pending' THEN 'failed' ELSE 'unknown' END,error=CASE WHEN status='pending' THEN '应用退出前未投递' ELSE '投递实例已离线，无法确认是否送达，未重复发送' END,updated_at=? WHERE owner<>? AND updated_at<? AND status IN ('pending','sending','accepted')`, now, owner, now-120000)
	return err
}

func (s *Store) LastScheduleOutput(ctx context.Context, id string) (string, bool, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT json_extract(result,'$.text') FROM schedule_runs WHERE task_id=? AND status='succeeded' AND source!='test' ORDER BY started_at DESC,id DESC LIMIT 1`, id).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return text, err == nil, err
}

// Commit the result and the intended deliveries before invoking any receiver.
func (s *Store) FinishSchedule(ctx context.Context, r ScheduleRun) error {
	data, err := json.Marshal(r.Output)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = expectScheduleRow(tx.ExecContext(ctx, `UPDATE schedule_runs SET finished_at=?,status=?,result=?,error=? WHERE id=? AND status='running'`, r.Run.FinishedAt, r.Run.Status, string(data), r.Error, r.Run.ID))
	if err != nil {
		return err
	}
	for _, d := range r.Deliveries {
		_, err = tx.ExecContext(ctx, `INSERT INTO schedule_deliveries(id,run_id,target,status,content,error,updated_at,owner) SELECT ?,id,?,?,?,?,?,owner FROM schedule_runs WHERE id=?`, d.ID, d.Target, d.Status, d.Content, d.Error, r.Run.FinishedAt, r.Run.ID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetScheduleDelivery(ctx context.Context, id, from, to, reason, owner string, now int64) error {
	return expectScheduleRow(s.db.ExecContext(ctx, `UPDATE schedule_deliveries SET status=?,error=?,updated_at=?,owner=? WHERE id=? AND status=? AND (status='failed' OR owner=?)`, to, reason, now, owner, id, from, owner))
}

const scheduleRunSelect = `SELECT r.id,r.task_id,r.source,r.scheduled_at,r.started_at,r.finished_at,r.status,
 (SELECT count(*) FROM schedule_deliveries WHERE run_id=r.id),
 (SELECT count(*) FROM schedule_deliveries WHERE run_id=r.id AND status IN ('failed','unknown')),
 (SELECT count(*) FROM schedule_deliveries WHERE run_id=r.id AND status IN ('pending','sending','accepted'))`

func runFields(r *ScheduleRunSummary) []any {
	return []any{&r.ID, &r.TaskID, &r.Source, &r.ScheduledAt, &r.StartedAt, &r.FinishedAt, &r.Status, &r.Deliveries, &r.Failed, &r.Pending}
}

func (s *Store) ListScheduleRuns(ctx context.Context, id string, page, size int) (ScheduleRunPage, error) {
	out := ScheduleRunPage{Items: []ScheduleRunSummary{}}
	offset, err := scheduleOffset(page, size)
	if err != nil {
		return out, err
	}
	filter := ` FROM schedule_runs r WHERE r.task_id=?`
	if id == "" {
		filter = ` FROM schedule_runs r WHERE r.source='test' AND r.task_id GLOB ?`
		id = "preview-*"
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+filter, id).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, scheduleRunSelect+filter+` ORDER BY r.started_at DESC,r.id DESC LIMIT ? OFFSET ?`, id, size, offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ScheduleRunSummary
		if err := rows.Scan(runFields(&item)...); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

func (s *Store) ScheduleRun(ctx context.Context, id string) (ScheduleRun, error) {
	r := ScheduleRun{Deliveries: []ScheduleDelivery{}}
	var snapshot, result string
	err := s.db.QueryRowContext(ctx, scheduleRunSelect+`,snapshot,result,error FROM schedule_runs r WHERE r.id=?`, id).Scan(append(runFields(&r.Run), &snapshot, &result, &r.Error)...)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal([]byte(snapshot), &r.Snapshot); err != nil {
		return r, fmt.Errorf("读取任务快照失败：%w", err)
	}
	if err = json.Unmarshal([]byte(result), &r.Output); err != nil {
		return r, fmt.Errorf("读取任务结果失败：%w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,target,content,status,error,updated_at FROM schedule_deliveries WHERE run_id=? ORDER BY rowid`, id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var d ScheduleDelivery
		d.RunID = id
		if err := rows.Scan(&d.ID, &d.Target, &d.Content, &d.Status, &d.Error, &d.UpdatedAt); err != nil {
			return r, err
		}
		r.Deliveries = append(r.Deliveries, d)
	}
	return r, rows.Err()
}

// Confirm only as part of the transaction that commits the destination input.
// A shutdown, stale lease or duplicate sender must not create another message.
func confirmScheduleDelivery(ctx context.Context, tx *sql.Tx, id, target, status string) error {
	return expectScheduleRow(tx.ExecContext(ctx, `UPDATE schedule_deliveries SET status=?,error='',updated_at=? WHERE id=? AND target=? AND status IN ('sending','accepted')`, status, time.Now().UnixMilli(), id, target))
}

func (s *Store) RejectScheduleDelivery(ctx context.Context, id, reason string) error {
	return expectScheduleRow(s.db.ExecContext(ctx, `UPDATE schedule_deliveries SET status='failed',error=?,updated_at=? WHERE id=? AND status IN ('sending','accepted')`, reason, time.Now().UnixMilli(), id))
}

func (s *Store) BeginScheduledControl(ctx context.Context, id, question, delivery string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT INTO control_turns(id,epoch,question,status,created,distilled) SELECT ?,epoch,?,'running',?,1 FROM control_state WHERE id=1`, id, question, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	seq, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := confirmControlSchedule(ctx, tx, id, delivery, "started"); err != nil {
		return 0, err
	}
	return seq, tx.Commit()
}

// Never extract preferences from a turn containing an automated input.
func (s *Store) AppendControlInputs(ctx context.Context, id, suffix string, deliveries []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := controlChanged(tx.ExecContext(ctx, `UPDATE control_turns SET question=question||?,distilled=MAX(distilled,?) WHERE id=? AND status='running' AND hidden=0`, suffix, len(deliveries) > 0, id)); err != nil {
		return err
	}
	for _, delivery := range deliveries {
		if err := confirmControlSchedule(ctx, tx, id, delivery, "appended"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scheduleSource(ctx context.Context, tx *sql.Tx, delivery string) (events.ScheduleSource, error) {
	src := events.ScheduleSource{DeliveryID: delivery}
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.id,json_extract(r.snapshot,'$.name') FROM schedule_deliveries d JOIN schedule_runs r ON r.id=d.run_id WHERE d.id=?`, delivery).Scan(&src.TaskID, &src.RunID, &src.Name)
	return src, err
}

func confirmControlSchedule(ctx context.Context, tx *sql.Tx, turn, delivery, status string) error {
	if err := confirmScheduleDelivery(ctx, tx, delivery, "control", status); err != nil {
		return err
	}
	src, err := scheduleSource(ctx, tx, delivery)
	if err != nil {
		return err
	}
	data, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return controlChanged(tx.ExecContext(ctx, `UPDATE control_turns SET schedule_sources=json_insert(schedule_sources,'$[#]',json(?)) WHERE id=?`, string(data), turn))
}

func (s *Store) ControlScheduleSources(ctx context.Context, id string) ([]events.ScheduleSource, error) {
	var data string
	if err := s.db.QueryRowContext(ctx, `SELECT schedule_sources FROM control_turns WHERE id=?`, id).Scan(&data); err != nil {
		return nil, err
	}
	var sources []events.ScheduleSource
	if err := json.Unmarshal([]byte(data), &sources); err != nil {
		return nil, err
	}
	return sources, nil
}
