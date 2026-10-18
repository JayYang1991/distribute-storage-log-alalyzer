package worker

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

var (
	testChunkOverrideMu   sync.RWMutex
	testChunkSizeOverride int64
)

// SetTestChunkSizeOverride 设置测试用的切片分块阈值（如设置为 256 字节），便于用小体积日志完成高保真多核并发切片测试
func SetTestChunkSizeOverride(sz int64) {
	testChunkOverrideMu.Lock()
	defer testChunkOverrideMu.Unlock()
	testChunkSizeOverride = sz
}

// ResetTestChunkSizeOverride 重置测试切片分块阈值
func ResetTestChunkSizeOverride() {
	testChunkOverrideMu.Lock()
	defer testChunkOverrideMu.Unlock()
	testChunkSizeOverride = 0
}

func getEffectiveChunkSize(chunkSize int64) int64 {
	testChunkOverrideMu.RLock()
	defer testChunkOverrideMu.RUnlock()
	if testChunkSizeOverride > 0 {
		return testChunkSizeOverride
	}
	if chunkSize <= 0 {
		return 16 * 1024 * 1024
	}
	return chunkSize
}

// ReadPhysicalLine 从带缓冲的 reader 中完整读取一行物理行，具备任意长行自适应缓存拼接、
// \r\n (CRLF) 与 \n 精确字节消费计量、以及文件末尾无换行符时的边界保真能力。
func ReadPhysicalLine(reader *bufio.Reader, lineBuf []byte) ([]byte, int64, error) {
	lineBuf = lineBuf[:0]
	var totalBytes int64
	for {
		slice, err := reader.ReadSlice('\n')
		totalBytes += int64(len(slice))
		if err == nil {
			if len(lineBuf) == 0 {
				return slice, totalBytes, nil
			}
			lineBuf = append(lineBuf, slice...)
			return lineBuf, totalBytes, nil
		}
		if err == bufio.ErrBufferFull {
			lineBuf = append(lineBuf, slice...)
			continue
		}
		if err == io.EOF {
			if len(lineBuf) == 0 && len(slice) > 0 {
				return slice, totalBytes, nil
			}
			if len(slice) > 0 {
				lineBuf = append(lineBuf, slice...)
			}
			if len(lineBuf) > 0 {
				return lineBuf, totalBytes, nil
			}
			return nil, totalBytes, io.EOF
		}
		return nil, totalBytes, err
	}
}

// FileChunkRange 描述单个并发分块的文件物理偏移与起始行号
type FileChunkRange struct {
	Index       int   // 分块索引 (0-based)
	StartOffset int64 // 起始字节偏移
	EndOffset   int64 // 结束字节偏移
	StartLine   int   // 对应物理起始行号 (1-based)
}

// PlanFileChunkRanges 自适应规划文件多核并发分块切片与起始物理行号
func PlanFileChunkRanges(filePath string, fileSize int64, chunkSize int64, maxWorkers int) []FileChunkRange {
	chunkSize = getEffectiveChunkSize(chunkSize)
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

// PlanSampleChunkRanges 自适应规划文件多核并发分块切片，优先将分块边界对齐至完整的采样块起始点，
// 杜绝分块交界处切断单时刻多核心/多设备指标采样，消除数据截断与重复。
func PlanSampleChunkRanges(filePath string, fileSize int64, chunkSize int64, maxWorkers int, isSampleBoundary func(line []byte) bool) []FileChunkRange {
	chunkSize = getEffectiveChunkSize(chunkSize)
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

	if numWorkers <= 1 || isSampleBoundary == nil {
		return PlanFileChunkRanges(filePath, fileSize, chunkSize, maxWorkers)
	}

	file, err := os.Open(filePath)
	if err != nil {
		return PlanFileChunkRanges(filePath, fileSize, chunkSize, maxWorkers)
	}
	defer file.Close()

	step := fileSize / int64(numWorkers)
	rawOffsets := make([]int64, numWorkers)
	for w := 0; w < numWorkers; w++ {
		rawOffsets[w] = int64(w) * step
	}

	adjustedOffsets := make([]int64, numWorkers)
	adjustedOffsets[0] = 0

	lineBuf := make([]byte, 0, 4096)
	for w := 1; w < numWorkers; w++ {
		target := rawOffsets[w]
		if _, err := file.Seek(target, io.SeekStart); err != nil {
			adjustedOffsets[w] = target
			continue
		}

		reader := bufio.NewReaderSize(file, 64*1024)
		currOffset := target

		// 检查 target 是否恰好位于行首（通过检查前一个字节是否为 \n）
		if target > 0 {
			var prevByte [1]byte
			if _, pErr := file.Seek(target-1, io.SeekStart); pErr == nil {
				if n, _ := file.Read(prevByte[:]); n == 1 && prevByte[0] != '\n' {
					file.Seek(target, io.SeekStart)
					reader.Reset(file)
					_, consumed, rErr := ReadPhysicalLine(reader, lineBuf)
					if rErr != nil {
						adjustedOffsets[w] = target
						continue
					}
					currOffset += consumed
				} else {
					file.Seek(target, io.SeekStart)
					reader.Reset(file)
				}
			}
		}

		// 从当前行首向前探查采样边界 (限制探查窗口在 512KB 内，避免长距离扫描)
		foundBoundary := false
		var boundaryOffset int64 = currOffset
		maxScanOffset := target + 512*1024
		if maxScanOffset > fileSize {
			maxScanOffset = fileSize
		}

		for currOffset < maxScanOffset {
			candidateOffset := currOffset
			lineBytes, consumed, rErr := ReadPhysicalLine(reader, lineBuf)
			if rErr != nil || consumed == 0 {
				break
			}
			currOffset += consumed
			trimmed := BytesTrim(lineBytes)
			if len(trimmed) > 0 && isSampleBoundary(trimmed) {
				foundBoundary = true
				boundaryOffset = candidateOffset
				break
			}
		}

		if foundBoundary && boundaryOffset > adjustedOffsets[w-1] && boundaryOffset < fileSize {
			adjustedOffsets[w] = boundaryOffset
		} else {
			adjustedOffsets[w] = adjustedOffsets[w-1]
		}
	}

	// 确保切片边界严格递增
	finalOffsets := []int64{0}
	for w := 1; w < len(adjustedOffsets); w++ {
		if adjustedOffsets[w] > finalOffsets[len(finalOffsets)-1] && adjustedOffsets[w] < fileSize {
			finalOffsets = append(finalOffsets, adjustedOffsets[w])
		}
	}

	startLines := ComputeChunkStartLines(filePath, finalOffsets)
	actualWorkers := len(finalOffsets)
	ranges := make([]FileChunkRange, actualWorkers)
	for w := 0; w < actualWorkers; w++ {
		end := fileSize
		if w+1 < actualWorkers {
			end = finalOffsets[w+1]
		}
		ranges[w] = FileChunkRange{
			Index:       w,
			StartOffset: finalOffsets[w],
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
	CommonTimeRegex1224 = regexp.MustCompile(`(?i)\b(\d{1,2}):(\d{2}):(\d{2})(?:\s*([ap]m))?\b`)
	CommonIsoDateRegex  = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	CommonCnDateRegex   = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	CommonEnDateRegex1  = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	CommonEnDateRegex2  = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

func isValidDate(yr, mo, da int) bool {
	if yr < 1970 || yr > 9999 || mo < 1 || mo > 12 || da < 1 || da > 31 {
		return false
	}
	t := time.Date(yr, time.Month(mo), da, 0, 0, 0, 0, time.UTC)
	return t.Year() == yr && int(t.Month()) == mo && t.Day() == da
}

func formatDateTime(date string, hh, mm, ss int) string {
	var buf [20]byte
	if len(date) >= 10 {
		copy(buf[:10], date[:10])
	} else {
		return date + " " + formatTime(hh, mm, ss)
	}
	buf[10] = ' '
	buf[11] = byte('0' + (hh/10)%10)
	buf[12] = byte('0' + hh%10)
	buf[13] = ':'
	buf[14] = byte('0' + (mm/10)%10)
	buf[15] = byte('0' + mm%10)
	buf[16] = ':'
	buf[17] = byte('0' + (ss/10)%10)
	buf[18] = byte('0' + ss%10)
	return string(buf[:19])
}

func formatTime(hh, mm, ss int) string {
	var buf [8]byte
	buf[0] = byte('0' + (hh/10)%10)
	buf[1] = byte('0' + hh%10)
	buf[2] = ':'
	buf[3] = byte('0' + (mm/10)%10)
	buf[4] = byte('0' + mm%10)
	buf[5] = ':'
	buf[6] = byte('0' + (ss/10)%10)
	buf[7] = byte('0' + ss%10)
	return string(buf[:8])
}

func formatDate(y, m, d int) string {
	var buf [10]byte
	buf[0] = byte('0' + (y/1000)%10)
	buf[1] = byte('0' + (y/100)%10)
	buf[2] = byte('0' + (y/10)%10)
	buf[3] = byte('0' + y%10)
	buf[4] = '-'
	buf[5] = byte('0' + (m/10)%10)
	buf[6] = byte('0' + m%10)
	buf[7] = '-'
	buf[8] = byte('0' + (d/10)%10)
	buf[9] = byte('0' + d%10)
	return string(buf[:10])
}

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

	canonical := strings.Trim(lineTrim, "[] \t\r\n")
	if ts, ok := FastExtractTimestampBytes([]byte(canonical), currDate, lastHour, is12Hour); ok {
		return ts, true
	}

	tMatch := CommonTimeRegex1224.FindStringSubmatch(lineTrim)
	if len(tMatch) < 4 {
		return "", false
	}

	hh, err1 := strconv.Atoi(tMatch[1])
	mm, err2 := strconv.Atoi(tMatch[2])
	ss, err3 := strconv.Atoi(tMatch[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return "", false
	}
	if mm < 0 || mm > 59 || ss < 0 || ss > 59 {
		return "", false
	}

	ampm := strings.ToUpper(tMatch[4])
	hasAMPM := (ampm == "AM" || ampm == "PM")
	if hasAMPM {
		if hh < 1 || hh > 12 {
			return "", false
		}
		if ampm == "PM" {
			if hh < 12 {
				hh += 12
			}
		} else if ampm == "AM" {
			if hh == 12 {
				hh = 0
			}
		}
	} else {
		if hh < 0 || hh > 23 {
			return "", false
		}
	}

	candidateDate := ""
	if currDate != nil {
		candidateDate = *currDate
	}
	hasExplicitDate := false

	if m := CommonIsoDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mo, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
			hasExplicitDate = true
		} else {
			return "", false
		}
	} else if m := CommonCnDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mo, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
			hasExplicitDate = true
		} else {
			return "", false
		}
	} else if m := CommonEnDateRegex1.FindStringSubmatch(lineTrim); len(m) == 4 {
		mo := CommonMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mo > 0 && y > 0 && d > 0 && isValidDate(y, mo, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
			hasExplicitDate = true
		} else {
			return "", false
		}
	} else if m := CommonEnDateRegex2.FindStringSubmatch(lineTrim); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo := CommonMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mo > 0 && y > 0 && d > 0 && isValidDate(y, mo, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
			hasExplicitDate = true
		} else {
			return "", false
		}
	}

	// 自动跨午夜检测：仅在无明确显式日期时推断午夜回绕
	if !hasExplicitDate && lastHour != nil && *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", candidateDate); err == nil {
			candidateDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}

	if currDate != nil && candidateDate != "" {
		*currDate = candidateDate
	}
	if lastHour != nil {
		*lastHour = hh
	}
	if is12Hour != nil && hasAMPM {
		*is12Hour = true
	}

	if candidateDate == "" {
		return formatTime(hh, mm, ss), true
	}
	return formatDateTime(candidateDate, hh, mm, ss), true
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
				p0, ok0 := ParseIntBytes(parts[0])
				p1, ok1 := ParseIntBytes(parts[1])
				p2, ok2 := ParseIntBytes(parts[2])
				if ok0 && ok1 && ok2 {
					var yr, mo, da int
					if p0 >= 1000 || len(parts[0]) == 4 {
						// YYYY/MM/DD
						yr = int(p0)
						mo = int(p1)
						da = int(p2)
					} else {
						// MM/DD/YYYY or MM/DD/YY
						mo = int(p0)
						da = int(p1)
						yr = int(p2)
						if yr < 100 {
							yr += 2000
						}
					}
					if isValidDate(yr, mo, da) {
						*currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
						return true
					}
				}
			}
		} else if len(f) == 10 && f[4] == '-' && f[7] == '-' {
			y, ok0 := ParseIntBytes(f[:4])
			mo, ok1 := ParseIntBytes(f[5:7])
			da, ok2 := ParseIntBytes(f[8:10])
			if ok0 && ok1 && ok2 && isValidDate(int(y), int(mo), int(da)) {
				*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, da)
				return true
			}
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
	if BytesHasPrefixFold(s, []byte("Date:")) {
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

	// 严禁 3 位或更多数字的小时，如 123:00:00
	if timeStartIdx > 0 && s[timeStartIdx-1] >= '0' && s[timeStartIdx-1] <= '9' {
		return "", false
	}
	if timeStartIdx > 0 {
		prevC := s[timeStartIdx-1]
		if prevC != ' ' && prevC != '\t' && prevC != 'T' && prevC != '[' {
			return "", false
		}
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
	if mm < 0 || mm > 59 || ss < 0 || ss > 59 {
		return "", false
	}

	// 提取 AM/PM (兼容带空格与不带空格格式，如 12:00:00 PM 与 12:00:00PM)
	suffix := s[idx+6:]
	hasAMPM := false
	isPM := false

	if len(suffix) > 0 {
		trimmedSuffix := bytes.TrimSpace(suffix)
		if len(trimmedSuffix) >= 2 {
			c0 := trimmedSuffix[0]
			c1 := trimmedSuffix[1]
			if (c0 == 'P' || c0 == 'p') && (c1 == 'M' || c1 == 'm') {
				if len(trimmedSuffix) == 2 || trimmedSuffix[2] == ' ' || trimmedSuffix[2] == '\t' || trimmedSuffix[2] == ']' || trimmedSuffix[2] == '\r' || trimmedSuffix[2] == '\n' {
					hasAMPM = true
					isPM = true
				} else {
					return "", false
				}
			} else if (c0 == 'A' || c0 == 'a') && (c1 == 'M' || c1 == 'm') {
				if len(trimmedSuffix) == 2 || trimmedSuffix[2] == ' ' || trimmedSuffix[2] == '\t' || trimmedSuffix[2] == ']' || trimmedSuffix[2] == '\r' || trimmedSuffix[2] == '\n' {
					hasAMPM = true
					isPM = false
				} else {
					return "", false
				}
			} else {
				c := suffix[0]
				if c != ' ' && c != '\t' && c != ']' && c != '\r' && c != '\n' {
					return "", false
				}
			}
		} else {
			c := suffix[0]
			if c != ' ' && c != '\t' && c != ']' && c != '\r' && c != '\n' {
				return "", false
			}
		}
	}

	if hasAMPM {
		if hh < 1 || hh > 12 {
			return "", false
		}
		if isPM {
			if hh < 12 {
				hh += 12
			}
		} else {
			if hh == 12 {
				hh = 0
			}
		}
	} else {
		if hh < 0 || hh > 23 {
			return "", false
		}
	}

	candidateDate := ""
	if currDate != nil {
		candidateDate = *currDate
	}
	hasExplicitDate := false

	// 提取前缀年月日 (如 09/16/2026 或 2026/09/16 或 2026-09-16)
	prefix := bytes.TrimSpace(s[:timeStartIdx])
	if len(prefix) > 0 {
		if bytes.Contains(prefix, []byte("/")) {
			parts := bytes.Split(prefix, []byte("/"))
			if len(parts) == 3 {
				p0, ok0 := ParseIntBytes(parts[0])
				p1, ok1 := ParseIntBytes(parts[1])
				p2, ok2 := ParseIntBytes(parts[2])
				if ok0 && ok1 && ok2 {
					var yr, mo, da int
					if p0 >= 1000 || len(parts[0]) == 4 {
						yr = int(p0)
						mo = int(p1)
						da = int(p2)
					} else {
						mo = int(p0)
						da = int(p1)
						yr = int(p2)
						if yr < 100 {
							yr += 2000
						}
					}
					if isValidDate(yr, mo, da) {
						candidateDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
						hasExplicitDate = true
					} else {
						return "", false
					}
				} else {
					return "", false
				}
			} else {
				return "", false
			}
		} else if len(prefix) == 10 && prefix[4] == '-' && prefix[7] == '-' {
			p0, ok0 := ParseIntBytes(prefix[:4])
			p1, ok1 := ParseIntBytes(prefix[5:7])
			p2, ok2 := ParseIntBytes(prefix[8:10])
			if ok0 && ok1 && ok2 && isValidDate(int(p0), int(p1), int(p2)) {
				candidateDate = string(prefix)
				hasExplicitDate = true
			} else {
				return "", false
			}
		} else {
			return "", false
		}
	}

	// 自动跨午夜检测：仅在无明确显式日期时推断午夜回绕
	if !hasExplicitDate && lastHour != nil && *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", candidateDate); err == nil {
			candidateDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}

	if currDate != nil && candidateDate != "" {
		*currDate = candidateDate
	}
	if lastHour != nil {
		*lastHour = hh
	}
	if is12Hour != nil && hasAMPM {
		*is12Hour = true
	}

	if candidateDate == "" {
		return formatTime(hh, mm, ss), true
	}
	return formatDateTime(candidateDate, hh, mm, ss), true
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
	if resp.TotalPoints == 0 {
		resp.TotalPoints = rawTotal
	}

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

// Repeated per-target rows carry the same clock. Reuse its validated canonical
// timestamp while still parsing every target and metric. Cache is per worker.
type chartTimestampCache struct {
	tokens          [4]string
	count           int
	date, timestamp string
}

func (c *chartTimestampCache) extract(line []byte, fields [][]byte, count int, date *string, hour *int, twelve *bool) (string, bool) {
	if count > 0 && count <= len(c.tokens) && count <= len(fields) && c.count == count && c.date == *date {
		same := true
		for i := 0; i < count; i++ {
			if string(fields[i]) != c.tokens[i] {
				same = false
				break
			}
		}
		if same {
			return c.timestamp, true
		}
	}
	ts, ok := FastExtractTimestampBytes(line, date, hour, twelve)
	if ok && count > 0 && count <= len(c.tokens) && count <= len(fields) {
		for i := 0; i < count; i++ {
			c.tokens[i] = string(fields[i])
		}
		c.count = count
		c.date = *date
		c.timestamp = ts
	}
	return ts, ok
}
