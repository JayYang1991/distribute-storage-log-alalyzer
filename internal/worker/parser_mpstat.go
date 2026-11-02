package worker

import (
	"bufio"
	"bytes"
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

// parseDrilldownCores 解析多核/单核下钻请求字符串 (如 "cpu37", "37,38", "cpu0, cpu1")
func parseDrilldownCores(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';'
	})
	seen := make(map[string]bool)
	var result []string
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if norm, ok := normalizeCPUTarget(tok); ok {
			if norm != "all" && !seen[norm] {
				seen[norm] = true
				result = append(result, norm)
			}
		} else {
			if tok != "all" && !seen[tok] {
				seen[tok] = true
				result = append(result, tok)
			}
		}
	}
	return result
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
	timeLineNumbers []int // 各采样时间戳对应的物理行号 (用于全景穿透)
	cpuMetrics      map[string]map[string][]float64
	cpuLineNumbers  map[string][]int // 各核心在各采样时刻的真实物理行号 (用于单核下钻 100% 精确直达)
	cpuOrder        []string
	headerSeenCols  map[string]bool
	is12Hour        bool
	err             error
}

type mpstatChunkPlan struct {
	Index           int
	StartOffset     int64
	EndOffset       int64
	StartLine       int
	InheritedDate   string
	InheritedLayout *mpstatColLayout
	Is12Hour        bool
}

func planMpstatChunks(ctx context.Context, filePath string, fileSize int64, chunkSize int64, maxWorkers int, defaultDate string, initialLayout *mpstatColLayout) []mpstatChunkPlan {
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

	fallbackPlan := []mpstatChunkPlan{{
		Index:           0,
		StartOffset:     0,
		EndOffset:       fileSize,
		StartLine:       1,
		InheritedDate:   defaultDate,
		InheritedLayout: initialLayout,
	}}

	if numWorkers <= 1 {
		return fallbackPlan
	}

	file, err := os.Open(filePath)
	if err != nil {
		return fallbackPlan
	}
	defer file.Close()

	step := fileSize / int64(numWorkers)
	targetOffsets := make([]int64, numWorkers)
	for w := 0; w < numWorkers; w++ {
		targetOffsets[w] = int64(w) * step
	}

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)

	currOffset := int64(0)
	currLine := 1
	currDate := defaultDate
	lastHour := -1
	var is12Hour bool
	currLayout := initialLayout
	currTimestamp := ""

	plans := make([]mpstatChunkPlan, 0, numWorkers)
	plans = append(plans, mpstatChunkPlan{
		Index:           0,
		StartOffset:     0,
		StartLine:       1,
		InheritedDate:   currDate,
		InheritedLayout: currLayout,
	})
	nextWorker := 1

	for {
		if currLine&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return fallbackPlan
		}

		lineStartOffset := currOffset
		lineStartLine := currLine

		lineBytes, consumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return fallbackPlan
		}
		if consumed == 0 && rErr == io.EOF {
			break
		}
		currOffset += consumed
		currLine++

		trimmed := BytesTrim(lineBytes)
		if len(trimmed) == 0 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 1. Linux 系统头
		if BytesHasPrefixFold(trimmed, []byte("linux")) {
			extractMpstatBannerDate(string(trimmed), &currDate)
			lastHour = -1
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, mpstatChunkPlan{
					Index:           nextWorker,
					StartOffset:     lineStartOffset,
					StartLine:       lineStartLine,
					InheritedDate:   currDate,
					InheritedLayout: currLayout,
					Is12Hour:        is12Hour,
				})
				nextWorker++
				currTimestamp = ""
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 表头行检测
		fields := FastSplitFields(trimmed, nil)
		if len(fields) >= 5 {
			strFields := make([]string, len(fields))
			for fi, f := range fields {
				strFields[fi] = string(f)
			}
			if isH, layout := isMpstatHeaderLine(strFields); isH {
				currLayout = layout
				if plans[0].InheritedLayout == nil {
					plans[0].InheritedLayout = currLayout
				}
				if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
					plans[nextWorker-1].EndOffset = lineStartOffset
					plans = append(plans, mpstatChunkPlan{
						Index:           nextWorker,
						StartOffset:     lineStartOffset,
						StartLine:       lineStartLine,
						InheritedDate:   currDate,
						InheritedLayout: currLayout,
						Is12Hour:        is12Hour,
					})
					nextWorker++
					currTimestamp = ""
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 3. 数据行时间戳检测
		tStr, ok := FastExtractTimestampBytes(trimmed, &currDate, &lastHour, &is12Hour)
		if ok {
			isNewTimeGroup := (currTimestamp != "" && tStr != currTimestamp)
			currTimestamp = tStr
			if isNewTimeGroup && nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, mpstatChunkPlan{
					Index:           nextWorker,
					StartOffset:     lineStartOffset,
					StartLine:       lineStartLine,
					InheritedDate:   currDate,
					InheritedLayout: currLayout,
					Is12Hour:        is12Hour,
				})
				nextWorker++
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	if plans[0].InheritedLayout == nil && currLayout != nil {
		plans[0].InheritedLayout = currLayout
	}
	return plans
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
	initialLayout *mpstatColLayout,
) (*mpstatChunkData, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := fileInfo.Size()

	currDate := baseDate
	lastHour := -1

	var drillSet map[string]bool
	if drillCore != "" {
		cores := parseDrilldownCores(drillCore)
		if len(cores) > 0 {
			drillSet = make(map[string]bool, len(cores))
			for _, c := range cores {
				drillSet[c] = true
			}
		}
	}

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
			_, nDiscarded, rErr := ReadPhysicalLine(reader, lineBuf)
			if rErr != nil && rErr != io.EOF {
				return nil, rErr
			}
			bytesConsumed += nDiscarded
		}
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &mpstatChunkData{
		cpuMetrics:     make(map[string]map[string][]float64),
		cpuLineNumbers: make(map[string][]int),
		headerSeenCols: make(map[string]bool),
	}

	cpuSeen := make(map[string]bool)
	currentLayout := initialLayout
	var (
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
			minLine := 0
			for _, l := range currentBlockLines {
				if l > 0 && (minLine == 0 || l < minLine) {
					minLine = l
				}
			}
			allLine = minLine
		}
		res.timeLineNumbers = append(res.timeLineNumbers, allLine)

		for cpuTarget, metricVals := range currentBlock {
			if !cpuSeen[cpuTarget] {
				cpuSeen[cpuTarget] = true
				res.cpuOrder = append(res.cpuOrder, cpuTarget)
				res.cpuMetrics[cpuTarget] = make(map[string][]float64)
				res.cpuLineNumbers[cpuTarget] = make([]int, 0)
				priorCount := len(res.timestamps) - 1
				if priorCount > 0 {
					for _, mKey := range defaultMpstatMetricOrder {
						res.cpuMetrics[cpuTarget][mKey] = make([]float64, priorCount)
					}
					paddedLines := make([]int, priorCount)
					for pi := 0; pi < priorCount; pi++ {
						if pi < len(res.timeLineNumbers)-1 {
							paddedLines[pi] = res.timeLineNumbers[pi]
						}
					}
					res.cpuLineNumbers[cpuTarget] = paddedLines
				}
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
		if endOffset > 0 && endOffset < fileSize && startOffset+bytesConsumed >= endOffset {
			flushBlock()
			break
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

		line := strings.TrimSpace(string(lineBytes))
		if line == "" {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 1. 尝试提取基准日期 (Linux 5.15 ... 09/17/2026 ...)
		if strings.HasPrefix(strings.ToLower(line), "linux") {
			if extractMpstatBannerDate(line, &currDate) {
				lastHour = -1
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 强过滤：彻底剔除 Average: / 平均时间: 汇总行及注释行
		lineLower := strings.ToLower(line)
		if strings.HasPrefix(lineLower, "average:") || strings.HasPrefix(lineLower, "average") ||
			strings.HasPrefix(line, "平均时间:") || strings.HasPrefix(line, "平均时间") ||
			strings.HasPrefix(line, "#") {
			if rErr == io.EOF {
				break
			}
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 4 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 表头感知与列映射构建
		if isH, layout := isMpstatHeaderLine(fields); isH {
			currentLayout = layout
			for _, col := range layout.metricCols {
				res.headerSeenCols[col] = true
			}
			res.headerSeenCols["%util"] = true // 标记派生利用率
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 4. 数据行特征解析
		layout := currentLayout
		if layout == nil {
			layout = defaultFallbackMpstatLayout()
		}
		numMetricCols := len(layout.metricCols)
		if len(fields) < numMetricCols+2 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		cpuTokenIdx := len(fields) - numMetricCols - 1
		cpuRaw := fields[cpuTokenIdx]
		cpuTarget, okCPU := normalizeCPUTarget(cpuRaw)
		if !okCPU {
			if rErr == io.EOF {
				break
			}
			continue
		}

		if drillSet != nil && cpuTarget != "all" && !drillSet[cpuTarget] {
			if rErr == io.EOF {
				break
			}
			continue
		}

		valTokens := fields[cpuTokenIdx+1:]
		metricMap := make(map[string]float64, len(valTokens)+1)
		allFloatsValid := true

		for i, vStr := range valTokens {
			val, pErr := strconv.ParseFloat(vStr, 64)
			if pErr != nil || math.IsNaN(val) || math.IsInf(val, 0) {
				allFloatsValid = false
				break
			}
			colName := layout.metricCols[i]
			metricMap[colName] = val
			res.headerSeenCols[colName] = true
		}

		if !allFloatsValid {
			if rErr == io.EOF {
				break
			}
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
			if !res.is12Hour && (strings.Contains(line, "AM") || strings.Contains(line, "PM") || strings.Contains(line, "am") || strings.Contains(line, "pm")) {
				res.is12Hour = true
			}
			tStr, okTime = extractMpstatTimestamp(line, &currDate, &lastHour)
			if !okTime {
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		if !hasSeenFirstTimestamp {
			hasSeenFirstTimestamp = true
			currentTime = tStr
		}

		// 判定时间是否跨步进入下一个采样时刻
		if tStr != currentTime {
			flushBlock()
			if endOffset > 0 && endOffset < fileSize && startOffset+bytesConsumed >= endOffset && len(res.timestamps) > 0 {
				return res, nil
			}
			currentTime = tStr
		}

		currentBlock[cpuTarget] = metricMap
		currentBlockLines[cpuTarget] = startLine + linesRead - 1

		if rErr == io.EOF {
			break
		}
	}

	flushBlock()
	return res, nil
}

type mpstatChunkFastResult struct {
	reducer     *BoundedTimeSeriesReducer
	seenMetrics [10]bool
	is12Hour    bool
	err         error
}

func parseMpstatChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	initialLayout *mpstatColLayout,
	drillCore string,
	maxTargets int,
	maxMemoryBudget int64,
) (mpstatChunkFastResult, error) {
	var res mpstatChunkFastResult
	if ctx != nil && ctx.Err() != nil {
		res.err = ctx.Err()
		return res, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		res.err = err
		return res, err
	}
	defer file.Close()

	if _, err := file.Seek(chunk.StartOffset, io.SeekStart); err != nil {
		res.err = err
		return res, err
	}

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)
	fieldsBuf := make([][]byte, 0, 32)
	var valsBuf [14]float64

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 14)
	if maxTargets > 0 {
		cReducer.SetMaxTargets(maxTargets)
	}
	if maxMemoryBudget > 0 {
		cReducer.SetMaxMemoryBudget(maxMemoryBudget)
	}
	res.reducer = cReducer

	currDate := baseDate
	lastHour := -1
	if state := chartStateFromContext(ctx); state != nil {
		currDate = state.date
		lastHour = state.hour
	}

	var drillSet map[string]bool
	if drillCore != "" {
		cores := parseDrilldownCores(drillCore)
		if len(cores) > 0 {
			drillSet = make(map[string]bool, len(cores))
			for _, c := range cores {
				drillSet[c] = true
			}
		}
	}

	var clockCache chartTimestampCache
	var is12Hour bool

	layout := initialLayout
	if state := chartStateFromContext(ctx); state != nil && len(state.header) > 0 {
		if ok, l := isMpstatHeaderLine(state.header); ok {
			layout = l
		}
	}
	if layout == nil {
		layout = defaultFallbackMpstatLayout()
	}
	var metricIndexes [10]int
	updateLayout := func(l *mpstatColLayout) {
		layout = l
		keys := []string{"%usr", "%nice", "%guest", "%gnice", "%sys", "%irq", "%soft", "%iowait", "%steal", "%idle"}
		for i, key := range keys {
			metricIndexes[i] = -1
			if idx, ok := layout.colIndex[key]; ok {
				metricIndexes[i] = idx
			}
		}
		if metricIndexes[0] < 0 {
			if idx, ok := layout.colIndex["%user"]; ok {
				metricIndexes[0] = idx
			}
		}
		if metricIndexes[4] < 0 {
			if idx, ok := layout.colIndex["%system"]; ok {
				metricIndexes[4] = idx
			}
		}
	}
	updateLayout(layout)

	type targetCacheEntry struct {
		nameBytes []byte
		target    string
		idx       int
	}
	var targetCache [256]targetCacheEntry
	targetCacheCount := 0

	var (
		currentTS       string
		currentUnix     int64
		currentInWindow bool
		bytesConsumed   int64
		linesRead       int
	)

	sampleCounted := false
	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			res.err = ctx.Err()
			return res, ctx.Err()
		}
		if chunk.EndOffset > 0 && chunk.StartOffset+bytesConsumed >= chunk.EndOffset {
			break
		}

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			res.err = rErr
			return res, rErr
		}
		bytesConsumed += nConsumed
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

		// 1. Linux 系统头
		if BytesHasPrefixFold(trimmed, []byte("linux")) {
			FastExtractLinuxDateBytes(trimmed, &currDate)
			lastHour = -1
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 表头行检测与过滤
		fieldsBuf = FastSplitFields(trimmed, fieldsBuf)
		if len(fieldsBuf) < 4 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		isHeader := false
		for _, f := range fieldsBuf {
			if BytesEqualFold(f, []byte("cpu")) {
				isHeader = true
				break
			}
		}
		if isHeader {
			header := make([]string, len(fieldsBuf))
			for i, f := range fieldsBuf {
				header[i] = string(f)
			}
			if ok, l := isMpstatHeaderLine(header); ok {
				updateLayout(l)
			}

			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 时间戳检测
		tStr, ok := clockCache.extract(trimmed, fieldsBuf, len(fieldsBuf)-len(layout.metricCols)-1, &currDate, &lastHour, &is12Hour)
		if !ok {
			if rErr == io.EOF {
				break
			}
			continue
		}

		if tStr != currentTS {
			inWin := true
			if startTimeWindow != "" && tStr < startTimeWindow {
				inWin = false
			}
			if endTimeWindow != "" && tStr > endTimeWindow {
				inWin = false
			}
			currentTS = tStr
			currentUnix = fastParseTSUnix(tStr, 0)
			currentInWindow = inWin
			sampleCounted = false
		}

		if !currentInWindow || !cReducer.wantsSample(currentTS) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 4. 解析 CPU 目标与指标值
		if len(fieldsBuf) < len(layout.metricCols)+2 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		cpuTokenIdx := len(fieldsBuf) - len(layout.metricCols) - 1
		cpuBytes := fieldsBuf[cpuTokenIdx]

		targetIdx := -1
		targetName := ""
		for i := 0; i < targetCacheCount; i++ {
			if bytes.Equal(targetCache[i].nameBytes, cpuBytes) {
				targetIdx = targetCache[i].idx
				targetName = targetCache[i].target
				break
			}
		}

		if targetIdx < 0 {
			rawStr := string(cpuBytes)
			normTarget, okNorm := normalizeCPUTarget(rawStr)
			if !okNorm {
				if rErr == io.EOF {
					break
				}
				continue
			}
			targetName = normTarget
			targetIdx = cReducer.GetOrCreateTarget(normTarget)
			if targetIdx < 0 {
				res.err = ErrResourceBudgetExceeded
				return res, ErrResourceBudgetExceeded
			}
			if targetCacheCount < len(targetCache) {
				targetCache[targetCacheCount] = targetCacheEntry{
					nameBytes: append([]byte(nil), cpuBytes...),
					target:    normTarget,
					idx:       targetIdx,
				}
				targetCacheCount++
			}
		}

		if drillSet != nil && targetName != "all" && !drillSet[targetName] {
			if rErr == io.EOF {
				break
			}
			continue
		}

		valTokens := fieldsBuf[cpuTokenIdx+1:]
		var decoded [10]float64
		valid := true
		for i, idx := range metricIndexes {
			if idx >= 0 {
				if idx >= len(valTokens) {
					valid = false
					break
				}
				v, ok := ParseFloatBytes(valTokens[idx])
				if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
					valid = false
					break
				}
				decoded[i] = v
			}
		}
		if !valid {
			if rErr == io.EOF {
				break
			}
			continue
		}
		usr, nice, guest, gnice, sys, irq, soft, iowait, steal, idle := decoded[0], decoded[1], decoded[2], decoded[3], decoded[4], decoded[5], decoded[6], decoded[7], decoded[8], decoded[9]
		util := 0.0
		if metricIndexes[9] >= 0 {
			util = math.Max(0, math.Min(100, 100-idle))
		}
		valsBuf[0] = util
		valsBuf[1] = usr
		valsBuf[2] = nice
		valsBuf[3] = guest
		valsBuf[4] = gnice
		valsBuf[5] = sys
		valsBuf[6] = irq
		valsBuf[7] = soft
		valsBuf[8] = iowait
		valsBuf[9] = steal

		valsBuf[10] = util
		valsBuf[11] = usr + nice
		valsBuf[12] = sys + irq + soft
		valsBuf[13] = iowait + steal

		res.seenMetrics[0] = res.seenMetrics[0] || metricIndexes[9] >= 0
		for m := 1; m < 10; m++ {
			res.seenMetrics[m] = res.seenMetrics[m] || metricIndexes[m-1] >= 0
		}

		currentPhysicalLine := chunk.StartLine + linesRead - 1
		if err := cReducer.AddSample(targetIdx, currentTS, currentUnix, currentPhysicalLine, valsBuf[:]); err != nil {
			res.err = err
			return res, err
		}
		if !sampleCounted {
			cReducer.totalPoints++
			sampleCounted = true
		}

		if rErr == io.EOF {
			break
		}
	}

	return res, nil
}

func (p *mpstatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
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

	// 探测文件首部，精准提取 Linux banner 基准日期与初始表头
	var initialLayout *mpstatColLayout
	if probeFile, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(probeFile)
		linesChecked := 0
		for scanner.Scan() && linesChecked < 100 {
			linesChecked++
			tLine := scanner.Text()
			if strings.HasPrefix(strings.ToLower(tLine), "linux") {
				var extractedDate string
				if extractMpstatBannerDate(tLine, &extractedDate) && extractedDate != "" {
					baseDate = extractedDate
				}
			}
			fields := strings.Fields(tLine)
			if isH, layout := isMpstatHeaderLine(fields); isH && initialLayout == nil {
				initialLayout = layout
			}
		}
		probeFile.Close()
	}
	if initialLayout == nil {
		initialLayout = defaultFallbackMpstatLayout()
	}

	// 针对单核/多核下钻模式，提前归一化下钻目标核心标识 (如 "cpu37" 或 "37" 统一为 "cpu37"，支持逗号多核)
	drillCores := parseDrilldownCores(pCtx.CoreDrilldown)
	var drillCore string
	if len(drillCores) > 0 {
		drillCore = drillCores[0]
	}
	drillCoreParam := pCtx.CoreDrilldown

	useReducer := fileSize >= 32*1024*1024 || pCtx.ForceStreaming || pCtx.BucketCount > 0
	if useReducer {
		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) < 8 {
				return false
			}
			return bytes.Contains(trimmed, []byte("CPU")) || bytes.Contains(trimmed, []byte("cpu"))
		}

		chunkSize := int64(16 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		maxWorkers := runtime.NumCPU()
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 32 {
			maxWorkers = 32
		}
		chunkRanges := PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			chunkStates, startUnix, endUnix, contextErr := scanChartChunkStates(ctx, filePath, chunkRanges, "mpstat", baseDate)
			if contextErr != nil {
				return nil, contextErr
			}

			numBuckets := pCtx.BucketCount
			if numBuckets <= 0 {
				numBuckets = 1000
			}
			globalReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 14)
			if pCtx.MaxTargets > 0 {
				globalReducer.SetMaxTargets(pCtx.MaxTargets)
			}
			if pCtx.MaxMemoryBudget > 0 {
				globalReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
			}

			results := make([]mpstatChunkFastResult, len(chunkRanges))
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				go func(idx int, c FileChunkRange) {
					defer wg.Done()
					workerDate := chunkStates[idx].date
					r, err := parseMpstatChunkFast(context.WithValue(ctx, chartChunkStateKey{}, &chunkStates[idx]), filePath, c, startUnix, endUnix, numBuckets, workerDate, pCtx.StartTime, pCtx.EndTime, initialLayout, drillCoreParam, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
					if err != nil && r.err == nil {
						r.err = err
					}
					results[idx] = r
				}(i, cr)
			}
			wg.Wait()

			var globalSeenMetrics [10]bool
			is12HourGlobal := false
			for _, res := range results {
				if res.err != nil {
					return nil, res.err
				}
				if res.is12Hour {
					is12HourGlobal = true
				}
				for m := 0; m < 10; m++ {
					if res.seenMetrics[m] {
						globalSeenMetrics[m] = true
					}
				}
				if res.reducer != nil {
					if err := globalReducer.Merge(res.reducer); err != nil {
						return nil, err
					}
				}
			}

			if true {
				allTargets := globalReducer.TargetNames()
				sortCPUTargets(allTargets)

				var pureCores []string
				for _, t := range allTargets {
					if t != "all" {
						pureCores = append(pureCores, t)
					}
				}

				if globalReducer.replay != nil {
					return nil, errReducerReplayComplete
				}
				globalTimestamps, globalLineNumbers := globalReducer.BuildReducedTimeline(maxPoints)
				if err := globalReducer.CompleteSelectedSamples(ctx, globalTimestamps, globalLineNumbers, func(replayCtx context.Context) error {
					_, replayErr := p.ParseStream(replayCtx, pCtx)
					return replayErr
				}); err != nil {
					return nil, err
				}

				// 1. Heatmap 生成 (1000 桶)
				var heatmapData *model.ChartHeatmapData
				if drillCore == "" && len(pureCores) > 1 {
					numCores := len(pureCores)
					bucketCount := pCtx.BucketCount
					if bucketCount <= 0 {
						bucketCount = 1000
					}
					if bucketCount > numBuckets {
						bucketCount = numBuckets
					}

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
					if metricDim == "" {
						metricDim = "util"
					}

					dimKeys := []string{"util", "user", "kernel", "io"}
					dimMetricIndices := map[string]int{
						"util":   10,
						"user":   11,
						"kernel": 12,
						"io":     13,
					}
					dimMetricMap := map[string]string{
						"util":   "%util",
						"user":   "%usr",
						"kernel": "%kernel_irq",
						"io":     "%iowait_steal",
					}

					type cpuDimCollector struct {
						matrix     [][]float64
						lineMatrix [][]int
						maxList    []float64
						minList    []float64
						avgList    []float64
						p95List    []float64
					}
					dimCollectors := make(map[string]*cpuDimCollector, len(dimKeys))
					for _, dKey := range dimKeys {
						dMat := make([][]float64, numCores)
						dLines := make([][]int, numCores)
						for c := 0; c < numCores; c++ {
							dMat[c] = make([]float64, bucketCount)
							dLines[c] = make([]int, bucketCount)
						}
						dimCollectors[dKey] = &cpuDimCollector{
							matrix:     dMat,
							lineMatrix: dLines,
							maxList:    make([]float64, bucketCount),
							minList:    make([]float64, bucketCount),
							avgList:    make([]float64, bucketCount),
							p95List:    make([]float64, bucketCount),
						}
					}

					bucketTimestamps := make([]string, bucketCount)
					if bucketCount >= len(globalTimestamps) && len(globalTimestamps) > 0 {
						for b := 0; b < bucketCount; b++ {
							if b < len(globalTimestamps) {
								bucketTimestamps[b] = globalTimestamps[b]
							} else {
								bucketTimestamps[b] = globalTimestamps[len(globalTimestamps)-1]
							}
						}
					} else {
						totalDuration := endUnix - startUnix
						if totalDuration <= 0 {
							totalDuration = 1
						}
						for b := 0; b < bucketCount; b++ {
							bSec := startUnix + int64(math.Ceil(float64(b)*float64(totalDuration)/float64(bucketCount)))
							bucketTimestamps[b] = time.Unix(bSec, 0).UTC().Format("2006-01-02 15:04:05")
						}
					}

					for b := 0; b < bucketCount; b++ {
						envBucket := b
						if numBuckets != bucketCount {
							envBucket = int(float64(b) * float64(numBuckets) / float64(bucketCount))
							if envBucket >= numBuckets {
								envBucket = numBuckets - 1
							}
						}

						for _, dKey := range dimKeys {
							mDimIdx := dimMetricIndices[dKey]
							col := dimCollectors[dKey]
							coreValsAtBucket := make([]float64, numCores)
							sumVal := 0.0
							minVal := 1e9
							maxVal := 0.0

							for cIdx, coreName := range pureCores {
								tIdx := globalReducer.GetOrCreateTarget(coreName)
								peak := 0.0
								peakLine := 0
								env := globalReducer.envelopes[tIdx][envBucket]
								if env != nil && env.HasData {
									peak = env.MaxSamples[mDimIdx].Value
									peakLine = env.MaxSamples[mDimIdx].LineNumber
								}
								col.matrix[cIdx][b] = math.Round(peak*100) / 100
								col.lineMatrix[cIdx][b] = peakLine
								coreValsAtBucket[cIdx] = peak

								sumVal += peak
								if peak > maxVal {
									maxVal = peak
								}
								if peak < minVal {
									minVal = peak
								}
							}

							if minVal > 1e8 {
								minVal = 0.0
							}
							col.maxList[b] = math.Round(maxVal*10) / 10
							col.minList[b] = math.Round(minVal*10) / 10
							if numCores > 0 {
								col.avgList[b] = math.Round((sumVal/float64(numCores))*10) / 10
							}

							sortedVals := append([]float64(nil), coreValsAtBucket...)
							sort.Float64s(sortedVals)
							p95Idx := int(math.Floor(0.95 * float64(numCores-1)))
							if p95Idx >= numCores {
								p95Idx = numCores - 1
							}
							if p95Idx < 0 {
								p95Idx = 0
							}
							col.p95List[b] = math.Round(sortedVals[p95Idx]*10) / 10
						}
					}

					dimPayloads := make(map[string]model.ChartHeatmapDimension, len(dimKeys))
					for _, dKey := range dimKeys {
						col := dimCollectors[dKey]
						dimPayloads[dKey] = model.ChartHeatmapDimension{
							Metric:     dimMetricMap[dKey],
							Matrix:     col.matrix,
							LineMatrix: col.lineMatrix,
							Quantiles: model.ChartQuantiles{
								Max: col.maxList,
								Min: col.minList,
								Avg: col.avgList,
								P95: col.p95List,
							},
						}
					}

					activeCol := dimCollectors[metricDim]
					if activeCol == nil {
						activeCol = dimCollectors["util"]
					}

					metricLabel := dimMetricMap[metricDim]
					if metricLabel == "" {
						metricLabel = "%util"
					}

					// 计算全核全局统计汇总与主要故障根因定性 (解决 #4: 提供精确 CoreSummaries)
					coreSummaries := make([]model.ChartCoreSummary, numCores)
					for cIdx, coreName := range pureCores {
						tIdx := globalReducer.GetOrCreateTarget(coreName)
						mean := func(metric int) float64 {
							sum, _ := globalReducer.TargetMetricSum(tIdx, metric)
							if total := globalReducer.TotalPoints(); total > 0 {
								return sum / float64(total)
							}
							return 0
						}
						avgUtil := mean(0)
						avgUsr := mean(1)
						avgSys := mean(5)
						avgIowait := mean(8)
						avgSteal := mean(9)
						avgSoft := mean(7)

						var pUtil, pUsr, pSys, pSoft, pIowait, pSteal float64
						var pUtilLine, pUsrLine int
						var pUtilTime, pUsrTime string
						for b := 0; b < globalReducer.NumBuckets; b++ {
							env := globalReducer.envelopes[tIdx][b]
							if env == nil || !env.HasData {
								continue
							}
							if v := env.MaxSamples[0].Value; v > pUtil {
								pUtil = v
								pUtilLine = env.MaxSamples[0].LineNumber
								pUtilTime = env.MaxSamples[0].Timestamp
							}
							if v := env.MaxSamples[1].Value; v > pUsr {
								pUsr = v
								pUsrLine = env.MaxSamples[1].LineNumber
								pUsrTime = env.MaxSamples[1].Timestamp
							}
							if v := env.MaxSamples[5].Value; v > pSys {
								pSys = v
							}
							if v := env.MaxSamples[8].Value; v > pIowait {
								pIowait = v
							}
							if v := env.MaxSamples[9].Value; v > pSteal {
								pSteal = v
							}
							if v := env.MaxSamples[7].Value; v > pSoft {
								pSoft = v
							}
						}

						dominant := "normal"
						if pSoft >= 30.0 || avgSoft >= 15.0 {
							dominant = "soft"
						} else if pIowait >= 25.0 || avgIowait >= 15.0 {
							dominant = "iowait"
						} else if pSteal >= 10.0 || avgSteal >= 5.0 {
							dominant = "steal"
						} else if pSys >= 40.0 || avgSys >= 25.0 {
							dominant = "sys"
						} else if pUsr >= 70.0 || avgUsr >= 40.0 {
							dominant = "usr"
						}

						bestPeakLine := pUtilLine
						bestPeakTime := pUtilTime
						if bestPeakLine == 0 || metricDim == "user" {
							if pUsrLine > 0 {
								bestPeakLine = pUsrLine
								bestPeakTime = pUsrTime
							}
						}

						coreSummaries[cIdx] = model.ChartCoreSummary{
							Core:          coreName,
							PeakUtil:      math.Round(pUtil*10) / 10,
							PeakLine:      bestPeakLine,
							PeakTime:      bestPeakTime,
							AvgUtil:       math.Round(avgUtil*10) / 10,
							PeakUsr:       math.Round(pUsr*10) / 10,
							AvgUsr:        math.Round(avgUsr*10) / 10,
							PeakSys:       math.Round(pSys*10) / 10,
							AvgSys:        math.Round(avgSys*10) / 10,
							PeakSoft:      math.Round(pSoft*10) / 10,
							AvgSoft:       math.Round(avgSoft*10) / 10,
							PeakIowait:    math.Round(pIowait*10) / 10,
							AvgIowait:     math.Round(avgIowait*10) / 10,
							PeakSteal:     math.Round(pSteal*10) / 10,
							AvgSteal:      math.Round(avgSteal*10) / 10,
							DominantCause: dominant,
						}
					}

					heatmapData = &model.ChartHeatmapData{
						Cores:           pureCores,
						Timestamps:      bucketTimestamps,
						Matrix:          activeCol.matrix,
						LineMatrix:      activeCol.lineMatrix,
						Metric:          metricLabel,
						MetricDimension: metricDim,
						Quantiles: model.ChartQuantiles{
							Max: activeCol.maxList,
							Min: activeCol.minList,
							Avg: activeCol.avgList,
							P95: activeCol.p95List,
						},
						CoreSummaries: coreSummaries,
						Dimensions:    dimPayloads,
					}
				}

				// 2. 生成 Series (按 drillCores 与视图模式精确过滤目标，解决 #6)
				var targetsToGenerate []string
				viewMode := "heatmap"
				if len(drillCores) > 0 {
					targetsToGenerate = append([]string{"all"}, drillCores...)
					viewMode = "line"
				} else if pCtx.ViewMode == "line" || pCtx.TargetGroup == "__all__" {
					targetsToGenerate = allTargets
					if pCtx.ViewMode == "line" {
						viewMode = "line"
					} else {
						viewMode = "heatmap"
					}
				} else if heatmapData != nil && (len(pureCores) > 8 || pCtx.ViewMode == "heatmap" || pCtx.BucketCount > 0) {
					targetsToGenerate = []string{"all"}
					viewMode = "heatmap"
				} else {
					targetsToGenerate = allTargets
					if heatmapData != nil {
						viewMode = "heatmap"
					} else {
						viewMode = "line"
					}
				}

				var series []model.ChartSeries
				for _, target := range targetsToGenerate {
					tIdx := globalReducer.GetOrCreateTarget(target)
					tSeries, tLines := globalReducer.ExtractTargetSeries(tIdx, globalTimestamps)
					for mIdx, metricKey := range defaultMpstatMetricOrder {
						if !globalSeenMetrics[mIdx] {
							continue
						}
						meta, ok := defaultMpstatMetricMap[metricKey]
						if !ok {
							continue
						}
						sGroup := meta.Group
						if len(drillCores) > 0 {
							sGroup = "单核全量指标"
						}
						series = append(series, model.ChartSeries{
							Name:        fmt.Sprintf("%s %s", target, meta.Label),
							Group:       sGroup,
							Target:      target,
							Metric:      metricKey,
							Unit:        meta.Unit,
							Color:       meta.Color,
							ChartType:   "line",
							Tags:        map[string]string{"cpu": target},
							Data:        tSeries[mIdx],
							LineNumbers: tLines,
						})
					}
				}

				var finalGroups []model.ChartGroupMeta
				if len(drillCores) > 0 {
					var metricList []string
					for _, s := range series {
						if s.Target == drillCore && s.Metric != "" {
							metricList = append(metricList, s.Metric)
						}
					}
					targetDesc := drillCore
					if len(drillCores) > 1 {
						targetDesc = strings.Join(drillCores, ", ")
					}
					finalGroups = []model.ChartGroupMeta{
						{
							ID:          "cpu_drilldown",
							Name:        "单核全量指标",
							Unit:        "%",
							Description: fmt.Sprintf("已下钻剖析 %s 全部细分指标 (%s) 及整机综合利用率全局基准", targetDesc, strings.Join(metricList, ", ")),
							ViewMode:    "line",
						},
					}
				} else {
					activeGroups := make(map[string]bool)
					for _, s := range series {
						activeGroups[s.Group] = true
					}
					for _, g := range defaultMpstatGroups {
						if activeGroups[g.Name] || heatmapData != nil {
							finalGroups = append(finalGroups, g)
						}
					}
				}

				rawTotal := int(globalReducer.TotalPoints())
				if rawTotal < len(globalTimestamps) {
					rawTotal = len(globalTimestamps)
				}

				resp := &model.ChartDataResponse{
					Title:       "mpstat CPU 多核负载性能时序分析",
					Description: "Go 原生流式多核 CPU 解析引擎，提供全量独立核心在 CPU 综合利用率、用户态、内核态及 I/O 等待等维度微秒级渲染呈现",
					XAxis: model.ChartXAxis{
						Label:       "采样时间",
						Type:        "time",
						Data:        globalTimestamps,
						LineNumbers: globalLineNumbers,
					},
					Groups:          finalGroups,
					Series:          series,
					AvailablePoints: pureCores,
					Heatmap:         heatmapData,
					TotalPoints:     rawTotal,
					ViewMode:        viewMode,
					SelectedCore: func() string {
						if len(drillCores) > 1 {
							return strings.Join(drillCores, ",")
						}
						return drillCore
					}(),
					TimeFormat: func() string {
						if is12HourGlobal {
							return "12h"
						}
						return "24h"
					}(),
				}

				groupSeriesMap := make(map[string][]model.ChartSeries)
				for _, s := range series {
					groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
				}

				var allRawAnomalies []model.ChartAnomaly
				for _, gMeta := range finalGroups {
					if gSeries, ok := groupSeriesMap[gMeta.Name]; ok && len(gSeries) > 0 {
						gAnomalies := DetectAnomalies(globalTimestamps, gSeries)
						allRawAnomalies = append(allRawAnomalies, gAnomalies...)
					}
				}
				resp.Anomalies = allRawAnomalies

				resp = FinalizeChartResponse(resp, "mpstat", len(chunkRanges), maxPoints)

				if len(drillCores) == 0 && pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
					resp = filterResponseByGroup(resp, pCtx.TargetGroup)
				}

				return resp, nil
			}
		}
	}

	// 多核并行切分策略：采样边界安全规划
	plans := planMpstatChunks(ctx, filePath, fileSize, 4*1024*1024, 16, baseDate, initialLayout)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	numWorkers := len(plans)
	chunkResults := make([]*mpstatChunkData, numWorkers)
	var wg sync.WaitGroup

	for _, p := range plans {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func(cp mpstatChunkPlan) {
			defer wg.Done()
			if ctx != nil && ctx.Err() != nil {
				chunkResults[cp.Index] = &mpstatChunkData{err: ctx.Err()}
				return
			}
			cData, cErr := parseMpstatChunkRange(ctx, filePath, cp.StartOffset, cp.EndOffset, cp.StartLine, cp.InheritedDate, startTimeWindow, endTimeWindow, drillCoreParam, cp.InheritedLayout)
			if cErr != nil {
				cData = &mpstatChunkData{err: cErr}
			}
			chunkResults[cp.Index] = cData
		}(p)
	}
	wg.Wait()

	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for _, c := range chunkResults {
		if c != nil && c.err != nil {
			return nil, c.err
		}
	}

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
		for _, cpuTarget := range c.cpuOrder {
			if !cpuSeenGlobal[cpuTarget] {
				cpuSeenGlobal[cpuTarget] = true
				finalCPUOrder = append(finalCPUOrder, cpuTarget)
				finalCPUMetrics[cpuTarget] = make(map[string][]float64)
				finalCPULineNumbers[cpuTarget] = make([]int, 0)
			}
		}
	}

	for _, c := range chunkResults {
		if c == nil || c.err != nil {
			continue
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
				continue
			}
			lastTimestampSeen = ts
			finalTimestamps = append(finalTimestamps, ts)
			if i < len(c.timeLineNumbers) {
				finalTimeLineNumbers = append(finalTimeLineNumbers, c.timeLineNumbers[i])
			} else {
				finalTimeLineNumbers = append(finalTimeLineNumbers, 0)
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
			Cores:      pureCores,
			Timestamps: bucketTimestamps,
			Matrix:     activeCol.matrix,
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

	if len(drillCores) > 0 {
		// 单核/多核下钻模式：仅生成该特定单核/多核与整体对比
		isDrilldown = true
		viewMode = "line"
		targetsToGenerate = append([]string{"all"}, drillCores...)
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
				vals = append(pad, vals...)
			} else if len(vals) > len(finalTimestamps) {
				vals = vals[:len(finalTimestamps)]
			}

			displayName := fmt.Sprintf("%s %s", cpuTarget, meta.Label)
			if cpuTarget == "all" {
				displayName = fmt.Sprintf("整体 %s (全局基准)", meta.Label)
			}

			var seriesLines []int
			if lines, okL := finalCPULineNumbers[cpuTarget]; okL {
				if len(lines) < len(vals) {
					padL := make([]int, len(vals)-len(lines))
					lines = append(padL, lines...)
				}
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
		// 单核/多核下钻模式：无需按多维度划分分组，统一归并为单个单核全量指标分组
		var metricList []string
		for _, s := range series {
			if s.Target == drillCore && s.Metric != "" {
				metricList = append(metricList, s.Metric)
			}
		}
		targetDesc := drillCore
		if len(drillCores) > 1 {
			targetDesc = strings.Join(drillCores, ", ")
		}
		finalGroups = []model.ChartGroupMeta{
			{
				ID:          "cpu_drilldown",
				Name:        "单核全量指标",
				Unit:        "%",
				Description: fmt.Sprintf("已下钻剖析 %s 全部细分指标 (%s) 及整机综合利用率全局基准", targetDesc, strings.Join(metricList, ", ")),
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
		targetDesc := drillCore
		if len(drillCores) > 1 {
			targetDesc = strings.Join(drillCores, ", ")
		}
		chartTitle = fmt.Sprintf("Linux mpstat CPU 单核深度指标分析 (%s)", targetDesc)
		chartDesc = fmt.Sprintf("已下钻深度剖析核心 %s，展示其在综合利用率、用户态、内核态、I/O 等待等细分指标并与整机全局平均对比", targetDesc)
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
		Groups:          finalGroups,
		Series:          series,
		AvailablePoints: pureCores,
		TotalPoints:     rawTotal,
		Heatmap:         heatmapData,
		SelectedCore: func() string {
			if len(drillCores) > 1 {
				return strings.Join(drillCores, ",")
			}
			return drillCore
		}(),
		ViewMode: viewMode,
		TimeFormat: func() string {
			if is12HourGlobal {
				return "12h"
			}
			return "24h"
		}(),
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
