package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

func init() {
	RegisterNativeParser(&mpstatNativeParser{})
}

type mpstatNativeParser struct{}

func (p *mpstatNativeParser) ID() string {
	return "native:mpstat"
}

func (p *mpstatNativeParser) Name() string {
	return "Go 原生 mpstat CPU 多核引擎 (内置)"
}

func (p *mpstatNativeParser) Description() string {
	return "Go 原生高性能解析 mpstat -P ALL 周期性多核 CPU 监控日志，强力过滤日志杂质与非目标行；支持全局汇总(all)与全量独立 CPU 核心在利用率、用户态、内核态及 I/O 等待等 4 核心维度深度分析"
}

func (p *mpstatNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:mpstat" || rule.Interpreter == "native:cpu" {
		return true
	}
	if (rule.ID == "chart_script_mpstat_default" || rule.ID == "chart_script_cpu_default") &&
		(rule.Interpreter == "" || rule.Interpreter == "native:mpstat" || rule.Interpreter == "native:cpu") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "mpstat") ||
		(strings.Contains(fLower, "cpu") && (strings.Contains(fLower, "stat") || strings.Contains(fLower, "core"))) ||
		strings.Contains(rNameLower, "mpstat") ||
		strings.Contains(rNameLower, "cpu -p all") ||
		strings.Contains(rNameLower, "mpstat -p all") {
		return true
	}
	return false
}

// 4 大核心 CPU 性能分组定义 (支持作为专属热力图维度或细分折线图)
var defaultMpstatGroups = []model.ChartGroupMeta{
	{ID: "cpu_util", Name: "CPU综合利用率", Unit: "%", Description: "整体及各核心实际计算负荷占比 (%util = 100 - %idle)", ViewMode: "heatmap"},
	{ID: "cpu_user", Name: "用户态与应用负载", Unit: "%", Description: "应用程序代码执行占比 (%usr)、Nice 低优先级进程 (%nice) 及虚拟机访客模式 (%guest, %gnice)", ViewMode: "heatmap"},
	{ID: "cpu_sys", Name: "内核系统态与中断", Unit: "%", Description: "操作系统内核态与系统调用耗时 (%sys)、硬件中断处理 (%irq) 与软件网络中断处理 (%soft)", ViewMode: "heatmap"},
	{ID: "cpu_wait_steal", Name: "I/O等待与虚拟化窃取", Unit: "%", Description: "等待磁盘/网络 I/O 阻塞时间占比 (%iowait) 与被 Hypervisor 虚拟化层抢占窃取时间 (%steal)", ViewMode: "heatmap"},
}

type mpstatMetricInfo struct {
	Group string
	Label string
	Unit  string
	Color string
}

// 核心指标映射与展示元数据
var defaultMpstatMetricMap = map[string]mpstatMetricInfo{
	"%util":   {"CPU综合利用率", "综合利用率 (%util)", "%", "#ec4899"},
	"%usr":    {"用户态与应用负载", "用户态占比 (%usr)", "%", "#38bdf8"},
	"%nice":   {"用户态与应用负载", "低优先级用户态 (%nice)", "%", "#06b6d4"},
	"%guest":  {"用户态与应用负载", "虚拟化访客模式 (%guest)", "%", "#3b82f6"},
	"%gnice":  {"用户态与应用负载", "Nice访客模式 (%gnice)", "%", "#6366f1"},
	"%sys":    {"内核系统态与中断", "系统内核态占比 (%sys)", "%", "#f59e0b"},
	"%irq":    {"内核系统态与中断", "硬中断处理 (%irq)", "%", "#fb923c"},
	"%soft":   {"内核系统态与中断", "软中断处理 (%soft)", "%", "#a855f7"},
	"%iowait": {"I/O等待与虚拟化窃取", "I/O等待时间占比 (%iowait)", "%", "#ef4444"},
	"%steal":  {"I/O等待与虚拟化窃取", "虚拟化窃取时间 (%steal)", "%", "#dc2626"},
}

var defaultMpstatMetricOrder = []string{
	"%util",
	"%usr",
	"%nice",
	"%guest",
	"%gnice",
	"%sys",
	"%irq",
	"%soft",
	"%iowait",
	"%steal",
}

var (
	mpstatCnDateRegex = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	mpstatCnTimeRegex = regexp.MustCompile(`(\d{1,2})\s*时\s*(\d{1,2})\s*分\s*(\d{1,2})\s*秒`)
)

// extractMpstatBannerDate 提取 Linux 系统头中的基准日期 (支持 09/17/26, 2026-09-17, 2026年09月17日 等)
func extractMpstatBannerDate(line string, currDate *string) bool {
	lower := strings.ToLower(line)
	if !strings.HasPrefix(lower, "linux") {
		return false
	}
	// 1. 中文日期：2026年09月17日
	if m := mpstatCnDateRegex.FindStringSubmatch(line); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		return true
	}
	// 2. 其它通用格式 (09/17/26, 2026-09-17)
	return fastExtractLinuxDate(line, currDate)
}

// extractMpstatTimestamp 提取并标准化 mpstat 时间戳，支持标准 24 小时制、12 小时制带 AM/PM、中文 HH时MM分SS秒
func extractMpstatTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	// 先尝试 fastExtractTimestamp
	if ts, ok := fastExtractTimestamp(line, currDate, lastHour); ok {
		return ts, true
	}

	// 匹配中文时间：09时10分24秒
	if m := mpstatCnTimeRegex.FindStringSubmatch(line); len(m) == 4 {
		hh, _ := strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		ss, _ := strconv.Atoi(m[3])

		if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
			if d, err := time.Parse("2006-01-02", *currDate); err == nil {
				*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
			}
		}
		*lastHour = hh
		return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
	}

	return "", false
}

// mpstatColLayout 记录表头中识别到的 CPU 指标列
type mpstatColLayout struct {
	metricCols []string       // 从 CPU 列之后依次的指标名称列表（小写标准化，如 ["%usr", "%nice", "%sys", ...]）
	colIndex   map[string]int // 指标在数据段中的相对索引
}

// isMpstatHeaderLine 判定是否为 mpstat 的表头行 (包含 CPU 字段且紧随至少 3 个 % 开头的指标)
func isMpstatHeaderLine(fields []string) (bool, *mpstatColLayout) {
	if len(fields) < 5 {
		return false, nil
	}

	cpuIdx := -1
	for i, f := range fields {
		if strings.EqualFold(f, "CPU") {
			cpuIdx = i
			break
		}
	}
	if cpuIdx == -1 || cpuIdx+3 >= len(fields) {
		return false, nil
	}

	layout := &mpstatColLayout{
		metricCols: make([]string, 0, len(fields)-cpuIdx-1),
		colIndex:   make(map[string]int),
	}

	percentCount := 0
	for i := cpuIdx + 1; i < len(fields); i++ {
		rawCol := fields[i]
		normCol := strings.ToLower(rawCol)
		if !strings.HasPrefix(normCol, "%") {
			normCol = "%" + normCol
		}
		if strings.HasPrefix(normCol, "%") {
			percentCount++
		}
		layout.metricCols = append(layout.metricCols, normCol)
		layout.colIndex[normCol] = len(layout.metricCols) - 1
	}

	if percentCount < 3 {
		return false, nil
	}
	return true, layout
}

// defaultFallbackMpstatLayout 缺省标准 mpstat 列布局 (兼容首行表头缺失或丢失的情况)
func defaultFallbackMpstatLayout() *mpstatColLayout {
	cols := []string{"%usr", "%nice", "%sys", "%iowait", "%irq", "%soft", "%steal", "%guest", "%gnice", "%idle"}
	idxMap := make(map[string]int, len(cols))
	for i, c := range cols {
		idxMap[c] = i
	}
	return &mpstatColLayout{
		metricCols: cols,
		colIndex:   idxMap,
	}
}

// normalizeCPUTarget 标准化 CPU 标识：
// "all" -> "all"
// "0", "1", "2"... -> "cpu0", "cpu1", "cpu2"...
// "cpu0" -> "cpu0"
func normalizeCPUTarget(raw string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "all" {
		return "all", true
	}
	if strings.HasPrefix(lower, "cpu") {
		numPart := lower[3:]
		if _, err := strconv.Atoi(numPart); err == nil {
			return lower, true
		}
	}
	if _, err := strconv.Atoi(lower); err == nil {
		return "cpu" + lower, true
	}
	return "", false
}

// sortCPUTargets 对 CPU 目标进行人类直观排序：all 最前，接下来是 cpu0, cpu1, cpu2, ... cpu15 等自然数顺序
func sortCPUTargets(targets []string) {
	sort.Slice(targets, func(i, j int) bool {
		a, b := targets[i], targets[j]
		if a == "all" {
			return true
		}
		if b == "all" {
			return false
		}
		var numA, numB int
		var errA, errB error
		if strings.HasPrefix(a, "cpu") {
			numA, errA = strconv.Atoi(a[3:])
		} else {
			numA, errA = strconv.Atoi(a)
		}
		if strings.HasPrefix(b, "cpu") {
			numB, errB = strconv.Atoi(b[3:])
		} else {
			numB, errB = strconv.Atoi(b)
		}
		if errA == nil && errB == nil {
			return numA < numB
		}
		return a < b
	})
}

type chunkTask struct {
	idx   int
	start int64
	end   int64
}

type mpstatChunkData struct {
	timestamps      []string
	timeLineNumbers []int                            // 各采样时间戳对应的物理行号 (用于全景穿透)
	cpuMetrics      map[string]map[string][]float64
	cpuLineNumbers  map[string][]int                 // 各核心在各采样时刻的真实物理行号 (用于单核下钻 100% 精确直达)
	cpuOrder        []string
	headerSeenCols  map[string]bool
	is12Hour        bool
	err             error
}

// parseMpstatChunkRange 解析指定文件字节区间内的 mpstat -P ALL 时序数据，具备强力杂质过滤能力
func parseMpstatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	drillCore string,
) (*mpstatChunkData, error) {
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
		// 丢弃第一行可能被分块截断的残行
		discarded, err := reader.ReadString('\n')
		if err != nil {
			return &mpstatChunkData{
				cpuMetrics:     make(map[string]map[string][]float64),
				cpuLineNumbers: make(map[string][]int),
				headerSeenCols: make(map[string]bool),
			}, nil
		}
		bytesConsumed += int64(len(discarded))
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &mpstatChunkData{
		cpuMetrics:     make(map[string]map[string][]float64),
		cpuLineNumbers: make(map[string][]int),
		headerSeenCols: make(map[string]bool),
	}

	cpuSeen := make(map[string]bool)
	var (
		currentLayout         *mpstatColLayout
		currentTime           = ""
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
		allLine := currentBlockLines["all"]
		if allLine <= 0 {
			for _, l := range currentBlockLines {
				allLine = l
				break
			}
		}
		res.timeLineNumbers = append(res.timeLineNumbers, allLine)

		for cpuTarget, metricVals := range currentBlock {
			if !cpuSeen[cpuTarget] {
				cpuSeen[cpuTarget] = true
				res.cpuOrder = append(res.cpuOrder, cpuTarget)
				res.cpuMetrics[cpuTarget] = make(map[string][]float64)
				res.cpuLineNumbers[cpuTarget] = make([]int, 0)
			}
			cpuMap := res.cpuMetrics[cpuTarget]
			for mKey, val := range metricVals {
				cpuMap[mKey] = append(cpuMap[mKey], val)
			}
			cLine := currentBlockLines[cpuTarget]
			if cLine <= 0 {
				cLine = allLine
			}
			res.cpuLineNumbers[cpuTarget] = append(res.cpuLineNumbers[cpuTarget], cLine)
		}

		// 为该采样时刻可能未上报数据的其他已发现核补齐 0 值，确保等长对齐
		for _, cpuTarget := range res.cpuOrder {
			if _, ok := currentBlock[cpuTarget]; !ok {
				cpuMap := res.cpuMetrics[cpuTarget]
				for _, mKey := range defaultMpstatMetricOrder {
					if res.headerSeenCols[mKey] {
						cpuMap[mKey] = append(cpuMap[mKey], 0.0)
					}
				}
				res.cpuLineNumbers[cpuTarget] = append(res.cpuLineNumbers[cpuTarget], allLine)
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
			var more []byte
			more, isPrefix, err = reader.ReadLine()
			if err != nil {
				break
			}
			bytesConsumed += int64(len(more))
		}

		line := strings.TrimSpace(string(lineBytes))
		if line == "" {
			continue
		}

		// 1. 尝试提取基准日期 (Linux 5.15 ... 09/17/2026 ...)
		if currDate == "" && strings.HasPrefix(strings.ToLower(line), "linux") {
			extractMpstatBannerDate(line, &currDate)
			continue
		}

		// 2. 强过滤：彻底剔除 Average: / 平均时间: 汇总行及注释行
		lineLower := strings.ToLower(line)
		if strings.HasPrefix(lineLower, "average:") || strings.HasPrefix(lineLower, "average") ||
			strings.HasPrefix(line, "平均时间:") || strings.HasPrefix(line, "平均时间") ||
			strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}

		// 3. 表头感知与列映射构建
		if isH, layout := isMpstatHeaderLine(fields); isH {
			currentLayout = layout
			for _, col := range layout.metricCols {
				res.headerSeenCols[col] = true
			}
			res.headerSeenCols["%util"] = true // 标记派生利用率
			continue
		}

		// 4. 数据行特征解析
		// mpstat 数据行末尾 M 个 token 必定全部为浮点数值，其前紧邻的 token 为 CPU 标识 (all 或 0, 1...)
		layout := currentLayout
		if layout == nil {
			layout = defaultFallbackMpstatLayout()
		}
		numMetricCols := len(layout.metricCols)
		if len(fields) < numMetricCols+2 {
			// 列数不足，判定为杂质日志
			continue
		}

		cpuTokenIdx := len(fields) - numMetricCols - 1
		cpuRaw := fields[cpuTokenIdx]
		cpuTarget, okCPU := normalizeCPUTarget(cpuRaw)
		if !okCPU {
			// 不是合法的 CPU 标识符，跳过杂质
			continue
		}

		// 单核下钻模式核心剪枝：仅保留全局汇总 all 与目标单核，跳过其余全部核心的浮点解析与哈希分配
		if drillCore != "" && cpuTarget != "all" && cpuTarget != drillCore {
			continue
		}

		// 验证末尾各列是否为合法的浮点数值
		valTokens := fields[cpuTokenIdx+1:]
		metricMap := make(map[string]float64, len(valTokens)+1)
		allFloatsValid := true

		for i, vStr := range valTokens {
			val, pErr := strconv.ParseFloat(vStr, 64)
			if pErr != nil {
				allFloatsValid = false
				break
			}
			colName := layout.metricCols[i]
			metricMap[colName] = val
			res.headerSeenCols[colName] = true
		}

		if !allFloatsValid {
			// 不是合法的数据行，跳过杂质日志
			continue
		}

		// 计算派生利用率 %util = 100.0 - %idle
		if idleVal, hasIdle := metricMap["%idle"]; hasIdle {
			util := math.Round((100.0-idleVal)*100) / 100
			if util < 0 {
				util = 0
			} else if util > 100 {
				util = 100
			}
			metricMap["%util"] = util
			res.headerSeenCols["%util"] = true
		}

		// 5. 提取时间戳并标准化
		timePrefix := strings.Join(fields[:cpuTokenIdx], " ")
		if !res.is12Hour && (strings.Contains(timePrefix, "AM") || strings.Contains(timePrefix, "PM") || strings.Contains(timePrefix, "am") || strings.Contains(timePrefix, "pm")) {
			res.is12Hour = true
		}
		tStr, okTime := extractMpstatTimestamp(timePrefix, &currDate, &lastHour)
		if !okTime {
			// 尝试回退从整行直接提取时间戳
			if !res.is12Hour && (strings.Contains(line, "AM") || strings.Contains(line, "PM") || strings.Contains(line, "am") || strings.Contains(line, "pm")) {
				res.is12Hour = true
			}
			tStr, okTime = extractMpstatTimestamp(line, &currDate, &lastHour)
			if !okTime {
				continue
			}
		}

		// 若在分块首部，对齐到首个完整采样时刻
		if !hasSeenFirstTimestamp {
			hasSeenFirstTimestamp = true
			currentTime = tStr
		}

		// 判定时间是否跨步进入下一个采样时刻
		if tStr != currentTime {
			flushBlock()
			currentTime = tStr
		}

		currentBlock[cpuTarget] = metricMap
		currentBlockLines[cpuTarget] = startLine + linesRead - 1
	}

	flushBlock()
	return res, nil
}

func (p *mpstatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	filePath := pCtx.TargetFilePath
	fileInfo := pCtx.FileInfo
	if fileInfo == nil {
		fi, err := os.Stat(filePath)
		if err != nil {
			return nil, fmt.Errorf("stat log file failed: %w", err)
		}
		fileInfo = fi
	}

	fileSize := fileInfo.Size()
	baseDate := fileInfo.ModTime().Format("2006-01-02")
	startTimeWindow := pCtx.StartTime
	endTimeWindow := pCtx.EndTime

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1500
	}

	// 探测文件首部，精准提取 Linux banner 基准日期
	if probeFile, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(probeFile)
		linesChecked := 0
		for scanner.Scan() && linesChecked < 50 {
			linesChecked++
			tLine := scanner.Text()
			if strings.HasPrefix(strings.ToLower(tLine), "linux") {
				var extractedDate string
				if extractMpstatBannerDate(tLine, &extractedDate) && extractedDate != "" {
					baseDate = extractedDate
					break
				}
			}
		}
		probeFile.Close()
	}

	// 针对单核下钻模式，提前归一化下钻目标核心标识 (如 "cpu37" 或 "37" 统一为 "cpu37")
	var drillCore string
	if pCtx.CoreDrilldown != "" {
		if dc, ok := normalizeCPUTarget(pCtx.CoreDrilldown); ok {
			drillCore = dc
		} else {
			drillCore = pCtx.CoreDrilldown
		}
	}

	// 多核并行切分策略：大文件 4MB 分块极速吞吐
	ranges := PlanFileChunkRanges(filePath, fileSize, 4*1024*1024, 16)
	numWorkers := len(ranges)
	chunkResults := make([]*mpstatChunkData, len(ranges))
	var wg sync.WaitGroup
	taskCh := make(chan FileChunkRange, len(ranges))
	for _, r := range ranges {
		taskCh <- r
	}
	close(taskCh)

	workerCount := numWorkers
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				cData, cErr := parseMpstatChunkRange(ctx, filePath, task.StartOffset, task.EndOffset, task.StartLine, baseDate, startTimeWindow, endTimeWindow, drillCore)
				if cErr != nil {
					cData = &mpstatChunkData{err: cErr}
				}
				chunkResults[task.Index] = cData
			}
		}()
	}
	wg.Wait()

	// 顺序聚合各分块数据并消除交界重叠采样与全局时钟校准
	var finalTimestamps []string
	var finalTimeLineNumbers []int
	finalCPUMetrics := make(map[string]map[string][]float64)
	finalCPULineNumbers := make(map[string][]int)
	finalCPUOrder := make([]string, 0)
	cpuSeenGlobal := make(map[string]bool)
	finalHeaderSeenCols := make(map[string]bool)

	calibrator := NewGlobalTimeCalibrator(baseDate)
	lastTimestampSeen := ""

	is12HourGlobal := false
	for _, c := range chunkResults {
		if c == nil || c.err != nil {
			continue
		}
		if c.is12Hour {
			is12HourGlobal = true
		}
		for col := range c.headerSeenCols {
			finalHeaderSeenCols[col] = true
		}

		for i, rawTS := range c.timestamps {
			ts := calibrator.Calibrate(rawTS)
			if startTimeWindow != "" && ts < startTimeWindow {
				continue
			}
			if endTimeWindow != "" && ts > endTimeWindow {
				continue
			}
			if ts == lastTimestampSeen && len(finalTimestamps) > 0 {
				// 分块交界可能存在重复对齐，跳过首点
				continue
			}
			lastTimestampSeen = ts
			finalTimestamps = append(finalTimestamps, ts)
			if i < len(c.timeLineNumbers) {
				finalTimeLineNumbers = append(finalTimeLineNumbers, c.timeLineNumbers[i])
			} else {
				finalTimeLineNumbers = append(finalTimeLineNumbers, 0)
			}

			for _, cpuTarget := range c.cpuOrder {
				if !cpuSeenGlobal[cpuTarget] {
					cpuSeenGlobal[cpuTarget] = true
					finalCPUOrder = append(finalCPUOrder, cpuTarget)
					finalCPUMetrics[cpuTarget] = make(map[string][]float64)
					finalCPULineNumbers[cpuTarget] = make([]int, 0)
				}
			}

			for _, cpuTarget := range finalCPUOrder {
				targetCPUMap := finalCPUMetrics[cpuTarget]
				if cpuMap, ok := c.cpuMetrics[cpuTarget]; ok {
					for _, metricKey := range defaultMpstatMetricOrder {
						if vals, okV := cpuMap[metricKey]; okV && i < len(vals) {
							targetCPUMap[metricKey] = append(targetCPUMap[metricKey], vals[i])
						} else {
							targetCPUMap[metricKey] = append(targetCPUMap[metricKey], 0.0)
						}
					}
					if lines, okL := c.cpuLineNumbers[cpuTarget]; okL && i < len(lines) {
						finalCPULineNumbers[cpuTarget] = append(finalCPULineNumbers[cpuTarget], lines[i])
					} else {
						finalCPULineNumbers[cpuTarget] = append(finalCPULineNumbers[cpuTarget], 0)
					}
				} else {
					for _, metricKey := range defaultMpstatMetricOrder {
						targetCPUMap[metricKey] = append(targetCPUMap[metricKey], 0.0)
					}
					finalCPULineNumbers[cpuTarget] = append(finalCPULineNumbers[cpuTarget], 0)
				}
			}
		}
	}

	// 排序 CPU 目标：all 置顶，其余按 cpu0, cpu1, cpu2... 自然数排序
	sortCPUTargets(finalCPUOrder)

	pureCores := make([]string, 0, len(finalCPUOrder))
	for _, cpuTarget := range finalCPUOrder {
		if cpuTarget != "all" {
			pureCores = append(pureCores, cpuTarget)
		}
	}

	rawTotal := len(finalTimestamps)
	var heatmapData *model.ChartHeatmapData

	// 当存在多个物理/逻辑核心时，构建 128 核时序热力图与全核分位数概览 (保峰时间分桶下采样)
	// 关键优化：处于单核下钻模式 (drillCore != "") 时，彻底跳过 128 核热力矩阵计算、分桶分位数排序与全核统计汇总
	if drillCore == "" && len(pureCores) > 1 && rawTotal > 0 {
		bucketCount := pCtx.BucketCount
		if bucketCount <= 0 {
			bucketCount = 1000 // 默认 1000 桶，兼顾全屏精度与秒级传输
		}
		if bucketCount > rawTotal {
			bucketCount = rawTotal
		}
		if bucketCount <= 0 {
			bucketCount = 1
		}

		numCores := len(pureCores)

		// 确定当前透视度量维度 (若未显式指定 metric_dimension，自适应由 target_group 映射)
		metricDim := strings.ToLower(strings.TrimSpace(pCtx.MetricDimension))
		if metricDim == "" && pCtx.TargetGroup != "" {
			switch pCtx.TargetGroup {
			case "内核系统态与中断", "cpu_sys":
				metricDim = "kernel"
			case "I/O等待与虚拟化窃取", "cpu_wait_steal":
				metricDim = "io"
			case "用户态与应用负载", "cpu_user":
				metricDim = "user"
			case "CPU综合利用率", "cpu_util":
				metricDim = "util"
			}
		}

		dimMetricMap := map[string]string{
			"util":   "%util",
			"user":   "%usr",
			"kernel": "%kernel_irq",
			"io":     "%iowait_steal",
		}

		metricLabel := dimMetricMap[metricDim]
		if metricLabel == "" {
			metricDim = "util"
			metricLabel = "%util"
		}

		dimKeys := []string{"util", "user", "kernel", "io"}
		type cpuDimCollector struct {
			matrix  [][]float64
			maxList []float64
			minList []float64
			avgList []float64
			p95List []float64
		}
		dimCollectors := make(map[string]*cpuDimCollector, len(dimKeys))
		for _, dKey := range dimKeys {
			dMat := make([][]float64, numCores)
			for c := 0; c < numCores; c++ {
				dMat[c] = make([]float64, bucketCount)
			}
			dimCollectors[dKey] = &cpuDimCollector{
				matrix:  dMat,
				maxList: make([]float64, bucketCount),
				minList: make([]float64, bucketCount),
				avgList: make([]float64, bucketCount),
				p95List: make([]float64, bucketCount),
			}
		}

		bucketTimestamps := make([]string, bucketCount)

		// 根据透视维度动态提取各时刻目标指标点位
		getMetricValAt := func(coreName string, i int, dim string) float64 {
			cMap := finalCPUMetrics[coreName]
			if cMap == nil {
				return 0.0
			}
			switch dim {
			case "kernel":
				v := 0.0
				if sys := cMap["%sys"]; i < len(sys) {
					v += sys[i]
				}
				if irq := cMap["%irq"]; i < len(irq) {
					v += irq[i]
				}
				if soft := cMap["%soft"]; i < len(soft) {
					v += soft[i]
				}
				if v > 100.0 {
					v = 100.0
				}
				return v
			case "io":
				v := 0.0
				if ioW := cMap["%iowait"]; i < len(ioW) {
					v += ioW[i]
				}
				if steal := cMap["%steal"]; i < len(steal) {
					v += steal[i]
				}
				if v > 100.0 {
					v = 100.0
				}
				return v
			case "user":
				v := 0.0
				if usr := cMap["%usr"]; i < len(usr) {
					v += usr[i]
				}
				if nice := cMap["%nice"]; i < len(nice) {
					v += nice[i]
				}
				if v > 100.0 {
					v = 100.0
				}
				return v
			default:
				if util := cMap["%util"]; i < len(util) {
					return util[i]
				}
				return 0.0
			}
		}

		for b := 0; b < bucketCount; b++ {
			sIdx := (b * rawTotal) / bucketCount
			eIdx := ((b + 1) * rawTotal) / bucketCount
			if eIdx <= sIdx {
				eIdx = sIdx + 1
			}
			if eIdx > rawTotal {
				eIdx = rawTotal
			}

			midIdx := (sIdx + eIdx) / 2
			if midIdx >= rawTotal {
				midIdx = rawTotal - 1
			}
			tStr := finalTimestamps[midIdx]
			bucketTimestamps[b] = tStr

			for _, dKey := range dimKeys {
				col := dimCollectors[dKey]
				coreValsAtBucket := make([]float64, numCores)
				sumVal := 0.0
				minVal := 100.0
				maxVal := 0.0

				for cIdx, coreName := range pureCores {
					peak := 0.0
					for i := sIdx; i < eIdx && i < rawTotal; i++ {
						v := getMetricValAt(coreName, i, dKey)
						if v > peak {
							peak = v
						}
					}
					val := math.Round(peak*10) / 10
					col.matrix[cIdx][b] = val
					coreValsAtBucket[cIdx] = val

					sumVal += val
					if val > maxVal {
						maxVal = val
					}
					if val < minVal {
						minVal = val
					}
				}

				avgVal := sumVal / float64(numCores)
				col.maxList[b] = math.Round(maxVal*10) / 10
				col.minList[b] = math.Round(minVal*10) / 10
				col.avgList[b] = math.Round(avgVal*10) / 10

				sorted := make([]float64, numCores)
				copy(sorted, coreValsAtBucket)
				sort.Float64s(sorted)
				p95Idx := int(math.Floor(0.95 * float64(numCores-1)))
				col.p95List[b] = math.Round(sorted[p95Idx]*10) / 10
			}
		}

		// 计算全核全局统计汇总与主要故障根因定性 (供前端 0ms 即时排序与根因占比看板)
		coreSummaries := make([]model.ChartCoreSummary, numCores)
		for cIdx, coreName := range pureCores {
			cMap := finalCPUMetrics[coreName]
			pUtil, sUtil := 0.0, 0.0
			pUsr, sUsr := 0.0, 0.0
			pSys, sSys := 0.0, 0.0
			pSoft, sSoft := 0.0, 0.0
			pIowait, sIowait := 0.0, 0.0
			pSteal, sSteal := 0.0, 0.0

			for i := 0; i < rawTotal; i++ {
				// Util
				if vals := cMap["%util"]; i < len(vals) {
					v := vals[i]
					if v > pUtil {
						pUtil = v
					}
					sUtil += v
				}
				// Usr
				if vals := cMap["%usr"]; i < len(vals) {
					v := vals[i]
					if v > pUsr {
						pUsr = v
					}
					sUsr += v
				}
				// Sys
				if vals := cMap["%sys"]; i < len(vals) {
					v := vals[i]
					if v > pSys {
						pSys = v
					}
					sSys += v
				}
				// Soft
				if vals := cMap["%soft"]; i < len(vals) {
					v := vals[i]
					if v > pSoft {
						pSoft = v
					}
					sSoft += v
				}
				// Iowait
				if vals := cMap["%iowait"]; i < len(vals) {
					v := vals[i]
					if v > pIowait {
						pIowait = v
					}
					sIowait += v
				}
				// Steal
				if vals := cMap["%steal"]; i < len(vals) {
					v := vals[i]
					if v > pSteal {
						pSteal = v
					}
					sSteal += v
				}
			}

			totalF := float64(rawTotal)
			if totalF <= 0 {
				totalF = 1.0
			}
			avgUtil := math.Round((sUtil/totalF)*10) / 10
			avgUsr := math.Round((sUsr/totalF)*10) / 10
			avgSys := math.Round((sSys/totalF)*10) / 10
			avgSoft := math.Round((sSoft/totalF)*10) / 10
			avgIowait := math.Round((sIowait/totalF)*10) / 10
			avgSteal := math.Round((sSteal/totalF)*10) / 10

			peakUtil := math.Round(pUtil*10) / 10
			peakUsr := math.Round(pUsr*10) / 10
			peakSys := math.Round(pSys*10) / 10
			peakSoft := math.Round(pSoft*10) / 10
			peakIowait := math.Round(pIowait*10) / 10
			peakSteal := math.Round(pSteal*10) / 10

			// 智能根因定性推断
			dominant := "normal"
			if peakSoft >= 30.0 || avgSoft >= 15.0 {
				dominant = "soft"
			} else if peakIowait >= 25.0 || avgIowait >= 15.0 {
				dominant = "iowait"
			} else if peakSteal >= 10.0 || avgSteal >= 5.0 {
				dominant = "steal"
			} else if peakSys >= 40.0 || avgSys >= 25.0 {
				dominant = "sys"
			} else if peakUsr >= 70.0 || avgUsr >= 40.0 {
				dominant = "usr"
			}

			coreSummaries[cIdx] = model.ChartCoreSummary{
				Core:          coreName,
				PeakUtil:      peakUtil,
				AvgUtil:       avgUtil,
				PeakUsr:       peakUsr,
				AvgUsr:        avgUsr,
				PeakSys:       peakSys,
				AvgSys:        avgSys,
				PeakSoft:      peakSoft,
				AvgSoft:       avgSoft,
				PeakIowait:    peakIowait,
				AvgIowait:     avgIowait,
				PeakSteal:     peakSteal,
				AvgSteal:      avgSteal,
				DominantCause: dominant,
			}
		}

		// 组装全部维度的 Dimensions 映射表
		dimPayloads := make(map[string]model.ChartHeatmapDimension, len(dimKeys))
		for _, dKey := range dimKeys {
			col := dimCollectors[dKey]
			dimPayloads[dKey] = model.ChartHeatmapDimension{
				Metric: dimMetricMap[dKey],
				Matrix: col.matrix,
				Quantiles: model.ChartQuantiles{
					Max: col.maxList,
					P95: col.p95List,
					Avg: col.avgList,
					Min: col.minList,
				},
			}
		}

		activeCol := dimCollectors[metricDim]
		if activeCol == nil {
			activeCol = dimCollectors["util"]
		}

		heatmapData = &model.ChartHeatmapData{
			Cores:           pureCores,
			Timestamps:      bucketTimestamps,
			Matrix:          activeCol.matrix,
			Quantiles: model.ChartQuantiles{
				Max: activeCol.maxList,
				P95: activeCol.p95List,
				Avg: activeCol.avgList,
				Min: activeCol.minList,
			},
			Metric:          metricLabel,
			MetricDimension: metricDim,
			CoreSummaries:   coreSummaries,
			Dimensions:      dimPayloads,
		}
	}

	// 确定需要生成折线 Series 的目标范围 (投影剪枝以实现秒级瘦身出图)
	var targetsToGenerate []string
	isDrilldown := false
	viewMode := "heatmap"

	if drillCore != "" {
		// 单核下钻模式：仅生成该特定单核与整体对比
		isDrilldown = true
		viewMode = "line"
		targetsToGenerate = []string{"all", drillCore}
	} else if pCtx.ViewMode == "line" {
		// 显式指定全量折线模式
		targetsToGenerate = finalCPUOrder
		viewMode = "line"
	} else if heatmapData != nil && (len(pureCores) > 8 || pCtx.ViewMode == "heatmap" || pCtx.BucketCount > 0) {
		// 默认 128 核热力图主视图：仅生成 "all" 汇总系列以极致瘦身传输载荷 (<500KB)
		targetsToGenerate = []string{"all"}
		viewMode = "heatmap"
	} else {
		// 核心数较少 (<=8核) 时，保留所有核心系列同时附带热力图，兼容性更佳
		targetsToGenerate = finalCPUOrder
		if heatmapData != nil {
			viewMode = "heatmap"
		} else {
			viewMode = "line"
		}
	}

	// 构建 Series 列表
	var series []model.ChartSeries

	for _, cpuTarget := range targetsToGenerate {
		cpuData := finalCPUMetrics[cpuTarget]
		if cpuData == nil {
			continue
		}
		for _, metricKey := range defaultMpstatMetricOrder {
			meta, ok := defaultMpstatMetricMap[metricKey]
			if !ok {
				continue
			}

			// 日志中完全不存在该指标列时跳过
			if !finalHeaderSeenCols[metricKey] {
				continue
			}

			// 单核下钻模式下：若为 "all" 整体对比，仅保留综合利用率 %util 作为全局基准线对比，避免混入过多其它干扰指标
			if isDrilldown && cpuTarget == "all" && metricKey != "%util" {
				continue
			}

			vals := cpuData[metricKey]
			if len(vals) == 0 {
				continue
			}

			if len(vals) < len(finalTimestamps) {
				pad := make([]float64, len(finalTimestamps)-len(vals))
				vals = append(vals, pad...)
			} else if len(vals) > len(finalTimestamps) {
				vals = vals[:len(finalTimestamps)]
			}

			displayName := fmt.Sprintf("%s %s", cpuTarget, meta.Label)
			if cpuTarget == "all" {
				displayName = fmt.Sprintf("整体 %s (全局基准)", meta.Label)
			}

			var seriesLines []int
			if lines, okL := finalCPULineNumbers[cpuTarget]; okL && len(lines) >= len(vals) {
				seriesLines = lines[:len(vals)]
			}

			sGroup := meta.Group
			if isDrilldown {
				sGroup = "单核全量指标"
			}

			series = append(series, model.ChartSeries{
				Name:        displayName,
				Group:       sGroup,
				Target:      cpuTarget,
				Metric:      metricKey,
				Unit:        meta.Unit,
				ChartType:   "line",
				Color:       meta.Color,
				Tags:        map[string]string{"cpu": cpuTarget},
				Data:        vals,
				LineNumbers: seriesLines,
			})
		}
	}

	var finalGroups []model.ChartGroupMeta
	if isDrilldown {
		// 单核下钻模式：无需按多维度划分分组，统一归并为单个单核全量指标分组
		var metricList []string
		for _, s := range series {
			if s.Target == drillCore && s.Metric != "" {
				metricList = append(metricList, s.Metric)
			}
		}
		finalGroups = []model.ChartGroupMeta{
			{
				ID:          "cpu_drilldown",
				Name:        "单核全量指标",
				Unit:        "%",
				Description: fmt.Sprintf("已下钻剖析 %s 全部细分指标 (%s) 及整机综合利用率全局基准", drillCore, strings.Join(metricList, ", ")),
				ViewMode:    "line",
			},
		}
	} else {
		// 仅保留存在实际 Series 的活跃分组
		activeGroups := make(map[string]bool)
		groupMetricNames := make(map[string][]string)
		groupUnits := make(map[string]string)
		for _, s := range series {
			activeGroups[s.Group] = true
			found := false
			for _, m := range groupMetricNames[s.Group] {
				if m == s.Metric {
					found = true
					break
				}
			}
			if !found && s.Metric != "" {
				groupMetricNames[s.Group] = append(groupMetricNames[s.Group], s.Metric)
			}
			if s.Unit != "" && groupUnits[s.Group] == "" {
				groupUnits[s.Group] = s.Unit
			}
		}

		for _, g := range defaultMpstatGroups {
			if activeGroups[g.Name] {
				gCopy := g
				if mList := groupMetricNames[g.Name]; len(mList) > 0 {
					gCopy.Description = fmt.Sprintf("各 CPU 核心%s (%s)", g.Name, strings.Join(mList, ", "))
				}
				if u := groupUnits[g.Name]; u != "" {
					gCopy.Unit = u
				}
				finalGroups = append(finalGroups, gCopy)
			}
		}
	}

	chartTitle := "Linux mpstat CPU 多核时序性能深度分析"
	chartDesc := "监控各独立物理/逻辑核心在用户态、内核态、I/O 等待等细分维度的负载表现"
	if isDrilldown {
		chartTitle = fmt.Sprintf("Linux mpstat CPU 单核深度指标分析 (%s)", drillCore)
		chartDesc = fmt.Sprintf("已下钻深度剖析核心 %s，展示其在综合利用率、用户态、内核态、I/O 等待等细分指标并与整机全局平均对比", drillCore)
	} else if heatmapData != nil {
		chartTitle = fmt.Sprintf("Linux mpstat CPU %d 核全景时序热力图", len(pureCores))
		chartDesc = fmt.Sprintf("Go 原生流式并发引擎，宏观掌控 %d 核心时序冷热分布、突变激光线与上方全核 Max/Avg 分位数趋势带 (支持点击任意核心下钻)", len(pureCores))
	}

	resp := &model.ChartDataResponse{
		Title:       chartTitle,
		Description: chartDesc,
		XAxis: model.ChartXAxis{
			Label:       "采样时间",
			Type:        "time",
			Data:        finalTimestamps,
			LineNumbers: finalTimeLineNumbers,
		},
		Groups:       finalGroups,
		Series:       series,
		TotalPoints:  rawTotal,
		Heatmap:      heatmapData,
		SelectedCore: pCtx.CoreDrilldown,
		ViewMode:     viewMode,
		TimeFormat:   func() string { if is12HourGlobal { return "12h" }; return "24h" }(),
	}

	// 仅标记利用率大于 95% 的点，且连续的多个点只记录最开始的一个；不标记突变
	var highUtilPoints []model.ChartAnomaly
	for _, s := range series {
		if s.Metric != "%util" {
			continue
		}
		inStreak := false
		for idx, val := range s.Data {
			if idx >= len(finalTimestamps) {
				break
			}
			if val > 95.0 {
				if !inStreak {
					inStreak = true
					lineNo := 0
					if idx < len(s.LineNumbers) {
						lineNo = s.LineNumbers[idx]
					}
					highUtilPoints = append(highUtilPoints, model.ChartAnomaly{
						Time:       finalTimestamps[idx],
						Index:      idx,
						Metric:     s.Name,
						Value:      val,
						Severity:   "CRITICAL",
						Reason:     fmt.Sprintf("%s 综合利用率达到 %.1f%% (>95%%)", s.Name, val),
						LineNumber: lineNo,
					})
				}
			} else {
				inStreak = false
			}
		}
	}

	sort.SliceStable(highUtilPoints, func(i, j int) bool {
		if highUtilPoints[i].Index != highUtilPoints[j].Index {
			return highUtilPoints[i].Index < highUtilPoints[j].Index
		}
		return highUtilPoints[i].Metric < highUtilPoints[j].Metric
	})
	resp.Anomalies = highUtilPoints

	// 2. 极值降采样 (保证 100% 突变保留)
	resp = FinalizeChartResponse(resp, "mpstat", numWorkers, maxPoints)
	if heatmapData != nil {
		if resp.Downsampled {
			resp.Resolution = fmt.Sprintf("Go原生 mpstat 引擎 (多核并行 %d核并发, %d核热力图 %d桶, 极值降采样 %d点)", numWorkers, len(pureCores), len(heatmapData.Timestamps), len(resp.XAxis.Data))
		} else if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 mpstat 引擎 (多核并行 %d核并发, %d核热力图 %d桶, 高精原始 %d点)", numWorkers, len(pureCores), len(heatmapData.Timestamps), rawTotal)
		}
	}

	// 3. 若指定了目标分组，按分组做列投影切片过滤与突变 Top 100 降序整理 (单核下钻模式下保留全量细分指标，不按组过滤)
	if !isDrilldown && pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
