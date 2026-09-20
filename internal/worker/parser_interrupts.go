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

var irqMonthMap = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var (
	irqTimeRegex    = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})(?:\s*([AP]M))?`)
	irqIsoDateRegex = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	irqCnDateRegex  = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	irqEnDateRegex1 = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	irqEnDateRegex2 = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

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

	tMatch := irqTimeRegex.FindStringSubmatch(lineTrim)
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

	if m := irqIsoDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := irqCnDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := irqEnDateRegex1.FindStringSubmatch(lineTrim); len(m) == 4 {
		mo := irqMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mo > 0 && y > 0 && d > 0 {
			*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		}
	} else if m := irqEnDateRegex2.FindStringSubmatch(lineTrim); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo := irqMonthMap[strings.ToLower(m[2])]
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

// isInterruptsHeaderLine 判定是否为 CPU0 CPU1 ... CPUn 表头行
func isInterruptsHeaderLine(fields []string) (bool, int) {
	if len(fields) < 2 {
		return false, 0
	}
	cpuCount := 0
	for _, f := range fields {
		if strings.HasPrefix(strings.ToUpper(f), "CPU") {
			cpuCount++
		} else {
			break
		}
	}
	if cpuCount >= 1 {
		return true, cpuCount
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

// parseInterruptsDataLine 严格校验并解析一行中断数据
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
		if err != nil {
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
	if expectedCPUs > 0 && len(cpuCounts) < expectedCPUs {
		// 补齐 0 值
		pad := make([]float64, expectedCPUs-len(cpuCounts))
		cpuCounts = append(cpuCounts, pad...)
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
	cpuTotals  []float64 // 各核中断总量
	grandSum   float64   // 全系统中断总量
}

type interruptsChunkData struct {
	snapshots []interruptsSnapshot
	cpuCount  int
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
	startTimeWindow, endTimeWindow string,
) (*interruptsChunkData, error) {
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

	res := &interruptsChunkData{
		snapshots: make([]interruptsSnapshot, 0, 128),
		cpuCount:  0,
	}

	var (
		currentTime           = ""
		lastTimeLine          = 0
		currentItems          = make(map[string]*irqLineParsed)
		currentItemOrder      = make([]string, 0, 128)
		inWindow              = true
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	flushSnapshot := func() {
		if currentTime == "" || !inWindow || len(currentItems) == 0 {
			currentItems = make(map[string]*irqLineParsed)
			currentItemOrder = make([]string, 0, 128)
			return
		}

		cpuTotals := make([]float64, res.cpuCount)
		var grandSum float64

		for _, item := range currentItems {
			for cIdx, cnt := range item.cpuCounts {
				if cIdx < len(cpuTotals) {
					cpuTotals[cIdx] += cnt
				}
			}
			grandSum += item.totalCount
		}

		res.snapshots = append(res.snapshots, interruptsSnapshot{
			timestamp:  currentTime,
			lineNumber: lastTimeLine,
			items:      currentItems,
			itemOrder:  currentItemOrder,
			cpuTotals:  cpuTotals,
			grandSum:   grandSum,
		})

		currentItems = make(map[string]*irqLineParsed)
		currentItemOrder = make([]string, 0, 128)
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

		// 1. 尝试提取时间戳
		currentPhysicalLine := startLine + linesRead - 1
		if tStr, ok := extractInterruptsTimestamp(line, &currDate, &lastHour, &res.is12Hour); ok {
			if !hasSeenFirstTimestamp {
				hasSeenFirstTimestamp = true
				currentTime = tStr
				lastTimeLine = currentPhysicalLine
			}

			if tStr != currentTime {
				flushSnapshot()
				currentTime = tStr
				lastTimeLine = currentPhysicalLine
			}
			continue
		}

		// 2. 表头行检测与 CPU 核心数感知
		fields := strings.Fields(line)
		if isHeader, cCount := isInterruptsHeaderLine(fields); isHeader {
			if cCount > res.cpuCount {
				res.cpuCount = cCount
			}
			continue
		}

		if !inWindow {
			continue
		}

		// 3. 数据行校验解析
		if parsed, ok := parseInterruptsDataLine(line, res.cpuCount); ok {
			parsed.lineNumber = currentPhysicalLine
			if len(parsed.cpuCounts) > res.cpuCount {
				res.cpuCount = len(parsed.cpuCounts)
			}
			if _, exists := currentItems[parsed.irqID]; !exists {
				currentItemOrder = append(currentItemOrder, parsed.irqID)
			}
			currentItems[parsed.irqID] = parsed
		}
	}

	flushSnapshot()
	return res, nil
}

func (p *interruptsNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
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
	baseDate := fileInfo.ModTime().Format("2006-01-02")
	startTimeWindow := pCtx.StartTime
	endTimeWindow := pCtx.EndTime

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1500
	}

	// 探测文件首部快速获知基准日期与 CPU 核心数
	detectedCPUCount := 0
	if probeFile, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(probeFile)
		linesChecked := 0
		var probeLastHour int = -1
		for scanner.Scan() && linesChecked < 80 {
			linesChecked++
			tLine := scanner.Text()
			if tStr, ok := extractInterruptsTimestamp(tLine, &baseDate, &probeLastHour, nil); ok && tStr != "" {
				// 已成功定位首部基准日期
			}
			fields := strings.Fields(tLine)
			if isH, cCount := isInterruptsHeaderLine(fields); isH && cCount > detectedCPUCount {
				detectedCPUCount = cCount
			}
		}
		probeFile.Close()
	}

	// 分块并发扫描
	const chunkSize = 16 * 1024 * 1024
	numWorkers := runtime.NumCPU()
	if numWorkers < 1 {
		numWorkers = 1
	}
	if numWorkers > 16 {
		numWorkers = 16
	}

	type chunkTask struct {
		idx   int
		start int64
		end   int64
	}

	var tasks []chunkTask
	if fileSize <= chunkSize {
		tasks = append(tasks, chunkTask{idx: 0, start: 0, end: fileSize})
	} else {
		idx := 0
		for offset := int64(0); offset < fileSize; offset += chunkSize {
			end := offset + chunkSize
			if end > fileSize {
				end = fileSize
			}
			tasks = append(tasks, chunkTask{idx: idx, start: offset, end: end})
			idx++
		}
	}

	offsets := make([]int64, len(tasks))
	for i, t := range tasks {
		offsets[i] = t.start
	}
	startLines := ComputeChunkStartLines(filePath, offsets)

	chunkResults := make([]*interruptsChunkData, len(tasks))
	var wg sync.WaitGroup
	taskCh := make(chan chunkTask, len(tasks))
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)

	workerCount := numWorkers
	if len(tasks) < workerCount {
		workerCount = len(tasks)
	}

	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				cData, cErr := parseInterruptsChunkRange(ctx, filePath, task.start, task.end, startLines[task.idx], baseDate, startTimeWindow, endTimeWindow)
				if cErr != nil {
					cData = &interruptsChunkData{err: cErr}
				}
				chunkResults[task.idx] = cData
			}
		}()
	}
	wg.Wait()

	// 聚合所有分块的快照 (带全局跨午夜时钟校准)
	var allSnapshots []interruptsSnapshot
	maxObservedCPUs := detectedCPUCount
	lastSeenTS := ""
	calibrator := NewGlobalTimeCalibrator(baseDate)
	is12HourGlobal := false

	for _, c := range chunkResults {
		if c == nil || c.err != nil {
			continue
		}
		if c.is12Hour {
			is12HourGlobal = true
		}
		if c.cpuCount > maxObservedCPUs {
			maxObservedCPUs = c.cpuCount
		}
		for _, snap := range c.snapshots {
			calibratedTS := calibrator.Calibrate(snap.timestamp)
			if pCtx.StartTime != "" && calibratedTS < pCtx.StartTime {
				continue
			}
			if pCtx.EndTime != "" && calibratedTS > pCtx.EndTime {
				continue
			}
			if calibratedTS == lastSeenTS {
				// 分块交界点去重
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

	// 统一对齐 CPU 核心数
	if maxObservedCPUs <= 0 {
		maxObservedCPUs = 1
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

	// ==========================================
	// 速率计算与增量推导 (Rate Calculation)
	// ==========================================
	// 如果快照只有 1 个点，则展示原始累计值
	// 如果快照有 >= 2 个点，则计算相邻时刻的时间差与增量，换算为每秒速率 IRQs/s
	numPoints := len(allSnapshots)
	var finalTimestamps []string
	var finalTimeLineNumbers []int
	var timeIntervals []float64

	isRateMode := (numPoints >= 2)

	irqLineNumbers := make(map[string][]int, len(globalIrqOrder))

	if isRateMode {
		finalTimestamps = make([]string, 0, numPoints-1)
		finalTimeLineNumbers = make([]int, 0, numPoints-1)
		timeIntervals = make([]float64, 0, numPoints-1)
		for _, id := range globalIrqOrder {
			irqLineNumbers[id] = make([]int, numPoints-1)
		}

		for i := 1; i < numPoints; i++ {
			outIdx := i - 1
			currSnap := allSnapshots[i]
			tPrev, err1 := time.Parse("2006-01-02 15:04:05", allSnapshots[i-1].timestamp)
			tCurr, err2 := time.Parse("2006-01-02 15:04:05", currSnap.timestamp)
			interval := 1.0
			if err1 == nil && err2 == nil {
				sec := tCurr.Sub(tPrev).Seconds()
				if sec > 0.001 && sec < 86400 {
					interval = sec
				}
			}
			finalTimestamps = append(finalTimestamps, currSnap.timestamp)
			finalTimeLineNumbers = append(finalTimeLineNumbers, currSnap.lineNumber)
			timeIntervals = append(timeIntervals, interval)

			for _, irqID := range globalIrqOrder {
				l := currSnap.lineNumber
				if cItem, ok := currSnap.items[irqID]; ok && cItem.lineNumber > 0 {
					l = cItem.lineNumber
				}
				irqLineNumbers[irqID][outIdx] = l
			}
		}
	} else {
		finalTimestamps = []string{allSnapshots[0].timestamp}
		finalTimeLineNumbers = []int{allSnapshots[0].lineNumber}
		timeIntervals = []float64{1.0}
		for _, irqID := range globalIrqOrder {
			l := allSnapshots[0].lineNumber
			if item, ok := allSnapshots[0].items[irqID]; ok && item.lineNumber > 0 {
				l = item.lineNumber
			}
			irqLineNumbers[irqID] = []int{l}
		}
	}

	// 1. 构建各设备/IRQ 维度的时序指标系列
	// 存储每个 IRQ 对应的数据点
	irqSeriesData := make(map[string][]float64, len(globalIrqOrder))
	for _, id := range globalIrqOrder {
		irqSeriesData[id] = make([]float64, len(finalTimestamps))
	}

	// 2. 构建各 CPU 核心总中断负载与全系统 Grand Total 速率
	cpuDistData := make(map[string][]float64, maxObservedCPUs+1)
	cpuDistData["total"] = make([]float64, len(finalTimestamps))
	for c := 0; c < maxObservedCPUs; c++ {
		cpuDistData[fmt.Sprintf("cpu%d", c)] = make([]float64, len(finalTimestamps))
	}

	if isRateMode {
		for i := 1; i < numPoints; i++ {
			outIdx := i - 1
			interval := timeIntervals[outIdx]
			prevSnap := allSnapshots[i-1]
			currSnap := allSnapshots[i]

			// 全系统 Grand Total 速率
			deltaGrand := currSnap.grandSum - prevSnap.grandSum
			if deltaGrand < 0 {
				deltaGrand = currSnap.grandSum // 系统可能发生计数器重置
			}
			rateGrand := math.Round((deltaGrand/interval)*100) / 100
			cpuDistData["total"][outIdx] = rateGrand

			// 各 CPU 核心总中断速率
			for c := 0; c < maxObservedCPUs; c++ {
				var prevCount, currCount float64
				if c < len(prevSnap.cpuTotals) {
					prevCount = prevSnap.cpuTotals[c]
				}
				if c < len(currSnap.cpuTotals) {
					currCount = currSnap.cpuTotals[c]
				}
				deltaC := currCount - prevCount
				if deltaC < 0 {
					deltaC = currCount
				}
				rateC := math.Round((deltaC/interval)*100) / 100
				cpuDistData[fmt.Sprintf("cpu%d", c)][outIdx] = rateC
			}

			// 各独立 IRQ 速率
			for _, irqID := range globalIrqOrder {
				var prevVal, currVal float64
				if pItem, ok := prevSnap.items[irqID]; ok {
					prevVal = pItem.totalCount
				}
				if cItem, ok := currSnap.items[irqID]; ok {
					currVal = cItem.totalCount
				}
				delta := currVal - prevVal
				if delta < 0 {
					delta = currVal
				}
				rate := math.Round((delta/interval)*100) / 100
				irqSeriesData[irqID][outIdx] = rate
			}
		}
	} else {
		// 单点原始展示
		snap := allSnapshots[0]
		cpuDistData["total"][0] = snap.grandSum
		for c := 0; c < maxObservedCPUs; c++ {
			if c < len(snap.cpuTotals) {
				cpuDistData[fmt.Sprintf("cpu%d", c)][0] = snap.cpuTotals[c]
			}
		}
		for _, irqID := range globalIrqOrder {
			if item, ok := snap.items[irqID]; ok {
				irqSeriesData[irqID][0] = item.totalCount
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
		ChartType:   "line",
		Tags:        map[string]string{"target": "total"},
		Data:        cpuDistData["total"],
		LineNumbers: finalTimeLineNumbers,
	})

	for c := 0; c < maxObservedCPUs; c++ {
		cpuTarget := fmt.Sprintf("cpu%d", c)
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
		TimeFormat:  func() string { if is12HourGlobal { return "12h" }; return "24h" }(),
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
	if isRateMode && maxObservedCPUs >= 2 {
		for idx := 0; idx < len(finalTimestamps); idx++ {
			totalRate := cpuDistData["total"][idx]
			if totalRate < 10000.0 {
				continue
			}
			for c := 0; c < maxObservedCPUs; c++ {
				cRate := cpuDistData[fmt.Sprintf("cpu%d", c)][idx]
				ratio := cRate / totalRate
				if ratio >= 0.80 {
					lineNo := 0
					if idx < len(finalTimeLineNumbers) {
						lineNo = finalTimeLineNumbers[idx]
					}
					allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
						Time:       finalTimestamps[idx],
						Index:      idx,
						Metric:     fmt.Sprintf("cpu%d 中断负荷", c),
						Value:      cRate,
						Severity:   "CRITICAL",
						Reason:     fmt.Sprintf("CPU%d 存在严重中断亲和性倾斜，单核承担了全系统 %.1f%% 的中断 (%.0f IRQs/s)", c, ratio*100, cRate),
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
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生 interrupts 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 interrupts 引擎 (多核并行 %d核并发, 高精原始 %d点)", numWorkers, rawTotal)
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
