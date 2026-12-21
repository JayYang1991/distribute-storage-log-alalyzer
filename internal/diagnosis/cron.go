package diagnosis

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type cronSchedule struct {
	minute [60]bool
	hour   [24]bool
	dom    [32]bool // 1..31
	month  [13]bool // 1..12
	dow    [7]bool  // 0..6 (Sunday=0)
	domAny bool
	dowAny bool
}

func parseCronField(field string, minVal, maxVal int, allowSevenAsZero bool) ([]bool, bool, error) {
	out := make([]bool, maxVal+1)
	field = strings.TrimSpace(field)
	if field == "" {
		return nil, false, errors.New("cron 字段不能为空")
	}
	isWildcard := field == "*"
	parts := strings.Split(field, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, false, fmt.Errorf("无效的 cron 片段: %q", field)
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = strings.TrimSpace(part[:idx])
			stepStr := strings.TrimSpace(part[idx+1:])
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return nil, false, fmt.Errorf("无效的 cron 步长: %q", part)
			}
			step = n
		}
		start, end := minVal, maxVal
		if rangePart == "*" {
			// full range
		} else if dash := strings.IndexByte(rangePart, '-'); dash >= 0 {
			a, err1 := strconv.Atoi(strings.TrimSpace(rangePart[:dash]))
			b, err2 := strconv.Atoi(strings.TrimSpace(rangePart[dash+1:]))
			if err1 != nil || err2 != nil {
				return nil, false, fmt.Errorf("无效的 cron 区间: %q", part)
			}
			if allowSevenAsZero && a == 7 {
				a = 0
			}
			if allowSevenAsZero && b == 7 {
				if a == 0 && b == 7 {
					// 0-7 means all days of week
					a, b = 0, 6
				} else {
					b = 6
				}
			}
			if a < minVal || a > maxVal || b < minVal || b > maxVal || a > b {
				return nil, false, fmt.Errorf("cron 区间越界: %q (允许 %d..%d)", part, minVal, maxVal)
			}
			start, end = a, b
		} else {
			n, err := strconv.Atoi(rangePart)
			if err != nil {
				return nil, false, fmt.Errorf("无效的 cron 数值: %q", part)
			}
			if allowSevenAsZero && n == 7 {
				n = 0
			}
			if n < minVal || n > maxVal {
				return nil, false, fmt.Errorf("cron 数值越界: %q (允许 %d..%d)", part, minVal, maxVal)
			}
			start = n
			if strings.ContainsRune(part, '/') {
				end = maxVal
			} else {
				end = n
			}
		}
		for v := start; v <= end; v += step {
			out[v] = true
		}
	}
	return out, isWildcard, nil
}

func parseCron(expr string) (*cronSchedule, error) {
	expr = strings.TrimSpace(expr)
	switch strings.ToLower(expr) {
	case "@hourly":
		expr = "0 * * * *"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@weekly":
		expr = "0 0 * * 0"
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式需要 5 个字段 (分 时 日 月 周)，或使用 @hourly/@daily/@weekly，当前为 %d 个字段", len(fields))
	}
	mins, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, fmt.Errorf("分钟字段无效: %w", err)
	}
	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, fmt.Errorf("小时字段无效: %w", err)
	}
	doms, domAny, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, fmt.Errorf("日期字段无效: %w", err)
	}
	months, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, fmt.Errorf("月份字段无效: %w", err)
	}
	dows, dowAny, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return nil, fmt.Errorf("星期字段无效: %w", err)
	}
	var s cronSchedule
	copy(s.minute[:], mins)
	copy(s.hour[:], hours)
	copy(s.dom[:], doms)
	copy(s.month[:], months)
	copy(s.dow[:], dows)
	s.domAny = domAny
	s.dowAny = dowAny
	return &s, nil
}

func (s *cronSchedule) matchesDay(t time.Time) bool {
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	if s.domAny && s.dowAny {
		return true
	}
	if s.domAny {
		return dowMatch
	}
	if s.dowAny {
		return domMatch
	}
	// Standard cron OR semantics when both day-of-month and day-of-week are constrained.
	return domMatch || dowMatch
}

// ValidateCron checks whether expr is a valid 5-field cron expression or alias.
func ValidateCron(expr string) error {
	_, err := parseCron(expr)
	return err
}

// NextCronTime returns the next scheduled instant strictly after `after` in `loc`.
// Returned time is normalized to UTC.
func NextCronTime(expr string, after time.Time, loc *time.Location) (time.Time, error) {
	sched, err := parseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	if loc == nil {
		loc = time.UTC
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(366 * 24 * time.Hour)
	for !t.After(limit) {
		if !sched.month[int(t.Month())] {
			// Skip to the 1st of next month at 00:00.
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !sched.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !sched.hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !sched.minute[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("cron 表达式 %q 在未来 366 天内无有效触发时间", expr)
}
