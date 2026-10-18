package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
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
	Color string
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
	"free_mb":       {"各区总空闲容量", "总空闲容量 (MB)", "MB", "#10b981"},
	"high_order_mb": {"高阶连续内存", "高阶大块容量 (MB, >=1MB)", "MB", "#0284c7"},
	"order_10":      {"高阶连续内存", "Order 10 (4MB块数)", "blocks", "#2563eb"},
	"order_9":       {"高阶连续内存", "Order 9 (2MB块数)", "blocks", "#0284c7"},
	"order_8":       {"高阶连续内存", "Order 8 (1MB块数)", "blocks", "#06b6d4"},
	"order_7":       {"中阶连续内存", "Order 7 (512KB块数)", "blocks", "#10b981"},
	"order_6":       {"中阶连续内存", "Order 6 (256KB块数)", "blocks", "#22c55e"},
	"order_5":       {"中阶连续内存", "Order 5 (128KB块数)", "blocks", "#84cc16"},
	"order_4":       {"中阶连续内存", "Order 4 (64KB块数)", "blocks", "#eab308"},
	"order_3":       {"低阶小页内存", "Order 3 (32KB块数)", "blocks", "#f59e0b"},
	"order_2":       {"低阶小页内存", "Order 2 (16KB块数)", "blocks", "#f97316"},
	"order_1":       {"低阶小页内存", "Order 1 (8KB块数)", "blocks", "#ea580c"},
	"order_0":       {"低阶小页内存", "Order 0 (4KB小页数)", "blocks", "#dc2626"},
	"frag_ratio":    {"内存碎片化比率", "内存碎片化比率 (%)", "%", "#ef4444"},
}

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
	return ParseHeaderOrCommentTimestamp(lineTrim, currDate, lastHour, nil)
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
// 支持动态阶数 (Order 0..10 乃至更多阶数，全量计入总容量与高阶容量)，严格拒绝负数、小数、非有限值与算术溢出
func parseBuddyInfoLine(fields []string) (target string, metricValues map[string]float64, ok bool) {
	if len(fields) < 5 {
		return "", nil, false
	}
	if !strings.EqualFold(fields[0], "node") {
		return "", nil, false
	}
	if !strings.EqualFold(fields[2], "zone") {
		return "", nil, false
	}

	node := strings.TrimSuffix(fields[1], ",")
	nodeID, errNode := strconv.Atoi(node)
	if errNode != nil || nodeID < 0 {
		return "", nil, false
	}
	zone := strings.TrimSpace(fields[3])
	if zone == "" {
		return "", nil, false
	}
	target = fmt.Sprintf("Node %d %s", nodeID, zone)

	orderCount := len(fields) - 4
	if orderCount < 1 || orderCount > 256 {
		return "", nil, false
	}
	orders := make([]float64, 11)
	var totalBytes float64
	var lowBytes float64
	var highBytes float64

	for i := 0; i < orderCount; i++ {
		// 严格校验整型非负页数，拒绝小数、负数、NaN 及非数字
		valInt, err := strconv.ParseUint(fields[4+i], 10, 64)
		if err != nil {
			return "", nil, false
		}
		val := float64(valInt)
		if i < 11 {
			orders[i] = val
		}
		// 使用 math.Ldexp 安全计算 4096 * 2^i，杜绝 uint64 左移在 order >= 52 时产生的位溢出
		orderPageMultiplier := math.Ldexp(4096, i)
		if math.IsInf(orderPageMultiplier, 0) || math.IsNaN(orderPageMultiplier) {
			return "", nil, false
		}
		orderBytes := val * orderPageMultiplier
		if math.IsInf(orderBytes, 0) || math.IsNaN(orderBytes) {
			return "", nil, false
		}
		totalBytes += orderBytes
		if math.IsInf(totalBytes, 0) || math.IsNaN(totalBytes) {
			return "", nil, false
		}
		if i <= 2 {
			lowBytes += orderBytes
		}
		if i >= 8 {
			highBytes += orderBytes
		}
	}

	freeMB := totalBytes / (1024 * 1024)
	highMB := highBytes / (1024 * 1024)
	if math.IsNaN(freeMB) || math.IsInf(freeMB, 0) || math.IsNaN(highMB) || math.IsInf(highMB, 0) {
		return "", nil, false
	}
	fragRatio := 0.0
	if totalBytes > 0 {
		fragRatio = (lowBytes / totalBytes) * 100.0
	}
	if math.IsNaN(fragRatio) || math.IsInf(fragRatio, 0) {
		return "", nil, false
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

type buddyInfoChunkPlan struct {
	Index         int
	StartOffset   int64
	EndOffset     int64
	StartLine     int
	InheritedDate string
	LastHour      int
}

func planBuddyInfoChunks(
	ctx context.Context,
	filePath string,
	fileSize int64,
	chunkSize int64,
	maxWorkers int,
	baseDate string,
) ([]buddyInfoChunkPlan, error) {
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

	if numWorkers <= 1 {
		return []buddyInfoChunkPlan{{
			Index:         0,
			StartOffset:   0,
			EndOffset:     fileSize,
			StartLine:     1,
			InheritedDate: baseDate,
			LastHour:      -1,
		}}, nil
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)

	targetStep := fileSize / int64(numWorkers)
	targetOffsets := make([]int64, numWorkers)
	for w := 0; w < numWorkers; w++ {
		targetOffsets[w] = int64(w) * targetStep
	}

	plans := []buddyInfoChunkPlan{{
		Index:         0,
		StartOffset:   0,
		StartLine:     1,
		InheritedDate: baseDate,
		LastHour:      -1,
	}}

	currDate := baseDate
	lastHour := -1

	var currOffset int64
	var currLine int
	nextWorker := 1

	for {
		if currLine&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		lineStartOffset := currOffset
		lineStartLine := currLine + 1

		lineBytes, consumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, rErr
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

		lineStr := string(trimmed)
		if _, ok := extractBuddyTimestamp(lineStr, &currDate, &lastHour); ok {
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, buddyInfoChunkPlan{
					Index:         nextWorker,
					StartOffset:   lineStartOffset,
					StartLine:     lineStartLine,
					InheritedDate: currDate,
					LastHour:      lastHour,
				})
				nextWorker++
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	return plans, nil
}

func parseBuddyInfoChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	lastHourInit int,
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
	lastHour := lastHourInit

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
				priorCount := len(res.timestamps) - 1 // 排除当前时刻后的已有采样总数
				for mKey := range defaultBuddyInfoMetricMap {
					res.targetMetrics[target][mKey] = make([]float64, priorCount)
				}
				padLines := make([]int, priorCount)
				for p := 0; p < priorCount; p++ {
					padLines[p] = res.timeLineNumbers[p]
				}
				res.targetLineNumbers[target] = padLines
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

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, rErr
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

		line := string(trimmed)
		currentPhysicalLine := startLine + linesRead - 1

		// 1. 尝试解析 buddyinfo 数据行 (以 Node 开头)
		fields := strings.Fields(line)
		if target, metricVals, ok := parseBuddyInfoLine(fields); ok {
			if hasSeenFirstTimestamp && inWindow {
				currentBlock[target] = metricVals
				currentBlockLines[target] = currentPhysicalLine
			}
			if rErr == io.EOF {
				break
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
			if rErr == io.EOF {
				break
			}
			continue
		}

		if rErr == io.EOF {
			break
		}
	}

	flushBlock()
	return res, nil
}

func parseBuddyInfoLineFast(trimmed []byte, fieldsBuf [][]byte, vals []float64) (string, bool) {
	fields := FastSplitFields(trimmed, fieldsBuf)
	if len(fields) < 5 {
		return "", false
	}
	if !bytes.EqualFold(fields[0], []byte("node")) || !bytes.EqualFold(fields[2], []byte("zone")) {
		return "", false
	}
	nodeBytes := bytes.TrimSuffix(fields[1], []byte(","))
	nodeID, okN := ParseIntBytes(nodeBytes)
	if !okN || nodeID < 0 {
		return "", false
	}
	zone := string(fields[3])
	target := "Node " + strconv.Itoa(int(nodeID)) + " " + zone

	orderCount := len(fields) - 4
	if orderCount < 1 || orderCount > 256 {
		return "", false
	}

	var orders [11]float64
	var totalBytes float64
	var lowBytes float64
	var highBytes float64

	// With <=256 int64 counters, weighted sums stay below 2^338, well within float64.
	orderPageMultiplier := 4096.0
	for i := 0; i < orderCount; i++ {
		valInt, okV := ParseIntBytes(fields[4+i])
		if !okV || valInt < 0 {
			return "", false
		}
		val := float64(valInt)
		if i < 11 {
			orders[i] = val
		}
		orderBytes := val * orderPageMultiplier
		orderPageMultiplier *= 2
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
	vals[0] = math.Round(freeMB*100) / 100
	vals[1] = math.Round(highMB*100) / 100
	vals[2] = math.Round(fragRatio*10) / 10
	vals[3] = orders[10]
	vals[4] = orders[9]
	vals[5] = orders[8]
	vals[6] = orders[7]
	vals[7] = orders[6]
	vals[8] = orders[5]
	vals[9] = orders[4]
	vals[10] = orders[3]
	vals[11] = orders[2]
	vals[12] = orders[1]
	vals[13] = orders[0]

	return target, true
}

func parseBuddyInfoChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	maxTargets int,
	maxMemoryBudget int64,
) (*BoundedTimeSeriesReducer, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if _, err := file.Seek(chunk.StartOffset, io.SeekStart); err != nil {
		return nil, err
	}

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)
	fieldsBuf := make([][]byte, 0, 32)
	valsBuf := make([]float64, 14)

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 14)
	if maxTargets > 0 {
		cReducer.SetMaxTargets(maxTargets)
	}
	if maxMemoryBudget > 0 {
		cReducer.SetMaxMemoryBudget(maxMemoryBudget)
	}

	currDate := baseDate
	lastHour := -1

	var (
		currentTS        string
		currentUnix      int64
		hasCurrentSample bool
		currentInWindow  bool
		bytesConsumed    int64
		linesRead        int
	)

	sampleCounted := false
	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if chunk.EndOffset > 0 && chunk.StartOffset+bytesConsumed >= chunk.EndOffset {
			break
		}

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, rErr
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

		currentPhysicalLine := chunk.StartLine + linesRead - 1

		// 检查时间戳
		if trimmed[0] == '[' || (len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-') {
			lineStr := string(trimmed)
			if ts, ok := extractBuddyTimestamp(lineStr, &currDate, &lastHour); ok {
				hasCurrentSample = true
				currentTS = ts
				currentUnix = fastParseTSUnix(ts, 0)
				currentInWindow = true
				if startTimeWindow != "" && ts < startTimeWindow {
					currentInWindow = false
				}
				if endTimeWindow != "" && ts > endTimeWindow {
					currentInWindow = false
				}
				sampleCounted = false
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		if !hasCurrentSample || !currentInWindow || !cReducer.wantsSample(currentTS) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 解析 zone 行
		target, ok := parseBuddyInfoLineFast(trimmed, fieldsBuf, valsBuf)
		if ok {
			targetIdx := cReducer.GetOrCreateTarget(target)
			if targetIdx < 0 {
				return nil, ErrResourceBudgetExceeded
			}
			if err := cReducer.AddSample(targetIdx, currentTS, currentUnix, currentPhysicalLine, valsBuf); err != nil {
				return nil, err
			}
			if !sampleCounted {
				cReducer.totalPoints++
				sampleCounted = true
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	return cReducer, nil
}

func (p *buddyinfoNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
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

	// 尝试时序范围探测与有界归约器快速路径
	var sTS, eTS string
	var probeStartTS, probeEndTS int64
	sTS, eTS, probeStartTS, probeEndTS, pErr := ProbeLogTimeRange(filePath, fileSize, func(line []byte) (string, int64, bool) {
		trimmed := BytesTrim(line)
		if len(trimmed) == 0 {
			return "", 0, false
		}
		if trimmed[0] == '[' || (len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-') {
			var cDate string
			var lHour int = -1
			if ts, ok := extractBuddyTimestamp(string(trimmed), &cDate, &lHour); ok {
				return ts, fastParseTSUnix(ts, 0), true
			}
		}
		return "", 0, false
	})
	_ = sTS
	_ = eTS

	useReducer := pCtx.ForceStreaming || fileSize >= 8*1024*1024 || pCtx.BucketCount > 0
	if useReducer && pErr == nil && probeStartTS > 0 && probeEndTS >= probeStartTS {
		numBuckets := maxPoints
		if numBuckets < 500 {
			numBuckets = 500
		}
		globalReducer := newReducerForContext(ctx, probeStartTS, probeEndTS, numBuckets, 14)
		if pCtx.MaxTargets > 0 {
			globalReducer.SetMaxTargets(pCtx.MaxTargets)
		}
		if pCtx.MaxMemoryBudget > 0 {
			globalReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
		}

		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				return false
			}
			return trimmed[0] == '['
		}

		maxWorkers := runtime.NumCPU()
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 32 {
			maxWorkers = 32
		}
		chunkSize := int64(16 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		chunkRanges := PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			type chunkRes struct {
				reducer *BoundedTimeSeriesReducer
				err     error
			}
			results := make([]chunkRes, len(chunkRanges))
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				go func(idx int, c FileChunkRange) {
					defer wg.Done()
					r, err := parseBuddyInfoChunkFast(ctx, filePath, c, probeStartTS, probeEndTS, numBuckets, baseDate, pCtx.StartTime, pCtx.EndTime, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
					results[idx] = chunkRes{reducer: r, err: err}
				}(i, cr)
			}
			wg.Wait()

			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			for _, res := range results {
				if res.err != nil {
					return nil, res.err
				}
				if res.reducer != nil {
					if err := globalReducer.Merge(res.reducer); err != nil {
						return nil, err
					}
				}
			}

			finalTargetOrder := make([]string, len(globalReducer.targetNames))
			copy(finalTargetOrder, globalReducer.targetNames)
			sort.Strings(finalTargetOrder)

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

			var series []model.ChartSeries
			for _, target := range finalTargetOrder {
				tIdx := globalReducer.GetOrCreateTarget(target)
				if tIdx < 0 {
					return nil, ErrResourceBudgetExceeded
				}
				tSeries, tLines := globalReducer.ExtractTargetSeries(tIdx, globalTimestamps)
				for mIdx, metricKey := range defaultBuddyInfoMetricOrder {
					meta, ok := defaultBuddyInfoMetricMap[metricKey]
					if !ok {
						continue
					}
					series = append(series, model.ChartSeries{
						Name:        fmt.Sprintf("%s %s", target, meta.Label),
						Group:       meta.Group,
						Target:      target,
						Metric:      metricKey,
						Unit:        meta.Unit,
						Color:       meta.Color,
						ChartType:   "line",
						Tags:        map[string]string{"zone": target},
						Data:        tSeries[mIdx],
						LineNumbers: tLines,
					})
				}
			}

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

			resp := &model.ChartDataResponse{
				Title:       "Linux buddyinfo 内存碎片多维时序分析",
				Description: "Go 原生流式伙伴系统内存解析引擎，支持各区空闲容量、高/中/低阶连续内存块及碎片化比率多维呈现",
				XAxis: model.ChartXAxis{
					Label:       "采样时间",
					Type:        "time",
					Data:        globalTimestamps,
					LineNumbers: globalLineNumbers,
				},
				Groups:      finalGroups,
				Series:      series,
				Anomalies:   allRawAnomalies,
				TotalPoints: int(globalReducer.totalPoints),
				Downsampled: int(globalReducer.totalPoints) > len(globalTimestamps),
			}

			if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
				resp = filterResponseByGroup(resp, pCtx.TargetGroup)
			}
			return resp, nil
		}
	}

	plans, pErr := planBuddyInfoChunks(ctx, filePath, fileSize, 16*1024*1024, 16, baseDate)
	if pErr != nil {
		return nil, pErr
	}
	numWorkers := len(plans)
	chunks := make([]*buddyInfoChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseBuddyInfoChunkRange(ctx, filePath, 0, fileSize, plans[0].StartLine, plans[0].InheritedDate, plans[0].LastHour, pCtx.StartTime, pCtx.EndTime)
		if err != nil {
			return nil, err
		}
		chunks[0] = cData
	} else {
		var wg sync.WaitGroup
		for _, pl := range plans {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			go func(plan buddyInfoChunkPlan) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[plan.Index] = &buddyInfoChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseBuddyInfoChunkRange(ctx, filePath, plan.StartOffset, plan.EndOffset, plan.StartLine, plan.InheritedDate, plan.LastHour, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &buddyInfoChunkData{err: err}
				}
				chunks[plan.Index] = cData
			}(pl)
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
				if c.targetLineNumbers != nil && i < len(c.targetLineNumbers[target]) && c.targetLineNumbers[target][i] > 0 {
					finalTargetLineNumbers[target] = append(finalTargetLineNumbers[target], c.targetLineNumbers[target][i])
				} else {
					currTimeLine := 0
					if i < len(c.timeLineNumbers) {
						currTimeLine = c.timeLineNumbers[i]
					}
					finalTargetLineNumbers[target] = append(finalTargetLineNumbers[target], currTimeLine)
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
				Color:       meta.Color,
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
	resp = FinalizeChartResponse(resp, "buddyinfo", numWorkers, maxPoints)

	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
