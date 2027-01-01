// Package scheduler runs independent scheduled work; delivery to chat is a separate operation.
package scheduler

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"lathe/internal/store"
)

type Trigger = store.ScheduleTrigger

// Next returns a Unix millisecond instant strictly after after. Zero means the
// schedule has ended. Preview, save and timer advancement use the same rules.
func Next(t Trigger, after int64) (int64, error) {
	loc := time.Local
	if t.Timezone != "" {
		var err error
		loc, err = time.LoadLocation(t.Timezone)
		if err != nil {
			return 0, fmt.Errorf("时区无效：%w", err)
		}
	}
	if t.StartAt > 253402300799999 || t.EndAt > 253402300799999 || t.At > 253402300799999 || len(t.Cron) > 256 || len(t.Days) > 31 {
		return 0, errors.New("调度参数超出范围")
	}
	if t.StartAt < 0 || t.EndAt < 0 || t.EndAt != 0 && t.EndAt < t.StartAt {
		return 0, errors.New("生效和截止时间无效")
	}
	if t.StartAt > after {
		after = t.StartAt - 1
	}
	var next int64
	switch t.Kind {
	case "once":
		if t.At <= 0 {
			return 0, errors.New("请选择单次执行时间")
		}
		if t.At > after {
			next = t.At
		}
	case "interval":
		if t.Seconds < 1 || t.Seconds > 31536000 {
			return 0, errors.New("间隔必须为 1 至 31536000 秒")
		}
		step := int64(t.Seconds) * 1000
		next = after + step
		if t.StartAt > 0 {
			next = t.StartAt
			if after >= t.StartAt {
				next += ((after-t.StartAt)/step + 1) * step
			}
		}
	case "daily", "weekly", "monthly", "cron":
		rule, err := calendarRule(t)
		if err != nil {
			return 0, err
		}
		next = rule.next(time.UnixMilli(after).In(loc))
		if next == 0 {
			return 0, errors.New("日期规则没有可执行的时间，请检查月份和日期")
		}
	default:
		return 0, errors.New("请选择有效的调度方式")
	}
	if t.EndAt > 0 && next > t.EndAt {
		return 0, nil
	}
	return next, nil
}

func Preview(t Trigger, now int64) ([]int64, error) {
	times := make([]int64, 0, 5)
	for len(times) < 5 {
		at, err := Next(t, now)
		if err != nil {
			return nil, err
		}
		if at == 0 {
			break
		}
		times = append(times, at)
		now = at
	}
	return times, nil
}

type calendar struct {
	minutes, hours, dates, months, weekdays uint64
	eitherDay                               bool
}

func calendarRule(t Trigger) (calendar, error) {
	fields := strings.Fields(t.Cron)
	if t.Kind != "cron" {
		clock, err := time.Parse("15:04", t.Time)
		if err != nil {
			return calendar{}, errors.New("请设置执行时间 HH:mm")
		}
		fields = []string{strconv.Itoa(clock.Minute()), strconv.Itoa(clock.Hour()), "*", "*", "*"}
		if t.Kind != "daily" {
			if len(t.Days) == 0 {
				return calendar{}, errors.New("请选择至少一个执行日")
			}
			days := make([]string, len(t.Days))
			for i, d := range t.Days {
				days[i] = strconv.Itoa(d)
			}
			if t.Kind == "weekly" {
				fields[4] = strings.Join(days, ",")
			} else {
				fields[2] = strings.Join(days, ",")
			}
		}
	}
	if len(fields) != 5 {
		return calendar{}, errors.New("Cron 需要五个字段：分 时 日 月 星期（0 为周日）")
	}
	c := calendar{eitherDay: !strings.HasPrefix(fields[2], "*") && !strings.HasPrefix(fields[4], "*")}
	masks := []*uint64{&c.minutes, &c.hours, &c.dates, &c.months, &c.weekdays}
	for i, bounds := range [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}} {
		m, err := parseField(fields[i], bounds[0], bounds[1])
		if err != nil {
			return c, fmt.Errorf("时间规则第 %d 项错误：%w", i+1, err)
		}
		*masks[i] = m
	}
	return c, nil
}

// Five numeric fields, lists, ranges and positive steps. Never interpret an
// invalid field as '*' (doing so could run a script much more frequently).
func parseField(s string, min, max int) (uint64, error) {
	var mask uint64
	for _, part := range strings.Split(s, ",") {
		term, str, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(str)
			if err != nil || n < 1 || n > max+1 {
				return 0, errors.New("步长无效")
			}
			step = n
		}
		lo, hi := min, max
		if term != "*" {
			a, b, span := strings.Cut(term, "-")
			var err error
			lo, err = strconv.Atoi(a)
			if err != nil {
				return 0, errors.New("需要数字、范围或 *")
			}
			if span {
				hi, err = strconv.Atoi(b)
			} else if !hasStep {
				hi = lo
			}
			if err != nil || lo < min || hi > max || lo > hi {
				return 0, fmt.Errorf("范围必须在 %d 至 %d 之间", min, max)
			}
		}
		for v := lo; v <= hi; v += step {
			mask |= 1 << v
		}
	}
	return mask, nil
}

func (c calendar) next(after time.Time) int64 {
	cursor := after.Truncate(time.Minute).Add(time.Minute)
	end := after.AddDate(8, 0, 1)
	for cursor.Before(end) {
		date := c.dates&(1<<cursor.Day()) != 0
		weekday := c.weekdays&(1<<cursor.Weekday()) != 0
		if c.months&(1<<cursor.Month()) == 0 || !(date && weekday || c.eitherDay && (date || weekday)) {
			nextDay := time.Date(cursor.Year(), cursor.Month(), cursor.Day()+1, 0, 0, 0, 0, cursor.Location())
			if nextDay.After(cursor) {
				cursor = nextDay
			} else {
				cursor = cursor.Add(time.Hour)
			}
			continue
		}
		if c.hours&(1<<cursor.Hour()) != 0 && c.minutes&(1<<cursor.Minute()) != 0 {
			return cursor.UnixMilli()
		}
		cursor = cursor.Add(time.Minute)
	}
	return 0
}
