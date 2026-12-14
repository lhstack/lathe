package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestImmediateTransactionSurvivesConcurrentWrite 守护 `_txlock=immediate`。
//
// 本项目的写事务几乎都是「事务内先 SELECT 求边界、再 DELETE/INSERT」
// （DeleteMessage / DeleteMessagesAfter / DeleteSession / BranchSession）。
// 在 WAL + deferred 下这会在并发写入后撞 SQLITE_BUSY_SNAPSHOT，
// 而 busy_timeout 对它无效——界面看到的就是「本地数据库正被占用」。
//
// 这里复现的是真实形状：事务先读、另一个连接提交写、事务再写。
// 启用 _txlock=immediate 后事务一开始就持写锁，第二个连接只能在
// busy_timeout 内排队，第一个事务不会被自己打断。
func TestImmediateTransactionSurvivesConcurrentWrite(t *testing.T) {
	dir := t.TempDir()
	writer, err := Open(dir)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer writer.Close()
	other, err := Open(dir)
	if err != nil {
		t.Fatalf("open other: %v", err)
	}
	defer other.Close()

	ctx := context.Background()
	if _, err := writer.CreateSession(ctx, Session{ID: "s1", Title: "t"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := writer.AppendMessage(ctx, Message{SessionID: "s1", Role: "user", Content: "原有"}); err != nil {
		t.Fatalf("seed message: %v", err)
	}

	tx, err := writer.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE session_id = ?`, "s1").Scan(&count); err != nil {
		t.Fatalf("read inside tx: %v", err)
	}

	// 另一个连接在快照之后尝试写入：immediate 事务已持写锁，它只能排队。
	done := make(chan error, 1)
	go func() {
		_, appendErr := other.AppendMessage(context.Background(), Message{
			SessionID: "s1", Role: "user", Content: "并发写入",
		})
		done <- appendErr
	}()

	// 关键断言：先读后写不再因快照过期失败。
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, "s1"); err != nil {
		t.Fatalf("先读后写的写事务不应冲突，实际 %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	select {
	case appendErr := <-done:
		if appendErr != nil && !isBusyError(appendErr) {
			t.Fatalf("并发写入出现非占用类错误：%v", appendErr)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("并发写入方在锁释放后仍未返回")
	}
}

// TestDeferredTransactionHitsBusySnapshot 记录**为什么**必须用 immediate。
//
// 用一份只设了 WAL 的裸连接复现旧行为：同一个「先读后写」形状，
// 并发写入后写事务报占用类错误，且 busy_timeout 完全不帮忙。
// 这是文档性测试：它一旦变成通过，说明旧路径已不再危险，可以重新评估配置。
func TestDeferredTransactionHitsBusySnapshot(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.ToSlash(filepath.Join(dir, "agent.db"))

	// 故意不设 _txlock：deferred（默认）。
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(200)", dbPath)
	first, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open first: %v", err)
	}
	defer first.Close()
	second, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer second.Close()

	ctx := context.Background()
	if _, err := first.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := first.ExecContext(ctx, `INSERT INTO t (v) VALUES ('seed')`); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	tx, err := first.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&count); err != nil {
		t.Fatalf("read inside tx: %v", err)
	}

	// 第二个连接在快照之后提交写入。
	if _, err := second.ExecContext(ctx, `INSERT INTO t (v) VALUES ('concurrent')`); err != nil {
		t.Fatalf("concurrent insert: %v", err)
	}

	_, writeErr := tx.ExecContext(ctx, `DELETE FROM t`)
	if writeErr == nil {
		t.Fatal("预期 deferred 事务在并发写入后写失败，实际成功——若如此可重新评估 _txlock 配置")
	}
	if !isBusyError(writeErr) {
		t.Fatalf("预期占用类错误，实际 %v", writeErr)
	}
	t.Logf("已复现旧行为（busy_timeout 对快照冲突无效）：%v", writeErr)
}

// isBusyError 判断错误是否属于 SQLite 占用类。
func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	var text = strings.ToLower(err.Error())
	return strings.Contains(text, "database is locked") ||
		strings.Contains(text, "sqlite_busy") ||
		errors.Is(err, sql.ErrConnDone)
}
