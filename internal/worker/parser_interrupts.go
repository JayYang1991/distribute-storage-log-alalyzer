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

type interruptsNativeParser struct{}

func (p *interruptsNativeParser) ID() string {
	return "native:interrupts"
}

func (p *interruptsNativeParser) Name() string {
	return "Go 原生 interrupts 系统中断分析引擎 (内置)"
}

func (p *interruptsNativeParser) Description() string {
	return "Go 原生高性能流式解析 /proc/interrupts 周期性中断数据，强力过滤日志杂质与非目标行；自动计算每秒中断速率(IRQs/s)与核间负载，按存储网卡硬件外设、CPU核间IPI、系统架构时钟中断及各核负载分布多维度呈现"
}

func (p *interruptsNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:interrupts" || rule.Interpreter == "native:irq" {
		return true
	}
	if (rule.ID == "chart_script_interrupts_default" || rule.ID == "chart_script_irq_default") &&
		(rule.Interpreter == "" || rule.Interpreter == "native:interrupts" || rule.Interpreter == "native:irq") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "interrupt") || strings.Contains(fLower, "irq") ||
		strings.Contains(rNameLower, "interrupt") || strings.Contains(rNameLower, "中断") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&interruptsNativeParser{})
}

// 4 大核心中断分析分组定义
var defaultInterruptsGroups = []model.ChartGroupMeta{
	{ID: "irq_hardware", Name: "硬件存储与网卡中断", Unit: "IRQs/s", Description: "NVMe 固态硬盘队列、网卡收发队列 (iwlwifi/eth/mlx/enp)、USB 控制器等硬件外设每秒中断触发速率"},
	{ID: "irq_ipi", Name: "CPU核心间中断(IPI)", Unit: "IRQs/s", Description: "跨核调度 (RES)、跨核函数调用 (CAL) 及 TLB 射落刷新 (TLB shootdowns) 等高频 CPU 核间中断速率"},
	{ID: "irq_system", Name: "系统架构与时钟中断", Unit: "IRQs/s", Description: "本地定时器时钟中断 (LOC)、非屏蔽中断 (NMI)、性能监视中断 (PMI) 及温度事件 (TRM) 等底层架构中断"},
	{ID: "irq_cpu_dist", Name: "各CPU核心中断负载分布", Unit: "IRQs/s", Description: "各 CPU 独立核心及全系统总计每秒承受的中断速率，直观反映单核软硬中断绑定倾斜 (Affinity Imbalance)"},
}

func isNonIrqDateNoiseLine(lower string) bool {
	noiseKeywords := []string{
		"kernel:", "systemd", "cron", "[error]", "[warn]", "[info]", "[debug]",
		"[fatal]", "exception", "failed", "error:", "sshd", "audit", "pam_unix",
		"cat /proc", "while true", "sleep ", "cpu0",
	}
	for _, kw := range noiseKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// extractInterruptsTimestamp 提取周期性时间戳 [ date: $(date) ] 或 ISO 标准时间戳
func extractInterruptsTimestamp(line string, currDate *string, lastHour *int, is12Hour *bool) (string, bool) {
	lineTrim := strings.TrimSpace(line)
	lower := strings.ToLower(lineTrim)
	if isNonIrqDateNoiseLine(lower) {
		return "", false
	}
	return ParseHeaderOrCommentTimestamp(lineTrim, currDate, lastHour, is12Hour)
}

// parseInterruptsHeaderLine 判定是否为 CPU0 CPU1 ... CPUn 表头行，支持单核 CPU0 与非连续 CPU 核心
func parseInterruptsHeaderLine(fields []string) (bool, []int) {
	if len(fields) < 1 {
		return false, nil
	}
	var cpuIDs []int
	seen := make(map[int]bool, len(fields))
	for _, f := range fields {
		fUpper := strings.ToUpper(f)
		if strings.HasPrefix(fUpper, "CPU") {
			idStr := fUpper[3:]
			if id, err := strconv.Atoi(idStr); err == nil && id >= 0 {
				if seen[id] {
					// 严格拒绝重复 CPU 核心 ID，防止表头覆盖
					return false, nil
				}
				seen[id] = true
				cpuIDs = append(cpuIDs, id)
			} else {
				return false, nil
			}
		} else {
			return false, nil
		}
	}
	if len(cpuIDs) >= 1 {
		return true, cpuIDs
	}
	return false, nil
}

// isInterruptsHeaderLine 判定是否为 CPU 表头行并返回核心数 (保持向后兼容)
func isInterruptsHeaderLine(fields []string) (bool, int) {
	ok, ids := parseInterruptsHeaderLine(fields)
	if ok {
		return true, len(ids)
	}
	return false, 0
}

// irqLineParsed 表示一行解析出的中断记录
type irqLineParsed struct {
	irqID      string    // 如 "158", "LOC", "RES"
	devName    string    // 如 "nvme0q1", "Local timer interrupts"
	group      string    // 对应分组名称
	metricKey  string    // 唯一 Metric 标识符
	seriesName string    // 图表显示名称
	cpuCounts  []float64 // 每个 CPU 核心上的累加计数值
	totalCount float64   // 全核累加和
	lineNumber int       // 物理行号
}

// parseInterruptsDataLine 严格校验并解析一行中断数据 (拒绝 NaN、Inf、负数与小数，杜绝截断行伪造零值)
func parseInterruptsDataLine(line string, expectedCPUs int) (*irqLineParsed, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil, false
	}

	rawID := fields[0]
	if !strings.HasSuffix(rawID, ":") {
		return nil, false
	}
	irqID := strings.TrimSuffix(rawID, ":")
	if irqID == "" {
		return nil, false
	}

	// 排除仅有 1 个数字的系统非 CPU 中断计数 (如 ERR: 0, MIS: 0)
	if strings.EqualFold(irqID, "ERR") || strings.EqualFold(irqID, "MIS") {
		return nil, false
	}

	// 紧随其后的应该是各 CPU 的整型中断计数值
	tokenIdx := 1
	var cpuCounts []float64
	for tokenIdx < len(fields) {
		val, err := strconv.ParseFloat(fields[tokenIdx], 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || math.Floor(val) != val {
			break
		}
		cpuCounts = append(cpuCounts, val)
		tokenIdx++
		if expectedCPUs > 0 && len(cpuCounts) == expectedCPUs {
			break
		}
	}

	if len(cpuCounts) == 0 {
		return nil, false
	}
	if expectedCPUs > 0 && len(cpuCounts) != expectedCPUs {
		// 截断行拒绝计入完整快照，杜绝误补 0 导致虚假重置或瞬态毛刺
		return nil, false
	}

	var total float64
	for _, c := range cpuCounts {
		total += c
	}

	// 剩余部分为中断控制器与设备描述信息
	rest := ""
	if tokenIdx < len(fields) {
		rest = strings.TrimSpace(strings.Join(fields[tokenIdx:], " "))
	}

	// 提炼设备名称与归属分组
	devName, group := categorizeInterrupt(irqID, rest)
	metricKey := fmt.Sprintf("irq_%s", irqID)
	seriesName := fmt.Sprintf("%s (IRQ %s)", devName, irqID)
	if devName == irqID || strings.HasPrefix(devName, irqID) {
		seriesName = devName
	}

	return &irqLineParsed{
		irqID:      irqID,
		devName:    devName,
		group:      group,
		metricKey:  metricKey,
		seriesName: seriesName,
		cpuCounts:  cpuCounts,
		totalCount: total,
	}, true
}

// categorizeInterrupt 判定中断归属的业务分组与友好名称
func categorizeInterrupt(irqID, rest string) (string, string) {
	upperID := strings.ToUpper(irqID)
	lowerRest := strings.ToLower(rest)

	// 1. CPU 核心间中断 (IPI)
	switch upperID {
	case "RES":
		return "RES 跨核重调度中断", "CPU核心间中断(IPI)"
	case "CAL":
		return "CAL 跨核函数调用", "CPU核心间中断(IPI)"
	case "TLB":
		return "TLB 跨核射落刷新", "CPU核心间中断(IPI)"
	case "IWI":
		return "IWI IRQ工作中断", "CPU核心间中断(IPI)"
	}

	// 2. 系统架构与时钟中断
	switch upperID {
	case "LOC":
		return "LOC 本地时钟定时器中断", "系统架构与时钟中断"
	case "NMI":
		return "NMI 非屏蔽中断", "系统架构与时钟中断"
	case "PMI":
		return "PMI 性能监视器中断", "系统架构与时钟中断"
	case "TRM":
		return "TRM CPU温度热事件中断", "系统架构与时钟中断"
	case "THR":
		return "THR 阈值APIC中断", "系统架构与时钟中断"
	case "MCE":
		return "MCE 机器检查异常", "系统架构与时钟中断"
	case "MCP":
		return "MCP 机器检查轮询", "系统架构与时钟中断"
	case "SPU":
		return "SPU 伪中断", "系统架构与时钟中断"
	case "PIN", "NPI", "PIW":
		return fmt.Sprintf("%s 虚拟化投递中断", upperID), "系统架构与时钟中断"
	}

	// 3. 硬件外设与存储网卡驱动
	// rest 典型结构如 "IR-PCI-MSIX-... nvme0q1" 或 "IR-IO-APIC 1-edge i8042"
	// 提取最末尾的实际设备驱动名
	dev := extractDriverName(rest)
	if dev == "" {
		dev = fmt.Sprintf("IRQ-%s", irqID)
	}

	// 分组判定
	if strings.Contains(lowerRest, "nvme") || strings.Contains(lowerRest, "scsi") ||
		strings.Contains(lowerRest, "sata") || strings.Contains(lowerRest, "ahci") ||
		strings.Contains(lowerRest, "eth") || strings.Contains(lowerRest, "enp") ||
		strings.Contains(lowerRest, "ens") || strings.Contains(lowerRest, "mlx") ||
		strings.Contains(lowerRest, "wifi") || strings.Contains(lowerRest, "wlan") ||
		strings.Contains(lowerRest, "network") || strings.Contains(lowerRest, "xhci") ||
		strings.Contains(lowerRest, "thunderbolt") || strings.Contains(lowerRest, "pci") {
		return dev, "硬件存储与网卡中断"
	}

	// 默认归入硬件外设组
	return dev, "硬件存储与网卡中断"
}

// extractDriverName 智能提取控制器后面的真实设备名 (如 "IR-PCI-MSIX-... 1-edge nvme0q1" -> "nvme0q1")
func extractDriverName(rest string) string {
	if rest == "" {
		return ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}

	// 从后往前找，通常最后一个或最后两个为设备名
	lastToken := fields[len(fields)-1]
	// 如果最后一个 token 是纯数字或 -edge / -fasteoi，则取其前一个
	if strings.HasSuffix(lastToken, "-edge") || strings.HasSuffix(lastToken, "-fasteoi") || strings.HasSuffix(lastToken, "-level") {
		if len(fields) >= 2 {
			return fields[len(fields)-2]
		}
		return lastToken
	}

	// 如果包含逗号复合驱动 (如 "idma64.5, processor_thermal_device_pci, i801_smbus")
	if strings.Contains(rest, ",") {
		// 寻找第一个不含 -APIC / -MSI 的部分
		for i, f := range fields {
			if !strings.Contains(f, "APIC") && !strings.Contains(f, "MSI") && !strings.Contains(f, "-edge") && !strings.Contains(f, "-fasteoi") {
				return strings.Join(fields[i:], " ")
			}
		}
	}

	return lastToken
}

// interruptsSnapshot 表示某一个采样时刻解析的所有中断快照数据
type interruptsSnapshot struct {
	timestamp  string
	lineNumber int
	items      map[string]*irqLineParsed // key 为 irqID (如 "158", "RES")
	itemOrder  []string
	cpuIDs     []int
	cpuTotals  map[int]float64
	grandSum   float64
}

type interruptsChunkPlan struct {
	Index         int
	StartOffset   int64
	EndOffset     int64
	StartLine     int
	InheritedDate string
	LastHour      int
	InheritedIDs  []int
}

func planInterruptsChunks(
	ctx context.Context,
	filePath string,
	fileSize int64,
	chunkSize int64,
	maxWorkers int,
	baseDate string,
) ([]interruptsChunkPlan, error) {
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
		return []interruptsChunkPlan{{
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

	plans := []interruptsChunkPlan{{
		Index:         0,
		StartOffset:   0,
		StartLine:     1,
		InheritedDate: baseDate,
		LastHour:      -1,
	}}

	currDate := baseDate
	lastHour := -1
	var currCPUIDs []int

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
		if _, ok := extractInterruptsTimestamp(lineStr, &currDate, &lastHour, nil); ok {
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, interruptsChunkPlan{
					Index:         nextWorker,
					StartOffset:   lineStartOffset,
					StartLine:     lineStartLine,
					InheritedDate: currDate,
					LastHour:      lastHour,
					InheritedIDs:  append([]int(nil), currCPUIDs...),
				})
				nextWorker++
			}
		} else {
			fields := strings.Fields(lineStr)
			if ok, ids := parseInterruptsHeaderLine(fields); ok {
				currCPUIDs = ids
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	return plans, nil
}

type interruptsChunkData struct {
	snapshots []interruptsSnapshot
	cpuIDs    []int
	is12Hour  bool
	err       error
}

// parseInterruptsChunkRange 解析指定文件字节区间内的 /proc/interrupts 数据
func parseInterruptsChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	inheritedCPUIDs []int,
) (*interruptsChunkData, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if startOffset > 0 {
		if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)

	currDate := baseDate
	lastHour := -1

	res := &interruptsChunkData{
		snapshots: make([]interruptsSnapshot, 0, 128),
		cpuIDs:    append([]int(nil), inheritedCPUIDs...),
	}

	var (
		currentTime      = ""
		lastTimeLine     = 0
		currentItems     = make(map[string]*irqLineParsed)
		currentItemOrder = make([]string, 0, 128)
		currentCPUIDs    = append([]int(nil), inheritedCPUIDs...)
		bytesConsumed    int64
		linesRead        int
	)

	flushSnapshot := func() {
		if currentTime == "" || len(currentItems) == 0 {
			currentItems = make(map[string]*irqLineParsed)
			currentItemOrder = make([]string, 0, 128)
			return
		}

		cpuTotals := make(map[int]float64, len(currentCPUIDs))
		var grandSum float64

		for _, item := range currentItems {
			for cIdx, cnt := range item.cpuCounts {
				if cIdx < len(currentCPUIDs) {
					cID := currentCPUIDs[cIdx]
					cpuTotals[cID] += cnt
				}
			}
			grandSum += item.totalCount
		}

		snapIDs := append([]int(nil), currentCPUIDs...)
		res.snapshots = append(res.snapshots, interruptsSnapshot{
			timestamp:  currentTime,
			lineNumber: lastTimeLine,
			items:      currentItems,
			itemOrder:  currentItemOrder,
			cpuIDs:     snapIDs,
			cpuTotals:  cpuTotals,
			grandSum:   grandSum,
		})

		currentItems = make(map[string]*irqLineParsed)
		currentItemOrder = make([]string, 0, 128)
	}

	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
			break
		}

		lineBytes, consumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, rErr
		}
		if consumed == 0 && rErr == io.EOF {
			break
		}
		bytesConsumed += consumed

		trimmed := BytesTrim(lineBytes)
		if len(trimmed) == 0 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		lineStr := string(trimmed)
		currentPhysicalLine := startLine + linesRead - 1

		// 1. 尝试提取时间戳
		if tStr, ok := extractInterruptsTimestamp(lineStr, &currDate, &lastHour, &res.is12Hour); ok {
			if tStr != currentTime {
				flushSnapshot()
				currentTime = tStr
				lastTimeLine = currentPhysicalLine
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 表头行检测与 CPU 核心数感知
		fields := strings.Fields(lineStr)
		if ok, ids := parseInterruptsHeaderLine(fields); ok {
			currentCPUIDs = ids
			if len(ids) > len(res.cpuIDs) {
				res.cpuIDs = append([]int(nil), ids...)
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 数据行校验解析
		if parsed, ok := parseInterruptsDataLine(lineStr, len(currentCPUIDs)); ok {
			parsed.lineNumber = currentPhysicalLine
			if _, exists := currentItems[parsed.irqID]; !exists {
				currentItemOrder = append(currentItemOrder, parsed.irqID)
			}
			currentItems[parsed.irqID] = parsed
		}

		if rErr == io.EOF {
			break
		}
	}

	flushSnapshot()
	return res, nil
}

type irqMetaInfo struct {
	irqID     string
	devName   string
	group     string
	targetIdx int
}

type irqFastSnapItem struct {
	irqID      string
	devName    string
	group      string
	targetIdx  int
	lineNumber int
	totalCount float64
	cpuCountN  int
	cpuCounts  [16]float64
	extraCPUs  []float64
}

func (item *irqFastSnapItem) getCPUCount(cIdx int) float64 {
	if cIdx < 16 {
		return item.cpuCounts[cIdx]
	}
	eIdx := cIdx - 16
	if eIdx < len(item.extraCPUs) {
		return item.extraCPUs[eIdx]
	}
	return 0
}

func (item *irqFastSnapItem) setCPUs(counts []float64) {
	item.cpuCountN = len(counts)
	n := copy(item.cpuCounts[:], counts)
	if len(counts) > n {
		item.extraCPUs = append(item.extraCPUs[:0], counts[n:]...)
	} else {
		item.extraCPUs = item.extraCPUs[:0]
	}
}

func parseInterruptsHeaderLineBytes(fields [][]byte) (bool, []int) {
	if len(fields) < 1 {
		return false, nil
	}
	var cpuIDs []int
	for _, f := range fields {
		if len(f) >= 4 && (f[0] == 'C' || f[0] == 'c') && (f[1] == 'P' || f[1] == 'p') && (f[2] == 'U' || f[2] == 'u') {
			id, ok := ParseIntBytes(f[3:])
			if ok && id >= 0 {
				cpuIDs = append(cpuIDs, int(id))
			} else {
				return false, nil
			}
		} else {
			return false, nil
		}
	}
	return len(cpuIDs) >= 1, cpuIDs
}

func parseInterruptsDataLineFast(
	trimmed []byte,
	colonIdx int,
	expectedCPUs int,
	fieldsBuf [][]byte,
	cpuCountsBuf []float64,
	cache map[string]irqMetaInfo,
	cReducer *BoundedTimeSeriesReducer,
) (irqID, devName, group string, targetIdx int, cpuCounts []float64, totalCount float64, ok bool) {
	if colonIdx <= 0 {
		return "", "", "", 0, nil, 0, false
	}
	endID := colonIdx
	for endID > 0 && (trimmed[endID-1] == ' ' || trimmed[endID-1] == '\t') {
		endID--
	}
	startID := 0
	for startID < endID && (trimmed[startID] == ' ' || trimmed[startID] == '\t') {
		startID++
	}
	if startID >= endID {
		return "", "", "", 0, nil, 0, false
	}
	irqIDBytes := trimmed[startID:endID]
	if len(irqIDBytes) == 3 && (irqIDBytes[0] == 'E' || irqIDBytes[0] == 'e' || irqIDBytes[0] == 'M' || irqIDBytes[0] == 'm') {
		if bytes.EqualFold(irqIDBytes, []byte("ERR")) || bytes.EqualFold(irqIDBytes, []byte("MIS")) {
			return "", "", "", 0, nil, 0, false
		}
	}

	totalCount = 0

	if expectedCPUs > 0 {
		pos := colonIdx + 1
		nTrimmed := len(trimmed)
		if cap(cpuCountsBuf) < expectedCPUs {
			cpuCountsBuf = make([]float64, expectedCPUs)
		}
		cpuCounts = cpuCountsBuf[:expectedCPUs]
		for cIdx := 0; cIdx < expectedCPUs; cIdx++ {
			for pos < nTrimmed && (trimmed[pos] == ' ' || trimmed[pos] == '\t') {
				pos++
			}
			if pos >= nTrimmed || trimmed[pos] < '0' || trimmed[pos] > '9' {
				return "", "", "", 0, nil, 0, false
			}
			var valInt int64
			for pos < nTrimmed && trimmed[pos] >= '0' && trimmed[pos] <= '9' {
				digit := int64(trimmed[pos] - '0')
				if valInt > math.MaxInt64/10 || (valInt == math.MaxInt64/10 && digit > math.MaxInt64%10) {
					return "", "", "", 0, nil, 0, false
				}
				valInt = valInt*10 + digit
				pos++
			}
			fVal := float64(valInt)
			cpuCounts[cIdx] = fVal
			totalCount += fVal
		}

		if cache != nil {
			if meta, hit := cache[string(irqIDBytes)]; hit {
				return meta.irqID, meta.devName, meta.group, meta.targetIdx, cpuCounts, totalCount, true
			}
		}

		irqID = string(irqIDBytes)

		// Cache miss: parse rest of line for device name
		restFields := FastSplitFields(trimmed[pos:], fieldsBuf[:0])
		rest := ""
		if len(restFields) > 0 {
			rest = string(bytes.Join(restFields, []byte(" ")))
		}
		devName, group = categorizeInterrupt(irqID, rest)
		targetIdx = 0
		if cReducer != nil {
			targetIdx = cReducer.GetOrCreateTarget("irq_" + irqID)
		}
		if cache != nil {
			cache[irqID] = irqMetaInfo{irqID: irqID, devName: devName, group: group, targetIdx: targetIdx}
		}
		return irqID, devName, group, targetIdx, cpuCounts, totalCount, true
	}

	if cache != nil {
		if meta, hit := cache[string(irqIDBytes)]; hit {
			irqID = meta.irqID
			devName = meta.devName
			group = meta.group
			targetIdx = meta.targetIdx
		}
	}
	if irqID == "" {
		irqID = string(irqIDBytes)
	}

	fields := FastSplitFields(trimmed[colonIdx+1:], fieldsBuf)
	if len(fields) == 0 {
		return "", "", "", 0, nil, 0, false
	}

	tokenIdx := 0
	for tokenIdx < len(fields) {
		valInt, okV := ParseIntBytes(fields[tokenIdx])
		if !okV || valInt < 0 {
			break
		}
		cpuCounts = append(cpuCounts, float64(valInt))
		tokenIdx++
	}

	if len(cpuCounts) == 0 {
		return "", "", "", 0, nil, 0, false
	}

	for _, c := range cpuCounts {
		totalCount += c
	}

	if devName != "" {
		return irqID, devName, group, targetIdx, cpuCounts, totalCount, true
	}

	rest := ""
	if tokenIdx < len(fields) {
		rest = string(bytes.Join(fields[tokenIdx:], []byte(" ")))
	}
	devName, group = categorizeInterrupt(irqID, rest)
	if cReducer != nil {
		targetIdx = cReducer.GetOrCreateTarget("irq_" + irqID)
	}
	if cache != nil {
		cache[irqID] = irqMetaInfo{irqID: irqID, devName: devName, group: group, targetIdx: targetIdx}
	}
	return irqID, devName, group, targetIdx, cpuCounts, totalCount, true
}

func probePrecedingSnapshot(ctx context.Context, filePath string, startOffset int64, baseDate string, initialCPUIDs []int) ([]irqFastSnapItem, int64, string, []int, error) {
	if startOffset <= 0 {
		return nil, 0, "", nil, nil
	}
	for window := int64(1024 * 1024); ; window *= 2 {
		start := startOffset - window
		if start < 0 {
			start = 0
		}
		file, err := os.Open(filePath)
		if err != nil {
			return nil, 0, "", nil, err
		}
		reader := bufio.NewReaderSize(io.NewSectionReader(file, start, startOffset-start), 256*1024)
		if start > 0 {
			_, _, err = ReadPhysicalLine(reader, nil)
			if err != nil && err != io.EOF {
				file.Close()
				return nil, 0, "", nil, err
			}
		}
		currDate := baseDate
		hour := -1
		cpuIDs := append([]int(nil), initialCPUIDs...)
		var current, last []irqFastSnapItem
		var ts, lastTS string
		var unix, lastUnix int64
		var lastCPUs []int
		flush := func() {
			if len(current) > 0 && unix > lastUnix {
				last, current = current, last
				lastUnix = unix
				lastTS = ts
				lastCPUs = append(lastCPUs[:0], cpuIDs...)
			}
			current = current[:0]
		}
		var fields [][]byte
		countsBuffer := make([]float64, len(initialCPUIDs))
		for n := 0; ; n++ {
			if n&2047 == 0 && ctx != nil && ctx.Err() != nil {
				file.Close()
				return nil, 0, "", nil, ctx.Err()
			}
			line, _, err := ReadPhysicalLine(reader, nil)
			if err != nil && err != io.EOF {
				file.Close()
				return nil, 0, "", nil, err
			}
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				if line[0] == '[' || (len(line) >= 19 && line[4] == '-' && line[7] == '-') {
					if next, ok := FastExtractTimestampBytes(line, &currDate, &hour, nil); ok {
						flush()
						ts = next
						unix = fastParseTSUnix(next, 0)
						if err == io.EOF {
							break
						}
						continue
					}
				}
				fields = FastSplitFields(line, fields[:0])
				if ok, ids := parseInterruptsHeaderLineBytes(fields); ok {
					cpuIDs = ids
				} else if ts != "" {
					id, device, group, _, counts, total, ok := parseInterruptsDataLineFast(line, bytes.IndexByte(line, ':'), len(cpuIDs), fields, countsBuffer, nil, nil)
					if ok {
						countsBuffer = counts[:0]
						item := irqFastSnapItem{irqID: id, devName: device, group: group, totalCount: total}
						item.setCPUs(counts)
						current = append(current, item)
					}
				}
			}
			if err == io.EOF {
				break
			}
		}
		flush()
		file.Close()
		if len(last) > 0 || start == 0 {
			return last, lastUnix, lastTS, lastCPUs, nil
		}
	}
}

func parseInterruptsChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	baseDate string,
	initialCPUIDs []int,
	startTimeWindow, endTimeWindow string,
	maxTargets int,
	maxMemoryBudget int64,
) (*BoundedTimeSeriesReducer, map[string]irqMetaInfo, []int, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, nil, err
	}
	defer file.Close()

	if _, err := file.Seek(chunk.StartOffset, io.SeekStart); err != nil {
		return nil, nil, nil, err
	}

	adviseSequential(file)
	reader := bufio.NewReaderSize(file, 512*1024)
	lineBuf := make([]byte, 0, 4096)
	fieldsBuf := make([][]byte, 0, 64)
	cpuCountsBuf := make([]float64, 0, 32)
	valBuf := make([]float64, 1)

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 1)
	if maxTargets > 0 {
		cReducer.SetMaxTargets(maxTargets)
	}
	if maxMemoryBudget > 0 {
		cReducer.SetMaxMemoryBudget(maxMemoryBudget)
	}
	allIrqMeta := make(map[string]irqMetaInfo)
	totalTargetIdx := cReducer.GetOrCreateTarget("total")
	if totalTargetIdx < 0 {
		return nil, nil, nil, ErrResourceBudgetExceeded
	}

	currDate := baseDate
	lastHour := -1
	currentCPUIDs := append([]int(nil), initialCPUIDs...)
	var prevCPUIDs []int
	seenCPUIDMap := make(map[int]bool)
	for _, id := range currentCPUIDs {
		seenCPUIDMap[id] = true
	}

	currItems := make([]irqFastSnapItem, 0, 128)
	var prevItems []irqFastSnapItem
	var prevUnix int64
	var currTS string
	var currUnix int64
	var hasCurrTS bool
	var currSnapLine int
	var snapHasSamples bool
	var itemIndexInSnapshot int

	if chunk.StartOffset > 0 {
		var preTS string
		var probeErr error
		prevItems, prevUnix, preTS, prevCPUIDs, probeErr = probePrecedingSnapshot(ctx, filePath, chunk.StartOffset, baseDate, initialCPUIDs)
		if probeErr != nil {
			return nil, nil, nil, probeErr
		}
		_ = preTS
		if len(prevCPUIDs) > 0 {
			currentCPUIDs = append([]int(nil), prevCPUIDs...)
			for _, id := range currentCPUIDs {
				seenCPUIDMap[id] = true
			}
		}
		for i := range prevItems {
			prevItems[i].targetIdx = cReducer.GetOrCreateTarget("irq_" + prevItems[i].irqID)
		}
	} else {
		prevItems = make([]irqFastSnapItem, 0, 128)
	}

	cpuDeltasMap := make(map[int]float64)
	var grandDelta float64

	flushAggregateTargets := func() error {
		if hasCurrTS && snapHasSamples && prevUnix > 0 && currUnix > prevUnix {
			inWindow := true
			if startTimeWindow != "" && currTS < startTimeWindow {
				inWindow = false
			}
			if endTimeWindow != "" && currTS > endTimeWindow {
				inWindow = false
			}

			interval := float64(currUnix - prevUnix)
			if interval > 0 && inWindow {
				cReducer.totalPoints++
				for cID, dCPU := range cpuDeltasMap {
					cTargetIdx := cReducer.GetOrCreateTarget(fmt.Sprintf("cpu%d", cID))
					if cTargetIdx < 0 {
						return ErrResourceBudgetExceeded
					}
					var cRate float64
					if interval == 1.0 {
						cRate = dCPU
					} else {
						cRate = math.Round((dCPU/interval)*100) / 100
					}
					valBuf[0] = cRate
					if err := cReducer.AddSample(cTargetIdx, currTS, currUnix, currSnapLine, valBuf); err != nil {
						return err
					}
				}
				var grandRate float64
				if interval == 1.0 {
					grandRate = grandDelta
				} else {
					grandRate = math.Round((grandDelta/interval)*100) / 100
				}
				valBuf[0] = grandRate
				if err := cReducer.AddSample(totalTargetIdx, currTS, currUnix, currSnapLine, valBuf); err != nil {
					return err
				}
			}
		}
		if hasCurrTS && len(currItems) > 0 {
			if prevUnix == 0 || currUnix > prevUnix {
				prevItems, currItems = currItems, prevItems
				prevUnix = currUnix
				prevCPUIDs = append(prevCPUIDs[:0], currentCPUIDs...)
			}
			currItems = currItems[:0]
		}
		return nil
	}

	var bytesConsumed int64
	linesRead := 0

	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, nil, nil, ctx.Err()
		}
		if chunk.EndOffset > 0 && chunk.StartOffset+bytesConsumed >= chunk.EndOffset {
			break
		}

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, nil, nil, rErr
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

		// 1. 时间戳优先判定：快速字节判断 '[' 或 ISO 日期
		if trimmed[0] == '[' || (len(trimmed) >= 10 && trimmed[4] == '-' && trimmed[7] == '-') {
			if ts, ok := FastExtractTimestampBytes(trimmed, &currDate, &lastHour, nil); ok {
				if err := flushAggregateTargets(); err != nil {
					return nil, nil, nil, err
				}
				hasCurrTS = true
				currTS = ts
				currUnix = fastParseTSUnix(ts, 0)
				currSnapLine = currentPhysicalLine
				snapHasSamples = false
				itemIndexInSnapshot = 0
				grandDelta = 0
				clear(cpuDeltasMap)
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 2. 数据行极速直通：数据行必定含有 ':'
		colonIdx := bytes.IndexByte(trimmed, ':')
		if colonIdx > 0 {
			if !hasCurrTS {
				if rErr == io.EOF {
					break
				}
				continue
			}
			irqID, devName, group, tIdx, counts, tot, okD := parseInterruptsDataLineFast(trimmed, colonIdx, len(currentCPUIDs), fieldsBuf, cpuCountsBuf, allIrqMeta, cReducer)
			if okD {
				if tIdx < 0 {
					return nil, nil, nil, ErrResourceBudgetExceeded
				}
				cpuCountsBuf = counts[:0]
				snapHasSamples = true
				var pItem *irqFastSnapItem
				if itemIndexInSnapshot < len(prevItems) && prevItems[itemIndexInSnapshot].irqID == irqID {
					pItem = &prevItems[itemIndexInSnapshot]
				} else {
					for j := range prevItems {
						if prevItems[j].irqID == irqID {
							pItem = &prevItems[j]
							break
						}
					}
				}
				itemIndexInSnapshot++

				if pItem != nil && prevUnix > 0 && currUnix > prevUnix {
					interval := float64(currUnix - prevUnix)
					if interval > 0 {
						var sumDeltaThisIRQ float64
						for cIdx, cID := range currentCPUIDs {
							cVal := counts[cIdx]
							var pVal float64
							var pHas bool
							if cIdx < len(prevCPUIDs) && prevCPUIDs[cIdx] == cID {
								if cIdx < 16 {
									pVal = pItem.cpuCounts[cIdx]
								} else {
									pVal = pItem.getCPUCount(cIdx)
								}
								pHas = true
							} else {
								for pIdx, pCID := range prevCPUIDs {
									if pCID == cID {
										if pIdx < 16 {
											pVal = pItem.cpuCounts[pIdx]
										} else {
											pVal = pItem.getCPUCount(pIdx)
										}
										pHas = true
										break
									}
								}
							}

							var dCPU float64
							if pHas {
								dCPU = cVal - pVal
								if dCPU < 0 {
									// 计数器复位
									dCPU = cVal
								}
							} else {
								// 热插拔单边缺失，置 0 消除虚假毛刺
								dCPU = 0
							}
							sumDeltaThisIRQ += dCPU
							cpuDeltasMap[cID] += dCPU
							grandDelta += dCPU
						}

						inWindow := true
						if startTimeWindow != "" && currTS < startTimeWindow {
							inWindow = false
						}
						if endTimeWindow != "" && currTS > endTimeWindow {
							inWindow = false
						}
						if inWindow {
							var rate float64
							if interval == 1.0 {
								rate = sumDeltaThisIRQ
							} else {
								rate = math.Round((sumDeltaThisIRQ/interval)*100) / 100
							}
							valBuf[0] = rate
							if tIdx < 0 {
								return nil, nil, nil, ErrResourceBudgetExceeded
							}
							if err := cReducer.AddSample(tIdx, currTS, currUnix, currentPhysicalLine, valBuf); err != nil {
								return nil, nil, nil, err
							}
						}
					}
				}

				cLen := len(currItems)
				if cLen < cap(currItems) {
					currItems = currItems[:cLen+1]
				} else {
					currItems = append(currItems, irqFastSnapItem{})
				}
				it := &currItems[cLen]
				it.irqID = irqID
				it.devName = devName
				it.group = group
				it.targetIdx = tIdx
				it.lineNumber = currentPhysicalLine
				it.totalCount = tot
				it.setCPUs(counts)
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		if !hasCurrTS {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 检查表头
		fieldsBuf = FastSplitFields(trimmed, fieldsBuf[:0])
		if ok, ids := parseInterruptsHeaderLineBytes(fieldsBuf); ok {
			currentCPUIDs = ids
			for _, id := range ids {
				seenCPUIDMap[id] = true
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

	if err := flushAggregateTargets(); err != nil {
		return nil, nil, nil, err
	}
	var finalCPUIDs []int
	for id := range seenCPUIDMap {
		finalCPUIDs = append(finalCPUIDs, id)
	}
	sort.Ints(finalCPUIDs)
	return cReducer, allIrqMeta, finalCPUIDs, nil
}

func (p *interruptsNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	filePath := pCtx.TargetFilePath
	fileInfo := pCtx.FileInfo
	if fileInfo == nil {
		fi, err := os.Stat(filePath)
		if err != nil {
			return nil, fmt.Errorf("stat interrupts log file failed: %w", err)
		}
		fileInfo = fi
	}

	fileSize := fileInfo.Size()
	if fileSize == 0 {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return &model.ChartDataResponse{
			Title:       "Linux /proc/interrupts 中断性能时序分析",
			Description: "未在日志文件中提取到有效的周期性中断采样数据",
			XAxis:       model.ChartXAxis{Label: "采样时间", Type: "time", Data: []string{}},
			Groups:      defaultInterruptsGroups,
			Series:      []model.ChartSeries{},
			TotalPoints: 0,
		}, nil
	}

	baseDate := fileInfo.ModTime().Format("2006-01-02")
	startTimeWindow := pCtx.StartTime
	endTimeWindow := pCtx.EndTime

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1500
	}

	// 探测首部快速获取基准日期与初始 CPU 拓扑
	var probeCPUIDs []int
	if probeFile, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(probeFile)
		linesChecked := 0
		var probeLastHour int = -1
		for scanner.Scan() && linesChecked < 80 {
			linesChecked++
			tLine := scanner.Text()
			if _, ok := extractInterruptsTimestamp(tLine, &baseDate, &probeLastHour, nil); ok {
				// 已成功定位首部基准日期
			}
			fields := strings.Fields(tLine)
			if ok, ids := parseInterruptsHeaderLine(fields); ok {
				probeCPUIDs = ids
			}
		}
		probeFile.Close()
	}

	// 尝试时序范围探测与有界归约器快速路径
	var sTS, eTS string
	var probeStartTS, probeEndTS int64
	sTS, eTS, probeStartTS, probeEndTS, pErr := ProbeLogTimeRange(filePath, fileSize, func(line []byte) (string, int64, bool) {
		trimmed := BytesTrim(line)
		if len(trimmed) == 0 {
			return "", 0, false
		}
		if trimmed[0] == '[' || (len(trimmed) >= 10 && trimmed[4] == '-' && trimmed[7] == '-') {
			var cDate string
			var lHour int = -1
			if ts, ok := FastExtractTimestampBytes(trimmed, &cDate, &lHour, nil); ok {
				return ts, fastParseTSUnix(ts, 0), true
			}
		}
		return "", 0, false
	})
	_ = sTS
	_ = eTS

	useReducer := pCtx.ForceStreaming || fileSize >= 32*1024*1024 || pCtx.BucketCount > 0
	if useReducer && pErr == nil && probeStartTS > 0 && probeEndTS >= probeStartTS {
		numBuckets := maxPoints
		if numBuckets < 500 {
			numBuckets = 500
		}
		globalReducer := newReducerForContext(ctx, probeStartTS, probeEndTS, numBuckets, 1)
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
			states, _, _, err := scanChartChunkStates(ctx, filePath, chunkRanges, "interrupts", baseDate)
			if err != nil {
				return nil, err
			}

			type chunkRes struct {
				reducer *BoundedTimeSeriesReducer
				meta    map[string]irqMetaInfo
				cpuIDs  []int
				err     error
			}
			results := make([]chunkRes, len(chunkRanges))
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				go func(idx int, c FileChunkRange) {
					defer wg.Done()
					inheritedCPUs := probeCPUIDs
					if ok, ids := parseInterruptsHeaderLine(states[idx].header); ok {
						inheritedCPUs = ids
					}
					r, meta, cpuIDs, err := parseInterruptsChunkFast(ctx, filePath, c, probeStartTS, probeEndTS, numBuckets, baseDate, inheritedCPUs, startTimeWindow, endTimeWindow, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
					results[idx] = chunkRes{reducer: r, meta: meta, cpuIDs: cpuIDs, err: err}
				}(i, cr)
			}
			wg.Wait()

			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			globalMeta := make(map[string]irqMetaInfo)
			cpuIDSet := make(map[int]bool)
			for _, res := range results {
				if res.err != nil {
					return nil, res.err
				}
				if res.reducer != nil {
					if err := globalReducer.Merge(res.reducer); err != nil {
						return nil, err
					}
				}
				for k, v := range res.meta {
					globalMeta[k] = v
				}
				for _, id := range res.cpuIDs {
					cpuIDSet[id] = true
				}
			}
			var sortedCPUIDs []int
			for id := range cpuIDSet {
				sortedCPUIDs = append(sortedCPUIDs, id)
			}
			sort.Ints(sortedCPUIDs)
			if len(sortedCPUIDs) == 0 {
				sortedCPUIDs = []int{0}
			}

			var sortedIrqIDs []string
			for id := range globalMeta {
				sortedIrqIDs = append(sortedIrqIDs, id)
			}
			sort.Strings(sortedIrqIDs)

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

			// 1. Total series
			totalTargetIdx := globalReducer.GetOrCreateTarget("total")
			totalSeries, _ := globalReducer.ExtractTargetSeries(totalTargetIdx, globalTimestamps)
			series = append(series, model.ChartSeries{
				Name:        "全系统总中断速率 (Total)",
				Group:       "各CPU核心中断负载分布",
				Target:      "total",
				Metric:      "irq_total_rate",
				Unit:        "IRQs/s",
				Color:       "#ef4444",
				ChartType:   "line",
				Tags:        map[string]string{"target": "total"},
				Data:        totalSeries[0],
				LineNumbers: globalLineNumbers,
			})

			// 2. CPU series
			for _, cID := range sortedCPUIDs {
				cpuTarget := fmt.Sprintf("cpu%d", cID)
				cpuTargetIdx := globalReducer.GetOrCreateTarget(cpuTarget)
				cpuData, _ := globalReducer.ExtractTargetSeries(cpuTargetIdx, globalTimestamps)
				series = append(series, model.ChartSeries{
					Name:        fmt.Sprintf("%s 中断负荷", cpuTarget),
					Group:       "各CPU核心中断负载分布",
					Target:      cpuTarget,
					Metric:      fmt.Sprintf("irq_%s", cpuTarget),
					Unit:        "IRQs/s",
					ChartType:   "line",
					Tags:        map[string]string{"cpu": cpuTarget},
					Data:        cpuData[0],
					LineNumbers: globalLineNumbers,
				})
			}

			// 3. IRQ device series
			for _, irqID := range sortedIrqIDs {
				meta := globalMeta[irqID]
				irqTarget := "irq_" + irqID
				irqTargetIdx := globalReducer.GetOrCreateTarget(irqTarget)
				irqData, irqLines := globalReducer.ExtractTargetSeries(irqTargetIdx, globalTimestamps)

				// 检查是否有活跃中断
				hasActivity := false
				for _, v := range irqData[0] {
					if v > 0.001 {
						hasActivity = true
						break
					}
				}
				if !hasActivity {
					continue
				}

				series = append(series, model.ChartSeries{
					Name:        fmt.Sprintf("[%s] %s", irqID, meta.devName),
					Group:       meta.group,
					Target:      meta.devName,
					Metric:      fmt.Sprintf("irq_%s", irqID),
					Unit:        "IRQs/s",
					ChartType:   "line",
					Tags:        map[string]string{"irq": irqID, "device": meta.devName},
					Data:        irqData[0],
					LineNumbers: irqLines,
				})
			}

			activeGroups := make(map[string]bool)
			for _, s := range series {
				activeGroups[s.Group] = true
			}
			var finalGroups []model.ChartGroupMeta
			for _, g := range defaultInterruptsGroups {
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
				Title:       "Linux /proc/interrupts 中断性能时序分析",
				Description: "Go 原生流式中断解析引擎，自动计算每秒中断速率(IRQs/s)与核间负载，多维聚合呈现",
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

	const chunkSize = 16 * 1024 * 1024
	numWorkers := runtime.NumCPU()
	if numWorkers < 1 {
		numWorkers = 1
	}
	if numWorkers > 16 {
		numWorkers = 16
	}

	plans, pErr := planInterruptsChunks(ctx, filePath, fileSize, chunkSize, numWorkers, baseDate)
	if pErr != nil {
		return nil, pErr
	}
	if len(plans) == 0 {
		plans = []interruptsChunkPlan{{
			Index:         0,
			StartOffset:   0,
			EndOffset:     fileSize,
			StartLine:     1,
			InheritedDate: baseDate,
			LastHour:      -1,
			InheritedIDs:  probeCPUIDs,
		}}
	}
	if len(plans[0].InheritedIDs) == 0 && len(probeCPUIDs) > 0 {
		plans[0].InheritedIDs = probeCPUIDs
	}

	chunkResults := make([]*interruptsChunkData, len(plans))
	var wg sync.WaitGroup
	taskCh := make(chan interruptsChunkPlan, len(plans))
	for _, pl := range plans {
		taskCh <- pl
	}
	close(taskCh)

	workerCount := len(plans)
	if workerCount > 16 {
		workerCount = 16
	}
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				cData, cErr := parseInterruptsChunkRange(ctx, filePath, task.StartOffset, task.EndOffset, task.StartLine, task.InheritedDate, task.InheritedIDs)
				if cErr != nil {
					cData = &interruptsChunkData{err: cErr}
				}
				chunkResults[task.Index] = cData
			}
		}()
	}
	wg.Wait()

	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var firstErr error
	for _, c := range chunkResults {
		if c != nil && c.err != nil {
			firstErr = c.err
			break
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}

	var allSnapshots []interruptsSnapshot
	lastSeenTS := ""
	calibrator := NewGlobalTimeCalibrator(baseDate)
	is12HourGlobal := false

	for _, c := range chunkResults {
		if c == nil {
			continue
		}
		if c.is12Hour {
			is12HourGlobal = true
		}
		for _, snap := range c.snapshots {
			calibratedTS := calibrator.Calibrate(snap.timestamp)
			if calibratedTS == lastSeenTS {
				continue
			}
			lastSeenTS = calibratedTS
			snap.timestamp = calibratedTS
			allSnapshots = append(allSnapshots, snap)
		}
	}

	if len(allSnapshots) == 0 {
		return &model.ChartDataResponse{
			Title:       "Linux /proc/interrupts 中断性能时序分析",
			Description: "未在日志文件中提取到有效的周期性中断采样数据",
			XAxis:       model.ChartXAxis{Label: "采样时间", Type: "time", Data: []string{}},
			Groups:      defaultInterruptsGroups,
			Series:      []model.ChartSeries{},
			TotalPoints: 0,
		}, nil
	}

	// 收集所有出现的 CPU ID
	cpuIDSet := make(map[int]bool)
	for _, snap := range allSnapshots {
		for _, id := range snap.cpuIDs {
			cpuIDSet[id] = true
		}
		for id := range snap.cpuTotals {
			cpuIDSet[id] = true
		}
	}
	var sortedCPUIDs []int
	for id := range cpuIDSet {
		sortedCPUIDs = append(sortedCPUIDs, id)
	}
	sort.Ints(sortedCPUIDs)
	if len(sortedCPUIDs) == 0 {
		sortedCPUIDs = []int{0}
	}

	// 收集所有出现过的 IRQ ID 及元数据
	irqMetaMap := make(map[string]*irqLineParsed)
	var globalIrqOrder []string
	irqSeen := make(map[string]bool)

	for _, snap := range allSnapshots {
		for _, irqID := range snap.itemOrder {
			if !irqSeen[irqID] {
				irqSeen[irqID] = true
				globalIrqOrder = append(globalIrqOrder, irqID)
				irqMetaMap[irqID] = snap.items[irqID]
			}
		}
	}

	numPoints := len(allSnapshots)
	var finalTimestamps []string
	var finalTimeLineNumbers []int

	// 准备时序存储容器
	irqSeriesData := make(map[string][]float64, len(globalIrqOrder))
	irqLineNumbers := make(map[string][]int, len(globalIrqOrder))
	for _, id := range globalIrqOrder {
		irqSeriesData[id] = make([]float64, 0, numPoints)
		irqLineNumbers[id] = make([]int, 0, numPoints)
	}

	cpuDistData := make(map[string][]float64, len(sortedCPUIDs)+1)
	cpuDistData["total"] = make([]float64, 0, numPoints)
	for _, cID := range sortedCPUIDs {
		cpuDistData[fmt.Sprintf("cpu%d", cID)] = make([]float64, 0, numPoints)
	}

	isRateMode := (numPoints >= 2)

	if isRateMode {
		var lastAcceptedSnap *interruptsSnapshot
		for i := 0; i < numPoints; i++ {
			currSnap := allSnapshots[i]
			if lastAcceptedSnap == nil {
				lastAcceptedSnap = &currSnap
				continue
			}

			tPrev, err1 := time.Parse("2006-01-02 15:04:05", lastAcceptedSnap.timestamp)
			tCurr, err2 := time.Parse("2006-01-02 15:04:05", currSnap.timestamp)
			interval := 0.0
			if err1 == nil && err2 == nil {
				sec := tCurr.Sub(tPrev).Seconds()
				if sec > 0.0001 {
					interval = sec
				}
			}
			if interval <= 0 {
				// 针对倒退或重复时间戳：忽略此异常点，且绝不推进基线，保持上一个合法递增点为基准
				continue
			}

			prevSnap := *lastAcceptedSnap
			lastAcceptedSnap = &currSnap

			// 时间窗口过滤在做差分后应用，保留前置采样作为速率计算基线
			inWindow := true
			if startTimeWindow != "" && currSnap.timestamp < startTimeWindow {
				inWindow = false
			}
			if endTimeWindow != "" && currSnap.timestamp > endTimeWindow {
				inWindow = false
			}
			if !inWindow {
				continue
			}

			// 建立上一时刻与当前时刻各 IRQ 在各 CPU 上的计数值索引
			deltaIRQPerCPU := make(map[string]map[int]float64, len(globalIrqOrder))
			deltaIRQ := make(map[string]float64, len(globalIrqOrder))

			for _, irqID := range globalIrqOrder {
				deltaIRQPerCPU[irqID] = make(map[int]float64, len(sortedCPUIDs))
				pItem, pOk := prevSnap.items[irqID]
				cItem, cOk := currSnap.items[irqID]
				if !pOk || !cOk {
					// 新增或消失的 IRQ，不设为 artificial zero，delta 为 0
					deltaIRQ[irqID] = 0
					for _, cID := range sortedCPUIDs {
						deltaIRQPerCPU[irqID][cID] = 0
					}
					continue
				}

				pCPUMap := make(map[int]float64, len(prevSnap.cpuIDs))
				for idx, cID := range prevSnap.cpuIDs {
					if idx < len(pItem.cpuCounts) {
						pCPUMap[cID] = pItem.cpuCounts[idx]
					}
				}
				cCPUMap := make(map[int]float64, len(currSnap.cpuIDs))
				for idx, cID := range currSnap.cpuIDs {
					if idx < len(cItem.cpuCounts) {
						cCPUMap[cID] = cItem.cpuCounts[idx]
					}
				}

				var sumDeltaThisIRQ float64
				for _, cID := range sortedCPUIDs {
					pCnt, pHas := pCPUMap[cID]
					cCnt, cHas := cCPUMap[cID]
					var d float64
					if pHas && cHas {
						d = cCnt - pCnt
						if d < 0 {
							// 计数器重置 (如 IRQ 驱动重载/设备复位)，增量取重置后的累计计数值
							d = cCnt
						}
					} else {
						// CPU 核心热插拔或动态上下线：
						// 仅在核心同时存在于前后两个快照时计算差分；单边缺失时不可差分，增量置为 0，杜绝虚假毛刺
						d = 0
					}
					deltaIRQPerCPU[irqID][cID] = d
					sumDeltaThisIRQ += d
				}
				deltaIRQ[irqID] = sumDeltaThisIRQ
			}

			// 计算各 CPU 核心速率与全系统 Grand Total 速率
			var deltaGrand float64
			for _, cID := range sortedCPUIDs {
				var dSum float64
				for _, irqID := range globalIrqOrder {
					dSum += deltaIRQPerCPU[irqID][cID]
				}
				deltaGrand += dSum
				cRate := math.Round((dSum/interval)*100) / 100
				cpuTarget := fmt.Sprintf("cpu%d", cID)
				cpuDistData[cpuTarget] = append(cpuDistData[cpuTarget], cRate)
			}

			grandRate := math.Round((deltaGrand/interval)*100) / 100
			cpuDistData["total"] = append(cpuDistData["total"], grandRate)

			// 记录各 IRQ 速率
			for _, irqID := range globalIrqOrder {
				rate := math.Round((deltaIRQ[irqID]/interval)*100) / 100
				irqSeriesData[irqID] = append(irqSeriesData[irqID], rate)
				l := currSnap.lineNumber
				if cItem, ok := currSnap.items[irqID]; ok && cItem.lineNumber > 0 {
					l = cItem.lineNumber
				}
				irqLineNumbers[irqID] = append(irqLineNumbers[irqID], l)
			}

			finalTimestamps = append(finalTimestamps, currSnap.timestamp)
			finalTimeLineNumbers = append(finalTimeLineNumbers, currSnap.lineNumber)
		}
	} else {
		// 单点原始展示
		snap := allSnapshots[0]
		inWindow := true
		if startTimeWindow != "" && snap.timestamp < startTimeWindow {
			inWindow = false
		}
		if endTimeWindow != "" && snap.timestamp > endTimeWindow {
			inWindow = false
		}
		if inWindow {
			finalTimestamps = append(finalTimestamps, snap.timestamp)
			finalTimeLineNumbers = append(finalTimeLineNumbers, snap.lineNumber)
			cpuDistData["total"] = append(cpuDistData["total"], snap.grandSum)
			for _, cID := range sortedCPUIDs {
				cpuTarget := fmt.Sprintf("cpu%d", cID)
				cpuDistData[cpuTarget] = append(cpuDistData[cpuTarget], snap.cpuTotals[cID])
			}
			for _, irqID := range globalIrqOrder {
				var cnt float64
				l := snap.lineNumber
				if item, ok := snap.items[irqID]; ok {
					cnt = item.totalCount
					if item.lineNumber > 0 {
						l = item.lineNumber
					}
				}
				irqSeriesData[irqID] = append(irqSeriesData[irqID], cnt)
				irqLineNumbers[irqID] = append(irqLineNumbers[irqID], l)
			}
		}
	}

	// 组装 Series
	var series []model.ChartSeries

	// 1. 各 CPU 核心及全系统负载分布 Series
	series = append(series, model.ChartSeries{
		Name:        "全系统总中断速率 (Total)",
		Group:       "各CPU核心中断负载分布",
		Target:      "total",
		Metric:      "irq_total_rate",
		Unit:        "IRQs/s",
		Color:       "#ef4444",
		ChartType:   "line",
		Tags:        map[string]string{"target": "total"},
		Data:        cpuDistData["total"],
		LineNumbers: finalTimeLineNumbers,
	})

	for _, cID := range sortedCPUIDs {
		cpuTarget := fmt.Sprintf("cpu%d", cID)
		series = append(series, model.ChartSeries{
			Name:        fmt.Sprintf("%s 中断负荷", cpuTarget),
			Group:       "各CPU核心中断负载分布",
			Target:      cpuTarget,
			Metric:      fmt.Sprintf("irq_%s", cpuTarget),
			Unit:        "IRQs/s",
			ChartType:   "line",
			Tags:        map[string]string{"cpu": cpuTarget},
			Data:        cpuDistData[cpuTarget],
			LineNumbers: finalTimeLineNumbers,
		})
	}

	// 2. 各 IRQ 设备/功能 Series（智能过滤全为 0 的静默冷中断以保持图表清爽）
	for _, irqID := range globalIrqOrder {
		meta := irqMetaMap[irqID]
		data := irqSeriesData[irqID]

		// 检查该中断序列是否全程为 0
		hasActivity := false
		for _, v := range data {
			if v > 0.001 {
				hasActivity = true
				break
			}
		}
		if !hasActivity {
			// 静默中断跳过
			continue
		}

		unit := "IRQs/s"
		if !isRateMode {
			unit = "IRQs"
		}

		seriesLines := irqLineNumbers[irqID]
		series = append(series, model.ChartSeries{
			Name:        meta.seriesName,
			Group:       meta.group,
			Target:      meta.devName,
			Metric:      meta.metricKey,
			Unit:        unit,
			ChartType:   "line",
			Tags:        map[string]string{"irq": irqID, "device": meta.devName},
			Data:        data,
			LineNumbers: seriesLines,
		})
	}

	// 保留活跃分组
	activeGroups := make(map[string]bool)
	for _, s := range series {
		activeGroups[s.Group] = true
	}

	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultInterruptsGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "Linux /proc/interrupts 中断性能与核间均衡分析",
		Description: "Go 原生流式高性能中断解析引擎，支持硬件外设(NVMe/网卡)、CPU核间IPI、系统时钟中断及各核负载分布(IRQs/s)多维度洞察",
		XAxis: model.ChartXAxis{
			Label:       "采样时间",
			Type:        "time",
			Data:        finalTimestamps,
			LineNumbers: finalTimeLineNumbers,
		},
		Groups:      finalGroups,
		Series:      series,
		TotalPoints: rawTotal,
		TimeFormat: func() string {
			if is12HourGlobal {
				return "12h"
			}
			return "24h"
		}(),
	}

	// ==========================================
	// 领域级异常突变与核间偏斜检测
	// ==========================================
	var allRawAnomalies []model.ChartAnomaly

	// 1. 中断风暴阈值检测 (单设备或总中断速率突增 > 50,000 IRQs/s)
	for _, s := range series {
		for idx, val := range s.Data {
			if idx >= len(finalTimestamps) {
				break
			}
			tStr := finalTimestamps[idx]
			lineNo := 0
			if idx < len(s.LineNumbers) {
				lineNo = s.LineNumbers[idx]
			}
			if (s.Target == "total" || s.Group == "硬件存储与网卡中断") && val >= 50000.0 {
				allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
					Time:       tStr,
					Index:      idx,
					Metric:     s.Name,
					Value:      val,
					Severity:   "CRITICAL",
					Reason:     fmt.Sprintf("%s 爆发中断风暴，瞬时速率高达 %.0f IRQs/s", s.Name, val),
					LineNumber: lineNo,
				})
			} else if (s.Target == "TLB 跨核射落刷新" || s.Metric == "irq_TLB") && val >= 20000.0 {
				allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
					Time:       tStr,
					Index:      idx,
					Metric:     s.Name,
					Value:      val,
					Severity:   "WARNING",
					Reason:     fmt.Sprintf("TLB shootdown 跨核刷新过高 (%.0f 次/s)，多进程内存竞争激烈", val),
					LineNumber: lineNo,
				})
			}
		}
	}

	// 2. 单核中断倾斜检测 (Imbalance Detection)
	// 在每一个采样时刻，如果某核心承担了全系统 80% 以上的中断且绝对速率 > 10,000 IRQs/s
	if isRateMode && len(sortedCPUIDs) >= 2 {
		for idx := 0; idx < len(finalTimestamps); idx++ {
			totalRate := cpuDistData["total"][idx]
			if totalRate < 10000.0 {
				continue
			}
			for _, cID := range sortedCPUIDs {
				targetName := fmt.Sprintf("cpu%d", cID)
				cRate := cpuDistData[targetName][idx]
				ratio := cRate / totalRate
				if ratio >= 0.80 {
					lineNo := 0
					if idx < len(finalTimeLineNumbers) {
						lineNo = finalTimeLineNumbers[idx]
					}
					allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
						Time:       finalTimestamps[idx],
						Index:      idx,
						Metric:     fmt.Sprintf("%s 中断负荷", targetName),
						Value:      cRate,
						Severity:   "CRITICAL",
						Reason:     fmt.Sprintf("CPU%d 存在严重中断亲和性倾斜，单核承担了全系统 %.1f%% 的中断 (%.0f IRQs/s)", cID, ratio*100, cRate),
						LineNumber: lineNo,
					})
				}
			}
		}
	}

	// 3. 通用突变检测
	groupSeriesMap := make(map[string][]model.ChartSeries)
	for _, s := range series {
		groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
	}
	for _, gMeta := range finalGroups {
		if gSeries, ok := groupSeriesMap[gMeta.Name]; ok && len(gSeries) > 0 {
			gAnomalies := DetectAnomalies(finalTimestamps, gSeries)
			allRawAnomalies = append(allRawAnomalies, gAnomalies...)
		}
	}
	resp.Anomalies = allRawAnomalies

	// 降采样
	resp = FinalizeChartResponse(resp, "interrupts", workerCount, maxPoints)

	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
