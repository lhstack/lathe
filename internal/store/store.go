// Package store 负责 SQLite 持久化：供应商、模型、会话、消息与压缩检查点。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// schemaVersion 是当前数据库结构版本。
//
// 结构演进只做「加列 / 加表」这类向后兼容的增量变更，
// 由 ensureColumns 与 schema 里的 CREATE TABLE IF NOT EXISTS 共同保证旧库可用；
// 需要破坏性重建时才升级版本号并在迁移里显式处理。
const schemaVersion = 20

// schema 是数据库表结构。
//
// 设计要点：
//   - providers 保存供应商的连接信息与凭据，protocol 记录请求协议
//     旧库的空串表示 OpenAI chat completions；
//   - models 属于某个 provider，同一 provider 内 model_name 唯一；
//     models.max_output_tokens 是该模型单次回复的输出预算，0 表示跟随供应商语义
//     （Anthropic 走服务端/窗口兜底，OpenAI 分支不下发该参数）。
//   - sessions 记住供应商、模型、推理级别、审批模式与工作目录，切换后下一轮生效；
//   - sessions.work_dir 是创建时快照的工作目录，为空时回落全局默认值；
//   - summarized_until 是完整轮次边界；summary_through 另记交接实际替换的前缀；
//   - sessions.compaction_provider_id / compaction_model_id 记录压缩摘要专用的模型，
//     空值表示与当前会话模型一致；
//   - subagents 是可复用的子代理定义（各自的供应商、模型与系统提示词）；
//   - messages 只增不改，seq 单调递增决定会话内顺序；
//   - messages.tool_calls 保存助手消息发起的工具调用（JSON），
//     回放历史时必须还原，否则 tool 消息失去对应的 tool_calls 会让协议校验失败；
//   - messages.prompt_tokens / completion_tokens 记录模型回报的用量，
//     用于展示上下文占用率与累计消耗；
//   - sessions.pinned / archived 支撑侧栏置顶与归档，分别按布尔与时间排序；
//   - approvals 是工具审批的审计记录，只增不改，用于「任务」页回顾被拒与放行；
//   - settings 是全局偏好（默认审批档位、压缩阈值上限等）的键值表，键固定、值均为字符串。
const schema = `
CREATE TABLE IF NOT EXISTS providers (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	base_url   TEXT NOT NULL,
	api_key    TEXT NOT NULL DEFAULT '',
	protocol   TEXT NOT NULL DEFAULT '',
	responses_transport TEXT NOT NULL DEFAULT 'sse',
	responses_cache_ttl TEXT NOT NULL DEFAULT '',
	responses_diagnostics INTEGER NOT NULL DEFAULT 0,
	instruction_mode TEXT NOT NULL DEFAULT '',
	cli_auth   TEXT NOT NULL DEFAULT '',
	codex_account_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS codex_accounts (
	id TEXT PRIMARY KEY,
	profile TEXT NOT NULL UNIQUE,
	owner TEXT NOT NULL,
	masked_email TEXT NOT NULL,
	plan TEXT NOT NULL,
	workspace TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS models (
	id             TEXT PRIMARY KEY,
	provider_id    TEXT NOT NULL,
	model_name     TEXT NOT NULL,
	label          TEXT NOT NULL DEFAULT '',
	context_window INTEGER NOT NULL DEFAULT 0,
	-- max_output_tokens 是该模型单次回复的输出预算，0 表示不指定、跟随供应商语义。
	-- 输出预算是「思考 + 正文 + 工具参数」共享的一份，写死一个偏小的值会让长思考
	-- 在正文开始前就把预算吃光，表现为「这一轮什么都没有，却显示完成」。
	max_output_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning      TEXT NOT NULL DEFAULT '',
	capabilities   TEXT NOT NULL DEFAULT '',
	native_tools   TEXT NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL,
	UNIQUE (provider_id, model_name)
);

CREATE INDEX IF NOT EXISTS idx_models_provider ON models (provider_id);
CREATE TABLE IF NOT EXISTS model_capability_catalog (
	model_id TEXT NOT NULL PRIMARY KEY COLLATE NOCASE,
	label TEXT NOT NULL,
	aliases TEXT NOT NULL DEFAULT '',
	context_window INTEGER NOT NULL DEFAULT 252000,
	max_output_tokens INTEGER NOT NULL DEFAULT 32768,
	capabilities TEXT NOT NULL,
	reasoning_levels TEXT NOT NULL DEFAULT '',
	web_search_protocol TEXT NOT NULL DEFAULT '',
	native_tools TEXT NOT NULL DEFAULT '',
	edited INTEGER NOT NULL DEFAULT 0,
	deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS prompts (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	content TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_prompts_updated ON prompts(updated_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS prompt_seeds (
	seed_key TEXT NOT NULL PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS sessions (
  todo_json        TEXT NOT NULL DEFAULT '[]',
  pending_asks     TEXT NOT NULL DEFAULT '[]',
	id               TEXT PRIMARY KEY,
	title            TEXT NOT NULL DEFAULT '',
	provider_id      TEXT NOT NULL DEFAULT '',
	model_id         TEXT NOT NULL DEFAULT '',
	reasoning        TEXT NOT NULL DEFAULT '',
	approval         TEXT NOT NULL DEFAULT 'suggest',
	web_search       INTEGER NOT NULL DEFAULT 0,
	enabled_native_tools TEXT NOT NULL DEFAULT '',
	work_dir         TEXT NOT NULL DEFAULT '',
	use_default_dir  INTEGER NOT NULL DEFAULT 0,
	prompt_id        TEXT NOT NULL DEFAULT '',
	pinned           INTEGER NOT NULL DEFAULT 0,
	archived         INTEGER NOT NULL DEFAULT 0,
	summary          TEXT NOT NULL DEFAULT '',
	summarized_until INTEGER NOT NULL DEFAULT 0,
	summary_through  INTEGER NOT NULL DEFAULT 0,
	compaction_provider_id TEXT NOT NULL DEFAULT '',
	compaction_model_id    TEXT NOT NULL DEFAULT '',
	compaction_sync        INTEGER NOT NULL DEFAULT 0,
	context_used     INTEGER NOT NULL DEFAULT 0,
	created_at       INTEGER NOT NULL,
	updated_at       INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS messages (
	id                TEXT PRIMARY KEY,
	session_id        TEXT NOT NULL,
	seq               INTEGER NOT NULL,
	role              TEXT NOT NULL,
	content           TEXT NOT NULL DEFAULT '',
	reasoning         TEXT NOT NULL DEFAULT '',
	tool_name         TEXT NOT NULL DEFAULT '',
	tool_call_id      TEXT NOT NULL DEFAULT '',
	tool_calls        TEXT NOT NULL DEFAULT '[]',
	response_tail     TEXT NOT NULL DEFAULT '',
	attachments       TEXT NOT NULL DEFAULT '[]',
	searches          TEXT NOT NULL DEFAULT '[]',
	task_notice       TEXT NOT NULL DEFAULT '',
	steering_before   TEXT NOT NULL DEFAULT '',
	schedule_sources TEXT NOT NULL DEFAULT '',
	feedback          TEXT NOT NULL DEFAULT '',
	-- stopped 标记这条助手消息所属的回合是被用户主动停止的。
	-- 它是数据库事实而不是界面状态：切会话后回合登记已消失，
	-- 只靠 done 事件回传的 Stopped 无法跨挂载存活。
	stopped           INTEGER NOT NULL DEFAULT 0,
	-- 本轮结束时队列仍有下一轮，与 done.more 同源。
	continued         INTEGER NOT NULL DEFAULT 0,
	-- error 存这一轮失败的文案（空串表示没失败）。
	-- 与 stopped 同理：失败是数据库事实，不能只活在前端内存气泡里，
	-- 否则切会话再回来，失败的回合会被当成「完成」。
	error             TEXT NOT NULL DEFAULT '',
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	context_tokens    INTEGER,
	cached_tokens     INTEGER,
	cache_write_tokens INTEGER,
	cache_write_30m INTEGER,
	cache_write_12h INTEGER,
	web_search_requests INTEGER,
	web_fetch_requests INTEGER,
	image_search_requests INTEGER,
	cache_diagnostic TEXT NOT NULL DEFAULT '',
	usage_inherited INTEGER NOT NULL DEFAULT 0,
	created_at        INTEGER NOT NULL,
	UNIQUE (session_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_messages_session_seq ON messages (session_id, seq);
CREATE INDEX IF NOT EXISTS idx_messages_turn_seq ON messages (session_id, seq) WHERE role IN ('user', 'task');

CREATE TABLE IF NOT EXISTS approvals (
	id          TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL,
	request_id  TEXT NOT NULL,
	tool_name   TEXT NOT NULL,
	policy      TEXT NOT NULL,
	arguments   TEXT NOT NULL DEFAULT '',
	approved    INTEGER NOT NULL DEFAULT 0,
	always_allow INTEGER NOT NULL DEFAULT 0,
	reason      TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_approvals_session ON approvals (session_id, created_at);

CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS session_extras (
	session_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	payload TEXT NOT NULL,
	PRIMARY KEY(session_id,kind)
);

-- 个人偏好不写入第三方配置或项目仓库；空目录表示全局默认，缺行表示继承。
CREATE TABLE IF NOT EXISTS extension_preferences (
	work_dir TEXT NOT NULL,
	source TEXT NOT NULL,
	kind TEXT NOT NULL,
	server TEXT NOT NULL,
	name TEXT NOT NULL,
	enabled INTEGER NOT NULL CHECK(enabled IN (0, 1)),
	PRIMARY KEY (work_dir, source, kind, server, name)
);

CREATE TABLE IF NOT EXISTS subagents (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	provider_id TEXT NOT NULL DEFAULT '',
	model_id    TEXT NOT NULL DEFAULT '',
	instruction TEXT NOT NULL DEFAULT '',
	allow_bash INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS session_subagents (
	session_id  TEXT NOT NULL,
	subagent_id TEXT NOT NULL,
	PRIMARY KEY (session_id, subagent_id)
);
` + generationSchema + controlSchema + scheduleSchema

// ErrNotFound 表示目标记录不存在。
var ErrNotFound = errors.New("store: record not found")

// columnAddition 描述一次增量补列。
//
// 只允许追加带默认值的列：旧行不需要回填就能读出确定值。
type columnAddition struct {
	table  string
	column string
	def    string
}

// columnAdditions 是全部需要向后兼容的补列。
//
// 新库由 schema 直接建出这些列，旧库靠这里补齐，两边结果一致。
var columnAdditions = []columnAddition{
	{table: "schedule_deliveries", column: "owner", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "control_receipts", column: "tool_detail", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "generation_models", column: "aliases", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "providers", column: "responses_transport", def: "TEXT NOT NULL DEFAULT 'sse'"},
	{table: "providers", column: "responses_cache_ttl", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "providers", column: "responses_diagnostics", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "providers", column: "instruction_mode", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "providers", column: "cli_auth", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "providers", column: "codex_account_id", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "sessions", column: "todo_json", def: "TEXT NOT NULL DEFAULT '[]'"},
	{table: "sessions", column: "pending_asks", def: "TEXT NOT NULL DEFAULT '[]'"},
	{table: "sessions", column: "prompt_id", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "models", column: "capabilities", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "models", column: "native_tools", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "model_capability_catalog", column: "deleted", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "model_capability_catalog", column: "native_tools", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "messages", column: "searches", def: "TEXT NOT NULL DEFAULT '[]'"},
	{table: "messages", column: "task_notice", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "messages", column: "steering_before", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "messages", column: "schedule_sources", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "control_turns", column: "schedule_sources", def: "TEXT NOT NULL DEFAULT '[]'"},
	{table: "subagents", column: "allow_bash", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "messages", column: "attachments", def: "TEXT NOT NULL DEFAULT '[]'"},
	// 旧库的供应商全部是 OpenAI 兼容协议，补列默认空串正好表示这一点。
	{table: "providers", column: "protocol", def: "TEXT NOT NULL DEFAULT ''"},
	// 压缩配置为空表示沿用会话当前模型。
	{table: "sessions", column: "compaction_provider_id", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "sessions", column: "compaction_model_id", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "sessions", column: "compaction_sync", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "sessions", column: "web_search", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "sessions", column: "enabled_native_tools", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "sessions", column: "use_default_dir", def: "INTEGER NOT NULL DEFAULT 0"},
	// 上下文占用需要单独存：累计 prompt_tokens 是历史总和，压缩后不会回落，
	// 用它当占用水位会让用户看到压完不变。
	{table: "sessions", column: "context_used", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "sessions", column: "summary_through", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "messages", column: "context_tokens", def: "INTEGER"},
	// 旧库的历史消息无法回溯「当时是否被停止」，统一按未停止处理。
	{table: "messages", column: "stopped", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "messages", column: "continued", def: "INTEGER NOT NULL DEFAULT 0"},
	// 同理，旧库无法回溯「当时为什么失败」，统一按无错误处理。
	{table: "messages", column: "error", def: "TEXT NOT NULL DEFAULT ''"},
	// NULL 表示旧记录，不将升级前的输入误算为缓存未命中。
	{table: "messages", column: "cached_tokens", def: "INTEGER"},
	{table: "messages", column: "cache_write_tokens", def: "INTEGER"},
	{table: "messages", column: "cache_write_30m", def: "INTEGER"},
	{table: "messages", column: "cache_write_12h", def: "INTEGER"},
	{table: "messages", column: "web_search_requests", def: "INTEGER"},
	{table: "messages", column: "web_fetch_requests", def: "INTEGER"},
	{table: "messages", column: "image_search_requests", def: "INTEGER"},
	{table: "messages", column: "response_tail", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "messages", column: "cache_diagnostic", def: "TEXT NOT NULL DEFAULT ''"},
	{table: "messages", column: "usage_inherited", def: "INTEGER NOT NULL DEFAULT 0"},
	{table: "models", column: "max_output_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
}

// repairSummarizedBoundaries 修正旧库里落在轮次中间的摘要边界。
//
// 旧版本的 MarkSummarized 直接取 MAX(seq) 当边界，压缩恰好发生在模型连续调工具的
// 途中时就会停在 tool 行上。回放只取 seq > boundary 的消息，于是历史以 assistant /
// tool 开头，上游（尤其是 Anthropic）会以 first non-system message should be user
// message 拒绝整条请求。
//
// 不能只在写入侧修：已经写坏的边界不会自愈，那条会话连一条新消息都发不出去。
// 这里只修「回放第一条不是 user」的边界，合法的边界（包括已经盖到末尾、回放为空）
// 一律不动；修正规则与 MarkSummarized 共用同一份 summaryBoundaryTx，因此幂等。
func repairSummarizedBoundaries(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx,
		`SELECT id, summarized_until FROM sessions WHERE summary <> '' AND summarized_until > 0`)
	if err != nil {
		return fmt.Errorf("store: list summarized sessions: %w", err)
	}

	type staleBoundary struct {
		sessionID string
		until     int64
	}
	var stale []staleBoundary
	for rows.Next() {
		var item staleBoundary
		if err := rows.Scan(&item.sessionID, &item.until); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan summarized session: %w", err)
		}
		stale = append(stale, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: iterate summarized sessions: %w", err)
	}
	rows.Close()

	for _, item := range stale {
		if err := repairSummarizedBoundary(ctx, db, item.sessionID, item.until); err != nil {
			return err
		}
	}
	return nil
}

// repairSummarizedBoundary 修正一个会话的摘要边界，已经是合法的就原样保留。
func repairSummarizedBoundary(ctx context.Context, db *sql.DB, sessionID string, until int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin repair summary boundary: %w", err)
	}
	defer tx.Rollback()

	valid, err := replayStartsAtUserTx(ctx, tx, sessionID, until)
	if err != nil {
		return err
	}
	if valid {
		return nil
	}

	// 按旧边界所在的 prefix 求修正值，不能用整个会话的最大 seq：
	// 旧摘要并没有覆盖边界之后的任何内容，把它往前推等于凭空声称覆盖了那些消息，
	// 下一轮回放会直接丢掉它们。
	fixed, err := summaryBoundaryTx(ctx, tx, sessionID, until)
	if err != nil {
		return err
	}
	if fixed >= until {
		return nil
	}
	// 第一轮中间的坏边界没有更早的合法位置：回放全部原文，不能同时保留重复摘要。
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET summarized_until=?, summary_through=0, summary=CASE WHEN ?=0 THEN '' ELSE summary END, context_used=0 WHERE id=?`, fixed, fixed, sessionID); err != nil {
		return fmt.Errorf("store: repair summary boundary: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit repair summary boundary: %w", err)
	}
	return nil
}

// replayStartsAtUserTx 报告「边界之后的第一条回放消息是用户提问」是否成立。
//
// 边界之后没有消息也算成立：此时回放只有摘要，既不会撞上协议校验，
// 也没有任何一手轮次能被破坏。
func replayStartsAtUserTx(ctx context.Context, tx *sql.Tx, sessionID string, until int64) (bool, error) {
	var role string
	err := tx.QueryRowContext(ctx,
		`SELECT role FROM messages WHERE session_id = ? AND seq > ? ORDER BY seq ASC LIMIT 1`,
		sessionID, until).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read first replayed message: %w", err)
	}
	return isTurnStart(role), nil
}

// ensureColumns 把尚未存在的列补上。
//
// SQLite 没有 ADD COLUMN IF NOT EXISTS，所以先读 PRAGMA table_info 再决定。
func ensureColumns(ctx context.Context, db *sql.DB, additions []columnAddition) error {
	for _, add := range additions {
		exists, err := columnExists(ctx, db, add.table, add.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", add.table, add.column, add.def)
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: add column %s.%s: %w", add.table, add.column, err)
		}
	}
	return nil
}

// columnExists 判断某个表是否已经有这一列。
func columnExists(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, fmt.Errorf("store: read table info of %s: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultV   sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultV, &primaryKey); err != nil {
			return false, fmt.Errorf("store: scan table info of %s: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("store: iterate table info of %s: %w", table, err)
	}
	return false, nil
}

// clientParameters 是连接级参数，每一项都对应一个实测踩过的坑。
//
//   - journal_mode(WAL)：读写不互斥，让「边流式落库边读历史」不至于互相阻塞；
//   - busy_timeout(10000)：并发写排队等锁的预算。用户可能同时开着几个会话，
//     5s 在长事务前不够用，表现为「本地数据库正被占用」；
//   - _txlock=immediate：**关键项**。deferred 事务的「先 SELECT 求边界、再 DELETE」
//     在 WAL 下会撞 SQLITE_BUSY_SNAPSHOT：读时建立快照，期间别的连接提交了写，
//     本事务升级为写时快照已过期，直接报 BUSY，且 busy_timeout 对它**无效**
//     （它需要的不是等待而是回滚重试）。immediate 让事务一开始就取写锁，
//     busy_timeout 才真正生效。回归测试：TestDeferredTransactionWriteConflict。
const clientParameters = "_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_txlock=immediate"

// Store 是持久化门面。
type Store struct {
	db *sql.DB
}

// execer 让单条写入也能复用调用方的事务。
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Open 打开（并在缺失时创建）数据目录下的 SQLite 数据库。
func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create data dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?%s",
		filepath.ToSlash(filepath.Join(dataDir, "agent.db")), clientParameters)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open database: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: apply schema: %w", err)
	}
	// 旧库的 CREATE TABLE IF NOT EXISTS 不会补列，需要逐列对齐一次。
	if err := ensureColumns(context.Background(), db, columnAdditions); err != nil {
		db.Close()
		return nil, err
	}
	// 旧模型只有一份声明（包括用户明确关闭的空集），只归属升级时的协议。
	if _, err := db.Exec(`UPDATE models SET native_tools = json_object(
		COALESCE(NULLIF(trim(p.protocol), ''), ?),
		json((SELECT json_group_array(value) FROM json_each(json_array(?, ?))
		 WHERE instr(',' || replace(models.capabilities, ' ', '') || ',', ',' || value || ',') > 0)))
		FROM providers p WHERE p.id = models.provider_id AND models.native_tools = ''`,
		config.ProtocolOpenAIChat, config.CapabilityWebSearch, config.CapabilityReadURL); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: bind legacy native tools to protocol: %w", err)
	}
	// 预设的 UPSERT 使用新增字段，必须在旧库补列之后运行。
	if _, err := db.Exec(modelCapabilityCatalogSQL, false); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: initialize model capability catalog: %w", err)
	}
	if err := initializeGenerationPresets(context.Background(), db, false); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: initialize generation presets: %w", err)
	}
	if err := seedProgrammingPrompt(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	// 旧版本的压缩边界可能停在轮次中间，回放会被上游以协议错误拒绝。
	if err := repairSummarizedBoundaries(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: set schema version: %w", err)
	}
	return &Store{db: db}, nil
}

// Close 释放数据库连接。
func (s *Store) Close() error {
	return s.db.Close()
}

// Provider 是一个模型供应商。
type Provider struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"-"`
	// Protocol 是请求协议，空串表示 OpenAI chat。
	//
	// 协议决定请求形状与推理参数，不能靠 BaseURL 推测。
	Protocol  string                  `json:"protocol"`
	Responses config.ResponsesOptions `json:"responses"`
	CreatedAt int64                   `json:"createdAt"`
	UpdatedAt int64                   `json:"updatedAt"`
}

// Model 是供应商下的一个可用模型。
type Model struct {
	ID            string `json:"id"`
	ProviderID    string `json:"providerId"`
	Name          string `json:"name"`
	Label         string `json:"label"`
	ContextWindow int    `json:"contextWindow"`
	// MaxOutputTokens 是该模型单次回复的输出预算，0 表示不指定。
	//
	// 输出预算覆盖思考、正文与工具参数三者之和，因此思考重的模型给得太小会
	// 在正文开始前耗尽预算，客户端只看到一条几乎为空的回复。
	MaxOutputTokens int    `json:"maxOutputTokens"`
	Reasoning       string `json:"reasoning"`
	// Capabilities 记录模型输入模态和可选能力，逗号分隔（如 text,image,web_search）。
	//
	// 它直接决定请求怎么组装：勾了 image 才会把附件编成 base64 的
	// image_url 部分发给模型；没勾就只发文本，避免给不支持的模型
	// 塞图片而只拿到一个来自服务端的 400。
	Capabilities string `json:"capabilities"`
	// NativeTools 单独保存各协议的声明；界面只接收本协议投影后的 Capabilities。
	NativeTools config.NativeToolMap `json:"-"`
	CreatedAt   int64                `json:"createdAt"`
}

// Session 是会话元信息。
type Session struct {
	ID                 string             `json:"id"`
	Title              string             `json:"title"`
	ProviderID         string             `json:"providerId"`
	ModelID            string             `json:"modelId"`
	PromptID           string             `json:"promptId"`
	Reasoning          string             `json:"reasoning"`
	Approval           string             `json:"approval"`
	WebSearch          bool               `json:"webSearch"`
	EnabledNativeTools config.NativeTools `json:"enabledNativeTools"`
	// CompactionProviderID / CompactionModelID 是压缩摘要专用的模型。
	// 同时为空表示跟随会话当前模型（而不是“没有模型”）。
	CompactionProviderID string `json:"compactionProviderId"`
	CompactionModelID    string `json:"compactionModelId"`
	// CompactionSync 只影响摘要请求。新旧会话默认都使用流式。
	CompactionSync bool `json:"compactionSync"`
	// ContextUsed 是最近一次请求的上下文占用水位（token）。
	//
	// 不能用累计 prompt_tokens：它是历史总和，压缩后也不会回落，
	// 用它当水位会让用户看到“压缩成功但占用没变”。
	ContextUsed int `json:"contextUsed"`
	// WorkDir 是创建会话时快照的工作目录。
	// 空串表示沿用当时的全局默认值，读取时必须走 chat.Service.effectiveWorkDir 回落，
	// 不能让调用方自行猜默认目录。
	WorkDir string `json:"workDir"`
	// UseDefaultDir 记录创建入口，用于侧栏分组。实际目录始终取 WorkDir 快照。
	UseDefaultDir bool `json:"useDefaultDir"`
	Pinned        bool `json:"pinned"`
	Archived      bool `json:"archived"`
	// 仅在会话列表里填充，改名、置顶等操作不能触发未读。
	LastReplyAt int64 `json:"lastReplyAt"`
	Running     bool  `json:"running"`
	CreatedAt   int64 `json:"createdAt"`
	UpdatedAt   int64 `json:"updatedAt"`
}

// SubAgent 是一个可复用的子代理定义。
//
// 它只描述「用什么模型、什么系统提示词」，不持有运行期状态：
// 同一份定义可以被任意会话重复使用，每次运行都在新上下文里启动。
type SubAgent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ProviderID  string `json:"providerId"`
	ModelID     string `json:"modelId"`
	Instruction string `json:"instruction"`
	AllowBash   bool   `json:"allowBash"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
}

// ApprovalRecord 是一次工具审批的审计记录。
type ApprovalRecord struct {
	ID          string `json:"id"`
	SessionID   string `json:"sessionId"`
	RequestID   string `json:"requestId"`
	ToolName    string `json:"toolName"`
	Policy      string `json:"policy"`
	Arguments   string `json:"arguments"`
	Approved    bool   `json:"approved"`
	AlwaysAllow bool   `json:"alwaysAllow"`
	Reason      string `json:"reason"`
	CreatedAt   int64  `json:"createdAt"`
}

// ToolCall 是一条持久化的工具调用请求。
//
// 字段与模型协议中的 tool_calls 对齐，回放历史时据此重建助手消息。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	// Replay 只写入 SQLite，不随 Wails 消息或 transcript 导出。
	Replay *ToolReplay `json:"-"`
}

// ToolReplay 仅保留工具续调所需的字段，不持久化任意 SDK Extra。
type ToolReplay struct {
	Protocol        string                  `json:"protocol,omitempty"`
	GeminiSignature []byte                  `json:"geminiSignature,omitempty"`
	ResponseItemID  string                  `json:"responseItemId,omitempty"`
	Reasoning       []ResponseReasoningItem `json:"reasoning,omitempty"`
}

// ResponseReasoningItem 按原顺序记录密文、时钟与助手消息分段。旧记录无 type，仍表示密文。
type ResponseReasoningItem struct {
	ID              string          `json:"id"`
	Type            string          `json:"type,omitempty"`
	Encrypted       string          `json:"encrypted,omitempty"`
	CallID          string          `json:"callId,omitempty"`
	Time            string          `json:"time,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	Phase           string          `json:"phase,omitempty"`
	TextBytes       int             `json:"textBytes,omitempty"`       // 只记录在助手正文中的长度，不复制正文。
	DeepSeekPayload json.RawMessage `json:"deepSeekPayload,omitempty"` // DeepSeek 续调需要的完整推理或网页输出项。
}

type storedToolCall struct {
	ToolCall
	Metadata *ToolReplay `json:"metadata,omitempty"`
}

// 只有独立续跑的首条通知是轮首；其余结果属于已有轮次，不能切开工具记录。
const RoleTask = "task"

// RoleSteer 是当前执行中的用户补充输入，不是下一次执行的轮首。
const RoleSteer = "steer"

const RoleTaskResult = "task_result"

func isTurnStart(role string) bool { return role == "user" || role == RoleTask }

// Message 是一条持久化的会话消息。
type Message struct {
	ScheduleDeliveryID string                  `json:"-"` // 仅写入时使用；回执和消息同事务提交。
	ScheduleSources    []events.ScheduleSource `json:"scheduleSources,omitempty"`
	ID                 string                  `json:"id"`
	SessionID          string                  `json:"sessionId"`
	Seq                int64                   `json:"seq"`
	Role               string                  `json:"role"`
	Content            string                  `json:"content"`
	Reasoning          string                  `json:"reasoning"`
	ToolName           string                  `json:"toolName"`
	ToolCallID         string                  `json:"toolCallId"`
	ToolCalls          []ToolCall              `json:"toolCalls"`
	// 最后一次函数调用之后（或没有函数调用时）的持久化推理项，只在同协议回放。
	ResponseTail []ResponseReasoningItem `json:"-"`
	// Feedback 是用户对这条回复的评价：good / bad / 空串（未评价）。
	Feedback string `json:"feedback"`
	// PromptTokens 是模型回报的输入 token 数，0 表示未回报。
	PromptTokens int64 `json:"promptTokens"`
	// ContextTokens 仅供模型回放：NULL 兼容旧库，用输入/输出还原；0 明确没有有效锚点。
	// 独立于累计费用，既能保留单独上报的 total，也能在删除可见历史后作废。
	ContextTokens *int  `json:"-"`
	CachedTokens  int64 `json:"cachedTokens"`
	cacheUnknown  bool
	ResponseCounters
	CacheDiagnostic *CacheDiagnostic `json:"cacheDiagnostic,omitempty"`
	inheritedUsage  bool             // 分支保留原请求用量供历史估算，但不重复计费。
	// CompletionTokens 是模型回报的输出 token 数，0 表示未回报。
	CompletionTokens int64 `json:"completionTokens"`
	// Attachments 是随消息一起发送的图片附件（不存原始 base64）。
	//
	// 只存 MIME 类型与尺寸，二进制放在会话文件里，回放时按需读回来。
	Attachments []Attachment `json:"attachments"`
	// Searches 只供界面查看，不参与模型历史回放。
	Searches []events.SearchRecord `json:"searches,omitempty"`
	// Codex 原生执行已完成，不能合成可回放的 tool_calls。
	NativeItems []events.Tool `json:"nativeItems,omitempty"`
	// 流中途追加时，助手行可能晚于引导落库。分界只供显示，不参与模型回放。
	SteeringBefore *events.SteeringBoundary `json:"steeringBefore,omitempty"`
	// Task 仅用于 role=task。输出放在 Content，元数据区分任务结局与后续模型回合的结局。
	Task *events.TaskNotice `json:"task,omitempty"`
	// Stopped 标记这条助手消息所属的回合是被用户主动停止的。
	//
	// 它随消息落库，回放时用户能看到「已停止」而不是「完成」；
	// 只靠内存里的运行登记或 done 事件都无法跨挂载/跨重启存活。
	Stopped bool `json:"stopped"`
	// Continued 记录引导打断或排队接力，后续是否又有用户消息不能作为推断依据。
	Continued bool `json:"continued"`
	// Error 是这一轮失败的文案，空串表示没失败。
	//
	// 必须落库：失败只活在内存气泡里的话，用户切走再回来（或重启）
	// 看到的会是「完成」，而实际那一轮什么都没产出。
	Error     string `json:"error"`
	CreatedAt int64  `json:"createdAt"`
}

// Attachment 是一条附件的元信息。
//
// 只描述文件本身，不包含二进制：模型拿到的是名字、类型、大小与路径，
// 附件用工作区副本供工具跨轮访问，媒体仍由 media 工具按需注入。
// Path 是相对于数据目录的路径，避免库里写入绝对路径导致数据目录整体搬迁后失效。
type Attachment struct {
	// ID 是数据目录下的文件名（不含扩展名）。
	ID string `json:"id"`
	// Name 是用户附上时的原始文件名，仅用于展示与模型识别。
	Name string `json:"name"`
	// MimeType 是文件的实际 MIME 类型（image/png 等）。
	MimeType string `json:"mimeType"`
	// Path 是相对于数据目录的存储路径。
	Path string `json:"path"`
	// WorkspacePath 是已发送附件相对会话工作区的副本路径；历史原件仍使用 Path。
	WorkspacePath string `json:"workspacePath,omitempty"`
	// Bytes 是原始字节数，用于界面展示与体积上限校验。
	Bytes int64 `json:"bytes"`
}

// CreateProvider 新建供应商。
func (s *Store) CreateProvider(ctx context.Context, p Provider) (Provider, error) {
	if config.Protocol(p.Protocol) == retiredClaudeCLI {
		return Provider{}, ErrProviderRetired
	}
	// 仅新建且未指定模式时默认 Developer。读取和更新旧库的空值仍表示原生。
	if p.Responses.InstructionMode == "" && config.SupportsDeveloperInstructions(p.Protocol) {
		p.Responses.InstructionMode = config.InstructionDeveloper
	}
	var err error
	p.Responses, err = p.Responses.ForProtocol(p.Protocol)
	if err != nil {
		return Provider{}, err
	}
	if err := s.validateCodexAccount(ctx, p.Responses.CodexAccountID); err != nil {
		return Provider{}, err
	}
	if config.IsCLI(p.Protocol) && p.Responses.CLIAuth != config.CLIAuthKey {
		p.APIKey, p.BaseURL = "", ""
	}
	now := time.Now().UnixMilli()
	p.CreatedAt = now
	p.UpdatedAt = now
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO providers (id, name, base_url, api_key, protocol, responses_transport, responses_cache_ttl, responses_diagnostics, instruction_mode, cli_auth, codex_account_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.BaseURL, p.APIKey, p.Protocol, p.Responses.Transport, p.Responses.CacheTTL, p.Responses.Diagnostics, p.Responses.InstructionMode, p.Responses.CLIAuth, p.Responses.CodexAccountID, p.CreatedAt, p.UpdatedAt); err != nil {
		return Provider{}, fmt.Errorf("store: create provider: %w", err)
	}
	return p, nil
}

// UpdateProvider 更新供应商的名称、地址、协议与凭据。
//
// 同一 CLI 协议和显式端点下不填密钥保留旧值；切换来源不沿用。HTTP 仍按原规则保留。
func (s *Store) UpdateProvider(ctx context.Context, p Provider) error {
	if config.Protocol(p.Protocol) == retiredClaudeCLI {
		return ErrProviderRetired
	}
	opts, err := p.Responses.ForProtocol(p.Protocol)
	if err != nil {
		return err
	}
	if err := s.validateCodexAccount(ctx, opts.CodexAccountID); err != nil {
		return err
	}
	clear := config.IsCLI(p.Protocol) && opts.CLIAuth != config.CLIAuthKey
	if clear {
		p.BaseURL, p.APIKey = "", ""
	}
	_, err = s.db.ExecContext(ctx, `UPDATE providers SET name = ?, base_url = ?, protocol = ?,
	 responses_transport = ?, responses_cache_ttl = ?, responses_diagnostics = ?, instruction_mode = ?, cli_auth = ?, codex_account_id = ?,
	 api_key = CASE WHEN ? THEN '' WHEN ? <> '' THEN ?
	   WHEN cli_auth = '' AND ? = '' THEN api_key
	   WHEN cli_auth = ? AND protocol = ? AND base_url = ? THEN api_key ELSE '' END,
	 updated_at = ? WHERE id = ?`,
		p.Name, p.BaseURL, p.Protocol, opts.Transport, opts.CacheTTL, opts.Diagnostics, opts.InstructionMode, opts.CLIAuth, opts.CodexAccountID,
		clear, p.APIKey, p.APIKey, opts.CLIAuth, opts.CLIAuth, p.Protocol, p.BaseURL, time.Now().UnixMilli(), p.ID)
	if err != nil {
		return fmt.Errorf("store: update provider: %w", err)
	}
	return nil
}

// ClearProviderKey 清空供应商的 API 密钥。
//
// 单独成方法而不是复用 UpdateProvider：那里空密钥表示「保留原值」，
// 用同一个入口表达完全相反的语义会看错。
func (s *Store) ClearProviderKey(ctx context.Context, providerID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE providers SET api_key = '', updated_at = ? WHERE id = ?`,
		time.Now().UnixMilli(), providerID)
	if err != nil {
		return fmt.Errorf("store: clear provider key: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: clear provider key: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: provider %q: %w", providerID, ErrNotFound)
	}
	return nil
}

// DeleteProvider 删除供应商，并清理其模型与引用它的会话设置。
func (s *Store) DeleteProvider(ctx context.Context, providerID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete provider: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM models WHERE provider_id = ?`, providerID); err != nil {
		return fmt.Errorf("store: delete provider models: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET provider_id = '', model_id = '' WHERE provider_id = ?`,
		providerID); err != nil {
		return fmt.Errorf("store: detach sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM providers WHERE id = ?`, providerID); err != nil {
		return fmt.Errorf("store: delete provider: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete provider: %w", err)
	}
	return nil
}

// 旧记录只保留历史引用；不迁移凭据，也不将旧协议解释为 HTTP 协议。
const retiredClaudeCLI = "claude-cli"

var ErrProviderRetired = errors.New("Claude Code 供应商已移除，请重新选择模型")

// GetProvider 读取单个可用供应商。
func (s *Store) GetProvider(ctx context.Context, providerID string) (Provider, error) {
	var p Provider
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, base_url, api_key, protocol, responses_transport, responses_cache_ttl, responses_diagnostics, instruction_mode, cli_auth, codex_account_id, created_at, updated_at FROM providers WHERE id = ?`,
		providerID).Scan(&p.ID, &p.Name, &p.BaseURL, &p.APIKey, &p.Protocol, &p.Responses.Transport, &p.Responses.CacheTTL, &p.Responses.Diagnostics, &p.Responses.InstructionMode, &p.Responses.CLIAuth, &p.Responses.CodexAccountID, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Provider{}, fmt.Errorf("store: provider %q: %w", providerID, ErrNotFound)
	}
	if err != nil {
		return Provider{}, fmt.Errorf("store: get provider: %w", err)
	}
	if config.Protocol(p.Protocol) == retiredClaudeCLI {
		return Provider{}, ErrProviderRetired
	}
	return p, nil
}

// ListProviders 按创建时间正序返回可用供应商。
func (s *Store) ListProviders(ctx context.Context) ([]Provider, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, base_url, api_key, protocol, responses_transport, responses_cache_ttl, responses_diagnostics, instruction_mode, cli_auth, codex_account_id, created_at, updated_at FROM providers WHERE trim(protocol) <> ? ORDER BY created_at ASC`, retiredClaudeCLI)
	if err != nil {
		return nil, fmt.Errorf("store: list providers: %w", err)
	}
	defer rows.Close()

	var out []Provider
	for rows.Next() {
		var p Provider
		if err := rows.Scan(&p.ID, &p.Name, &p.BaseURL, &p.APIKey, &p.Protocol, &p.Responses.Transport, &p.Responses.CacheTTL, &p.Responses.Diagnostics, &p.Responses.InstructionMode, &p.Responses.CLIAuth, &p.Responses.CodexAccountID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan provider: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate providers: %w", err)
	}
	return out, nil
}

// CountProviders 返回可用供应商数量。
func (s *Store) CountProviders(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM providers WHERE trim(protocol) <> ?`, retiredClaudeCLI).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count providers: %w", err)
	}
	return count, nil
}

// CreateModel 新增模型。同一 provider 下 model_name 不可重复。
func (s *Store) CreateModel(ctx context.Context, m Model) (Model, error) {
	m.CreatedAt = time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO models (id, provider_id, model_name, label, context_window, max_output_tokens, reasoning, capabilities, native_tools, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ProviderID, m.Name, m.Label, m.ContextWindow, m.MaxOutputTokens, m.Reasoning, m.Capabilities, m.NativeTools, m.CreatedAt); err != nil {
		return Model{}, fmt.Errorf("store: create model: %w", err)
	}
	return m, nil
}

// UpdateModel 更新模型参数。
func (s *Store) UpdateModel(ctx context.Context, m Model) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE models SET label = ?, context_window = ?, max_output_tokens = ?, reasoning = ?, capabilities = ?, native_tools = ? WHERE id = ?`,
		m.Label, m.ContextWindow, m.MaxOutputTokens, m.Reasoning, m.Capabilities, m.NativeTools, m.ID); err != nil {
		return fmt.Errorf("store: update model: %w", err)
	}
	return nil
}

// DeleteModel 删除模型，并把引用它的会话模型设置清空。
func (s *Store) DeleteModel(ctx context.Context, modelID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete model: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET model_id = '' WHERE model_id = ?`, modelID); err != nil {
		return fmt.Errorf("store: detach sessions from model: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM models WHERE id = ?`, modelID); err != nil {
		return fmt.Errorf("store: delete model: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete model: %w", err)
	}
	return nil
}

// DeleteModels 在同一事务内删除指定供应商的模型并解除会话引用。
// 用 json_each 传递整批 ID，不按模型反复扫描 sessions，也不受 SQL 占位符数量限制。
func (s *Store) DeleteModels(ctx context.Context, providerID string, modelIDs []string) error {
	ids, err := json.Marshal(modelIDs)
	if err != nil {
		return fmt.Errorf("store: encode model IDs: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete models: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`DELETE FROM models WHERE provider_id = ? AND id IN (SELECT value FROM json_each(?))`,
		providerID, string(ids))
	if err != nil {
		return fmt.Errorf("store: delete models: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: count deleted models: %w", err)
	}
	// 选择过期或混入其他供应商的模型时，整批回滚，不能按未核实的 ID 解除会话引用。
	if deleted != int64(len(modelIDs)) {
		return fmt.Errorf("store: selected models for provider %q: %w", providerID, ErrNotFound)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET model_id = '' WHERE model_id IN (SELECT value FROM json_each(?))`, string(ids)); err != nil {
		return fmt.Errorf("store: detach sessions from models: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete models: %w", err)
	}
	return nil
}

// GetModel 读取单个模型。
func (s *Store) GetModel(ctx context.Context, modelID string) (Model, error) {
	var m Model
	err := s.db.QueryRowContext(ctx,
		`SELECT id, provider_id, model_name, label, context_window, max_output_tokens, reasoning, capabilities, native_tools, created_at
		 FROM models WHERE id = ?`, modelID).Scan(
		&m.ID, &m.ProviderID, &m.Name, &m.Label, &m.ContextWindow, &m.MaxOutputTokens, &m.Reasoning, &m.Capabilities, &m.NativeTools, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Model{}, fmt.Errorf("store: model %q: %w", modelID, ErrNotFound)
	}
	if err != nil {
		return Model{}, fmt.Errorf("store: get model: %w", err)
	}
	return m, nil
}

// ListModels 返回某个供应商下的模型。
func (s *Store) ListModels(ctx context.Context, providerID string) ([]Model, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, provider_id, model_name, label, context_window, max_output_tokens, reasoning, capabilities, native_tools, created_at
		 FROM models WHERE provider_id = ? AND provider_id NOT IN (SELECT id FROM providers WHERE trim(protocol) = ?)
         ORDER BY created_at ASC`, providerID, retiredClaudeCLI)
	if err != nil {
		return nil, fmt.Errorf("store: list models: %w", err)
	}
	defer rows.Close()
	return scanModels(rows)
}

// ListAllModels 返回可用供应商的模型，按供应商聚合使用。
func (s *Store) ListAllModels(ctx context.Context) ([]Model, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, provider_id, model_name, label, context_window, max_output_tokens, reasoning, capabilities, native_tools, created_at
		 FROM models WHERE provider_id NOT IN (SELECT id FROM providers WHERE trim(protocol) = ?)
         ORDER BY created_at ASC`, retiredClaudeCLI)
	if err != nil {
		return nil, fmt.Errorf("store: list all models: %w", err)
	}
	defer rows.Close()
	return scanModels(rows)
}

// scanModels 把结果集扫描为模型切片。
func scanModels(rows *sql.Rows) ([]Model, error) {
	var out []Model
	for rows.Next() {
		var m Model
		if err := rows.Scan(&m.ID, &m.ProviderID, &m.Name, &m.Label,
			&m.ContextWindow, &m.MaxOutputTokens, &m.Reasoning, &m.Capabilities, &m.NativeTools, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan model: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate models: %w", err)
	}
	return out, nil
}

// CreateSession 新建会话。
func (s *Store) CreateSession(ctx context.Context, sess Session) (Session, error) {
	return s.createSession(ctx, sess, nil)
}

// CreateSessionWithPreferences 在同一事务中创建会话及其初始偏好。
func (s *Store) CreateSessionWithPreferences(ctx context.Context, sess Session, prefs SessionPreferences) (Session, error) {
	return s.createSession(ctx, sess, &prefs)
}

func (s *Store) createSession(ctx context.Context, sess Session, prefs *SessionPreferences) (Session, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, fmt.Errorf("store: begin create session: %w", err)
	}
	defer tx.Rollback()

	created, err := s.createSessionTx(ctx, tx, sess)
	if err != nil {
		return Session{}, err
	}
	if prefs != nil {
		if err := writeSessionExtra(ctx, tx, created.ID, "preferences", *prefs); err != nil {
			return Session{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Session{}, fmt.Errorf("store: commit create session: %w", err)
	}
	return created, nil
}

// createSessionTx 在事务内插入会话，时间戳统一取当前时间。
func (s *Store) createSessionTx(ctx context.Context, tx *sql.Tx, sess Session) (Session, error) {
	now := time.Now().UnixMilli()
	sess.CreatedAt = now
	sess.UpdatedAt = now
	if sess.WebSearch {
		sess.EnabledNativeTools |= config.NativeSearch
	}
	sess.WebSearch = sess.EnabledNativeTools&config.NativeSearch != 0
	tools, err := json.Marshal(sess.EnabledNativeTools)
	if err != nil {
		return Session{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sessions (id, title, provider_id, model_id, reasoning, approval, web_search, enabled_native_tools, work_dir, use_default_dir,
		                      compaction_provider_id, compaction_model_id, compaction_sync, context_used,
		                      prompt_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.Title, sess.ProviderID, sess.ModelID, sess.Reasoning, sess.Approval, sess.WebSearch, string(tools),
		sess.WorkDir, sess.UseDefaultDir, sess.CompactionProviderID, sess.CompactionModelID, sess.CompactionSync, sess.ContextUsed,
		sess.PromptID, sess.CreatedAt, sess.UpdatedAt); err != nil {
		return Session{}, fmt.Errorf("store: create session: %w", err)
	}
	return sess, nil
}

// ListSessions 按置顶优先、创建时间倒序（最新建的在最上面）列出会话。
//
// 排序基准是 created_at，**不是 updated_at**：模型回复会刷新 updated_at，
// 用它排序会让会话列表在对话过程中不断跳位置，用户找不到刚刚那条。
// 方向仍保持「新的在上面」（与原行为一致），只把排序键从活动时间换成创建时间。
// 同一毫秒创建（批量导入）时用 id 兜底，保证顺序稳定可重复。
func (s *Store) ListSessions(ctx context.Context) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, provider_id, model_id, reasoning, approval, web_search, enabled_native_tools, work_dir, use_default_dir, pinned, archived,
		        compaction_provider_id, compaction_model_id, compaction_sync, context_used, prompt_id, created_at, updated_at,
		        COALESCE((SELECT created_at FROM messages WHERE session_id = sessions.id AND role = 'assistant' ORDER BY seq DESC LIMIT 1), 0)
		 FROM sessions ORDER BY pinned DESC, created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		var sess Session
		var tools string
		if err := rows.Scan(&sess.ID, &sess.Title, &sess.ProviderID, &sess.ModelID,
			&sess.Reasoning, &sess.Approval, &sess.WebSearch, &tools, &sess.WorkDir, &sess.UseDefaultDir, &sess.Pinned, &sess.Archived,
			&sess.CompactionProviderID, &sess.CompactionModelID, &sess.CompactionSync, &sess.ContextUsed,
			&sess.PromptID, &sess.CreatedAt, &sess.UpdatedAt, &sess.LastReplyAt); err != nil {
			return nil, fmt.Errorf("store: scan session: %w", err)
		}
		if err := sess.decodeNativeTools(tools); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sessions: %w", err)
	}
	return out, nil
}

// GetSession 读取单个会话。
func (s *Store) GetSession(ctx context.Context, sessionID string) (Session, error) {
	var sess Session
	var tools string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, title, provider_id, model_id, reasoning, approval, web_search, enabled_native_tools, work_dir, use_default_dir, pinned, archived,
		        compaction_provider_id, compaction_model_id, compaction_sync, context_used, prompt_id, created_at, updated_at
		 FROM sessions WHERE id = ?`, sessionID).Scan(&sess.ID, &sess.Title, &sess.ProviderID,
		&sess.ModelID, &sess.Reasoning, &sess.Approval, &sess.WebSearch, &tools, &sess.WorkDir, &sess.UseDefaultDir, &sess.Pinned, &sess.Archived,
		&sess.CompactionProviderID, &sess.CompactionModelID, &sess.CompactionSync, &sess.ContextUsed,
		&sess.PromptID, &sess.CreatedAt, &sess.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, fmt.Errorf("store: session %q: %w", sessionID, ErrNotFound)
	}
	if err != nil {
		return Session{}, fmt.Errorf("store: get session: %w", err)
	}
	if err := sess.decodeNativeTools(tools); err != nil {
		return Session{}, err
	}
	return sess, nil
}

// SessionExists 判断会话是否存在。
func (s *Store) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sessions WHERE id = ?`, sessionID).Scan(&count); err != nil {
		return false, fmt.Errorf("store: check session: %w", err)
	}
	return count > 0, nil
}

// SetSessionModel 更新会话使用的供应商、模型与推理级别。
//
// 刻意不写 updated_at：这是「设置变更」而不是「会话有新活动」。
// 触碰它会让会话在列表里跳位（点开就跳），列表顺序应保持稳定。
func (s *Store) SetSessionModel(ctx context.Context, sessionID, providerID, modelID, reasoning string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET provider_id = ?, model_id = ?, reasoning = ? WHERE id = ?`,
		providerID, modelID, reasoning, sessionID); err != nil {
		return fmt.Errorf("store: set session model: %w", err)
	}
	return nil
}

// SetSessionApproval 更新会话的审批模式。同样不触碰 updated_at。
func (s *Store) SetSessionApproval(ctx context.Context, sessionID, approval string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET approval = ? WHERE id = ?`,
		approval, sessionID); err != nil {
		return fmt.Errorf("store: set session approval: %w", err)
	}
	return nil
}

// SetSessionWebSearch 只保存当前会话的搜索偏好，不改变会话排序。
func (s *Store) SetSessionWebSearch(ctx context.Context, sessionID string, enabled bool) error {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	tools := sess.EnabledNativeTools &^ config.NativeSearch
	if enabled {
		tools |= config.NativeSearch
	}
	return s.SetSessionNativeTools(ctx, sessionID, tools)
}

func (sess *Session) decodeNativeTools(raw string) error {
	if raw == "" {
		// 仅旧库空串回落到单一搜索开关；显式 [] 永远表示全部关闭。
		if sess.WebSearch {
			sess.EnabledNativeTools = config.NativeSearch
		}
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &sess.EnabledNativeTools); err != nil {
		return fmt.Errorf("store: decode session native tools: %w", err)
	}
	sess.WebSearch = sess.EnabledNativeTools&config.NativeSearch != 0
	return nil
}

func (s *Store) SetSessionNativeTools(ctx context.Context, sessionID string, tools config.NativeTools) error {
	raw, err := json.Marshal(tools)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET web_search = ?, enabled_native_tools = ? WHERE id = ?`, tools&config.NativeSearch != 0, string(raw), sessionID)
	if err != nil {
		return fmt.Errorf("store: set session native tools: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: check session native tools: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("store: session %q: %w", sessionID, ErrNotFound)
	}
	return nil
}

// SetSessionPinned 设置会话是否置顶。同样不触碰 updated_at。
func (s *Store) SetSessionPinned(ctx context.Context, sessionID string, pinned bool) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET pinned = ? WHERE id = ?`,
		pinned, sessionID); err != nil {
		return fmt.Errorf("store: set session pinned: %w", err)
	}
	return nil
}

// SetSessionArchived 设置会话是否归档。同样不触碰 updated_at。
func (s *Store) SetSessionArchived(ctx context.Context, sessionID string, archived bool) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET archived = ? WHERE id = ?`,
		archived, sessionID); err != nil {
		return fmt.Errorf("store: set session archived: %w", err)
	}
	return nil
}

// SetSessionCompactionModel 设置压缩摘要专用的供应商与模型。
//
// 两者同时传空表示「跟会话当前模型一致」，这是默认语义，不是“未配置”。
// 同样不触碰 updated_at。
func (s *Store) SetSessionCompactionModel(ctx context.Context, sessionID, providerID, modelID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET compaction_provider_id = ?, compaction_model_id = ? WHERE id = ?`,
		providerID, modelID, sessionID)
	if err != nil {
		return fmt.Errorf("store: set session compaction model: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set session compaction model: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: session %q: %w", sessionID, ErrNotFound)
	}
	return nil
}

// SetSessionCompactionSync 独立保存摘要模式，不改变模型或会话排序。
func (s *Store) SetSessionCompactionSync(ctx context.Context, sessionID string, synchronous bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET compaction_sync = ? WHERE id = ?`, synchronous, sessionID)
	if err != nil {
		return fmt.Errorf("store: set compaction mode: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: check compaction mode: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("store: session %q: %w", sessionID, ErrNotFound)
	}
	return nil
}

// SetSessionContextUsed 记录最近一次请求的上下文占用水位。
//
// 每次模型回报用量后回写，压缩后归零；界面直接读它，
// 不需要再用累计 token 逆向推算。
func (s *Store) SetSessionContextUsed(ctx context.Context, sessionID string, used int) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET context_used = ? WHERE id = ?`, used, sessionID); err != nil {
		return fmt.Errorf("store: set session context used: %w", err)
	}
	return nil
}

// ClearMessages 清空会话的全部消息与摘要检查点，返回删除的消息条数。
//
// 摘要与消息必须在同一事务里一起清：只删消息会把摘要边界留在半空，
// 回放时摘要仍然生效但原文早已不在，用户看到的内容与模型看到的历史会彻底不一。
func (s *Store) ClearMessages(ctx context.Context, sessionID string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin clear messages: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, sessionID)
	if err != nil {
		return 0, fmt.Errorf("store: clear messages: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: clear messages: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_extras WHERE session_id=? AND (kind='breakdown' OR kind GLOB 'codex:*')`, sessionID); err != nil {
		return 0, fmt.Errorf("store: clear context breakdown: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET todo_json = '[]', pending_asks = '[]', summary = '', summarized_until = 0, summary_through = 0, context_used = 0, updated_at = ? WHERE id = ?`,
		time.Now().UnixMilli(), sessionID); err != nil {
		return 0, fmt.Errorf("store: reset summary on clear: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit clear messages: %w", err)
	}
	return int(deleted), nil
}

// AppendApproval 记录一次工具审批裁决。
func (s *Store) AppendApproval(ctx context.Context, rec ApprovalRecord) error {
	rec.CreatedAt = time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO approvals (id, session_id, request_id, tool_name, policy, arguments,
		                        approved, always_allow, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.SessionID, rec.RequestID, rec.ToolName, rec.Policy, rec.Arguments,
		rec.Approved, rec.AlwaysAllow, rec.Reason, rec.CreatedAt); err != nil {
		return fmt.Errorf("store: append approval: %w", err)
	}
	return nil
}

// ListApprovals 按时间倒序返回审批记录。
//
// sessionID 为空表示跨会话读取；limit <= 0 时不限制条数。
func (s *Store) ListApprovals(ctx context.Context, sessionID string, limit int) ([]ApprovalRecord, error) {
	query := `SELECT id, session_id, request_id, tool_name, policy, arguments,
	                 approved, always_allow, reason, created_at
	          FROM approvals`
	args := make([]any, 0, 2)
	if sessionID != "" {
		query += ` WHERE session_id = ?`
		args = append(args, sessionID)
	}
	query += ` ORDER BY created_at DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list approvals: %w", err)
	}
	defer rows.Close()

	var out []ApprovalRecord
	for rows.Next() {
		var rec ApprovalRecord
		if err := rows.Scan(&rec.ID, &rec.SessionID, &rec.RequestID, &rec.ToolName, &rec.Policy,
			&rec.Arguments, &rec.Approved, &rec.AlwaysAllow, &rec.Reason, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan approval: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate approvals: %w", err)
	}
	return out, nil
}

// HasMessage 使用不可复用的消息 ID 判断发起任务的轮次是否还在，清空后 seq 可能重复。
func (s *Store) HasMessage(ctx context.Context, sessionID, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE session_id = ? AND id = ?)`, sessionID, id).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("store: check message: %w", err)
	}
	return exists, nil
}

// AppendMessage 追加一条消息并返回带序号的记录。
func (s *Store) AppendMessage(ctx context.Context, msg Message) (Message, error) {
	return s.AppendAfterTurn(ctx, msg, 0)
}

// AppendAfterTurn 只在下一条提问确实落库时标记接续，避免撤单或准备失败留下假状态。
func (s *Store) AppendAfterTurn(ctx context.Context, msg Message, continuedSeq int64) (Message, error) {
	rows, err := s.AppendTurnBatch(ctx, []Message{msg}, continuedSeq)
	if err != nil {
		return Message{}, err
	}
	return rows[0], nil
}

// AppendTurnBatch 在同一事务提交一批连续的通知；任何一条写入失败都不能先确认队头。
func (s *Store) AppendTurnBatch(ctx context.Context, messages []Message, continuedSeq int64) ([]Message, error) {
	if len(messages) == 0 {
		return nil, fmt.Errorf("store: empty message batch")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin append message: %w", err)
	}
	defer tx.Rollback()

	if continuedSeq > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET continued = 1 WHERE session_id = ? AND seq = ?`, messages[0].SessionID, continuedSeq); err != nil {
			return nil, fmt.Errorf("store: mark preceding turn continued: %w", err)
		}
	}
	rows := make([]Message, 0, len(messages))
	for _, msg := range messages {
		if msg.SessionID != messages[0].SessionID {
			return nil, fmt.Errorf("store: mixed session message batch")
		}
		if msg.ScheduleDeliveryID != "" {
			source, err := scheduleSource(ctx, tx, msg.ScheduleDeliveryID)
			if err != nil {
				return nil, err
			}
			msg.ScheduleSources = []events.ScheduleSource{source}
		}
		stored, err := s.appendMessageTx(ctx, tx, msg)
		if err != nil {
			return nil, err
		}
		if msg.ScheduleDeliveryID != "" {
			status := "started"
			if msg.Role == RoleSteer {
				status = "appended"
			}
			if err := confirmScheduleDelivery(ctx, tx, msg.ScheduleDeliveryID, msg.SessionID, status); err != nil {
				return nil, err
			}
		}
		rows = append(rows, stored)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit append message: %w", err)
	}
	return rows, nil
}

// appendMessageTx 在事务内写入一条消息并更新会话时间戳。
//
// 新消息必须超过摘要边界，即使已删除被摘要覆盖的末轮。分支仍可指定紧凑序号。
func (s *Store) appendMessageTx(ctx context.Context, tx *sql.Tx, msg Message) (Message, error) {
	if msg.Seq <= 0 {
		if err := tx.QueryRowContext(ctx,
			`SELECT MAX(summarized_until, summary_through, COALESCE(
			    (SELECT MAX(seq) FROM messages WHERE session_id = sessions.id), 0)) + 1
			 FROM sessions WHERE id = ?`,
			msg.SessionID).Scan(&msg.Seq); err != nil {
			return Message{}, fmt.Errorf("store: next message seq: %w", err)
		}
	}

	encodedToolCalls, err := encodeToolCalls(msg.ToolCalls)
	if err != nil {
		return Message{}, err
	}
	searches, err := encodeSearches(msg.Searches)
	if err != nil {
		return Message{}, err
	}
	encodedAttachments, err := encodeAttachments(msg.Attachments)
	if err != nil {
		return Message{}, err
	}

	var tail string
	if len(msg.ResponseTail) != 0 {
		encoded, err := json.Marshal(msg.ResponseTail)
		if err != nil {
			return Message{}, fmt.Errorf("store: encode response tail: %w", err)
		}
		tail = string(encoded)
	}
	var before string
	if msg.SteeringBefore != nil {
		if msg.Role != RoleSteer {
			return Message{}, fmt.Errorf("store: steering boundary on role %q", msg.Role)
		}
		raw, err := json.Marshal(msg.SteeringBefore)
		if err != nil {
			return Message{}, fmt.Errorf("store: encode steering boundary: %w", err)
		}
		before = string(raw)
	}
	var notice string
	if msg.Task != nil {
		encoded, err := json.Marshal(msg.Task)
		if err != nil {
			return Message{}, fmt.Errorf("store: encode task notice: %w", err)
		}
		notice = string(encoded)
	}
	now := time.Now().UnixMilli()
	if msg.CreatedAt == 0 {
		msg.CreatedAt = now
	}
	var cached any = msg.CachedTokens
	if msg.cacheUnknown {
		cached = nil
	}
	var sources string
	if len(msg.ScheduleSources) > 0 {
		raw, err := json.Marshal(msg.ScheduleSources)
		if err != nil {
			return Message{}, err
		}
		sources = string(raw)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO messages (id, session_id, seq, role, content, reasoning, tool_name, tool_call_id,
		                       tool_calls, attachments, searches, task_notice, feedback, stopped, continued, error, prompt_tokens, completion_tokens, context_tokens, cached_tokens,
		                       cache_write_tokens, cache_write_30m, cache_write_12h, web_search_requests, web_fetch_requests, image_search_requests,
		                       cache_diagnostic, usage_inherited, response_tail, steering_before, schedule_sources, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.ID, msg.SessionID, msg.Seq, msg.Role, msg.Content, msg.Reasoning,
		msg.ToolName, msg.ToolCallID, encodedToolCalls, encodedAttachments, searches, notice, msg.Feedback, msg.Stopped, msg.Continued,
		msg.Error, msg.PromptTokens, msg.CompletionTokens, msg.ContextTokens, cached,
		msg.CacheWriteTokens, msg.CacheWrite30m, msg.CacheWrite12h, msg.WebSearchRequests, msg.WebFetchRequests, msg.ImageSearchRequests,
		msg.CacheDiagnostic.encode(), msg.inheritedUsage, tail, before, sources, msg.CreatedAt); err != nil {
		return Message{}, fmt.Errorf("store: append message: %w", err)
	}
	// 直到新输入确实落库才作废上一轮的恢复入口；工具结果本身不能清除并行提问。
	touch := `UPDATE sessions SET updated_at = ? WHERE id = ?`
	if isTurnStart(msg.Role) {
		touch = `UPDATE sessions SET updated_at = ?, pending_asks = '[]' WHERE id = ?`
	}
	if _, err := tx.ExecContext(ctx, touch, now, msg.SessionID); err != nil {
		return Message{}, fmt.Errorf("store: touch session: %w", err)
	}
	return msg, nil
}

func decodeTaskNotice(raw string, msg *Message) error {
	if raw == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &msg.Task); err != nil {
		return fmt.Errorf("store: decode task notice: %w", err)
	}
	return nil
}

func encodeSearches(records []events.SearchRecord) (string, error) {
	if len(records) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(records)
	if err != nil {
		return "", fmt.Errorf("store: encode searches: %w", err)
	}
	return string(data), nil
}

func decodeSearches(raw string, msg *Message) error {
	if raw == "[]" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &msg.Searches); err != nil {
		return fmt.Errorf("store: decode searches: %w", err)
	}
	return nil
}

// AddFailedToolUsage 在回合收尾时仅补记没有完整助手消息的请求，保留 NULL 与 0 的区别。
func (s *Store) AddFailedToolUsage(ctx context.Context, sessionID string, seq int64, c ResponseCounters) error {
	res, err := s.db.ExecContext(ctx, `UPDATE messages SET
		web_search_requests = COALESCE(COALESCE(web_search_requests,0) + ?, web_search_requests),
		web_fetch_requests = COALESCE(COALESCE(web_fetch_requests,0) + ?, web_fetch_requests),
		image_search_requests = COALESCE(COALESCE(image_search_requests,0) + ?, image_search_requests)
		WHERE session_id = ? AND seq = ?`, c.WebSearchRequests, c.WebFetchRequests, c.ImageSearchRequests, sessionID, seq)
	if err != nil {
		return fmt.Errorf("store: add failed tool usage: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetMessageSearches 在回合结束时一次写入，流式更新期间不反复写库。
func (s *Store) SetMessageSearches(ctx context.Context, sessionID string, seq int64, records []events.SearchRecord) error {
	data, err := encodeSearches(records)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE messages SET searches = ? WHERE session_id = ? AND seq = ?`, data, sessionID, seq)
	if err != nil {
		return fmt.Errorf("store: set message searches: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set message searches: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// encodeToolCalls 把工具调用序列化为 JSON，nil 视为空数组。
func encodeToolCalls(calls []ToolCall) (string, error) {
	if len(calls) == 0 {
		return "[]", nil
	}
	rows := make([]storedToolCall, len(calls))
	for i, call := range calls {
		rows[i] = storedToolCall{ToolCall: call, Metadata: call.Replay}
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return "", fmt.Errorf("store: encode tool calls: %w", err)
	}
	return string(raw), nil
}

// decodeToolCalls 把 JSON 还原为工具调用列表。
func decodeToolCalls(raw string) ([]ToolCall, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var rows []storedToolCall
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		return nil, fmt.Errorf("store: decode tool calls: %w", err)
	}
	calls := make([]ToolCall, len(rows))
	for i, row := range rows {
		calls[i] = row.ToolCall
		calls[i].Replay = row.Metadata
	}
	return calls, nil
}

// encodeAttachments 把附件元信息序列化为 JSON，nil 视为空数组。
func encodeAttachments(items []Attachment) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("store: encode attachments: %w", err)
	}
	return string(raw), nil
}

// decodeAttachments 把 JSON 还原为附件列表。
func decodeAttachments(raw string) ([]Attachment, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var items []Attachment
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, fmt.Errorf("store: decode attachments: %w", err)
	}
	return items, nil
}

// MessagePage 按用户提问分页，包含每轮截至读取时已落库的所有消息。
// NextBeforeSeq 为本页首条消息的序号，下一页不含该消息。
type MessagePage struct {
	Messages      []Message `json:"messages"`
	HasMore       bool      `json:"hasMore"`
	EarlierTurns  int       `json:"earlierTurns"`
	NextBeforeSeq int64     `json:"nextBeforeSeq"`
}

// ListMessages 按序号正序返回会话消息。
func (s *Store) ListMessages(ctx context.Context, sessionID string) ([]Message, error) {
	return s.ListMessagesAfter(ctx, sessionID, 0)
}

// WithoutCacheReport 区分“没有上报缓存信息”与明确上报零命中。
func (m Message) WithoutCacheReport() Message { m.cacheUnknown = true; return m }

// ListMessagesAfter 只解码摘要边界之后需要回放的原文。
func (s *Store) ListMessagesAfter(ctx context.Context, sessionID string, after int64) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+messageColumns+` FROM messages WHERE session_id = ? AND seq > ? ORDER BY seq ASC`, sessionID, after)
	if err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	defer rows.Close()
	return scanMessageRows(rows)
}

// ListMessagesPage 按普通用户消息分页，首次读取传 0。引导和后台续跑跟随最近一次提问，
// 不改变删除、重做和压缩使用的执行边界。页边界、消息和更早轮数来自同一个快照。
func (s *Store) ListMessagesPage(ctx context.Context, sessionID string, beforeSeq int64, turnLimit int) (MessagePage, error) {
	if turnLimit <= 0 {
		turnLimit = 10
	}
	turnLimit = min(turnLimit, 50)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MessagePage{}, fmt.Errorf("store: begin message page: %w", err)
	}
	defer tx.Rollback()
	end := int64(math.MaxInt64)
	if beforeSeq > 0 {
		end = beforeSeq - 1
		// 旧游标可能指向任务、工具结果或助手行。将它所在的展示轮整体排除。
		// 已被删除的游标仍按原序号翻页，不能再跳过它前面的一轮。
		var start int64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((
			SELECT MAX(seq) FROM messages WHERE session_id = ? AND role = 'user' AND seq < ?
		), 0) FROM messages WHERE session_id = ? AND seq = ? AND role <> 'user'`,
			sessionID, beforeSeq, sessionID, beforeSeq).Scan(&start)
		if err == nil {
			end = start - 1
		} else if !errors.Is(err, sql.ErrNoRows) {
			return MessagePage{}, fmt.Errorf("store: align message cursor: %w", err)
		}
	}

	var turns int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE session_id = ? AND role = 'user' AND seq <= ?`,
		sessionID, end).Scan(&turns); err != nil {
		return MessagePage{}, fmt.Errorf("store: count turns: %w", err)
	}
	// 最早一页从头读取，兼容没有提问或第一条提问之前就有消息的旧会话。
	var start int64
	if turns > turnLimit {
		if err := tx.QueryRowContext(ctx, `SELECT seq FROM messages
			WHERE session_id = ? AND role = 'user' AND seq <= ? ORDER BY seq DESC LIMIT 1 OFFSET ?`,
			sessionID, end, turnLimit-1).Scan(&start); err != nil {
			return MessagePage{}, fmt.Errorf("store: find turn boundary: %w", err)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages
		WHERE session_id = ? AND seq BETWEEN ? AND ? ORDER BY seq ASC`, sessionID, start, end)
	if err != nil {
		return MessagePage{}, fmt.Errorf("store: list message page: %w", err)
	}
	messages, err := scanMessageRows(rows)
	closeErr := rows.Close()
	if err != nil {
		return MessagePage{}, err
	}
	if closeErr != nil {
		return MessagePage{}, fmt.Errorf("store: close message page: %w", closeErr)
	}
	if err := tx.Commit(); err != nil {
		return MessagePage{}, fmt.Errorf("store: finish message page: %w", err)
	}
	if len(messages) == 0 {
		return MessagePage{Messages: []Message{}}, nil
	}
	return MessagePage{
		Messages: messages, HasMore: turns > turnLimit, EarlierTurns: max(0, turns-turnLimit),
		NextBeforeSeq: messages[0].Seq,
	}, nil
}

const messageColumns = `id, session_id, seq, role, content, reasoning, tool_name, tool_call_id, tool_calls,
 attachments, searches, task_notice, feedback, stopped, continued, error, prompt_tokens, completion_tokens, context_tokens, cached_tokens,
 cache_write_tokens, cache_write_30m, cache_write_12h, web_search_requests, web_fetch_requests, image_search_requests,
 cache_diagnostic, usage_inherited, response_tail, steering_before, schedule_sources, created_at,
 CASE WHEN role IN ('user','task') THEN (SELECT payload FROM session_extras WHERE session_id=messages.session_id AND kind='codex:items:'||messages.id) END`

func scanMessageRows(rows *sql.Rows) ([]Message, error) {
	var out []Message
	for rows.Next() {
		var (
			msg                           Message
			toolCall                      string
			attachments, searches, notice string
		)
		var cached sql.NullInt64
		var native sql.NullString
		var diagnosis, tail, before, sources string
		if err := rows.Scan(&msg.ID, &msg.SessionID, &msg.Seq, &msg.Role, &msg.Content,
			&msg.Reasoning, &msg.ToolName, &msg.ToolCallID, &toolCall, &attachments, &searches, &notice, &msg.Feedback,
			&msg.Stopped, &msg.Continued, &msg.Error, &msg.PromptTokens, &msg.CompletionTokens, &msg.ContextTokens, &cached,
			&msg.CacheWriteTokens, &msg.CacheWrite30m, &msg.CacheWrite12h, &msg.WebSearchRequests, &msg.WebFetchRequests, &msg.ImageSearchRequests,
			&diagnosis, &msg.inheritedUsage, &tail, &before, &sources, &msg.CreatedAt, &native); err != nil {
			return nil, fmt.Errorf("store: scan message: %w", err)
		}
		msg.CachedTokens, msg.cacheUnknown = cached.Int64, !cached.Valid
		msg.CacheDiagnostic = decodeDiagnostic(diagnosis)
		if sources != "" {
			if err := json.Unmarshal([]byte(sources), &msg.ScheduleSources); err != nil {
				return nil, fmt.Errorf("store: decode schedule sources: %w", err)
			}
		}
		if before != "" {
			if err := json.Unmarshal([]byte(before), &msg.SteeringBefore); err != nil {
				return nil, fmt.Errorf("store: decode steering boundary: %w", err)
			}
		}
		if native.Valid {
			if err := json.Unmarshal([]byte(native.String), &msg.NativeItems); err != nil {
				return nil, fmt.Errorf("store: decode Codex items: %w", err)
			}
		}
		if tail != "" {
			if err := json.Unmarshal([]byte(tail), &msg.ResponseTail); err != nil {
				return nil, fmt.Errorf("store: decode response tail: %w", err)
			}
		}
		calls, err := decodeToolCalls(toolCall)
		if err != nil {
			return nil, err
		}
		if msg.Attachments, err = decodeAttachments(attachments); err != nil {
			return nil, err
		}
		if err := decodeSearches(searches, &msg); err != nil {
			return nil, err
		}
		if err := decodeTaskNotice(notice, &msg); err != nil {
			return nil, err
		}
		msg.ToolCalls = calls
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate messages: %w", err)
	}
	return out, nil
}

// 消息评价取值。
const (
	// FeedbackGood 表示用户认可这条回复。
	FeedbackGood = "good"
	// FeedbackBad 表示用户不认可这条回复。
	FeedbackBad = "bad"
)

// SetMessageFeedback 记录用户对某条消息的评价。
//
// feedback 只允许 good / bad / 空串（清除评价）；空串以外的非法值一律报错，
// 不允许静默写入垃圾值。
func (s *Store) SetMessageFeedback(ctx context.Context, messageID, feedback string) error {
	feedback = strings.TrimSpace(feedback)
	if feedback != "" && feedback != FeedbackGood && feedback != FeedbackBad {
		return fmt.Errorf("store: invalid feedback %q", feedback)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE messages SET feedback = ? WHERE id = ?`, feedback, messageID)
	if err != nil {
		return fmt.Errorf("store: set message feedback: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set message feedback: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}
	return nil
}

// DeleteMessage 删除目标消息所属的整轮消息，返回实际删除条数。
//
// 一轮 = 一条用户消息，加上它之后、下一条用户消息之前的全部助手与工具消息。
// 删除单位是整轮，提问也一起删：
//   - 一次带工具的对话会落多行（助手发起调用 → 工具结果 → 助手最终回答），
//     只删其中一行会留下半轮内容，界面上表现为「删了回复却还剩一段」；
//   - 只删提问会留下没有提问的回答，回放时上下文直接错乱。
//
// 因此无论是点提问还是点回复，被删的都是同一条完整轮次。
//
// 调用方负责拒绝运行中的会话。删除已压缩的原文不改变摘要边界。
func (s *Store) DeleteMessage(ctx context.Context, sessionID, messageID string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin delete message: %w", err)
	}
	defer tx.Rollback()

	var (
		role string
		seq  int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT role, seq FROM messages WHERE session_id = ? AND id = ?`,
		sessionID, messageID).Scan(&role, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("store: read message for delete: %w", err)
	}

	start, end, err := turnBounds(ctx, tx, sessionID, role, seq)
	if err != nil {
		return 0, err
	}
	if err := invalidateDeletedContext(ctx, tx, sessionID, start, end); err != nil {
		return 0, err
	}
	deleted, err := deleteTurnTx(ctx, tx, sessionID, messageID, start, end)
	if err != nil {
		return 0, err
	}
	if deleted == 0 {
		return 0, fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}

	if end == 0 {
		if err := discardPendingAsks(ctx, tx, sessionID); err != nil {
			return 0, err
		}
	}

	// 标题、时间戳保持原样：删一轮消息不是新活动，不应把会话顶到列表最前。
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit delete message: %w", err)
	}
	return deleted, nil
}

// turnBounds 返回目标消息所在轮的闭开区间 [start, end)，end 为 0 表示开到末尾。
//
// start 是这一轮第一条消息的 seq：
//   - 目标本身是用户消息时就是它自己的 seq（不能往前找：上一轮的提问不属于本轮）；
//   - 目标不是用户消息时取「在它之前或就是它的最后一条用户消息」
//     （会话开头就出现孤立助手消息时退回会话最小 seq）。
//
// end 是下一条用户消息的 seq。不能用 seq-1 之类的相邻值代替：
// seq 由 MAX(seq)+1 生成，删过消息后会出现空洞，相邻假设会误删别的轮次。
func turnBounds(ctx context.Context, tx *sql.Tx, sessionID, targetRole string, seq int64) (int64, int64, error) {
	var (
		start, end int64
		wrong      error
	)
	if isTurnStart(targetRole) {
		start = seq
	} else {
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE session_id = ? AND role IN ('user', 'task') AND seq <= ?`,
			sessionID, seq).Scan(&start); err != nil {
			return 0, 0, fmt.Errorf("store: turn start: %w", err)
		}
		if start == 0 {
			wrong = tx.QueryRowContext(ctx,
				`SELECT COALESCE(MIN(seq), 0) FROM messages WHERE session_id = ?`,
				sessionID).Scan(&start)
			if wrong != nil {
				return 0, 0, fmt.Errorf("store: turn start: %w", wrong)
			}
		}
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(seq), 0) FROM messages WHERE session_id = ? AND role IN ('user', 'task') AND seq > ?`,
		sessionID, seq).Scan(&end); err != nil {
		return 0, 0, fmt.Errorf("store: turn end: %w", err)
	}
	if start <= 0 {
		return 0, 0, fmt.Errorf("store: message %q: %w", sessionID, ErrNotFound)
	}
	return start, end, nil
}

// deleteTurnTx 在事务内删掉 [start, end) 区间内的全部消息。
func deleteTurnTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, messageID string,
	start, end int64,
) (int, error) {
	if err := cutCodexTx(ctx, tx, sessionID, start, end, 0); err != nil {
		return 0, err
	}
	var (
		res sql.Result
		err error
	)
	if end > 0 {
		res, err = tx.ExecContext(ctx,
			`DELETE FROM messages WHERE session_id = ? AND seq >= ? AND seq < ?`, sessionID, start, end)
	} else {
		res, err = tx.ExecContext(ctx,
			`DELETE FROM messages WHERE session_id = ? AND seq >= ?`, sessionID, start)
	}
	if err != nil {
		return 0, fmt.Errorf("store: delete turn of %q: %w", messageID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete turn of %q: %w", messageID, err)
	}
	return int(affected), nil
}

// DeleteMessagesAfter 删除会话内序号大于 seq 的全部消息。
func (s *Store) DeleteMessagesAfter(ctx context.Context, sessionID string, seq int64) error {
	return s.truncateMessages(ctx, sessionID, seq, 0)
}

// ResetLastTurn 重做时保留轮首及同批任务结果，原子丢弃旧输出和轮首上的旧结局。
// 首个助手片段前失败的回合也可能有后续引导，不能靠尾部是否为空判断结局存在哪里。
func (s *Store) ResetLastTurn(ctx context.Context, sessionID string, turnSeq, inputEnd int64) error {
	if turnSeq <= 0 || inputEnd < turnSeq {
		return errors.New("store: invalid regeneration boundary")
	}
	return s.truncateMessages(ctx, sessionID, inputEnd, turnSeq)
}

func (s *Store) truncateMessages(ctx context.Context, sessionID string, seq, resetTurnSeq int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 即使调用方预检后边界发生变化，也不能把已经交接的轮次截成半轮。
	var through int64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(summarized_until,summary_through) FROM sessions WHERE id=?`, sessionID).Scan(&through); err != nil {
		return err
	}
	if seq < through || (resetTurnSeq > 0 && resetTurnSeq <= through) {
		return errors.New("store: cannot truncate summarized history")
	}
	if resetTurnSeq > 0 {
		var latest int64
		if err := tx.QueryRowContext(ctx, `SELECT seq FROM messages WHERE session_id = ?
			AND role IN ('user', 'task') ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&latest); err != nil {
			return fmt.Errorf("store: read last turn: %w", err)
		}
		if latest != resetTurnSeq {
			return errors.New("store: last turn changed before regeneration")
		}
	}
	if err := discardPendingAsks(ctx, tx, sessionID); err != nil {
		return err
	}
	if err := cutCodexTx(ctx, tx, sessionID, seq+1, 0, resetTurnSeq); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ? AND seq > ?`, sessionID, seq); err != nil {
		return fmt.Errorf("store: delete messages after %d: %w", seq, err)
	}
	if resetTurnSeq > 0 {
		if err := setEmptyTurnOutcome(ctx, tx, sessionID, resetTurnSeq, false, false, ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BranchSession 把 sourceID 的前 untilSeq 条消息复制成一个新会话，返回新会话 ID。
//
// 复制而不是引用：分支后两个会话各自读写自己的消息，删一边不会影响另一边。
// provider/model/reasoning/approval 从源会话继承，标题由调用方给出。
func (s *Store) BranchSession(ctx context.Context, sourceID, newID, title string, untilSeq int64) (Session, error) {
	source, err := s.GetSession(ctx, sourceID)
	if err != nil {
		return Session{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, fmt.Errorf("store: begin branch session: %w", err)
	}
	defer tx.Rollback()

	created, err := s.createSessionTx(ctx, tx, Session{
		ID:         newID,
		Title:      title,
		ProviderID: source.ProviderID,
		ModelID:    source.ModelID,
		Reasoning:  source.Reasoning,
		Approval:   source.Approval,
		PromptID:   source.PromptID,
		// 分支会话与源会话同属一个工作区，否则复制过来的相对路径会指向别处。
		WorkDir:       source.WorkDir,
		UseDefaultDir: source.UseDefaultDir,
	})
	if err != nil {
		return Session{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_extras(session_id,kind,payload) SELECT ?,kind,payload FROM session_extras WHERE session_id=? AND kind='preferences'`, newID, sourceID); err != nil {
		return Session{}, fmt.Errorf("store: copy session preferences: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO generation_selection(session_id,kind,model_id) SELECT ?,kind,model_id FROM generation_selection WHERE session_id=?`, newID, sourceID); err != nil {
		return Session{}, fmt.Errorf("store: copy generation settings: %w", err)
	}

	// 界面以助手消息的序号分支。额外取紧邻的工具结果，不跨入下一条非工具消息。
	rows, err := tx.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages
 WHERE session_id=? AND seq < COALESCE((SELECT MIN(seq) FROM messages WHERE session_id=? AND seq>? AND role<>'tool'),9223372036854775807)
 ORDER BY seq`, sourceID, sourceID, untilSeq)
	if err != nil {
		return Session{}, fmt.Errorf("store: list branch source messages: %w", err)
	}
	copies, err := scanMessageRows(rows)
	closeErr := rows.Close()
	if err != nil {
		return Session{}, err
	}
	if closeErr != nil {
		return Session{}, fmt.Errorf("store: close branch messages: %w", closeErr)
	}
	if err := copySummaryTx(ctx, tx, sourceID, newID, copies); err != nil {
		return Session{}, err
	}
	inputIDs := make(map[string]string)
	var lastSeq int64
	if len(copies) > 0 {
		lastSeq = copies[len(copies)-1].Seq
	}
	for i := range copies {
		msg := &copies[i]
		original := *msg
		msg.SessionID = newID
		msg.inheritedUsage = true
		msg.Seq = int64(i + 1)
		if msg.Task != nil && msg.Task.OriginID != "" {
			msg.Task.OriginID = inputIDs[msg.Task.OriginID]
		}
		oldID := msg.ID
		msg.ID = uuid.NewString()
		if msg.Role == "user" || msg.Role == RoleTask {
			inputIDs[oldID] = msg.ID
			if err := copyCodexTx(ctx, tx, sourceID, original, *msg, lastSeq); err != nil {
				return Session{}, err
			}
		}
	}
	for _, msg := range copies {
		if _, err := s.appendMessageTx(ctx, tx, msg); err != nil {
			return Session{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Session{}, fmt.Errorf("store: commit branch session: %w", err)
	}
	return created, nil
}

// MessageHit 是一条命中检索关键词的消息。
type MessageHit struct {
	MessageID    string `json:"messageId"`
	SessionID    string `json:"sessionId"`
	SessionTitle string `json:"sessionTitle"`
	Role         string `json:"role"`
	Snippet      string `json:"snippet"`
	CreatedAt    int64  `json:"createdAt"`
}

// SearchMessages 在全部会话正文中检索关键词，按时间倒序返回命中片段。
//
// 只匹配正文 content：思考过程与工具结果往往是大段载荷，
// 把它们纳入检索会让结果里充满无意义的命中。
func (s *Store) SearchMessages(ctx context.Context, keyword string, limit int) ([]MessageHit, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT m.id, m.session_id, s.title, m.role, m.content, m.created_at
		 FROM messages m JOIN sessions s ON s.id = m.session_id
		 WHERE m.content LIKE ? ESCAPE '\'
		 ORDER BY m.created_at DESC, m.seq DESC LIMIT ?`,
		"%"+escapeLike(keyword)+"%", limit)
	if err != nil {
		return nil, fmt.Errorf("store: search messages: %w", err)
	}
	defer rows.Close()

	var out []MessageHit
	for rows.Next() {
		var (
			hit     MessageHit
			content string
		)
		if err := rows.Scan(&hit.MessageID, &hit.SessionID, &hit.SessionTitle,
			&hit.Role, &content, &hit.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan message hit: %w", err)
		}
		hit.Snippet = snippetAround(content, keyword)
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate message hits: %w", err)
	}
	return out, nil
}

// escapeLike 转义 LIKE 的通配符，避免用户输入的 % 与 _ 变成模式。
func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

// snippetAround 截取关键词附近的片段，两侧各保留 30 个字符。
func snippetAround(content, keyword string) string {
	runes := []rune(content)
	lower := strings.ToLower(content)
	index := strings.Index(lower, strings.ToLower(keyword))
	if index < 0 {
		return truncateRunes(runes, 70)
	}
	// Index 返回的是字节位置，换算成字符位置后才能安全切片。
	start := len([]rune(content[:index]))
	const window = 30
	from := start - window
	if from < 0 {
		from = 0
	}
	to := start + len([]rune(keyword)) + window
	if to > len(runes) {
		to = len(runes)
	}
	text := string(runes[from:to])
	if from > 0 {
		text = "…" + text
	}
	if to < len(runes) {
		text += "…"
	}
	return strings.TrimSpace(text)
}

// truncateRunes 保留前 limit 个字符，用于关键词没命中时兜底展示。
func truncateRunes(runes []rune, limit int) string {
	if len(runes) <= limit {
		return strings.TrimSpace(string(runes))
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}

// SessionSummary 是会话的摘要与摘要边界。
type SessionSummary struct {
	Summary         string
	SummarizedUntil int64
	// SummaryThrough 可以落在工具批次之后，但绝不随该轮后续写入而推进。
	SummaryThrough int64
}

func (s SessionSummary) CoveredUntil() int64 {
	return max(s.SummarizedUntil, s.SummaryThrough)
}

// LoadSummary 读取会话摘要。
func (s *Store) LoadSummary(ctx context.Context, sessionID string) (SessionSummary, error) {
	return scanSummary(s.db.QueryRowContext(ctx, summaryQuery, sessionID))
}

const summaryQuery = `SELECT summary, summarized_until, summary_through FROM sessions WHERE id = ?`

func scanSummary(row *sql.Row) (SessionSummary, error) {
	var out SessionSummary
	if err := row.Scan(&out.Summary, &out.SummarizedUntil, &out.SummaryThrough); err != nil {
		return SessionSummary{}, fmt.Errorf("store: load summary: %w", err)
	}
	return out, nil
}

// MarkSummarized 把已落库的消息标记为被摘要覆盖，并保存摘要文本。
//
// 边界与摘要在同一事务内写入；在 summaryBoundaryTx 的保守边界上识别已结束的工具轮。
// 返回本次覆盖到的最大消息序号。
//
// 找不到安全边界（只有 0）时不写库。轮内交接另走 MarkAutoSummary。
func (s *Store) MarkSummarized(ctx context.Context, sessionID, summary string) (int64, error) {
	return s.markSummarized(ctx, sessionID, summary, nil)
}

// MarkSummarySnapshot 用于手动和回合末压缩。只提交与模型输入快照完全一致的
// 整轮边界；截断至更早一轮会使未覆盖的尾部既在新摘要中又出现在下次请求里。
func (s *Store) MarkSummarySnapshot(ctx context.Context, sessionID, summary string, through int64) (int64, error) {
	return s.markSummarized(ctx, sessionID, summary, &through)
}

func (s *Store) markSummarized(ctx context.Context, sessionID, summary string, expected *int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin mark summarized: %w", err)
	}
	defer tx.Rollback()

	lastSeq, err := maxSeqTx(ctx, tx, sessionID, 0)
	if err != nil {
		return 0, err
	}
	if expected != nil && *expected != lastSeq {
		return 0, errors.New("store: summary input changed")
	}
	if lastSeq == 0 {
		return 0, nil
	}

	boundary, err := summaryBoundaryTx(ctx, tx, sessionID, lastSeq)
	if err != nil {
		return 0, err
	}
	// 停止或失败可能发生在工具返回后，结局记在最后一条助手消息上。
	// 该轮已经结束，整批工具结果也已参与摘要，回放时不能再带回旧请求的用量。
	// 仅在写新摘要时检查当前末尾；修复旧边界时不能用后来的结局推断旧摘要范围。
	if boundary < lastSeq {
		var ended bool
		err := tx.QueryRowContext(ctx, `SELECT role = 'assistant' AND (stopped <> 0 OR error <> '' OR continued <> 0)
			FROM messages WHERE session_id = ? AND role NOT IN ('tool', 'task_result') ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&ended)
		if err != nil && err != sql.ErrNoRows {
			return 0, fmt.Errorf("store: read last turn outcome: %w", err)
		}
		if ended {
			boundary = lastSeq
		}
	}
	if boundary == 0 || (expected != nil && boundary != lastSeq) {
		return 0, nil
	}
	if err := commitSummaryTx(ctx, tx, sessionID, SessionSummary{Summary: summary, SummarizedUntil: boundary}); err != nil {
		return 0, fmt.Errorf("store: commit mark summarized: %w", err)
	}
	return boundary, nil
}

// summaryBoundaryTx 求出摘要边界的最大合法取值。
//
// 常规摘要只取 seq > boundary 的消息，因此边界必须落在轮次边界上，
// 让边界之后的第一个消息是用户的提问。停在 tool 或 assistant 行上会让
// 回放以 assistant / tool 开头：上游协议要求第一条非 system 消息是 user
// （Anthropic 适配器直接拒绝整条请求，OpenAI 侧则是一个找不到上下文的孤立回答）。
// 压缩发生在一条轮次的中途（模型正在连续调工具）时，最后一条落库消息
// 往往正是 tool 行，所以这里不能简单取 MAX(seq)。
//
// 两条合法位置：
//   - 最后一条消息就是某轮的最终回答（assistant 且没有待执行的工具调用），
//     整段历史都完整，边界取它；此后新增的内容必然从用户提问开始，边界一直合法；
//   - 否则当前轮还没收尾（最后一条是提问、带工具调用的 assistant 或 tool），
//     边界退到这一轮提问之前，整轮留在回放里——正在进行的轮次本来也不该被摘要吃掉。
//
// lastSeq 是本次计算的范围上限（含）：校验旧库边界时传旧边界本身，
// 这样只能向回退、不会把旧摘要未覆盖的消息也声称盖住。
func summaryBoundaryTx(ctx context.Context, tx *sql.Tx, sessionID string, lastSeq int64) (int64, error) {
	final, err := isTurnFinalTx(ctx, tx, sessionID, lastSeq)
	if err != nil {
		return 0, err
	}
	if final {
		return lastSeq, nil
	}

	lastUser := lastUserSeqTx(ctx, tx, sessionID, lastSeq)
	if lastUser == 0 {
		// 范围里一条用户消息都没有（理论上不该出现）：没有安全边界可用，宁可不盖。
		return 0, nil
	}
	return maxSeqTx(ctx, tx, sessionID, lastUser)
}

// maxSeqTx 返回 sessionID 在 limit 之前（不含 limit 本身，limit 为 0 表示不限）的最大序号。
//
// 不能用 seq-1 之类相邻值代替：seq 由 MAX(seq)+1 生成，删过消息后必然出现空洞。
func maxSeqTx(ctx context.Context, tx *sql.Tx, sessionID string, limit int64) (int64, error) {
	var seq int64
	if limit > 0 {
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE session_id = ? AND seq < ?`,
			sessionID, limit).Scan(&seq); err != nil {
			return 0, fmt.Errorf("store: read summary boundary: %w", err)
		}
		return seq, nil
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE session_id = ?`,
		sessionID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: read summary boundary: %w", err)
	}
	return seq, nil
}

// lastUserSeqTx 返回会话在 limit 以内（含 limit）的最后一条用户消息序号，没有时返回 0。
//
// 必须带上 limit：求的始终是“某个 prefix 内”的最后一个提问，
// 用全表的最后一条会把边界推到范围之外。
func lastUserSeqTx(ctx context.Context, tx *sql.Tx, sessionID string, limit int64) int64 {
	var seq int64
	// 求边界是压缩路径上的旁支，读不到就当作没有用户消息（后退到 0，
	// 即整段回放），不把这一轮压缩整体弄失败。
	_ = tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE session_id = ? AND role IN ('user', 'task') AND seq <= ?`,
		sessionID, limit).Scan(&seq)
	return seq
}

// isTurnFinalTx 报告 seq 对应的消息是否是一条等待收尾的轮次终点。
//
// 只有「assistant 且没有未执行的工具调用」才算最终回答：
// 带 tool_calls 的 assistant 后面必然跟着 tool 行，停在它上面同样会让回放丢掉工具结果。
func isTurnFinalTx(ctx context.Context, tx *sql.Tx, sessionID string, seq int64) (bool, error) {
	var (
		role      string
		toolCalls string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT role, tool_calls FROM messages WHERE session_id = ? AND seq = ?`,
		sessionID, seq).Scan(&role, &toolCalls); err != nil {
		return false, fmt.Errorf("store: read summary boundary message: %w", err)
	}
	if role != "assistant" {
		return false, nil
	}
	calls, err := decodeToolCalls(toolCalls)
	if err != nil {
		return false, err
	}
	return len(calls) == 0, nil
}

// UpdateTitle 更新会话标题。
func (s *Store) UpdateTitle(ctx context.Context, sessionID, title string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`,
		title, time.Now().UnixMilli(), sessionID); err != nil {
		return fmt.Errorf("store: update title: %w", err)
	}
	return nil
}

// SessionUsage 是会话累计的 token 用量。
type SessionUsage struct {
	ResponseCounters
	SessionCount     int64 `json:"sessionCount"`
	UsedSessionCount int64 `json:"usedSessionCount"`
	PromptTokens     int64 `json:"promptTokens"`
	CompletionTokens int64 `json:"completionTokens"`
	CachedTokens     int64 `json:"cachedTokens"`
	CacheInputTokens int64 `json:"cacheInputTokens"`
}

// UsageTotals 汇总会话累计 token 用量。
func (s *Store) UsageTotals(ctx context.Context, sessionID string) (SessionUsage, error) {
	var out SessionUsage
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(cached_tokens), 0)
		 , COALESCE(SUM(prompt_tokens) FILTER (WHERE cached_tokens IS NOT NULL), 0)
   , SUM(cache_write_tokens), SUM(cache_write_30m), SUM(cache_write_12h), SUM(web_search_requests), SUM(web_fetch_requests), SUM(image_search_requests)
		 FROM messages WHERE session_id = ? AND usage_inherited = 0`, sessionID).
		Scan(&out.PromptTokens, &out.CompletionTokens, &out.CachedTokens, &out.CacheInputTokens,
			&out.CacheWriteTokens, &out.CacheWrite30m, &out.CacheWrite12h, &out.WebSearchRequests, &out.WebFetchRequests, &out.ImageSearchRequests); err != nil {
		return SessionUsage{}, fmt.Errorf("store: usage totals: %w", err)
	}
	return out, nil
}

// UsageTotalsAll 汇总全部会话的累计 token 用量。
func (s *Store) UsageTotalsAll(ctx context.Context) (SessionUsage, error) {
	var out SessionUsage
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(cached_tokens), 0)
		 , COALESCE(SUM(prompt_tokens) FILTER (WHERE cached_tokens IS NOT NULL), 0)
   , SUM(cache_write_tokens), SUM(cache_write_30m), SUM(cache_write_12h), SUM(web_search_requests), SUM(web_fetch_requests), SUM(image_search_requests)
		 , (SELECT COUNT(*) FROM sessions), COUNT(DISTINCT session_id) FILTER (WHERE prompt_tokens > 0 OR completion_tokens > 0)
 FROM messages WHERE usage_inherited = 0`).
		Scan(&out.PromptTokens, &out.CompletionTokens, &out.CachedTokens, &out.CacheInputTokens,
			&out.CacheWriteTokens, &out.CacheWrite30m, &out.CacheWrite12h, &out.WebSearchRequests, &out.WebFetchRequests, &out.ImageSearchRequests,
			&out.SessionCount, &out.UsedSessionCount); err != nil {
		return SessionUsage{}, fmt.Errorf("store: usage totals all: %w", err)
	}
	return out, nil
}

// SessionUsageRow 是某个会话的用量明细，供用量页跨会话聚合展示。
type SessionUsageRow struct {
	ResponseCounters
	CacheDiagnostic  *CacheDiagnostic `json:"cacheDiagnostic,omitempty"`
	SessionID        string           `json:"sessionId"`
	Title            string           `json:"title"`
	PromptTokens     int64            `json:"promptTokens"`
	CompletionTokens int64            `json:"completionTokens"`
	CachedTokens     int64            `json:"cachedTokens"`
	CacheInputTokens int64            `json:"cacheInputTokens"`
	Messages         int64            `json:"messages"`
	UpdatedAt        int64            `json:"updatedAt"`
}

// UsageBySession 按用量倒序返回各会话的 token 汇总。
func (s *Store) UsageBySession(ctx context.Context, limit int) ([]SessionUsageRow, error) {
	query := `SELECT s.id, s.title,
	                 COALESCE(SUM(m.prompt_tokens), 0), COALESCE(SUM(m.completion_tokens), 0),
	                 COALESCE(SUM(m.prompt_tokens) FILTER (WHERE m.cached_tokens IS NOT NULL), 0),
	                 COALESCE(SUM(m.cached_tokens), 0), SUM(m.cache_write_tokens), SUM(m.cache_write_30m), SUM(m.cache_write_12h), SUM(m.web_search_requests),
	                 SUM(m.web_fetch_requests), SUM(m.image_search_requests),
                  COALESCE((SELECT cache_diagnostic FROM messages WHERE session_id=s.id AND usage_inherited=0 AND cache_diagnostic <> '' ORDER BY seq DESC LIMIT 1), ''),
                  (SELECT COUNT(*) FROM messages WHERE session_id=s.id), s.updated_at
           FROM sessions s LEFT JOIN messages m ON m.session_id = s.id AND m.usage_inherited=0
	          GROUP BY s.id ORDER BY (COALESCE(SUM(m.prompt_tokens), 0) +
	                                  COALESCE(SUM(m.completion_tokens), 0)) DESC, s.updated_at DESC`
	args := make([]any, 0, 1)
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: usage by session: %w", err)
	}
	defer rows.Close()

	var out []SessionUsageRow
	for rows.Next() {
		var row SessionUsageRow
		var diagnosis string
		if err := rows.Scan(&row.SessionID, &row.Title, &row.PromptTokens, &row.CompletionTokens,
			&row.CacheInputTokens, &row.CachedTokens, &row.CacheWriteTokens, &row.CacheWrite30m, &row.CacheWrite12h, &row.WebSearchRequests,
			&row.WebFetchRequests, &row.ImageSearchRequests, &diagnosis, &row.Messages, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan usage row: %w", err)
		}
		row.CacheDiagnostic = decodeDiagnostic(diagnosis)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate usage rows: %w", err)
	}
	return out, nil
}

// DeleteSession 删除会话及其消息。
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete session: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("store: delete session messages: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM approvals WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("store: delete session approvals: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_subagents WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("store: delete session subagents: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_extras WHERE session_id=?`, sessionID); err != nil {
		return fmt.Errorf("store: delete session extras: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM generation_selection WHERE session_id=?`, sessionID); err != nil {
		return fmt.Errorf("store: delete generation settings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete session: %w", err)
	}
	return nil
}

// Query 子代理（SubAgent）的 CRUD。

// SubAgent 按创建时间正序返回全部子代理定义。
func (s *Store) ListSubAgents(ctx context.Context) ([]SubAgent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, description, provider_id, model_id, instruction, allow_bash, created_at, updated_at
		 FROM subagents ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list subagents: %w", err)
	}
	defer rows.Close()

	var out []SubAgent
	for rows.Next() {
		var item SubAgent
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.ProviderID,
			&item.ModelID, &item.Instruction, &item.AllowBash, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan subagent: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate subagents: %w", err)
	}
	return out, nil
}

// GetSubAgent 读取单个子代理定义。
func (s *Store) GetSubAgent(ctx context.Context, id string) (SubAgent, error) {
	var item SubAgent
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, description, provider_id, model_id, instruction, allow_bash, created_at, updated_at
		 FROM subagents WHERE id = ?`, id).Scan(&item.ID, &item.Name, &item.Description,
		&item.ProviderID, &item.ModelID, &item.Instruction, &item.AllowBash, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SubAgent{}, fmt.Errorf("store: subagent %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return SubAgent{}, fmt.Errorf("store: get subagent: %w", err)
	}
	return item, nil
}

// CreateSubAgent 新增一个子代理定义。
func (s *Store) CreateSubAgent(ctx context.Context, item SubAgent) (SubAgent, error) {
	now := time.Now().UnixMilli()
	item.CreatedAt = now
	item.UpdatedAt = now
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO subagents (id, name, description, provider_id, model_id, instruction, allow_bash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.Name, item.Description, item.ProviderID, item.ModelID, item.Instruction, item.AllowBash,
		item.CreatedAt, item.UpdatedAt); err != nil {
		return SubAgent{}, fmt.Errorf("store: create subagent: %w", err)
	}
	return item, nil
}

// UpdateSubAgent 更新子代理定义。
func (s *Store) UpdateSubAgent(ctx context.Context, item SubAgent) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE subagents SET name = ?, description = ?, provider_id = ?, model_id = ?,
		                      instruction = ?, allow_bash = ?, updated_at = ?
		 WHERE id = ?`,
		item.Name, item.Description, item.ProviderID, item.ModelID, item.Instruction, item.AllowBash,
		time.Now().UnixMilli(), item.ID)
	if err != nil {
		return fmt.Errorf("store: update subagent: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update subagent: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: subagent %q: %w", item.ID, ErrNotFound)
	}
	return nil
}

// DeleteSubAgent 删除子代理定义，并清理引用它的会话关联。
func (s *Store) DeleteSubAgent(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete subagent: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_subagents WHERE subagent_id = ?`, id); err != nil {
		return fmt.Errorf("store: delete subagent links: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM subagents WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete subagent: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete subagent: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: subagent %q: %w", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete subagent: %w", err)
	}
	return nil
}

// ListSessionSubAgents 返回某个会话已启用的子代理 id。
func (s *Store) ListSessionSubAgents(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT subagent_id FROM session_subagents WHERE session_id = ? ORDER BY subagent_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("store: list session subagents: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan session subagent: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate session subagents: %w", err)
	}
	return out, nil
}

// SetSessionSubAgents 整体替换某个会话启用的子代理集合。
//
// 走「先清后插」而不是增量比对：界面上就是一组勾选，
// 整体替换语义最直接，也不会因为漏掉某条删除而留下脏关联。
func (s *Store) SetSessionSubAgents(ctx context.Context, sessionID string, ids []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin set session subagents: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_subagents WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("store: clear session subagents: %w", err)
	}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO session_subagents (session_id, subagent_id) VALUES (?, ?)`,
			sessionID, id); err != nil {
			return fmt.Errorf("store: add session subagent: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit session subagents: %w", err)
	}
	return nil
}

// 全局设置的固定键。只允许这些键，避免把 settings 表当垃圾桶。
const (
	SettingDefaultApproval = "default_approval"
	SettingContextTokens   = "context_tokens"
	SettingDefaultWorkDir  = "work_dir"
	// SettingRetryMax 是单次模型请求的最大重试次数，0 表示不重试。
	SettingRetryMax = "retry_max"
	// SettingRetryDelayMs 是两次重试之间的等待毫秒数。
	SettingRetryDelayMs = "retry_delay_ms"
	// SettingMaxIterations 是单轮模型调用次数上限。
	SettingMaxIterations = "max_iterations"
	// SettingCommandShell 是 bash 工具使用的 shell ID（见 internal/shell）。
	//
	// 存稳定 ID 而不是可执行文件路径：白名单在写入时校验，运行时再解析成
	// 真实路径，换机器或装/卸 shell 后不需要改配置。
	SettingCommandShell = "command_shell"
)

// 重试设置的默认值与间隔上限。
const (
	// DefaultRetryMax 是默认重试次数：偶发的网络抖动与 5xx 通常两三次内恢复。
	DefaultRetryMax = 3
	// DefaultRetryDelayMs 是默认重试间隔（毫秒）。
	DefaultRetryDelayMs = 1000
	// MaxRetryDelayMs 是间隔上界（毫秒）：30 秒一次的等待已经很难接受。
	MaxRetryDelayMs = 30000
)

// Settings 是界面可编辑的全局偏好。
type Settings struct {
	// DefaultApproval 是新建会话时使用的审批档位。
	DefaultApproval string `json:"defaultApproval"`
	// ContextTokens 是全局的压缩触发阈值；会话级模型窗口更大时不覆盖它。
	ContextTokens int `json:"contextTokens"`
	// WorkDir 是用户指定的工作目录；空值表示跟随启动参数/进程目录。
	WorkDir string `json:"workDir"`
	// MaxIterations 限制一轮内的模型生成次数，包含最终回答。
	MaxIterations int `json:"maxIterations"`
	// RetryMax 是单次模型请求的最大重试次数，0 表示失败即报错。
	RetryMax int `json:"retryMax"`
	// RetryDelayMs 是两次重试之间的等待毫秒数。
	RetryDelayMs int `json:"retryDelayMs"`
	// CommandShell 是 bash 工具使用的 shell ID；空值表示平台默认。
	CommandShell string `json:"commandShell"`
}

// LoadSettings 读取全局偏好，缺失的键回退到默认值。
func (s *Store) LoadSettings(ctx context.Context) (Settings, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return Settings{}, fmt.Errorf("store: list settings: %w", err)
	}
	defer rows.Close()

	stored := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Settings{}, fmt.Errorf("store: scan setting: %w", err)
		}
		stored[key] = value
	}
	if err := rows.Err(); err != nil {
		return Settings{}, fmt.Errorf("store: iterate settings: %w", err)
	}

	out := Settings{
		DefaultApproval: config.NormalizeApproval(stored[SettingDefaultApproval]),
		ContextTokens:   0,
		WorkDir:         strings.TrimSpace(stored[SettingDefaultWorkDir]),
		MaxIterations:   config.DefaultMaxIterations,
		RetryMax:        DefaultRetryMax,
		RetryDelayMs:    DefaultRetryDelayMs,
		CommandShell:    strings.TrimSpace(stored[SettingCommandShell]),
	}
	if raw := strings.TrimSpace(stored[SettingMaxIterations]); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > config.MaxIterationsLimit {
			return Settings{}, fmt.Errorf("store: invalid %s %q", SettingMaxIterations, raw)
		}
		out.MaxIterations = n
	}
	// 重试设置缺失（旧库）时保留默认值，而不是回落成 0：
	// 回落成 0 等于默默关掉重试，用户不会知道自己失去了保护。
	if raw, ok := stored[SettingRetryMax]; ok {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			n, err := strconv.Atoi(trimmed)
			if err != nil {
				return Settings{}, fmt.Errorf("store: parse %s %q: %w", SettingRetryMax, raw, err)
			}
			out.RetryMax = n
		}
	}
	if raw, ok := stored[SettingRetryDelayMs]; ok {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			n, err := strconv.Atoi(trimmed)
			if err != nil {
				return Settings{}, fmt.Errorf("store: parse %s %q: %w", SettingRetryDelayMs, raw, err)
			}
			out.RetryDelayMs = n
		}
	}
	if raw, ok := stored[SettingContextTokens]; ok {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" {
			n, err := strconv.Atoi(trimmed)
			if err != nil {
				return Settings{}, fmt.Errorf("store: parse %s %q: %w", SettingContextTokens, raw, err)
			}
			out.ContextTokens = n
		}
	}
	return out, nil
}

// normalizeMaxIterations 兼容旧调用方省略新字段的情况。正式入口 chat.SaveSettings 会严格校验。
func normalizeMaxIterations(value int) int {
	if value <= 0 {
		return config.DefaultMaxIterations
	}
	return value
}

// SaveSettings 在单个事务内写入全部可编辑项。
func (s *Store) SaveSettings(ctx context.Context, in Settings) error {
	pairs := map[string]string{
		SettingDefaultApproval: config.NormalizeApproval(in.DefaultApproval),
		SettingContextTokens:   strconv.Itoa(in.ContextTokens),
		SettingDefaultWorkDir:  strings.TrimSpace(in.WorkDir),
		SettingMaxIterations:   strconv.Itoa(normalizeMaxIterations(in.MaxIterations)),
		SettingRetryMax:        strconv.Itoa(in.RetryMax),
		SettingRetryDelayMs:    strconv.Itoa(in.RetryDelayMs),
		SettingCommandShell:    strings.TrimSpace(in.CommandShell),
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin save settings: %w", err)
	}
	defer tx.Rollback()

	for key, value := range pairs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			return fmt.Errorf("store: save setting %s: %w", key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit save settings: %w", err)
	}
	return nil
}

// SetMessageStopped 回填「这条助手消息所属回合被用户停止」的标记。
//
// 流式助手消息现在会在流结束时就落库（工具执行、尤其审批挂起期间，
// 重挂载要靠它重建工具卡片）。那个时点还没人知道用户会不会停止，
// 因此停止标记只能事后回填；不补这一步，「已停止」回放后就成了「完成」。
func (s *Store) SetMessageStopped(ctx context.Context, messageID string, stopped bool) error {
	value := 0
	if stopped {
		value = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE messages SET stopped = ? WHERE id = ?`, value, messageID)
	if err != nil {
		return fmt.Errorf("store: set message stopped: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set message stopped: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}
	return nil
}

// SetEmptyTurnOutcome 在首个助手片段之前就结束时，状态归属本轮提问。
// 不额外插入 assistant 消息，避免空内容进入下次请求的模型上下文。
func (s *Store) SetEmptyTurnOutcome(ctx context.Context, sessionID string, userSeq int64, stopped, continued bool, failure string) error {
	return setEmptyTurnOutcome(ctx, s.db, sessionID, userSeq, stopped, continued, failure)
}

func setEmptyTurnOutcome(ctx context.Context, db execer, sessionID string, userSeq int64, stopped, continued bool, failure string) error {
	res, err := db.ExecContext(ctx, `UPDATE messages SET stopped = ?, continued = ?, error = ?, searches = '[]',
		web_search_requests = NULL, web_fetch_requests = NULL, image_search_requests = NULL
		WHERE session_id = ? AND seq = ? AND role IN ('user', 'task')`, stopped, continued, failure, sessionID, userSeq)
	if err != nil {
		return fmt.Errorf("store: set empty turn outcome: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set empty turn outcome: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("store: missing user message %d: %w", userSeq, ErrNotFound)
	}
	return nil
}

// MarkMessageContinued 在队列确定接续时补记状态，保留原有的停止和失败标记。
func (s *Store) MarkMessageContinued(ctx context.Context, messageID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE messages SET continued = 1 WHERE id = ? AND role = 'assistant'`, messageID)
	if err != nil {
		return fmt.Errorf("store: mark message continued: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: mark message continued: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}
	return nil
}

// SetMessageError 回填「这一轮失败」的文案。
//
// 与 SetMessageStopped 同理：失败与已生成内容属于同一条事件，
// 但助手消息在流结束时就已经落库了，那时还无人知道后续会否报错。
// 不回填的话，切会话回放时失败的回合会被画成「完成」。
func (s *Store) SetMessageError(ctx context.Context, messageID, message string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE messages SET error = ? WHERE id = ?`, message, messageID)
	if err != nil {
		return fmt.Errorf("store: set message error: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set message error: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("store: message %q: %w", messageID, ErrNotFound)
	}
	return nil
}
