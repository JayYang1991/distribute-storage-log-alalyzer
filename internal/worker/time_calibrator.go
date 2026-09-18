package worker

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// GlobalTimeCalibrator 实现跨分块/跨天的全局时序时钟连续性校准
// 负责在各解析器按文件字节偏移顺序归并（Merge）各分块数据时，消除分块并发切片上下文隔离导致的日期倒流或停滞
type GlobalTimeCalibrator struct {
	baseDate   string    // 基准年月日 (如 "2026-06-02")
	baseTime   time.Time // 基准年月日解析后的 Time 对象
	currDate   string    // 当前有效日期
	lastHour   int       // 上一个有效采样点的小时 (0~23)
	lastMinute int       // 上一个有效采样点的分钟 (0~59)
	lastSecond int       // 上一个有效采样点的秒数 (0~59)
	dayOffset  int       // 跨午夜累计递增的天数
	hasBase    bool      // 是否具有合法基准日期
}

// NewGlobalTimeCalibrator 初始化全局时序校准器
func NewGlobalTimeCalibrator(baseDate string) *GlobalTimeCalibrator {
	c := &GlobalTimeCalibrator{
		baseDate:   baseDate,
		currDate:   baseDate,
		lastHour:   -1,
		lastMinute: -1,
		lastSecond: -1,
		dayOffset:  0,
	}

	cleanDate := strings.TrimSpace(baseDate)
	if t, err := time.Parse("2006-01-02", cleanDate); err == nil {
		c.baseDate = cleanDate
		c.currDate = cleanDate
		c.baseTime = t
		c.hasBase = true
	} else if len(cleanDate) >= 10 {
		prefix := cleanDate[:10]
		if t, err := time.Parse("2006-01-02", prefix); err == nil {
			c.baseDate = prefix
			c.currDate = prefix
			c.baseTime = t
			c.hasBase = true
		}
	}

	if !c.hasBase {
		now := time.Now()
		c.baseDate = now.Format("2006-01-02")
		c.currDate = c.baseDate
		c.baseTime = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		c.hasBase = true
	}

	return c
}

// Calibrate 对顺序流入的时间戳进行全局跨午夜时钟校准并返回标准化的 "YYYY-MM-DD HH:MM:SS"
func (c *GlobalTimeCalibrator) Calibrate(rawTS string) string {
	rawTS = strings.TrimSpace(rawTS)
	if rawTS == "" {
		return ""
	}

	var rawDate string
	var timeStr string
	var ampm string

	parts := strings.Fields(rawTS)
	if len(parts) == 1 {
		timeStr = parts[0]
	} else if len(parts) == 2 {
		p1Lower := strings.ToLower(parts[1])
		if p1Lower == "am" || p1Lower == "pm" {
			timeStr = parts[0]
			ampm = p1Lower
		} else {
			rawDate = parts[0]
			timeStr = parts[1]
		}
	} else if len(parts) >= 3 {
		rawDate = parts[0]
		timeStr = parts[1]
		p2Lower := strings.ToLower(parts[2])
		if p2Lower == "am" || p2Lower == "pm" {
			ampm = p2Lower
		}
	}

	// 提取 HH:MM:SS
	col1 := strings.IndexByte(timeStr, ':')
	if col1 == -1 {
		return rawTS
	}
	col2 := strings.IndexByte(timeStr[col1+1:], ':')
	if col2 == -1 {
		return rawTS
	}
	col2 += col1 + 1

	hh, errH := strconv.Atoi(timeStr[:col1])
	mm, errM := strconv.Atoi(timeStr[col1+1 : col2])
	secStr := timeStr[col2+1:]

	var ss int
	var subSec string
	var errS error
	if dot := strings.IndexByte(secStr, '.'); dot != -1 {
		ss, errS = strconv.Atoi(secStr[:dot])
		subSec = secStr[dot:]
	} else {
		// 容错处理尾随非数字字符
		endIdx := 0
		for endIdx < len(secStr) && secStr[endIdx] >= '0' && secStr[endIdx] <= '9' {
			endIdx++
		}
		if endIdx > 0 {
			ss, errS = strconv.Atoi(secStr[:endIdx])
		} else {
			errS = fmt.Errorf("invalid sec")
		}
	}

	if errH != nil || errM != nil || errS != nil {
		return rawTS
	}

	// 换算 12 小时制 AM/PM
	if ampm == "pm" && hh < 12 {
		hh += 12
	} else if ampm == "am" && hh == 12 {
		hh = 0
	}

	// 如果是首个点，且输入本身具有明确的真实日期，优先以日志首个点的真实日期作为基准
	if c.lastHour < 0 && rawDate != "" {
		if t, err := time.Parse("2006-01-02", rawDate); err == nil {
			c.baseDate = rawDate
			c.currDate = rawDate
			c.baseTime = t
			c.dayOffset = 0
		}
	}

	// 核心逻辑：检测跨午夜小时回绕 (如 23 -> 00, 22 -> 01, 差值 >= 12 小时)
	if c.lastHour >= 0 && hh < c.lastHour && (c.lastHour-hh) >= 12 {
		c.dayOffset++
		c.currDate = c.baseTime.AddDate(0, 0, c.dayOffset).Format("2006-01-02")
	} else if rawDate != "" && rawDate != c.baseDate && rawDate != c.currDate {
		// 若日志后续行带有显式变更的日期字符串且晚于当前计算日期，对齐基准
		if t, err := time.Parse("2006-01-02", rawDate); err == nil {
			curCalDate := c.baseTime.AddDate(0, 0, c.dayOffset)
			if t.After(curCalDate) {
				diffDays := int(t.Sub(c.baseTime).Hours() / 24)
				if diffDays > c.dayOffset {
					c.dayOffset = diffDays
					c.currDate = rawDate
				}
			}
		}
	}

	c.lastHour = hh
	c.lastMinute = mm
	c.lastSecond = ss

	if subSec != "" {
		return fmt.Sprintf("%s %02d:%02d:%02d%s", c.currDate, hh, mm, ss, subSec)
	}
	return fmt.Sprintf("%s %02d:%02d:%02d", c.currDate, hh, mm, ss)
}
