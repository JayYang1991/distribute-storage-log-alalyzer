package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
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
	"cpu_util": {"CPU利用率分布", "总 CPU 使用率 (%)", "%"},
	"us":       {"CPU利用率分布", "用户态 CPU (us)", "%"},
	"sy":       {"CPU利用率分布", "系统态 CPU (sy)", "%"},
	"wa":       {"CPU利用率分布", "IO等待 CPU (wa)", "%"},
	"id":       {"CPU利用率分布", "空闲 CPU (id)", "%"},
	"st":       {"CPU利用率分布", "虚拟机偷取 CPU (st)", "%"},
	"gu":       {"CPU利用率分布", "虚拟机 Guest CPU (gu)", "%"},

	"r": {"进程队列与阻塞状态", "运行队列就绪进程 (r)", "个"},
	"b": {"进程队列与阻塞状态", "不可中断阻塞进程 (b)", "个"},

	"cs": {"中断与上下文切换", "上下文切换 (cs)", "次/s"},
	"in": {"中断与上下文切换", "系统中断数 (in)", "次/s"},

	"free_mb":  {"物理与虚拟内存分布", "空闲物理内存 (MB)", "MB"},
	"buff_mb":  {"物理与虚拟内存分布", "Buffer 缓冲区 (MB)", "MB"},
	"cache_mb": {"物理与虚拟内存分布", "Page Cache 缓存 (MB)", "MB"},
	"swpd_mb":  {"物理与虚拟内存分布", "已用 Swap 容量 (MB)", "MB"},

	"bi": {"块设备IO读写", "块设备读 (bi)", "blocks/s"},
	"bo": {"块设备IO读写", "块设备写 (bo)", "blocks/s"},

	"si": {"Swap换页速率", "Swap 换入 (si)", "KB/s"},
	"so": {"Swap换页速率", "Swap 换出 (so)", "KB/s"},
}

var vmstatMonthMap = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var (
	vmstatTimeRegex    = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})`)
	vmstatIsoDateRegex = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	vmstatCnDateRegex  = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	vmstatEnDateRegex1 = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	vmstatEnDateRegex2 = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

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

	tMatch := vmstatTimeRegex.FindStringSubmatch(lineTrim)
	if len(tMatch) < 4 {
		return "", false
	}
	hh, _ := strconv.Atoi(tMatch[1])
	mm, _ := strconv.Atoi(tMatch[2])
	ss, _ := strconv.Atoi(tMatch[3])
	timeStr := fmt.Sprintf("%02d:%02d:%02d", hh, mm, ss)

	var dateStr string
	if m := vmstatIsoDateRegex.FindStringSubmatch(lineTrim); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
	} else if m := vmstatCnDateRegex.FindStringSubmatch(lineTrim); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
	} else if m := vmstatEnDateRegex1.FindStringSubmatch(lineTrim); len(m) >= 4 {
		mon := vmstatMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := vmstatEnDateRegex2.FindStringSubmatch(lineTrim); len(m) >= 4 {
		d, _ := strconv.Atoi(m[1])
		mon := vmstatMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	}

	if dateStr != "" {
		*currDate = dateStr
	} else if *currDate != "" {
		dateStr = *currDate
	} else {
		dateStr = time.Now().Format("2006-01-02")
		*currDate = dateStr
	}

	return fmt.Sprintf("%s %s", dateStr, timeStr), true
}

// parseVmstatLine 解析单行 vmstat 数据行，兼容 -t 时间戳尾随与无时间戳格式
func parseVmstatLine(line string, currDate, currTime string) (string, map[string]float64, bool) {
	fields := strings.Fields(line)
	if len(fields) < 16 {
		return "", nil, false
	}

	// 快速校验前 16 个字段是否全为有效数值
	// 0: r, 1: b, 2: swpd, 3: free, 4: buff, 5: cache, 6: si, 7: so,
	// 8: bi, 9: bo, 10: in, 11: cs, 12: us, 13: sy, 14: id, 15: wa
	nums := make([]float64, 16)
	for i := 0; i < 16; i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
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
			st = v
			remaining = remaining[1:]
		}
	}

	// 尝试解析 gu (部分内核支持 guest 时间)
	if len(remaining) > 0 {
		if v, err := strconv.ParseFloat(remaining[0], 64); err == nil {
			gu = v
			remaining = remaining[1:]
		}
	}

	// 解析时间戳部分 (如 vmstat -t 输出 "2026-09-16 17:09:54" 或 "17:09:54")
	parsedTime := ""
	if len(remaining) >= 2 && vmstatIsoDateRegex.MatchString(remaining[0]) && vmstatTimeRegex.MatchString(remaining[1]) {
		parsedTime = remaining[0] + " " + remaining[1]
	} else if len(remaining) >= 1 && vmstatTimeRegex.MatchString(remaining[len(remaining)-1]) {
		if currDate != "" {
			parsedTime = currDate + " " + remaining[len(remaining)-1]
		} else {
			parsedTime = remaining[len(remaining)-1]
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

type vmstatChunkData struct {
	timestamps     []string
	lineNumbers    []int
	systemMetrics  map[string][]float64
	headerSeenCols map[string]bool
	err            error
}

func parseVmstatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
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

	if startOffset > 0 {
		if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
			return nil, err
		}
		reader = bufio.NewReaderSize(file, 256*1024)
		discarded, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		bytesConsumed += int64(len(discarded))
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &vmstatChunkData{
		timestamps:     make([]string, 0, 1024),
		lineNumbers:    make([]int, 0, 1024),
		systemMetrics:  make(map[string][]float64),
		headerSeenCols: make(map[string]bool),
	}
	for _, k := range defaultVmstatMetricOrder {
		res.systemMetrics[k] = make([]float64, 0, 1024)
	}

	var (
		currentTrackerTime = ""
		sampleCountInBlock = 0
	)

	advanceCurrentTime := func() string {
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
		if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
			break
		}

		line, readErr := reader.ReadString('\n')
		lineLen := int64(len(line))
		bytesConsumed += lineLen

		if readErr != nil && readErr != io.EOF {
			return nil, readErr
		}
		if lineLen == 0 && readErr == io.EOF {
			break
		}

		lineTrim := strings.TrimSpace(line)
		if lineTrim == "" {
			if readErr == io.EOF {
				break
			}
			continue
		}

		currentPhysicalLine := startLine + linesRead - 1

		// 1. 尝试作为 vmstat 数据行解析
		pTime, metrics, isData := parseVmstatLine(lineTrim, currDate, currentTrackerTime)
		if isData {
			finalPointTime := pTime
			if finalPointTime == "" {
				finalPointTime = advanceCurrentTime()
			} else {
				currentTrackerTime = finalPointTime
				sampleCountInBlock = 1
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

			if readErr == io.EOF {
				break
			}
			continue
		}

		// 2. 尝试作为外部时间戳 [ date: $(date) ] 解析
		if ts, ok := extractVmstatTimestamp(lineTrim, &currDate); ok {
			currentTrackerTime = ts
			sampleCountInBlock = 0
		}

		if readErr == io.EOF {
			break
		}
	}

	return res, nil
}

func (p *vmstatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	fileInfo, err := os.Stat(pCtx.TargetFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat vmstat log file: %w", err)
	}

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	baseDate := time.Now().Format("2006-01-02")
	if pCtx.FileInfo != nil {
		baseDate = pCtx.FileInfo.ModTime().Format("2006-01-02")
	}

	fileSize := fileInfo.Size()
	filePath := pCtx.TargetFilePath

	numWorkers := 1
	const chunkSize = 16 * 1024 * 1024 // 16MB 分块
	if fileSize >= chunkSize*2 {
		numWorkers = runtime.NumCPU()
		if numWorkers > 16 {
			numWorkers = 16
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

	chunks := make([]*vmstatChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseVmstatChunkRange(ctx, filePath, 0, fileSize, startLines[0], baseDate, pCtx.StartTime, pCtx.EndTime)
		if err != nil {
			return nil, err
		}
		chunks[0] = cData
	} else {
		var wg sync.WaitGroup
		for w := 0; w < numWorkers; w++ {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			start := int64(w) * step
			end := start + step
			if w == numWorkers-1 {
				end = fileSize
			}
			idx := w
			go func(wIdx int, sOff, eOff int64) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[wIdx] = &vmstatChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseVmstatChunkRange(ctx, filePath, sOff, eOff, startLines[wIdx], baseDate, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &vmstatChunkData{err: err}
				}
				chunks[wIdx] = cData
			}(idx, start, end)
		}
		wg.Wait()
	}

	for _, c := range chunks {
		if c != nil && c.err != nil {
			return nil, c.err
		}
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
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生 vmstat 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 vmstat 引擎 (多核并行 %d核并发, 高精原始 %d点)", numWorkers, rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}

	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}

	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
