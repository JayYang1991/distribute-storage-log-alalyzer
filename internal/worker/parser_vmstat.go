package worker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// vmstatNativeParser 实现内置 Go 原生 vmstat 解析引擎
type vmstatNativeParser struct{}

func (p *vmstatNativeParser) ID() string {
	return "native:vmstat"
}

func (p *vmstatNativeParser) Name() string {
	return "Go 原生 vmstat 系统核心指标引擎 (内置)"
}

func (p *vmstatNativeParser) Description() string {
	return "内核级高性能流式解析 Linux vmstat 周期性时序数据，深度过滤系统杂质日志，按 CPU利用率/进程队列/系统中断与上下文切换/内存分布/块设备IO/Swap 6 核心维度聚合呈现"
}

func (p *vmstatNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:vmstat" {
		return true
	}
	if rule.ID == "chart_script_vmstat_default" && (rule.Interpreter == "" || rule.Interpreter == "native:vmstat") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "vmstat") || strings.Contains(rNameLower, "vmstat") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&vmstatNativeParser{})
}

// 6 大核心系统性能分组定义
var defaultVmstatGroups = []model.ChartGroupMeta{
	{ID: "cpu_utilization", Name: "CPU利用率分布", Unit: "%", Description: "CPU 各状态占比 (用户态 us、内核态 sy、I/O 等待 wa、空闲 id、虚拟机偷取 st 与综合使用率)"},
	{ID: "procs_queue", Name: "进程队列与阻塞状态", Unit: "个", Description: "CPU 运行队列可运行就绪进程数 (r) 与因 I/O 等资源等待的不可中断阻塞进程数 (b)"},
	{ID: "system_interrupts", Name: "中断与上下文切换", Unit: "次/s", Description: "系统每秒硬件/时钟中断发生次数 (in) 与 CPU 上下文切换速率 (cs)"},
	{ID: "memory_usage", Name: "物理与虚拟内存分布", Unit: "MB", Description: "系统当前空闲物理内存 (free)、缓冲区 (buff)、页面缓存 (cache) 与 Swap 虚拟内存容量"},
	{ID: "block_io", Name: "块设备IO读写", Unit: "blocks/s", Description: "从块设备读入块速率 (bi) 与写入块设备速率 (bo)"},
	{ID: "swap_activity", Name: "Swap换页速率", Unit: "KB/s", Description: "磁盘 Swap 分区换入速率 (si) 与换出速率 (so)，数值持续大于 0 说明物理内存严重不足"},
}

type vmstatMetricInfo struct {
	Group string
	Label string
	Unit  string
	Color string
}

var defaultVmstatMetricOrder = []string{
	// CPU利用率分布
	"cpu_util",
	"us",
	"sy",
	"wa",
	"id",
	"st",
	"gu",
	// 进程队列与阻塞状态
	"r",
	"b",
	// 中断与上下文切换
	"cs",
	"in",
	// 物理与虚拟内存分布
	"free_mb",
	"buff_mb",
	"cache_mb",
	"swpd_mb",
	// 块设备IO读写
	"bi",
	"bo",
	// Swap换页速率
	"si",
	"so",
}

var defaultVmstatMetricMap = map[string]vmstatMetricInfo{
	"cpu_util": {"CPU利用率分布", "总 CPU 使用率 (%)", "%", "#ec4899"},
	"us":       {"CPU利用率分布", "用户态 CPU (us)", "%", "#38bdf8"},
	"sy":       {"CPU利用率分布", "系统态 CPU (sy)", "%", "#f59e0b"},
	"wa":       {"CPU利用率分布", "IO等待 CPU (wa)", "%", "#ef4444"},
	"id":       {"CPU利用率分布", "空闲 CPU (id)", "%", "#34d399"},
	"st":       {"CPU利用率分布", "虚拟机偷取 CPU (st)", "%", "#a855f7"},
	"gu":       {"CPU利用率分布", "虚拟机 Guest CPU (gu)", "%", "#3b82f6"},

	"r": {"进程队列与阻塞状态", "运行队列就绪进程 (r)", "个", "#38bdf8"},
	"b": {"进程队列与阻塞状态", "不可中断阻塞进程 (b)", "个", "#ef4444"},

	"cs": {"中断与上下文切换", "上下文切换 (cs)", "次/s", "#06b6d4"},
	"in": {"中断与上下文切换", "系统中断数 (in)", "次/s", "#f97316"},

	"free_mb":  {"物理与虚拟内存分布", "空闲物理内存 (MB)", "MB", "#34d399"},
	"buff_mb":  {"物理与虚拟内存分布", "Buffer 缓冲区 (MB)", "MB", "#38bdf8"},
	"cache_mb": {"物理与虚拟内存分布", "Page Cache 缓存 (MB)", "MB", "#a855f7"},
	"swpd_mb":  {"物理与虚拟内存分布", "已用 Swap 容量 (MB)", "MB", "#f59e0b"},

	"bi": {"块设备IO读写", "块设备读 (bi)", "blocks/s", "#38bdf8"},
	"bo": {"块设备IO读写", "块设备写 (bo)", "blocks/s", "#f59e0b"},

	"si": {"Swap换页速率", "Swap 换入 (si)", "KB/s", "#06b6d4"},
	"so": {"Swap换页速率", "Swap 换出 (so)", "KB/s", "#f97316"},
}

func isNonVmstatNoiseLine(lower string) bool {
	noiseKeywords := []string{
		"kernel:", "systemd", "cron", "[error]", "[warn]", "[info]", "[debug]",
		"[fatal]", "exception", "failed", "error:", "sshd", "audit", "pam_unix",
		"while true", "sleep ", "echo ",
	}
	for _, kw := range noiseKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// extractVmstatTimestamp 从类似 [ date: $(date) ]、[date: ...] 或外部日期行中提取标准时间戳
func extractVmstatTimestamp(line string, currDate *string) (string, bool) {
	lineTrim := strings.TrimSpace(line)
	lower := strings.ToLower(lineTrim)

	if isNonVmstatNoiseLine(lower) {
		// 允许包含 date 的行通过提取
		if !strings.Contains(lower, "date") {
			return "", false
		}
	}

	// 排除表头干扰
	if strings.HasPrefix(lower, "procs") || strings.HasPrefix(lower, "--procs--") {
		return "", false
	}

	tMatch := CommonTimeRegex1224.FindStringSubmatch(lineTrim)
	if len(tMatch) < 4 {
		return "", false
	}
	hh, errH := strconv.Atoi(tMatch[1])
	mm, errM := strconv.Atoi(tMatch[2])
	ss, errS := strconv.Atoi(tMatch[3])
	if errH != nil || errM != nil || errS != nil {
		return "", false
	}
	if mm < 0 || mm > 59 || ss < 0 || ss > 59 {
		return "", false
	}

	ampm := strings.ToUpper(tMatch[4])
	if ampm == "PM" {
		if hh < 1 || hh > 12 {
			return "", false
		}
		if hh < 12 {
			hh += 12
		}
	} else if ampm == "AM" {
		if hh < 1 || hh > 12 {
			return "", false
		}
		if hh == 12 {
			hh = 0
		}
	} else {
		if hh < 0 || hh > 23 {
			return "", false
		}
	}
	timeStr := fmt.Sprintf("%02d:%02d:%02d", hh, mm, ss)

	var dateStr string
	if m := CommonIsoDateRegex.FindStringSubmatch(lineTrim); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mon, d) {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := CommonCnDateRegex.FindStringSubmatch(lineTrim); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mon, d) {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := CommonEnDateRegex1.FindStringSubmatch(lineTrim); len(m) >= 4 {
		mon := CommonMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 && isValidDate(y, mon, d) {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := CommonEnDateRegex2.FindStringSubmatch(lineTrim); len(m) >= 4 {
		d, _ := strconv.Atoi(m[1])
		mon := CommonMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 && isValidDate(y, mon, d) {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	}

	if dateStr != "" {
		if currDate != nil {
			*currDate = dateStr
		}
	} else if currDate != nil && *currDate != "" {
		dateStr = *currDate
	} else {
		dateStr = time.Now().Format("2006-01-02")
	}

	return fmt.Sprintf("%s %s", dateStr, timeStr), true
}

// parseVmstatLine 解析单行 vmstat 数据行，兼容 -t 时间戳尾随与无时间戳格式
func parseVmstatLine(line string, currDate, currTime string) (string, map[string]float64, bool) {
	fields := strings.Fields(line)
	if len(fields) < 16 {
		return "", nil, false
	}

	// 快速校验前 16 个字段是否全为有效数值，彻底拒绝 NaN / Inf
	nums := make([]float64, 16)
	for i := 0; i < 16; i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return "", nil, false
		}
		nums[i] = v
	}

	st := 0.0
	gu := -1.0
	remaining := fields[16:]

	// 尝试解析 st (第 17 列)
	if len(remaining) > 0 {
		if v, err := strconv.ParseFloat(remaining[0], 64); err == nil {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return "", nil, false
			}
			st = v
			remaining = remaining[1:]
		}
	}

	// 尝试解析 gu (部分内核支持 guest 时间)
	if len(remaining) > 0 {
		if v, err := strconv.ParseFloat(remaining[0], 64); err == nil {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return "", nil, false
			}
			gu = v
			remaining = remaining[1:]
		}
	}

	// 解析时间戳部分 (如 vmstat -t 输出 "2026-09-16 17:09:54" 或 "17:09:54" 或 "2026-09-16 02:30:00 PM")
	parsedTime := ""
	if len(remaining) > 0 {
		remStr := strings.TrimSpace(strings.Join(remaining, " "))
		if len(remStr) >= 7 {
			var dummyHour int
			var dummyIs12 bool
			cd := currDate
			if ts, ok := FastExtractTimestampBytes([]byte(remStr), &cd, &dummyHour, &dummyIs12); ok {
				parsedTime = ts
			}
		}
	}

	cpuUtil := 100.0 - nums[14]
	if cpuUtil < 0 {
		cpuUtil = 0
	} else if cpuUtil > 100 {
		cpuUtil = 100
	}

	metrics := map[string]float64{
		"r":        nums[0],
		"b":        nums[1],
		"swpd_mb":  math.Round((nums[2]/1024.0)*100) / 100,
		"free_mb":  math.Round((nums[3]/1024.0)*100) / 100,
		"buff_mb":  math.Round((nums[4]/1024.0)*100) / 100,
		"cache_mb": math.Round((nums[5]/1024.0)*100) / 100,
		"si":       nums[6],
		"so":       nums[7],
		"bi":       nums[8],
		"bo":       nums[9],
		"in":       nums[10],
		"cs":       nums[11],
		"us":       nums[12],
		"sy":       nums[13],
		"id":       nums[14],
		"wa":       nums[15],
		"st":       st,
		"cpu_util": math.Round(cpuUtil*10) / 10,
	}
	if gu >= 0 {
		metrics["gu"] = gu
	}

	return parsedTime, metrics, true
}

func parseVmstatLineBytesToSlice(line []byte, currDate, currTime string, fieldsBuf [][]byte, outVals []float64) (string, [][]byte, bool, bool) {
	fields := FastSplitFields(line, fieldsBuf)
	if len(fields) < 16 {
		return "", fields, false, false
	}

	var nums [16]float64
	for i := 0; i < 16; i++ {
		v, ok := ParseFloatBytes(fields[i])
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fields, false, false
		}
		nums[i] = v
	}

	st := 0.0
	gu := 0.0
	hasGu := false
	remIdx := 16

	if remIdx < len(fields) {
		if v, ok := ParseFloatBytes(fields[remIdx]); ok {
			st = v
			remIdx++
		}
	}

	if remIdx < len(fields) {
		if v, ok := ParseFloatBytes(fields[remIdx]); ok {
			gu = v
			hasGu = true
			remIdx++
		}
	}

	parsedTime := ""
	if remIdx < len(fields) {
		if len(fields)-remIdx == 2 && len(fields[remIdx]) == 10 && len(fields[remIdx+1]) == 8 && fields[remIdx][4] == '-' {
			var stamp [19]byte
			copy(stamp[:10], fields[remIdx])
			stamp[10] = ' '
			copy(stamp[11:], fields[remIdx+1])
			if _, _, valid := chartClock(stamp[:], "vmstat"); valid {
				parsedTime = string(stamp[:])
			}
		} else {
			remBytes := bytes.Join(fields[remIdx:], []byte(" "))
			if len(remBytes) >= 7 {
				var dummyHour int
				var dummyIs12 bool
				cd := currDate
				if ts, ok := FastExtractTimestampBytes(remBytes, &cd, &dummyHour, &dummyIs12); ok {
					parsedTime = ts
				}
			}
		}

	}
	cpuUtil := 100.0 - nums[14]
	if cpuUtil < 0 {
		cpuUtil = 0
	} else if cpuUtil > 100 {
		cpuUtil = 100
	}

	// 0: cpu_util, 1: us, 2: sy, 3: wa, 4: id, 5: st, 6: gu
	// 7: r, 8: b, 9: cs, 10: in
	// 11: free_mb, 12: buff_mb, 13: cache_mb, 14: swpd_mb
	// 15: bi, 16: bo, 17: si, 18: so
	outVals[0] = math.Round(cpuUtil*10) / 10
	outVals[1] = nums[12]
	outVals[2] = nums[13]
	outVals[3] = nums[15]
	outVals[4] = nums[14]
	outVals[5] = st
	outVals[6] = gu
	outVals[7] = nums[0]
	outVals[8] = nums[1]
	outVals[9] = nums[11]
	outVals[10] = nums[10]
	outVals[11] = math.Round((nums[3]/1024.0)*100) / 100
	outVals[12] = math.Round((nums[4]/1024.0)*100) / 100
	outVals[13] = math.Round((nums[5]/1024.0)*100) / 100
	outVals[14] = math.Round((nums[2]/1024.0)*100) / 100
	outVals[15] = nums[8]
	outVals[16] = nums[9]
	outVals[17] = nums[6]
	outVals[18] = nums[7]

	return parsedTime, fields, true, hasGu
}

type vmstatInlineClockKey struct{}

var errVmstatStatefulClock = errors.New("vmstat row requires inherited clock")

type vmstatChunkData struct {
	timestamps     []string
	lineNumbers    []int
	systemMetrics  map[string][]float64
	headerSeenCols map[string]bool
	reducer        *BoundedTimeSeriesReducer
	hasGU          bool
	err            error
}

func isVmstatSampleBoundary(line []byte) bool {
	str := string(line)
	pTime, _, isData := parseVmstatLine(str, "", "")
	return isData && len(pTime) >= 19 && pTime[4] == '-' && pTime[7] == '-'
}

func parseVmstatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	useReducer bool,
	startUnix, endUnix int64,
	numBuckets int,
	maxTargets int,
	maxMemoryBudget int64,
) (*vmstatChunkData, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	currDate := baseDate
	var reader *bufio.Reader
	var bytesConsumed int64
	lineBuf := make([]byte, 0, 4096)

	if startOffset > 0 {
		var isMidLine bool
		var prev [1]byte
		if _, pErr := file.Seek(startOffset-1, io.SeekStart); pErr == nil {
			if n, _ := file.Read(prev[:]); n == 1 && prev[0] != '\n' {
				isMidLine = true
			}
		}
		if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
			return nil, err
		}
		reader = bufio.NewReaderSize(file, 256*1024)
		if isMidLine {
			_, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
			if rErr != nil && rErr != io.EOF {
				return nil, rErr
			}
			bytesConsumed += nConsumed
		}
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &vmstatChunkData{
		headerSeenCols: make(map[string]bool),
	}

	var cReducer *BoundedTimeSeriesReducer
	var targetIdx int
	expectInline := false
	if ctx != nil {
		expectInline, _ = ctx.Value(vmstatInlineClockKey{}).(bool)
	}
	valsBuf := make([]float64, len(defaultVmstatMetricOrder))
	fieldsBuf := make([][]byte, 32)
	if useReducer {
		cReducer = newReducerForContext(ctx, startUnix, endUnix, numBuckets, len(defaultVmstatMetricOrder))
		if maxTargets > 0 {
			cReducer.SetMaxTargets(maxTargets)
		}
		if maxMemoryBudget > 0 {
			cReducer.SetMaxMemoryBudget(maxMemoryBudget)
		}
		targetIdx = cReducer.GetOrCreateTarget("system")
		if targetIdx < 0 {
			return nil, ErrResourceBudgetExceeded
		}
		res.reducer = cReducer
	} else {
		res.timestamps = make([]string, 0, 1024)
		res.lineNumbers = make([]int, 0, 1024)
		res.systemMetrics = make(map[string][]float64)
		for _, k := range defaultVmstatMetricOrder {
			res.systemMetrics[k] = make([]float64, 0, 1024)
		}
	}

	var (
		currentTrackerTime = ""
		sampleCountInBlock = 0
	)

	advanceCurrentTime := func() string {
		if currentTrackerTime == "" {
			return ""
		}
		if sampleCountInBlock == 0 {
			sampleCountInBlock++
			return currentTrackerTime
		}
		sampleCountInBlock++
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", currentTrackerTime, time.Local); err == nil {
			currentTrackerTime = t.Add(time.Second).Format("2006-01-02 15:04:05")
			return currentTrackerTime
		}
		return currentTrackerTime
	}

	linesRead := 0
	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil {
			if rErr == io.EOF {
				if len(lineBytes) == 0 {
					break
				}
			} else {
				return nil, rErr
			}
		}
		bytesConsumed += nConsumed

		trimBytes := BytesTrim(lineBytes)
		if len(trimBytes) == 0 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		lineTrim := ""
		if !useReducer || trimBytes[0] < '0' || trimBytes[0] > '9' {
			lineTrim = string(trimBytes)
		}
		currentPhysicalLine := startLine + linesRead - 1

		// 1. 尝试作为 vmstat 数据行解析
		if useReducer {
			parseDate := currDate
			if expectInline {
				parseDate = ""
			}
			pTime, fBuf, isData, hasGu := parseVmstatLineBytesToSlice(trimBytes, parseDate, currentTrackerTime, fieldsBuf, valsBuf)
			if expectInline && isData && (len(pTime) < 19 || pTime[4] != '-' || pTime[7] != '-') {
				return nil, errVmstatStatefulClock
			}
			fieldsBuf = fBuf
			if isData {
				if hasGu {
					res.hasGU = true
				}
				finalPointTime := pTime
				if finalPointTime == "" {
					finalPointTime = advanceCurrentTime()
				} else {
					currentTrackerTime = finalPointTime
					sampleCountInBlock = 1
					if len(finalPointTime) >= 10 && finalPointTime[4] == '-' && finalPointTime[7] == '-' {
						currDate = finalPointTime[:10]
					}
				}

				if finalPointTime != "" {
					inWin := true
					if startTimeWindow != "" && finalPointTime < startTimeWindow {
						inWin = false
					}
					if endTimeWindow != "" && finalPointTime > endTimeWindow {
						inWin = false
					}
					if inWin {
						u := fastParseTSUnix(finalPointTime, startUnix)
						if err := cReducer.AddSample(targetIdx, finalPointTime, u, currentPhysicalLine, valsBuf); err != nil {
							return nil, err
						}
						cReducer.IncTotalPoints(1)
						if len(res.headerSeenCols) == 0 {
							for _, k := range defaultVmstatMetricOrder {
								if k != "gu" {
									res.headerSeenCols[k] = true
								}
							}
						}
						if hasGu {
							res.headerSeenCols["gu"] = true
						}
					}
				}

				if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
					break
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		} else {
			pTime, metrics, isData := parseVmstatLine(lineTrim, currDate, currentTrackerTime)
			if isData {
				finalPointTime := pTime
				if finalPointTime == "" {
					finalPointTime = advanceCurrentTime()
				} else {
					currentTrackerTime = finalPointTime
					sampleCountInBlock = 1
					if len(finalPointTime) >= 10 && finalPointTime[4] == '-' && finalPointTime[7] == '-' {
						currDate = finalPointTime[:10]
					}
				}

				if finalPointTime != "" {
					res.timestamps = append(res.timestamps, finalPointTime)
					res.lineNumbers = append(res.lineNumbers, currentPhysicalLine)
					for k, v := range metrics {
						res.headerSeenCols[k] = true
						res.systemMetrics[k] = append(res.systemMetrics[k], v)
					}
					// 若 gu 未出现则补充 0
					if _, hasGu := metrics["gu"]; !hasGu {
						res.systemMetrics["gu"] = append(res.systemMetrics["gu"], 0)
					}
				}

				if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
					break
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 严禁数据行特征文本误穿透入外部时间戳匹配逻辑
		if len(lineTrim) > 0 && lineTrim[0] >= '0' && lineTrim[0] <= '9' {
			if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
				break
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 尝试作为外部时间戳 [ date: $(date) ] 解析
		if ts, ok := extractVmstatTimestamp(lineTrim, &currDate); ok {
			currentTrackerTime = ts
			sampleCountInBlock = 0
			if len(ts) >= 10 && ts[4] == '-' && ts[7] == '-' {
				currDate = ts[:10]
			}
		}

		if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
			break
		}
		if rErr == io.EOF {
			break
		}
	}

	return res, nil
}

func (p *vmstatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	fileInfo, err := os.Stat(pCtx.TargetFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat vmstat log file: %w", err)
	}

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	fileSize := fileInfo.Size()
	filePath := pCtx.TargetFilePath

	// 完整安全线性预检：建立多核并发切片资格 (使用 ReadPhysicalLine 与上下文取消感知)
	// 任何无 FULL 权威日期+时间的数据行均强制触发单核顺序降级，同时保留日志首个权威基准日期，严禁无效日期升格为权威日期
	hasInlineTimestamps := true
	dataRowCount := 0
	authoritativeDate := ""

	probeFile, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open vmstat log file: %w", err)
	}
	defer probeFile.Close()

	reader := bufio.NewReaderSize(probeFile, 256*1024)
	lineBuf := make([]byte, 0, 4096)
	linesRead := 0

	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		lineBytes, _, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, rErr
		}
		if len(lineBytes) == 0 && rErr == io.EOF {
			break
		}

		trimmed := BytesTrim(lineBytes)
		if len(trimmed) == 0 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		lineStr := string(trimmed)

		// 1. 尝试从外部标记行 (如 [ date: 2026-09-16 10:00:00 ]) 提取真实有效日期
		if len(trimmed) > 0 && (trimmed[0] < '0' || trimmed[0] > '9') {
			var extDate string
			if _, ok := extractVmstatTimestamp(lineStr, &extDate); ok && extDate != "" {
				if authoritativeDate == "" {
					authoritativeDate = extDate
				}
			}
		}

		// 2. 尝试解析为 vmstat 数据行
		pTime, _, isData := parseVmstatLine(lineStr, "", "")
		if isData {
			dataRowCount++
			// 任何数据行若没有完整权威的日期+时间（如仅时间、无时间或时间戳无效），
			// 均无法在多核并行分块中正确独立继承日期，必须安全降级至单核顺序解析
			hasFullDateTime := len(pTime) >= 19 && pTime[4] == '-' && pTime[7] == '-'
			if !hasFullDateTime {
				hasInlineTimestamps = false
			} else if authoritativeDate == "" {
				authoritativeDate = pTime[:10]
			}
		}

		if dataRowCount >= 10 || linesRead >= 200 {
			break
		}

		if rErr == io.EOF {
			break
		}
	}
	probeFile.Close()

	if dataRowCount == 0 || !hasInlineTimestamps {
		hasInlineTimestamps = false
	}

	baseDate := authoritativeDate
	if baseDate == "" {
		if pCtx.FileInfo != nil {
			baseDate = pCtx.FileInfo.ModTime().Format("2006-01-02")
		} else {
			baseDate = time.Now().Format("2006-01-02")
		}
	}

	useReducer := pCtx.ForceStreaming || fileSize >= 2*1024*1024 || pCtx.BucketCount > 0
	numBuckets := pCtx.BucketCount
	if numBuckets <= 0 {
		numBuckets = 1000
	}
	var startUnix, endUnix int64
	if useReducer {
		probeFields := make([][]byte, 32)
		var sTS, eTS string
		sTS, eTS, startUnix, endUnix, _ = ProbeLogTimeRange(filePath, fileSize, func(line []byte) (string, int64, bool) {
			var vals [19]float64
			pTime, fBuf, isData, _ := parseVmstatLineBytesToSlice(BytesTrim(line), baseDate, "", probeFields, vals[:])
			probeFields = fBuf
			if isData && pTime != "" {
				u := fastParseTSUnix(pTime, 0)
				return pTime, u, true
			}
			return "", 0, false
		})
		_ = sTS
		_ = eTS
	}

	// 对于依赖外部时间基准或纯合成时间的 vmstat 日志，并行分块无法确定后续分块的时间基准，合情合理地采用安全单核极速快扫
	var ranges []FileChunkRange
	if !hasInlineTimestamps {
		ranges = []FileChunkRange{{
			Index:       0,
			StartOffset: 0,
			EndOffset:   fileSize,
			StartLine:   1,
		}}
	} else {
		maxWorkers := runtime.NumCPU()
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 32 {
			maxWorkers = 32
		}
		chunkSize := int64(8 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		ranges = PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isVmstatSampleBoundary)
	}

	numWorkers := len(ranges)
	chunks := make([]*vmstatChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseVmstatChunkRange(ctx, filePath, 0, fileSize, ranges[0].StartLine, baseDate, pCtx.StartTime, pCtx.EndTime, useReducer, startUnix, endUnix, numBuckets, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
		if err != nil {
			return nil, err
		}
		chunks[0] = cData
	} else {
		var wg sync.WaitGroup
		for _, r := range ranges {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			go func(cr FileChunkRange) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[cr.Index] = &vmstatChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseVmstatChunkRange(context.WithValue(ctx, vmstatInlineClockKey{}, useReducer), filePath, cr.StartOffset, cr.EndOffset, cr.StartLine, baseDate, pCtx.StartTime, pCtx.EndTime, useReducer, startUnix, endUnix, numBuckets, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
				if err != nil {
					cData = &vmstatChunkData{err: err}
				}
				chunks[cr.Index] = cData
			}(r)
		}
		wg.Wait()
	}

	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	needsSequential := false
	for _, c := range chunks {
		if c != nil && errors.Is(c.err, errVmstatStatefulClock) {
			needsSequential = true
		}
	}
	if needsSequential {
		data, err := parseVmstatChunkRange(ctx, filePath, 0, fileSize, 1, baseDate, pCtx.StartTime, pCtx.EndTime, useReducer, startUnix, endUnix, numBuckets, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
		if err != nil {
			return nil, err
		}
		chunks = []*vmstatChunkData{data}
		numWorkers = 1
	}

	for _, c := range chunks {
		if c != nil && c.err != nil {
			return nil, c.err
		}
	}

	if useReducer {
		mainReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, len(defaultVmstatMetricOrder))
		if pCtx.MaxTargets > 0 {
			mainReducer.SetMaxTargets(pCtx.MaxTargets)
		}
		if pCtx.MaxMemoryBudget > 0 {
			mainReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
		}
		hasGU := false
		for _, c := range chunks {
			if c != nil {
				if c.reducer != nil {
					if err := mainReducer.Merge(c.reducer); err != nil {
						return nil, err
					}
				}
				if c.hasGU {
					hasGU = true
				}
			}
		}
		if mainReducer.replay != nil {
			return nil, errReducerReplayComplete
		}
		finalTimestamps, finalTimeLineNumbers := mainReducer.BuildReducedTimeline(maxPoints)
		if err := mainReducer.CompleteSelectedSamples(ctx, finalTimestamps, finalTimeLineNumbers, func(replayCtx context.Context) error {
			_, replayErr := p.ParseStream(replayCtx, pCtx)
			return replayErr
		}); err != nil {
			return nil, err
		}
		targetIdx := mainReducer.GetOrCreateTarget("system")
		if targetIdx < 0 {
			return nil, ErrResourceBudgetExceeded
		}
		systemMetrics, systemLines := mainReducer.ExtractTargetSeries(targetIdx, finalTimestamps)

		var series []model.ChartSeries
		for mIdx, metricKey := range defaultVmstatMetricOrder {
			if metricKey == "gu" && !hasGU {
				continue
			}
			meta, ok := defaultVmstatMetricMap[metricKey]
			if !ok {
				continue
			}
			vals := systemMetrics[mIdx]
			series = append(series, model.ChartSeries{
				Name:        meta.Label,
				Group:       meta.Group,
				Target:      "system",
				Metric:      metricKey,
				Unit:        meta.Unit,
				Color:       meta.Color,
				ChartType:   "line",
				Tags:        map[string]string{"category": "system"},
				Data:        vals,
				LineNumbers: systemLines,
			})
		}

		rawTotal := int(mainReducer.TotalPoints())
		resp := &model.ChartDataResponse{
			Title:       "Linux 系统核心性能时序分析 (vmstat)",
			Description: "内核级极速多核并行流式解析器，支持CPU利用率/进程队列/系统中断与上下文切换/内存分布/块设备IO/Swap 6 核心维度聚合呈现",
			TotalPoints: rawTotal,
			XAxis: model.ChartXAxis{
				Label:       "时间",
				Type:        "time",
				Data:        finalTimestamps,
				LineNumbers: finalTimeLineNumbers,
			},
			Groups: defaultVmstatGroups,
			Series: series,
		}
		resp = FinalizeChartResponse(resp, "native:vmstat", numWorkers, maxPoints)
		resp.Downsampled = true
		resp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, 保真分桶 %d桶, 极值降采样 %d点)", numWorkers, numBuckets, len(resp.XAxis.Data))
		return resp, nil
	}

	// 合并分块结果 (带全局跨午夜时钟校准)
	var finalTimestamps []string
	var finalLineNumbers []int
	finalHeaderSeenCols := make(map[string]bool)
	finalMetrics := make(map[string][]float64)
	for _, k := range defaultVmstatMetricOrder {
		finalMetrics[k] = make([]float64, 0, 1024)
	}

	calibrator := NewGlobalTimeCalibrator(baseDate)

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		for k := range c.headerSeenCols {
			finalHeaderSeenCols[k] = true
		}
		for i, rawTS := range c.timestamps {
			ts := calibrator.Calibrate(rawTS)
			if pCtx.StartTime != "" && ts < pCtx.StartTime {
				continue
			}
			if pCtx.EndTime != "" && ts > pCtx.EndTime {
				continue
			}
			finalTimestamps = append(finalTimestamps, ts)
			if i < len(c.lineNumbers) {
				finalLineNumbers = append(finalLineNumbers, c.lineNumbers[i])
			} else {
				finalLineNumbers = append(finalLineNumbers, 0)
			}
			for _, k := range defaultVmstatMetricOrder {
				if vals, ok := c.systemMetrics[k]; ok && i < len(vals) {
					finalMetrics[k] = append(finalMetrics[k], vals[i])
				} else {
					finalMetrics[k] = append(finalMetrics[k], 0)
				}
			}
		}
	}

	// 构建 Series 列表
	var series []model.ChartSeries
	target := "system"

	for _, metricKey := range defaultVmstatMetricOrder {
		meta, ok := defaultVmstatMetricMap[metricKey]
		if !ok {
			continue
		}

		// 日志中没有的指标项不要展示 (例如未开启 guest 时不展示 gu)
		if !finalHeaderSeenCols[metricKey] {
			continue
		}

		vals := finalMetrics[metricKey]
		if len(vals) == 0 {
			continue
		}

		if len(vals) < len(finalTimestamps) {
			pad := make([]float64, len(finalTimestamps)-len(vals))
			vals = append(vals, pad...)
		} else if len(vals) > len(finalTimestamps) {
			vals = vals[:len(finalTimestamps)]
		}

		var seriesLines []int
		if len(finalLineNumbers) >= len(vals) {
			seriesLines = finalLineNumbers[:len(vals)]
		}

		series = append(series, model.ChartSeries{
			Name:        meta.Label,
			Group:       meta.Group,
			Target:      target,
			Metric:      metricKey,
			Unit:        meta.Unit,
			ChartType:   "line",
			Color:       meta.Color,
			Tags:        map[string]string{"target": target},
			Data:        vals,
			LineNumbers: seriesLines,
		})
	}

	// 仅保留存在实际 Series 的活跃分组
	activeGroups := make(map[string]bool)
	for _, s := range series {
		activeGroups[s.Group] = true
	}
	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultVmstatGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "Linux vmstat 系统核心时序分析",
		Description: "Go 原生流式 vmstat 系统核心性能指标解析引擎，支持 CPU利用率、进程队列、系统中断/上下文切换、内存分布、块设备IO与Swap 6 核心维度呈现",
		XAxis: model.ChartXAxis{
			Label:       "采样时间",
			Type:        "time",
			Data:        finalTimestamps,
			LineNumbers: finalLineNumbers,
		},
		Groups:      finalGroups,
		Series:      series,
		TotalPoints: rawTotal,
	}

	// 1. 在原始高精点位上按组运行突变检测
	groupSeriesMap := make(map[string][]model.ChartSeries)
	for _, s := range series {
		groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
	}

	var allRawAnomalies []model.ChartAnomaly
	for _, gMeta := range finalGroups {
		if gSeries, ok := groupSeriesMap[gMeta.Name]; ok && len(gSeries) > 0 {
			gAnomalies := DetectAnomalies(finalTimestamps, gSeries)
			allRawAnomalies = append(allRawAnomalies, gAnomalies...)
		}
	}
	resp.Anomalies = allRawAnomalies

	// 2. 极值降采样 (保证 100% 突变保留)
	resp = FinalizeChartResponse(resp, "vmstat", numWorkers, maxPoints)

	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
