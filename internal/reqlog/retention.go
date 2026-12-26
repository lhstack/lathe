package reqlog

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"weak"
)

const (
	retentionDays  = 3
	requestLog     = "requests"
	promptLog      = "prompts"
	contextLog     = "context"
	diagnosticsLog = "diagnostics"
)

// 启动时立即清理；即使整天没有新请求，也在下一个本地零点清理。
// 定时器和所有日志写入共用同一个检查点，不在每次写入时扫描目录。
func (l *Logger) cleanupIfDue(now time.Time) {
	l.cleanupMu.Lock()
	defer l.cleanupMu.Unlock()
	if l.closed || now.Before(l.cleanupAt) {
		return
	}
	if err := pruneLogs(l.dir, now); err != nil {
		log.Printf("reqlog: 清理过期日志失败：%v", err)
	}
	l.cleanupAt = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	delay := time.Until(l.cleanupAt)
	if l.cleanupTimer == nil {
		// 定时器本身不能让已废弃的临时记录器一直存活并删除文件。
		ref := weak.Make(l)
		l.cleanupTimer = time.AfterFunc(delay, func() {
			if logger := ref.Value(); logger != nil {
				logger.cleanupIfDue(time.Now())
			}
		})
	} else {
		l.cleanupTimer.Reset(delay)
	}
}

// 文件名与写入时间使用同一时区，保留今天及前两天，不受夏令时或文件复制时间影响。
func pruneLogs(dir string, now time.Time) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("检查日志目录：%w", err)
	}
	if !info.IsDir() { // 不跟随指向其他位置的 logs 软链接。
		return fmt.Errorf("%s 不是普通日志目录", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("读取日志目录：%w", err)
	}
	oldest := now.AddDate(0, 0, 1-retentionDays).Format(time.DateOnly)
	var failures []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !expiredLog(entry.Name(), oldest) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("删除过期日志：%w", err))
		}
	}
	return errors.Join(failures...)
}

func expiredLog(name, oldest string) bool {
	prefix, rest, ok := strings.Cut(name, "-")
	if !ok || (prefix != promptLog && prefix != requestLog && prefix != contextLog && prefix != diagnosticsLog) {
		return false
	}
	date, ok := strings.CutSuffix(rest, ".log")
	if !ok || date >= oldest {
		return false
	}
	_, err := time.Parse(time.DateOnly, date)
	return err == nil
}
