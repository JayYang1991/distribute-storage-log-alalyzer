package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TimeWindowInference aliases model.TimeWindowInference.
type TimeWindowInference = model.TimeWindowInference

var (
	// ISO or standard date-time range: 2026-10-18 14:20:00 [至到~-] 2026-10-18 14:35:00
	reStandardRange = regexp.MustCompile(`(?i)(\d{4}[-/.]\d{1,2}[-/.]\d{1,2}(?:[ T]\d{1,2}:\d{2}(?::\d{2})?)?)\s*(?:至|到|~|[-]{1,2})\s*(\d{4}[-/.]\d{1,2}[-/.]\d{1,2}(?:[ T]\d{1,2}:\d{2}(?::\d{2})?)?)`)

	// Standard time only range: 14:20(:00)? [至到~-] 14:35(:00)?
	reTimeOnlyRange = regexp.MustCompile(`(?:^|[^\d:])(\d{1,2}:\d{2}(?::\d{2})?)\s*(?:至|到|~|[-]{1,2})\s*(\d{1,2}:\d{2}(?::\d{2})?)(?:[^\d:]|$)`)

	// Chinese time range: (上午/下午)? (十点半|1点20分) 到 (三点|2点40分)
	reChineseRange = regexp.MustCompile(`((?:凌晨|早晨|早上|上午|中午|下午|傍晚|晚上|晚间|夜间|昨晚)?\s*[\d零一二两三四五六七八九十]+(?:点|时)(?:半|一刻|三刻|[\d零一二两三四五六七八九十]+分?)?)\s*(?:至|到|~|[-]{1,2})\s*((?:凌晨|早晨|早上|上午|中午|下午|傍晚|晚上|晚间|夜间|昨晚)?\s*[\d零一二两三四五六七八九十]+(?:点|时)(?:半|一刻|三刻|[\d零一二两三四五六七八九十]+分?)?)`)

	// Single point Chinese: (下午一点半|两点一刻) 左右
	reSinglePointChinese = regexp.MustCompile(`(?:故障|异常|报错|卡死|崩溃|重启|发生|出现在)?\s*(?:时间|在|于|at)?\s*((?:凌晨|早晨|早上|上午|中午|下午|傍晚|晚上|晚间|夜间|昨晚)?\s*[\d零一二两三四五六七八九十]+(?:点|时)(?:半|一刻|三刻|[\d零一二两三四五六七八九十]+分?)?)\s*(?:左右|前后|上下)?`)

	// Single point standard format: 14:20(:00)? (左右|前后|上下)?
	reSinglePointStd = regexp.MustCompile(`(?:故障|异常|报错|卡死|崩溃|重启|发生|出现在)?\s*(?:时间|在|于|at)?\s*(\d{4}[-/.]\d{1,2}[-/.]\d{1,2}[ T]\d{1,2}:\d{2}(?::\d{2})?|\d{1,2}:\d{2}(?::\d{2})?)\s*(?:左右|前后|上下)?`)
)

// ValidateTimeWindowFormat checks if both start and end comply with "YYYY-MM-DD HH:mm:ss" and start <= end.
func ValidateTimeWindowFormat(start, end string) error {
	start = strings.TrimSpace(start)
	end = strings.TrimSpace(end)
	if start == "" && end == "" {
		return nil
	}
	const layout = "2006-01-02 15:04:05"
	var tStart, tEnd time.Time
	var err error
	if start != "" {
		tStart, err = time.Parse(layout, start)
		if err != nil {
			return fmt.Errorf("开始时间格式错误(需 YYYY-MM-DD HH:mm:ss): %w", err)
		}
	}
	if end != "" {
		tEnd, err = time.Parse(layout, end)
		if err != nil {
			return fmt.Errorf("结束时间格式错误(需 YYYY-MM-DD HH:mm:ss): %w", err)
		}
	}
	if !tStart.IsZero() && !tEnd.IsZero() && tStart.After(tEnd) {
		return fmt.Errorf("开始时间(%s)不能晚于结束时间(%s)", start, end)
	}
	return nil
}

// ParseChineseNum converts a Chinese number string (1..59) to an integer.
func ParseChineseNum(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	// Try standard integer first
	if v, err := strconv.Atoi(s); err == nil {
		return v, true
	}

	digitMap := map[rune]int{
		'零': 0, '〇': 0,
		'一': 1, '壹': 1,
		'二': 2, '两': 2, '贰': 2,
		'三': 3, '叁': 3,
		'四': 4, '肆': 4,
		'五': 5, '伍': 5,
		'六': 6, '陆': 6,
		'七': 7, '柒': 7,
		'八': 8, '捌': 8,
		'九': 9, '玖': 9,
		'十': 10, '拾': 10,
	}

	runes := []rune(s)
	// Single digit or "十"
	if len(runes) == 1 {
		if val, ok := digitMap[runes[0]]; ok {
			return val, true
		}
		return 0, false
	}

	// Two runes: "十几" e.g. "十三" -> 13; "几十" e.g. "三十" -> 30; "零五" -> 5
	if len(runes) == 2 {
		if runes[0] == '十' || runes[0] == '拾' {
			if v, ok := digitMap[runes[1]]; ok {
				return 10 + v, true
			}
		}
		if runes[1] == '十' || runes[1] == '拾' {
			if v, ok := digitMap[runes[0]]; ok {
				return v * 10, true
			}
		}
		if runes[0] == '零' || runes[0] == '〇' {
			if v, ok := digitMap[runes[1]]; ok {
				return v, true
			}
		}
	}

	// Three runes: "几十几" e.g. "三十五" -> 35
	if len(runes) == 3 && (runes[1] == '十' || runes[1] == '拾') {
		tens, ok1 := digitMap[runes[0]]
		units, ok2 := digitMap[runes[2]]
		if ok1 && ok2 {
			return tens*10 + units, true
		}
	}

	return 0, false
}

// ParseChineseTimePoint parses strings like "下午一点半", "两点一刻", "14点20分", "10点" into (hour, min, sec, ok).
func ParseChineseTimePoint(s string, inheritedPeriod string) (int, int, int, string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, 0, "", false
	}

	period := inheritedPeriod
	for _, p := range []string{"凌晨", "早晨", "早上", "上午", "中午", "下午", "傍晚", "晚上", "晚间", "夜间", "昨晚"} {
		if strings.HasPrefix(s, p) {
			period = p
			s = strings.TrimPrefix(s, p)
			s = strings.TrimSpace(s)
			break
		}
	}

	// Match (Hour) [点时] (Minute)?
	idxDot := strings.IndexAny(s, "点时")
	if idxDot == -1 {
		return 0, 0, 0, period, false
	}

	hourPart := s[:idxDot]
	rest := s[idxDot+len("点"):] // "点" or "时" are 3 bytes in UTF-8
	if strings.HasPrefix(s[idxDot:], "时") {
		rest = s[idxDot+len("时"):]
	}
	rest = strings.TrimSpace(rest)

	hour, ok := ParseChineseNum(hourPart)
	if !ok || hour < 0 || hour > 24 {
		return 0, 0, 0, period, false
	}

	min := 0
	sec := 0

	if rest == "半" {
		min = 30
	} else if rest == "一刻" {
		min = 15
	} else if rest == "三刻" {
		min = 45
	} else if rest != "" {
		restClean := strings.TrimSuffix(rest, "分")
		restClean = strings.TrimSuffix(restClean, "分钟")
		if m, mOk := ParseChineseNum(restClean); mOk {
			min = m
		}
	}

	// Period adjustment (12h -> 24h)
	switch period {
	case "下午", "傍晚", "晚上", "晚间", "夜间", "昨晚":
		if hour < 12 {
			hour += 12
		}
	case "凌晨", "早晨", "早上", "上午":
		if hour == 12 {
			hour = 0
		}
	case "中午":
		if hour < 11 {
			hour += 12
		}
	}

	if hour > 23 || min > 59 || sec > 59 {
		return 0, 0, 0, period, false
	}

	return hour, min, sec, period, true
}

// NormalizeStandardDateTime parses dates and times into "YYYY-MM-DD HH:mm:ss".
func NormalizeStandardDateTime(raw string, anchor time.Time) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, "T", " ")
	raw = strings.ReplaceAll(raw, "/", "-")
	raw = strings.ReplaceAll(raw, ".", "-")

	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, raw, time.UTC); err == nil {
			return t, true
		}
	}

	// Check if it's only time "15:04:05" or "15:04"
	timeLayouts := []string{"15:04:05", "15:04"}
	for _, l := range timeLayouts {
		if t, err := time.ParseInLocation(l, raw, time.UTC); err == nil {
			if anchor.IsZero() {
				anchor = time.Now().UTC()
			}
			return time.Date(anchor.Year(), anchor.Month(), anchor.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC), true
		}
	}

	return time.Time{}, false
}

// InferFaultTimeWindow extracts a time window from natural language description.
// anchor is used as the baseline calendar date when description specifies time only.
func InferFaultTimeWindow(desc string, anchor time.Time) (*TimeWindowInference, bool) {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return nil, false
	}
	if anchor.IsZero() {
		anchor = time.Now().UTC()
	}

	const layout = "2006-01-02 15:04:05"

	// 1. Try standard date-time range: YYYY-MM-DD HH:mm:ss ~ YYYY-MM-DD HH:mm:ss
	if m := reStandardRange.FindStringSubmatch(desc); len(m) == 3 {
		t1, ok1 := NormalizeStandardDateTime(m[1], anchor)
		t2, ok2 := NormalizeStandardDateTime(m[2], anchor)
		if ok1 && ok2 {
			if t1.After(t2) {
				t1, t2 = t2, t1
			}
			return &TimeWindowInference{
				StartTime:  t1.Format(layout),
				EndTime:    t2.Format(layout),
				Source:     "regex_standard",
				Reason:     fmt.Sprintf("从文本匹配到标准时间段: %s 至 %s", m[1], m[2]),
				IsSinglePt: false,
			}, true
		}
	}

	// 2. Try time-only range: 14:20 ~ 14:35
	if m := reTimeOnlyRange.FindStringSubmatch(desc); len(m) == 3 {
		t1, ok1 := NormalizeStandardDateTime(m[1], anchor)
		t2, ok2 := NormalizeStandardDateTime(m[2], anchor)
		if ok1 && ok2 {
			if t1.After(t2) {
				t1, t2 = t2, t1
			}
			return &TimeWindowInference{
				StartTime:  t1.Format(layout),
				EndTime:    t2.Format(layout),
				Source:     "regex_time_only",
				Reason:     fmt.Sprintf("从文本匹配到时间段 %s 至 %s，基于基准日期 %s 补全", m[1], m[2], anchor.Format("2006-01-02")),
				IsSinglePt: false,
			}, true
		}
	}

	// 3. Try Chinese time range: 下午两点到三点半
	if m := reChineseRange.FindStringSubmatch(desc); len(m) == 3 {
		h1, m1, s1, period1, ok1 := ParseChineseTimePoint(m[1], "")
		h2, m2, s2, _, ok2 := ParseChineseTimePoint(m[2], period1)
		if ok1 && ok2 {
			t1 := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), h1, m1, s1, 0, time.UTC)
			t2 := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), h2, m2, s2, 0, time.UTC)
			if period1 == "昨晚" {
				t1 = t1.AddDate(0, 0, -1)
				t2 = t2.AddDate(0, 0, -1)
			}
			if t1.After(t2) {
				t1, t2 = t2, t1
			}
			return &TimeWindowInference{
				StartTime:  t1.Format(layout),
				EndTime:    t2.Format(layout),
				Source:     "regex_chinese",
				Reason:     fmt.Sprintf("从中文表达识别时间段 %s 至 %s，对应 %s ~ %s", m[1], m[2], t1.Format("15:04:05"), t2.Format("15:04:05")),
				IsSinglePt: false,
			}, true
		}
	}

	// 4. Try single point Chinese (e.g. "一点半左右", "下午2点一刻") -> Auto-expand [-10m, +5m]
	if m := reSinglePointChinese.FindStringSubmatch(desc); len(m) == 2 {
		h, min, sec, period, ok := ParseChineseTimePoint(m[1], "")
		if ok {
			tp := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), h, min, sec, 0, time.UTC)
			if period == "昨晚" {
				tp = tp.AddDate(0, 0, -1)
			}
			tStart := tp.Add(-10 * time.Minute)
			tEnd := tp.Add(5 * time.Minute)
			return &TimeWindowInference{
				StartTime:  tStart.Format(layout),
				EndTime:    tEnd.Format(layout),
				Source:     "regex_chinese_single_point",
				Reason:     fmt.Sprintf("从中文识别单点时间 %s (%s)，自动向前缓冲10分钟、向后缓冲5分钟", m[1], tp.Format("15:04:05")),
				IsSinglePt: true,
			}, true
		}
	}

	// 5. Try single point standard format (e.g. "14:25 发生卡死") -> Auto-expand [-10m, +5m]
	if m := reSinglePointStd.FindStringSubmatch(desc); len(m) == 2 {
		tp, ok := NormalizeStandardDateTime(m[1], anchor)
		if ok {
			tStart := tp.Add(-10 * time.Minute)
			tEnd := tp.Add(5 * time.Minute)
			return &TimeWindowInference{
				StartTime:  tStart.Format(layout),
				EndTime:    tEnd.Format(layout),
				Source:     "regex_standard_single_point",
				Reason:     fmt.Sprintf("识别单点故障时间 %s，自动向前缓冲10分钟、向后缓冲5分钟", tp.Format("15:04:05")),
				IsSinglePt: true,
			}, true
		}
	}

	return nil, false
}
