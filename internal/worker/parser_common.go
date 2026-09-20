package worker

import (
	"bytes"
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// FileChunkRange 描述单个并发分块的文件物理偏移与起始行号
type FileChunkRange struct {
	Index       int   // 分块索引 (0-based)
	StartOffset int64 // 起始字节偏移
	EndOffset   int64 // 结束字节偏移
	StartLine   int   // 对应物理起始行号 (1-based)
}

// PlanFileChunkRanges 自适应规划文件多核并发分块切片与起始物理行号
func PlanFileChunkRanges(filePath string, fileSize int64, chunkSize int64, maxWorkers int) []FileChunkRange {
	if chunkSize <= 0 {
		chunkSize = 16 * 1024 * 1024 // 默认 16MB 分块
	}
	if maxWorkers <= 0 {
		maxWorkers = 16
	}

	numWorkers := 1
	if fileSize >= chunkSize*2 {
		numWorkers = runtime.NumCPU()
		if numWorkers > maxWorkers {
			numWorkers = maxWorkers
		}
		if int64(numWorkers) > fileSize/chunkSize {
			numWorkers = int(fileSize / chunkSize)
		}
		if numWorkers < 1 {
			numWorkers = 1
		}
	}

	offsets := make([]int64, numWorkers)
	step := fileSize / int64(numWorkers)
	for w := 0; w < numWorkers; w++ {
		offsets[w] = int64(w) * step
	}
	startLines := ComputeChunkStartLines(filePath, offsets)

	ranges := make([]FileChunkRange, numWorkers)
	for w := 0; w < numWorkers; w++ {
		start := int64(w) * step
		end := start + step
		if w == numWorkers-1 {
			end = fileSize
		}
		ranges[w] = FileChunkRange{
			Index:       w,
			StartOffset: start,
			EndOffset:   end,
			StartLine:   startLines[w],
		}
	}
	return ranges
}

// CommonMonthMap 统一的英文 3 字母月份缩写与数字映射表
var CommonMonthMap = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

// 统一的自然语言日期与时间提取正则表达式
var (
	CommonTimeRegex1224 = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)?`)
	CommonIsoDateRegex  = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	CommonCnDateRegex   = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	CommonEnDateRegex1  = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	CommonEnDateRegex2  = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

// ParseHeaderOrCommentTimestamp 通用自然语言与注释行时序时间戳提取器
// 兼容 "=== 2026-09-16 12:00:00 ===", "# Time: 12:00:00 PM", "[Tue Sep 16 12:00:00 2026]" 等格式
func ParseHeaderOrCommentTimestamp(lineTrim string, currDate *string, lastHour *int, is12Hour *bool) (string, bool) {
	if len(lineTrim) < 7 {
		return "", false
	}
	lower := strings.ToLower(lineTrim)
	isDateLine := strings.HasPrefix(lineTrim, "#") ||
		strings.HasPrefix(lineTrim, "//") ||
		strings.HasPrefix(lineTrim, "[") ||
		strings.HasPrefix(lineTrim, "===") ||
		strings.HasPrefix(lineTrim, "---") ||
		strings.HasPrefix(lower, "mon ") || strings.HasPrefix(lower, "tue ") ||
		strings.HasPrefix(lower, "wed ") || strings.HasPrefix(lower, "thu ") ||
		strings.HasPrefix(lower, "fri ") || strings.HasPrefix(lower, "sat ") ||
		strings.HasPrefix(lower, "sun ")

	if !isDateLine {
		if len(lineTrim) >= 19 && lineTrim[4] == '-' && lineTrim[7] == '-' {
			isDateLine = true
		}
	}

	if !isDateLine {
		return "", false
	}

	tMatch := CommonTimeRegex1224.FindStringSubmatch(lineTrim)
	if len(tMatch) == 0 {
		return "", false
	}

	hh, _ := strconv.Atoi(tMatch[1])
	mm, _ := strconv.Atoi(tMatch[2])
	ss, _ := strconv.Atoi(tMatch[3])
	ampm := strings.ToUpper(tMatch[4])

	if ampm == "PM" {
		if is12Hour != nil {
			*is12Hour = true
		}
		if hh < 12 {
			hh += 12
		}
	} else if ampm == "AM" {
		if is12Hour != nil {
			*is12Hour = true
		}
		if hh == 12 {
			hh = 0
		}
	}

	if m := CommonIsoDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := CommonCnDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := CommonEnDateRegex1.FindStringSubmatch(lineTrim); len(m) == 4 {
		mo := CommonMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mo > 0 && y > 0 && d > 0 {
			*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		}
	} else if m := CommonEnDateRegex2.FindStringSubmatch(lineTrim); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo := CommonMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mo > 0 && y > 0 && d > 0 {
			*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		}
	}

	if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", *currDate); err == nil {
			*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	*lastHour = hh

	return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
}

// FastExtractLinuxDateBytes 零拷贝快速提取 Linux 系统头行基准日期，避免正则匹配开销
func FastExtractLinuxDateBytes(line []byte, currDate *string) bool {
	if !BytesHasPrefixFold(line, []byte("linux")) {
		return false
	}
	fields := FastSplitFields(line, nil)
	for _, f := range fields {
		if bytes.Contains(f, []byte("/")) {
			parts := bytes.Split(f, []byte("/"))
			if len(parts) == 3 {
				mo, ok1 := ParseIntBytes(parts[0])
				da, ok2 := ParseIntBytes(parts[1])
				yr, ok3 := ParseIntBytes(parts[2])
				if ok1 && ok2 && ok3 {
					if yr < 100 {
						yr += 2000
					}
					*currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
					return true
				}
			}
		} else if len(f) == 10 && f[4] == '-' && f[7] == '-' {
			*currDate = string(f)
			return true
		}
	}
	return true
}

// FastExtractLinuxDate 字符串版本
func FastExtractLinuxDate(line string, currDate *string) bool {
	return FastExtractLinuxDateBytes([]byte(line), currDate)
}

// FastExtractTimestampBytes 纯字节快速提取并标准化时序采样时间戳，支持方括号清洗、Time前缀与12/24小时制自动换算，0内存堆分配
func FastExtractTimestampBytes(b []byte, currDate *string, lastHour *int, is12Hour *bool) (string, bool) {
	s := BytesTrim(b)
	for len(s) > 0 && (s[0] == '[' || s[0] == ']' || s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == '[' || s[len(s)-1] == ']' || s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\r' || s[len(s)-1] == '\n') {
		s = s[:len(s)-1]
	}
	if len(s) < 7 {
		return "", false
	}
	if BytesHasPrefixFold(s, []byte("Time:")) {
		s = bytes.TrimSpace(s[5:])
	}

	idx := bytes.IndexByte(s, ':')
	if idx < 1 || idx+6 > len(s) {
		return "", false
	}

	var hh, mm, ss int
	var timeStartIdx int
	if idx >= 2 && s[idx-2] >= '0' && s[idx-2] <= '9' && s[idx-1] >= '0' && s[idx-1] <= '9' {
		hh = int(s[idx-2]-'0')*10 + int(s[idx-1]-'0')
		timeStartIdx = idx - 2
	} else if s[idx-1] >= '0' && s[idx-1] <= '9' {
		hh = int(s[idx-1] - '0')
		timeStartIdx = idx - 1
	} else {
		return "", false
	}

	if idx+5 >= len(s) || s[idx+3] != ':' {
		return "", false
	}
	if s[idx+1] < '0' || s[idx+1] > '9' || s[idx+2] < '0' || s[idx+2] > '9' {
		return "", false
	}
	mm = int(s[idx+1]-'0')*10 + int(s[idx+2]-'0')
	if s[idx+4] < '0' || s[idx+4] > '9' || s[idx+5] < '0' || s[idx+5] > '9' {
		return "", false
	}
	ss = int(s[idx+4]-'0')*10 + int(s[idx+5]-'0')

	// 提取前缀年月日 (如 09/16/2026 或 2026-09-16)
	prefix := bytes.TrimSpace(s[:timeStartIdx])
	if len(prefix) > 0 {
		if bytes.Contains(prefix, []byte("/")) {
			parts := bytes.Split(prefix, []byte("/"))
			if len(parts) == 3 {
				mo, ok1 := ParseIntBytes(parts[0])
				da, ok2 := ParseIntBytes(parts[1])
				yr, ok3 := ParseIntBytes(parts[2])
				if ok1 && ok2 && ok3 {
					if yr < 100 {
						yr += 2000
					}
					*currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
				}
			}
		} else if len(prefix) == 10 && prefix[4] == '-' && prefix[7] == '-' {
			*currDate = string(prefix)
		}
	}

	// 提取 AM/PM
	suffix := bytes.TrimSpace(s[idx+6:])
	if len(suffix) >= 2 {
		if (suffix[0] == 'P' || suffix[0] == 'p') && (suffix[1] == 'M' || suffix[1] == 'm') {
			if is12Hour != nil {
				*is12Hour = true
			}
			if hh < 12 {
				hh += 12
			}
		} else if (suffix[0] == 'A' || suffix[0] == 'a') && (suffix[1] == 'M' || suffix[1] == 'm') {
			if is12Hour != nil {
				*is12Hour = true
			}
			if hh == 12 {
				hh = 0
			}
		}
	}

	// 自动跨午夜检测
	if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", *currDate); err == nil {
			*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	*lastHour = hh

	return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
}

// FastExtractTimestamp 字符串版本
func FastExtractTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	return FastExtractTimestampBytes([]byte(line), currDate, lastHour, nil)
}

func fastExtractTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	return FastExtractTimestamp(line, currDate, lastHour)
}

func fastExtractLinuxDate(line string, currDate *string) bool {
	return FastExtractLinuxDate(line, currDate)
}

// IsTimestampInWindow 判定时间戳是否落入指定时间窗口 [startTime, endTime]
func IsTimestampInWindow(ts, startTime, endTime string) bool {
	if startTime != "" && ts < startTime {
		return false
	}
	if endTime != "" && ts > endTime {
		return false
	}
	return true
}

// FinalizeChartResponse 统一处理图表最终响应：设置 TotalPoints、执行 Min-Max 极值降采样、格式化分辨率并更新起止时间
func FinalizeChartResponse(resp *model.ChartDataResponse, engineName string, numWorkers int, maxPoints int) *model.ChartDataResponse {
	if resp == nil {
		return nil
	}
	rawTotal := len(resp.XAxis.Data)
	resp.TotalPoints = rawTotal

	var enginePrefix string
	if engineName == "" || engineName == "极速" {
		enginePrefix = "Go原生极速引擎"
	} else {
		enginePrefix = fmt.Sprintf("Go原生 %s 引擎", engineName)
	}

	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("%s (多核并行 %d核并发, 降采样全景 %d点)", enginePrefix, numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("%s (多核并行 %d核并发, %d点)", enginePrefix, numWorkers, rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}
	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}
	return resp
}
