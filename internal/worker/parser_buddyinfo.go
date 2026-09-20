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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

type buddyinfoNativeParser struct{}

func (p *buddyinfoNativeParser) ID() string {
	return "native:buddyinfo"
}

func (p *buddyinfoNativeParser) Name() string {
	return "Go 原生 buddyinfo 内存碎片引擎 (内置)"
}

func (p *buddyinfoNativeParser) Description() string {
	return "内核级高性能流式解析 /proc/buddyinfo 伙伴系统分页指标，过滤杂质干扰，按总容量/高阶大块/中阶/低阶/碎片率 5 核心维度聚合呈现"
}

func (p *buddyinfoNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:buddyinfo" {
		return true
	}
	if rule.ID == "chart_script_buddyinfo_default" && (rule.Interpreter == "" || rule.Interpreter == "native:buddyinfo") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "buddyinfo") || strings.Contains(fLower, "buddy_info") || strings.Contains(fLower, "buddy") ||
		strings.Contains(rNameLower, "buddyinfo") || strings.Contains(rNameLower, "buddy_info") || strings.Contains(rNameLower, "伙伴系统") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&buddyinfoNativeParser{})
}

// 5 大核心内存分析分组定义
var defaultBuddyInfoGroups = []model.ChartGroupMeta{
	{ID: "free_memory", Name: "各区总空闲容量", Unit: "MB", Description: "各 NUMA 节点与内存区域当前空闲物理内存总量 (MB)"},
	{ID: "high_order", Name: "高阶连续内存", Unit: "blocks", Description: "1MB~4MB大块连续内存 (Order 8~10) 空闲块数，用于评估大页与连续大IO分配外碎片风险"},
	{ID: "mid_order", Name: "中阶连续内存", Unit: "blocks", Description: "64KB~512KB连续内存 (Order 4~7) 空闲块数，网络收发包缓冲与跨页存储IO的主要申请阶次"},
	{ID: "low_order", Name: "低阶小页内存", Unit: "blocks", Description: "4KB~32KB基础分页 (Order 0~3) 空闲块数，低阶数量过多而高阶归零是典型严重碎片化表象"},
	{ID: "frag_ratio", Name: "内存碎片化比率", Unit: "%", Description: "低阶小页 (Order 0~2) 占总可用内存百分比，比例过高 (>80%) 表明连续物理内存极度匮乏"},
}

type buddyinfoMetricInfo struct {
	Group string
	Label string
	Unit  string
}

var defaultBuddyInfoMetricOrder = []string{
	"free_mb",
	"high_order_mb",
	"frag_ratio",
	"order_10",
	"order_9",
	"order_8",
	"order_7",
	"order_6",
	"order_5",
	"order_4",
	"order_3",
	"order_2",
	"order_1",
	"order_0",
}

var defaultBuddyInfoMetricMap = map[string]buddyinfoMetricInfo{
	"free_mb":       {"各区总空闲容量", "总空闲容量 (MB)", "MB"},
	"high_order_mb": {"高阶连续内存", "高阶大块容量 (MB, >=1MB)", "MB"},
	"order_10":      {"高阶连续内存", "Order 10 (4MB块数)", "blocks"},
	"order_9":       {"高阶连续内存", "Order 9 (2MB块数)", "blocks"},
	"order_8":       {"高阶连续内存", "Order 8 (1MB块数)", "blocks"},
	"order_7":       {"中阶连续内存", "Order 7 (512KB块数)", "blocks"},
	"order_6":       {"中阶连续内存", "Order 6 (256KB块数)", "blocks"},
	"order_5":       {"中阶连续内存", "Order 5 (128KB块数)", "blocks"},
	"order_4":       {"中阶连续内存", "Order 4 (64KB块数)", "blocks"},
	"order_3":       {"低阶小页内存", "Order 3 (32KB块数)", "blocks"},
	"order_2":       {"低阶小页内存", "Order 2 (16KB块数)", "blocks"},
	"order_1":       {"低阶小页内存", "Order 1 (8KB块数)", "blocks"},
	"order_0":       {"低阶小页内存", "Order 0 (4KB小页数)", "blocks"},
	"frag_ratio":    {"内存碎片化比率", "内存碎片化比率 (%)", "%"},
}

var buddyMonthMap = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var (
	buddyTimeRegex    = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})(?:\s*([AP]M))?`)
	buddyIsoDateRegex = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	buddyCnDateRegex  = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	buddyEnDateRegex1 = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	buddyEnDateRegex2 = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

func isNonDateNoiseLine(lower string) bool {
	noiseKeywords := []string{
		"kernel:", "systemd", "cron", "[error]", "[warn]", "[info]", "[debug]",
		"[fatal]", "exception", "failed", "error:", "sshd", "audit", "pam_unix",
		"node ", "zone ", "cat /proc", "while true", "sleep ",
	}
	for _, kw := range noiseKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// extractBuddyTimestamp 从类似 [ date: $(date) ]、[date: ...] 或纯时间行中提取标准时序时间戳
func extractBuddyTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	lineTrim := strings.TrimSpace(line)
	lower := strings.ToLower(lineTrim)

	if isNonDateNoiseLine(lower) {
		return "", false
	}

	isDateLine := strings.Contains(lower, "date") ||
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

	tMatch := buddyTimeRegex.FindStringSubmatch(lineTrim)
	if len(tMatch) == 0 {
		return "", false
	}

	hh, _ := strconv.Atoi(tMatch[1])
	mm, _ := strconv.Atoi(tMatch[2])
	ss, _ := strconv.Atoi(tMatch[3])
	ampm := strings.ToUpper(tMatch[4])

	if ampm == "PM" && hh < 12 {
		hh += 12
	} else if ampm == "AM" && hh == 12 {
		hh = 0
	}

	if m := buddyIsoDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := buddyCnDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := buddyEnDateRegex1.FindStringSubmatch(lineTrim); len(m) == 4 {
		mo := buddyMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := buddyEnDateRegex2.FindStringSubmatch(lineTrim); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo := buddyMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	}

	if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", *currDate); err == nil {
			*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	*lastHour = hh

	return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
}

type buddyInfoChunkData struct {
	timestamps        []string
	timeLineNumbers   []int
	targetMetrics     map[string]map[string][]float64
	targetLineNumbers map[string][]int
	targetOrder       []string
	err               error
}

// parseBuddyInfoLine 校验并解析类似 "Node 0, zone Normal 32064 18872 ..." 的 buddyinfo 行
func parseBuddyInfoLine(fields []string) (target string, metricValues map[string]float64, ok bool) {
	if len(fields) < 15 {
		return "", nil, false
	}
	if !strings.EqualFold(fields[0], "node") {
		return "", nil, false
	}
	if !strings.EqualFold(fields[2], "zone") {
		return "", nil, false
	}

	node := strings.TrimSuffix(fields[1], ",")
	zone := fields[3]
	target = fmt.Sprintf("Node %s %s", node, zone)

	orders := make([]float64, 11)
	var totalBytes float64
	var lowBytes float64
	var highBytes float64

	for i := 0; i < 11; i++ {
		val, err := strconv.ParseFloat(fields[4+i], 64)
		if err != nil {
			return "", nil, false
		}
		orders[i] = val
		orderBytes := val * float64(uint64(4096)<<i)
		totalBytes += orderBytes
		if i <= 2 {
			lowBytes += orderBytes
		}
		if i >= 8 {
			highBytes += orderBytes
		}
	}

	freeMB := totalBytes / (1024 * 1024)
	highMB := highBytes / (1024 * 1024)
	fragRatio := 0.0
	if totalBytes > 0 {
		fragRatio = (lowBytes / totalBytes) * 100.0
	}

	metricValues = map[string]float64{
		"free_mb":       math.Round(freeMB*100) / 100,
		"high_order_mb": math.Round(highMB*100) / 100,
		"frag_ratio":    math.Round(fragRatio*10) / 10,
		"order_10":      orders[10],
		"order_9":       orders[9],
		"order_8":       orders[8],
		"order_7":       orders[7],
		"order_6":       orders[6],
		"order_5":       orders[5],
		"order_4":       orders[4],
		"order_3":       orders[3],
		"order_2":       orders[2],
		"order_1":       orders[1],
		"order_0":       orders[0],
	}

	return target, metricValues, true
}

func parseBuddyInfoChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
) (*buddyInfoChunkData, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	currDate := baseDate
	lastHour := -1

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

	res := &buddyInfoChunkData{
		timestamps:        make([]string, 0, 1024),
		timeLineNumbers:   make([]int, 0, 1024),
		targetMetrics:     make(map[string]map[string][]float64),
		targetLineNumbers: make(map[string][]int),
		targetOrder:       make([]string, 0, 8),
	}

	targetSeen := make(map[string]bool)

	var (
		currentTime           = ""
		lastTimeLine          = 0
		currentBlock          = make(map[string]map[string]float64)
		currentBlockLines     = make(map[string]int)
		inWindow              = true
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	flushBlock := func() {
		if currentTime == "" || !inWindow || len(currentBlock) == 0 {
			currentBlock = make(map[string]map[string]float64)
			currentBlockLines = make(map[string]int)
			return
		}

		res.timestamps = append(res.timestamps, currentTime)
		res.timeLineNumbers = append(res.timeLineNumbers, lastTimeLine)
		for target, metricVals := range currentBlock {
			if !targetSeen[target] {
				targetSeen[target] = true
				res.targetOrder = append(res.targetOrder, target)
				res.targetMetrics[target] = make(map[string][]float64)
				res.targetLineNumbers[target] = make([]int, 0)
			}
			targetMap := res.targetMetrics[target]
			for mKey, val := range metricVals {
				targetMap[mKey] = append(targetMap[mKey], val)
			}
			l := lastTimeLine
			if cl, ok := currentBlockLines[target]; ok && cl > 0 {
				l = cl
			}
			res.targetLineNumbers[target] = append(res.targetLineNumbers[target], l)
		}

		// 为该采样时刻未上报数据的其他已发现区补齐 0 值，确保等长对齐
		for _, target := range res.targetOrder {
			if _, ok := currentBlock[target]; !ok {
				targetMap := res.targetMetrics[target]
				for mKey := range defaultBuddyInfoMetricMap {
					targetMap[mKey] = append(targetMap[mKey], 0.0)
				}
				res.targetLineNumbers[target] = append(res.targetLineNumbers[target], lastTimeLine)
			}
		}

		currentBlock = make(map[string]map[string]float64)
		currentBlockLines = make(map[string]int)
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

		lineBytes, isPrefix, err := reader.ReadLine()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		bytesConsumed += int64(len(lineBytes)) + 1
		for isPrefix {
			extra, extraPrefix, rErr := reader.ReadLine()
			if rErr != nil {
				break
			}
			bytesConsumed += int64(len(extra))
			isPrefix = extraPrefix
		}

		line := strings.TrimSpace(string(lineBytes))
		if len(line) == 0 {
			continue
		}

		currentPhysicalLine := startLine + linesRead - 1

		// 1. 尝试解析 buddyinfo 数据行 (以 Node 开头，至少包含 15 个字段)
		fields := strings.Fields(line)
		if target, metricVals, ok := parseBuddyInfoLine(fields); ok {
			if hasSeenFirstTimestamp && inWindow {
				currentBlock[target] = metricVals
				currentBlockLines[target] = currentPhysicalLine
			}
			continue
		}

		// 2. 尝试提取时间戳
		tStr, ok := extractBuddyTimestamp(line, &currDate, &lastHour)
		if ok {
			if !hasSeenFirstTimestamp {
				hasSeenFirstTimestamp = true
				currentTime = tStr
				lastTimeLine = currentPhysicalLine
			}

			if tStr != currentTime {
				flushBlock()
				currentTime = tStr
				lastTimeLine = currentPhysicalLine
			}
			continue
		}

		// 3. 其他非 buddyinfo 数据行且非采样时间行（如系统日志、内核报错、shell 回显等），彻底过滤丢弃
	}

	flushBlock()
	return res, nil
}

func (p *buddyinfoNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	fileInfo, err := os.Stat(pCtx.TargetFilePath)
	if err != nil {
		return nil, err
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

	chunks := make([]*buddyInfoChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseBuddyInfoChunkRange(ctx, filePath, 0, fileSize, startLines[0], baseDate, pCtx.StartTime, pCtx.EndTime)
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
					chunks[wIdx] = &buddyInfoChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseBuddyInfoChunkRange(ctx, filePath, sOff, eOff, startLines[wIdx], baseDate, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &buddyInfoChunkData{err: err}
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
	var finalTimeLineNumbers []int
	var finalTargetOrder []string
	targetSeen := make(map[string]bool)
	finalTargetMetrics := make(map[string]map[string][]float64)
	finalTargetLineNumbers := make(map[string][]int)

	calibrator := NewGlobalTimeCalibrator(baseDate)

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		for _, target := range c.targetOrder {
			if !targetSeen[target] {
				targetSeen[target] = true
				finalTargetOrder = append(finalTargetOrder, target)
				finalTargetMetrics[target] = make(map[string][]float64)
				finalTargetLineNumbers[target] = make([]int, 0)
				for metricKey := range defaultBuddyInfoMetricMap {
					finalTargetMetrics[target][metricKey] = make([]float64, 0)
				}
			}
		}
	}

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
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
			if i < len(c.timeLineNumbers) {
				finalTimeLineNumbers = append(finalTimeLineNumbers, c.timeLineNumbers[i])
			} else {
				finalTimeLineNumbers = append(finalTimeLineNumbers, 0)
			}
			for _, target := range finalTargetOrder {
				targetChunkMetrics := c.targetMetrics[target]
				targetMap := finalTargetMetrics[target]
				for metricKey := range defaultBuddyInfoMetricMap {
					if targetChunkMetrics != nil && i < len(targetChunkMetrics[metricKey]) {
						targetMap[metricKey] = append(targetMap[metricKey], targetChunkMetrics[metricKey][i])
					} else {
						targetMap[metricKey] = append(targetMap[metricKey], 0)
					}
				}
				if c.targetLineNumbers != nil && i < len(c.targetLineNumbers[target]) {
					finalTargetLineNumbers[target] = append(finalTargetLineNumbers[target], c.targetLineNumbers[target][i])
				} else {
					finalTargetLineNumbers[target] = append(finalTargetLineNumbers[target], 0)
				}
			}
		}
	}

	// 构建 Series 列表
	var series []model.ChartSeries
	sort.Strings(finalTargetOrder)

	for _, target := range finalTargetOrder {
		tData := finalTargetMetrics[target]
		for _, metricKey := range defaultBuddyInfoMetricOrder {
			meta, ok := defaultBuddyInfoMetricMap[metricKey]
			if !ok {
				continue
			}
			vals := tData[metricKey]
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
			if lines, okL := finalTargetLineNumbers[target]; okL && len(lines) >= len(vals) {
				seriesLines = lines[:len(vals)]
			}

			series = append(series, model.ChartSeries{
				Name:        fmt.Sprintf("%s %s", target, meta.Label),
				Group:       meta.Group,
				Target:      target,
				Metric:      metricKey,
				Unit:        meta.Unit,
				ChartType:   "line",
				Tags:        map[string]string{"zone": target},
				Data:        vals,
				LineNumbers: seriesLines,
			})
		}
	}

	// 仅保留存在实际 Series 的活跃分组
	activeGroups := make(map[string]bool)
	for _, s := range series {
		activeGroups[s.Group] = true
	}
	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultBuddyInfoGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "Linux buddyinfo 内存碎片多维时序分析",
		Description: "Go 原生流式伙伴系统内存解析引擎，支持各区空闲容量、高/中/低阶连续内存块及碎片化比率多维呈现",
		XAxis: model.ChartXAxis{
			Label:       "采样时间",
			Type:        "time",
			Data:        finalTimestamps,
			LineNumbers: finalTimeLineNumbers,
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
		downsampledResp.Resolution = fmt.Sprintf("Go原生 buddyinfo 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 buddyinfo 引擎 (多核并行 %d核并发, 高精原始 %d点)", numWorkers, rawTotal)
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
