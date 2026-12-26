package reqlog

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetentionAtStartupOnlyRemovesExpiredDailyLogs(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	var keep, expire []string
	for _, prefix := range []string{"prompts", "requests", "context"} {
		for _, delta := range []int{-30, -3, -2, -1, 0, 1} {
			name := dailyLog(prefix, now.AddDate(0, 0, delta))
			if delta < -2 {
				expire = append(expire, name)
			} else {
				keep = append(keep, name)
			}
		}
	}
	keep = append(keep, "user-1999-12-31.log", "requests-1999-02-30.log", "context-1999-12-31.log.bak",
		"prompts-extra-1999-01-01.log", "prompts-1999-01-01.jsonl", "session.jsonl", "agent.db")
	for _, name := range append(keep, expire...) {
		seedLog(t, dir, name)
	}
	// 恢复备份带来的旧修改时间不能影响按日保留。
	old := now.AddDate(0, 0, -100)
	if err := os.Chtimes(filepath.Join(dir, dailyLog("prompts", now)), old, old); err != nil {
		t.Fatal(err)
	}
	nested := "requests-1999-01-01.log"
	if err := os.Mkdir(filepath.Join(dir, nested), 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(nested, "prompts-1999-01-01.log")
	seedLog(t, dir, child)
	keep = append(keep, nested, child)
	l := New(dir)
	defer l.Close()
	for _, name := range keep {
		checkLog(t, dir, name, true)
	}
	for _, name := range expire {
		checkLog(t, dir, name, false)
	}
}

func TestRetentionIdleMidnightsAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		now := time.Now()
		for _, prefix := range []string{"prompts", "requests", "context"} {
			seedLog(t, dir, dailyLog(prefix, now.AddDate(0, 0, -2)))
		}
		l := New(dir)
		defer l.Close()
		l.WritePrompt(PromptEntry{}, []byte(`{"input":"test"}`))
		l.WriteContext(ContextEntry{Phase: "request"})
		l.Write(Entry{Kind: KindRun})
		midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
		time.Sleep(time.Until(midnight) - time.Second)
		checkLog(t, dir, dailyLog("prompts", now.AddDate(0, 0, -2)), true)
		for day := 0; day <= 2; day++ {
			time.Sleep(time.Until(midnight.AddDate(0, 0, day)))
			synctest.Wait()
			for _, prefix := range []string{"prompts", "requests", "context"} {
				checkLog(t, dir, dailyLog(prefix, now.AddDate(0, 0, -2)), false)
				checkLog(t, dir, dailyLog(prefix, now), day < 2)
			}
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		seedLog(t, dir, dailyLog("requests", now))
		time.Sleep(48 * time.Hour)
		synctest.Wait()
		checkLog(t, dir, dailyLog("requests", now), true)
	})
}

func TestRetentionUsesFirstWriteAfterMissedMidnight(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	defer l.Close()
	// 模拟机器休眠错过定时器，三类日志同时写入。
	l.cleanupMu.Lock()
	l.cleanupTimer.Stop()
	l.cleanupAt = time.Now().Add(-time.Hour)
	l.cleanupMu.Unlock()
	seedLog(t, dir, "prompts-2001-01-01.log")
	var group sync.WaitGroup
	group.Go(func() { l.Write(Entry{Kind: KindRun}) })
	group.Go(func() { l.WriteContext(ContextEntry{Phase: "request"}) })
	group.Go(func() { l.WritePrompt(PromptEntry{}, nil) })
	group.Wait()
	checkLog(t, dir, "prompts-2001-01-01.log", false)
	for _, prefix := range []string{"prompts", "requests", "context"} {
		checkLog(t, dir, dailyLog(prefix, time.Now()), true)
	}
}

func TestRetentionDoesNotFollowSymlinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	const name = "prompts-1999-01-01.log"
	seedLog(t, outside, name)
	if err := os.Symlink(filepath.Join(outside, name), filepath.Join(dir, name)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	link := filepath.Join(dir, "logs")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := pruneLogs(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := pruneLogs(link, time.Now()); err == nil {
		t.Fatal("accepted a symlink as log directory")
	}
	checkLog(t, dir, name, true)
	checkLog(t, outside, name, true)
}

func dailyLog(prefix string, at time.Time) string {
	return prefix + "-" + at.Format(time.DateOnly) + ".log"
}

func seedLog(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkLog(t *testing.T, dir, name string, want bool) {
	t.Helper()
	_, err := os.Lstat(filepath.Join(dir, name))
	if want && err != nil || !want && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: want present=%t, err=%v", name, want, err)
	}
}

func TestDiagnosticsRetentionUsesDailyPrefix(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := dailyLog("diagnostics", now.AddDate(0, 0, -3))
	current := dailyLog("diagnostics", now)
	seedLog(t, dir, old)
	seedLog(t, dir, current)
	if err := pruneLogs(dir, now); err != nil {
		t.Fatal(err)
	}
	checkLog(t, dir, old, false)
	checkLog(t, dir, current, true)
}
