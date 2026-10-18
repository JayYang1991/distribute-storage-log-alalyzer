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
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// meminfoNativeParser 实现内置 Go 原生 /proc/meminfo 解析引擎
type meminfoNativeParser struct{}

func (p *meminfoNativeParser) ID() string {
	return "native:meminfo"
}

func (p *meminfoNativeParser) Name() string {
	return "Go 原生 meminfo 内存全景引擎 (内置)"
}

func (p *meminfoNativeParser) Description() string {
	return "内核级高性能流式解析 Linux /proc/meminfo 周期性指标，自动适配单行展开与多行格式，过滤杂乱日志行，按核心水位/脏页刷盘/Slab内核开销/进程匿名页/Swap/大页 6 核心维度聚合呈现"
}

func (p *meminfoNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:meminfo" {
		return true
	}
	if rule.ID == "chart_script_meminfo_default" && (rule.Interpreter == "" || rule.Interpreter == "native:meminfo") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "meminfo") || strings.Contains(fLower, "mem_info") ||
		strings.Contains(rNameLower, "meminfo") || strings.Contains(rNameLower, "mem_info") ||
		strings.Contains(rNameLower, "内存信息") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&meminfoNativeParser{})
}

// 6 大核心内存分组定义
var defaultMeminfoGroups = []model.ChartGroupMeta{
	{ID: "memory_core_watermark", Name: "物理内存核心水位", Unit: "MB", Description: "总物理内存 (MemTotal)、可用内存 (MemAvailable)、空闲内存 (MemFree)、实际已用内存与使用率"},
	{ID: "page_cache_dirty", Name: "页面缓存与脏页刷盘", Unit: "MB", Description: "页面文件缓存 (Cached)、块缓冲区 (Buffers)、待刷盘脏页 (Dirty)、正在回写 (Writeback) 与共享内存 (Shmem)"},
	{ID: "kernel_slab_overhead", Name: "内核与Slab内存开销", Unit: "MB", Description: "内核 Slab 缓存总量、可回收 Slab (SReclaimable)、不可回收 Slab (SUnreclaim) 与页表占用 (PageTables)"},
	{ID: "anon_process_memory", Name: "匿名页与进程内存", Unit: "MB", Description: "进程私有堆栈匿名页 (AnonPages)、文件映射 (Mapped) 与活跃/非活跃内存分布"},
	{ID: "swap_memory_metrics", Name: "Swap交换分区监控", Unit: "MB", Description: "Swap 交换分区总容量、已用空间、空闲空间与 Swap 缓存"},
	{ID: "huge_pages_metrics", Name: "大页与巨页内存", Unit: "MB", Description: "透明大页 (AnonHugePages)、巨页总数 (HugePages_Total) 与空闲巨页数 (HugePages_Free)"},
}

type meminfoMetricInfo struct {
	Group string
	Label string
	Unit  string
	Color string
}

var defaultMeminfoMetricOrder = []string{
	// 物理内存核心水位
	"mem_total_mb",
	"mem_avail_mb",
	"mem_used_mb",
	"mem_free_mb",
	"mem_util_pct",
	// 页面缓存与脏页刷盘
	"cached_mb",
	"buffers_mb",
	"dirty_mb",
	"writeback_mb",
	"shmem_mb",
	// 内核与Slab内存开销
	"slab_mb",
	"sreclaim_mb",
	"sunreclaim_mb",
	"kreclaim_mb",
	"pagetables_mb",
	"kernel_stack_mb",
	// 匿名页与进程内存
	"anon_mb",
	"mapped_mb",
	"active_anon_mb",
	"inactive_anon_mb",
	"active_file_mb",
	"inactive_file_mb",
	// Swap交换分区监控
	"swap_total_mb",
	"swap_used_mb",
	"swap_free_mb",
	"swap_cached_mb",
	// 大页与巨页内存
	"anon_huge_mb",
	"huge_total",
	"huge_free",
}

var (
	meminfoMetricKeyToID = func() map[string]int {
		m := make(map[string]int, len(defaultMeminfoMetricOrder))
		for i, k := range defaultMeminfoMetricOrder {
			m[k] = i
		}
		return m
	}()
	memTotalIdx   = meminfoMetricKeyToID["mem_total_mb"]
	memAvailIdx   = meminfoMetricKeyToID["mem_avail_mb"]
	memFreeIdx    = meminfoMetricKeyToID["mem_free_mb"]
	memUsedMBIdx  = meminfoMetricKeyToID["mem_used_mb"]
	memUtilPctIdx = meminfoMetricKeyToID["mem_util_pct"]
	swapTotalIdx  = meminfoMetricKeyToID["swap_total_mb"]
	swapFreeIdx   = meminfoMetricKeyToID["swap_free_mb"]
	swapUsedMBIdx = meminfoMetricKeyToID["swap_used_mb"]
)

var defaultMeminfoMetricMap = map[string]meminfoMetricInfo{
	"mem_total_mb": {"物理内存核心水位", "总物理内存 (MB)", "MB", "#64748b"},
	"mem_avail_mb": {"物理内存核心水位", "可用物理内存 (MB)", "MB", "#38bdf8"},
	"mem_used_mb":  {"物理内存核心水位", "实际已用内存 (MB)", "MB", "#f59e0b"},
	"mem_free_mb":  {"物理内存核心水位", "空闲物理内存 (MB)", "MB", "#34d399"},
	"mem_util_pct": {"物理内存核心水位", "物理内存使用率 (%)", "%", "#ec4899"},

	"cached_mb":    {"页面缓存与脏页刷盘", "文件页面缓存 (Cached, MB)", "MB", "#38bdf8"},
	"buffers_mb":   {"页面缓存与脏页刷盘", "块设备缓冲 (Buffers, MB)", "MB", "#06b6d4"},
	"dirty_mb":     {"页面缓存与脏页刷盘", "待刷盘脏页 (Dirty, MB)", "MB", "#ef4444"},
	"writeback_mb": {"页面缓存与脏页刷盘", "正在回写脏页 (Writeback, MB)", "MB", "#f97316"},
	"shmem_mb":     {"页面缓存与脏页刷盘", "共享内存/tmpfs (Shmem, MB)", "MB", "#a855f7"},

	"slab_mb":         {"内核与Slab内存开销", "Slab 缓存总量 (MB)", "MB", "#a855f7"},
	"sreclaim_mb":     {"内核与Slab内存开销", "可回收 Slab (SReclaimable, MB)", "MB", "#34d399"},
	"sunreclaim_mb":   {"内核与Slab内存开销", "不可回收 Slab (SUnreclaim, MB)", "MB", "#ef4444"},
	"kreclaim_mb":     {"内核与Slab内存开销", "内核可回收总计 (KReclaimable, MB)", "MB", "#06b6d4"},
	"pagetables_mb":   {"内核与Slab内存开销", "进程页表开销 (PageTables, MB)", "MB", "#f59e0b"},
	"kernel_stack_mb": {"内核与Slab内存开销", "内核栈开销 (KernelStack, MB)", "MB", "#ec4899"},
	"vmalloc_used_mb": {"内核与Slab内存开销", "Vmalloc 开销 (VmallocUsed, MB)", "MB", "#3b82f6"},

	"anon_mb":          {"匿名页与进程内存", "匿名页内存 (AnonPages, MB)", "MB", "#38bdf8"},
	"mapped_mb":        {"匿名页与进程内存", "映射文件内存 (Mapped, MB)", "MB", "#06b6d4"},
	"active_anon_mb":   {"匿名页与进程内存", "活跃匿名页 Active(anon) (MB)", "MB", "#f59e0b"},
	"inactive_anon_mb": {"匿名页与进程内存", "非活跃匿名页 Inactive(anon) (MB)", "MB", "#fb923c"},
	"active_file_mb":   {"匿名页与进程内存", "活跃文件页 Active(file) (MB)", "MB", "#34d399"},
	"inactive_file_mb": {"匿名页与进程内存", "非活跃文件页 Inactive(file) (MB)", "MB", "#a3e635"},

	"swap_total_mb":  {"Swap交换分区监控", "Swap 总容量 (MB)", "MB", "#64748b"},
	"swap_used_mb":   {"Swap交换分区监控", "Swap 已用容量 (MB)", "MB", "#ef4444"},
	"swap_free_mb":   {"Swap交换分区监控", "Swap 空闲容量 (MB)", "MB", "#34d399"},
	"swap_cached_mb": {"Swap交换分区监控", "Swap 换入缓存 (SwapCached, MB)", "MB", "#a855f7"},

	"anon_huge_mb": {"大页与巨页内存", "透明大页 (AnonHugePages, MB)", "MB", "#38bdf8"},
	"huge_total":   {"大页与巨页内存", "预留巨页总数 (HugePages_Total)", "pages", "#64748b"},
	"huge_free":    {"大页与巨页内存", "空闲巨页数 (HugePages_Free)", "pages", "#34d399"},
}

// 原始 /proc/meminfo key 到规范化 key 映射
var rawKeyToCanonical = map[string]string{
	"memtotal":        "mem_total_mb",
	"memfree":         "mem_free_mb",
	"memavailable":    "mem_avail_mb",
	"buffers":         "buffers_mb",
	"cached":          "cached_mb",
	"swapcached":      "swap_cached_mb",
	"swaptotal":       "swap_total_mb",
	"swapfree":        "swap_free_mb",
	"dirty":           "dirty_mb",
	"writeback":       "writeback_mb",
	"anonpages":       "anon_mb",
	"mapped":          "mapped_mb",
	"shmem":           "shmem_mb",
	"slab":            "slab_mb",
	"sreclaimable":    "sreclaim_mb",
	"sunreclaim":      "sunreclaim_mb",
	"kreclaimable":    "kreclaim_mb",
	"pagetables":      "pagetables_mb",
	"kernelstack":     "kernel_stack_mb",
	"vmallocused":     "vmalloc_used_mb",
	"active(anon)":    "active_anon_mb",
	"inactive(anon)":  "inactive_anon_mb",
	"active(file)":    "active_file_mb",
	"inactive(file)":  "inactive_file_mb",
	"anonhugepages":   "anon_huge_mb",
	"hugepages_total": "huge_total",
	"hugepages_free":  "huge_free",
}

var meminfoCompactDateRegex = regexp.MustCompile(`\b(20\d{2}|19\d{2})(\d{2})(\d{2})\b`)

func isNonMeminfoNoiseLine(lower string) bool {
	noiseKeywords := []string{
		"kernel:", "systemd", "cron", "[error]", "[warn]", "[info]", "[debug]",
		"[fatal]", "exception", "failed", "error:", "sshd", "audit", "pam_unix",
		"while true", "sleep ", "awk ", "xargs",
	}
	for _, kw := range noiseKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// parseMeminfoTimestampExtended 从前导字符串中提取标准格式日期时间 "YYYY-MM-DD HH:MM:SS"，支持 12/24 小时制、AM/PM 换算、日历有效性校验与跨午夜回绕
func parseMeminfoTimestampExtended(tsStr string, defaultDate string, currDate *string, lastHour *int, is12Hour *bool) string {
	tsStr = strings.TrimSpace(tsStr)
	if tsStr == "" {
		return ""
	}

	commitDateAndHour := func(t time.Time) string {
		formatted := t.Format("2006-01-02 15:04:05")
		if currDate != nil {
			*currDate = t.Format("2006-01-02")
		}
		if lastHour != nil {
			*lastHour = t.Hour()
		}
		return formatted
	}

	// 1. 紧凑纯数字时间戳: 14位 YYYYMMDDHHmmss 或 17位 YYYYMMDDHHmmssSSS 或 12位 YYYYMMDDHHmm
	if len(tsStr) == 14 {
		if t, err := time.Parse("20060102150405", tsStr); err == nil {
			if isValidDate(t.Year(), int(t.Month()), t.Day()) {
				return commitDateAndHour(t)
			}
			return ""
		}
	} else if len(tsStr) == 17 {
		// 17 位纯数字时间戳必须确保后 3 位也是纯数字
		if tsStr[14] >= '0' && tsStr[14] <= '9' && tsStr[15] >= '0' && tsStr[15] <= '9' && tsStr[16] >= '0' && tsStr[16] <= '9' {
			if t, err := time.Parse("20060102150405", tsStr[:14]); err == nil {
				if isValidDate(t.Year(), int(t.Month()), t.Day()) {
					return commitDateAndHour(t)
				}
				return ""
			}
		}
	} else if len(tsStr) == 12 {
		if t, err := time.Parse("200601021504", tsStr); err == nil {
			if isValidDate(t.Year(), int(t.Month()), t.Day()) {
				return commitDateAndHour(t)
			}
			return ""
		}
	}

	// 2. 纯 Unix epoch 毫秒 (13位) 或秒数 (10位)
	if n, err := strconv.ParseInt(tsStr, 10, 64); err == nil {
		if len(tsStr) == 13 && n >= 1000000000000 && n < 4000000000000 {
			t := time.UnixMilli(n)
			return commitDateAndHour(t)
		} else if len(tsStr) == 10 && n >= 1000000000 && n < 4000000000 {
			t := time.Unix(n, 0)
			return commitDateAndHour(t)
		}
	}

	// 3. 包含时间 hh:mm:ss 的标准/自然格式 (包含 AM/PM、中英文日期、跨午夜时钟校准与严格日历校验)
	tMatch := CommonTimeRegex1224.FindStringSubmatch(tsStr)
	if len(tMatch) < 4 {
		return ""
	}
	hh, err1 := strconv.Atoi(tMatch[1])
	mm, err2 := strconv.Atoi(tMatch[2])
	ss, err3 := strconv.Atoi(tMatch[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return ""
	}
	if mm < 0 || mm > 59 || ss < 0 || ss > 59 {
		return ""
	}

	ampm := strings.ToUpper(tMatch[4])
	hasAMPM := (ampm == "AM" || ampm == "PM")
	if hasAMPM {
		if hh < 1 || hh > 12 {
			return ""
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
			return ""
		}
	}

	timeStr := fmt.Sprintf("%02d:%02d:%02d", hh, mm, ss)

	candidateDate := ""
	if currDate != nil && *currDate != "" {
		candidateDate = *currDate
	}
	hasExplicitDate := false

	if m := CommonIsoDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mon, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
			hasExplicitDate = true
		} else {
			return ""
		}
	} else if m := meminfoCompactDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mon, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
			hasExplicitDate = true
		} else {
			return ""
		}
	} else if m := CommonCnDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if isValidDate(y, mon, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
			hasExplicitDate = true
		} else {
			return ""
		}
	} else if m := CommonEnDateRegex1.FindStringSubmatch(tsStr); len(m) >= 4 {
		mon := CommonMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 && isValidDate(y, mon, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
			hasExplicitDate = true
		} else {
			return ""
		}
	} else if m := CommonEnDateRegex2.FindStringSubmatch(tsStr); len(m) >= 4 {
		d, _ := strconv.Atoi(m[1])
		mon := CommonMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 && isValidDate(y, mon, d) {
			candidateDate = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
			hasExplicitDate = true
		} else {
			return ""
		}
	}

	if !hasExplicitDate && candidateDate == "" {
		if defaultDate != "" {
			candidateDate = defaultDate
		} else {
			candidateDate = time.Now().Format("2006-01-02")
		}
	}

	// 自动跨午夜检测：仅在无明确显式日期时推断午夜回绕
	if !hasExplicitDate && lastHour != nil && *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", candidateDate); err == nil {
			candidateDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}

	// 只有当时间戳与日期全量校验合法时，才持久化更新状态
	if is12Hour != nil && hasAMPM {
		*is12Hour = true
	}
	if currDate != nil && candidateDate != "" {
		*currDate = candidateDate
	}
	if lastHour != nil {
		*lastHour = hh
	}

	return fmt.Sprintf("%s %s", candidateDate, timeStr)
}

// parseMeminfoTimestamp 从前导字符串中提取标准格式日期时间 "YYYY-MM-DD HH:MM:SS" (保持向后兼容)
func parseMeminfoTimestamp(tsStr string, defaultDate string) string {
	cd := defaultDate
	lh := -1
	var is12 bool
	return parseMeminfoTimestampExtended(tsStr, defaultDate, &cd, &lh, &is12)
}

// tryParseMeminfoHeader 尝试解析表头 (如 "timestamp MemTotal MemFree ...", "20260602231825 MemTotal MemFree ...", "MemTotal MemFree ...")
func tryParseMeminfoHeader(line string) ([]string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return nil, false
	}
	first := -1
	hasTotal := false
	for i, f := range fields {
		key := strings.ToLower(strings.TrimSuffix(f, ":"))
		if key == "memtotal" || key == "mem_total_mb" {
			hasTotal = true
		}
		if _, ok := rawKeyToCanonical[key]; ok && first < 0 {
			first = i
		}
		if _, ok := defaultMeminfoMetricMap[key]; ok && first < 0 {
			first = i
		}
	}
	if !hasTotal || first < 0 {
		return nil, false
	}
	return fields[first:], true
}

type meminfoChunkData struct {
	timestamps     []string
	lineNumbers    []int
	systemMetrics  map[string][]float64
	headerSeenCols map[string]bool
	reducer        *BoundedTimeSeriesReducer
	err            error
}

func findInitialMeminfoHeader(filePath string) []string {
	file, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	lines := 0
	for scanner.Scan() && lines < 200 {
		lines++
		line := strings.TrimSpace(scanner.Text())
		if cols, ok := tryParseMeminfoHeader(line); ok {
			return cols
		}
	}
	return nil
}

type meminfoChunkPlan struct {
	Index         int
	StartOffset   int64
	EndOffset     int64
	StartLine     int
	InheritedCols []string
	InheritedDate string
	LastHour      int
	Is12Hour      bool
}

func planMeminfoChunks(
	ctx context.Context,
	filePath string,
	fileSize int64,
	chunkSize int64,
	maxWorkers int,
	initialCols []string,
	baseDate string,
) ([]meminfoChunkPlan, error) {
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
		return []meminfoChunkPlan{{
			Index:         0,
			StartOffset:   0,
			EndOffset:     fileSize,
			StartLine:     1,
			InheritedCols: initialCols,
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

	plans := []meminfoChunkPlan{{
		Index:         0,
		StartOffset:   0,
		StartLine:     1,
		InheritedCols: initialCols,
		InheritedDate: baseDate,
		LastHour:      -1,
	}}

	currMetricCols := initialCols
	currDate := baseDate
	lastHour := -1
	var is12Hour bool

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

		// 检查表头行
		if cols, ok := tryParseMeminfoHeader(lineStr); ok {
			currMetricCols = cols
			if plans[0].InheritedCols == nil {
				plans[0].InheritedCols = currMetricCols
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 检查数据行特征并对齐切片边界
		if len(currMetricCols) > 0 {
			fields := strings.Fields(lineStr)
			if len(fields) >= len(currMetricCols) {
				tsPrefix := ""
				if len(fields) > len(currMetricCols) {
					tsPrefix = strings.Join(fields[:len(fields)-len(currMetricCols)], " ")
				}
				if tsPrefix != "" {
					ts := parseMeminfoTimestampExtended(tsPrefix, currDate, &currDate, &lastHour, &is12Hour)
					if ts != "" {
						if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
							plans[nextWorker-1].EndOffset = lineStartOffset
							plans = append(plans, meminfoChunkPlan{
								Index:         nextWorker,
								StartOffset:   lineStartOffset,
								StartLine:     lineStartLine,
								InheritedCols: currMetricCols,
								InheritedDate: currDate,
								LastHour:      lastHour,
								Is12Hour:      is12Hour,
							})
							nextWorker++
						}
					}
				}
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	if plans[0].InheritedCols == nil && currMetricCols != nil {
		plans[0].InheritedCols = currMetricCols
	}
	return plans, nil
}

func parseMeminfoChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	initialCols []string,
	lastHourInit int,
	is12HourInit bool,
	useReducer bool,
	startUnix, endUnix int64,
	numBuckets int,
	maxTargets int,
	maxMemoryBudget int64,
) (*meminfoChunkData, error) {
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
	is12Hour := is12HourInit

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

	res := &meminfoChunkData{
		headerSeenCols: make(map[string]bool),
		systemMetrics:  make(map[string][]float64),
	}

	var cReducer *BoundedTimeSeriesReducer
	var targetIdx int
	valsBuf := make([]float64, len(defaultMeminfoMetricOrder))
	if useReducer {
		cReducer = newReducerForContext(ctx, startUnix, endUnix, numBuckets, len(defaultMeminfoMetricOrder))
		if maxTargets > 0 {
			cReducer.SetMaxTargets(maxTargets)
		}
		if maxMemoryBudget > 0 {
			cReducer.SetMaxMemoryBudget(maxMemoryBudget)
		}
		targetIdx = cReducer.GetOrCreateTarget("system")
		if targetIdx < 0 {
			res.err = ErrResourceBudgetExceeded
			return res, ErrResourceBudgetExceeded
		}
		res.reducer = cReducer
	} else {
		for _, k := range defaultMeminfoMetricOrder {
			res.systemMetrics[k] = make([]float64, 0, 1024)
		}
	}

	fieldsBuf := make([][]byte, 64)
	valNums := make([]float64, 64)
	rowValues := make(map[string]float64, 64)

	var (
		mCount         = 0
		colIndexToKey  []string
		colToMetricIdx []int
		colIsMB        []bool
	)

	updateHeaderCols := func(cols []string) {
		mCount = len(cols)
		colIndexToKey = make([]string, mCount)
		colToMetricIdx = make([]int, mCount)
		colIsMB = make([]bool, mCount)
		for i, raw := range cols {
			clean := strings.ToLower(strings.TrimSuffix(raw, ":"))
			if canon, ok := rawKeyToCanonical[clean]; ok {
				colIndexToKey[i] = canon
			} else {
				colIndexToKey[i] = clean
			}
			if idx, ok := meminfoMetricKeyToID[colIndexToKey[i]]; ok {
				colToMetricIdx[i] = idx
			} else {
				colToMetricIdx[i] = -1
			}
			colIsMB[i] = strings.HasSuffix(colIndexToKey[i], "_mb")
		}
	}

	if len(initialCols) > 0 {
		updateHeaderCols(initialCols)
	}

	seenMetrics := make([]bool, len(defaultMeminfoMetricOrder))
	seenDerivedMem, seenDerivedSwap := false, false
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

		c0 := trimmed[0]
		if !(c0 >= '0' && c0 <= '9') {
			lineTrim := string(trimmed)
			lower := strings.ToLower(lineTrim)

			// 1. 尝试识别并更新表头定义 (支持日志中有周期性 header 打印与列顺序变更)
			if cols, ok := tryParseMeminfoHeader(lineTrim); ok {
				updateHeaderCols(cols)
				if rErr == io.EOF {
					break
				}
				continue
			}

			// 2. 检查噪音过滤
			if isNonMeminfoNoiseLine(lower) {
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 3. 尝试解析单行平铺数据行
		if mCount > 0 {
			fields := FastSplitFields(trimmed, fieldsBuf)
			fieldsBuf = fields
			if len(fields) >= mCount {
				startIdx := len(fields) - mCount
				valid := true
				if len(valNums) < mCount {
					valNums = make([]float64, mCount)
				}
				for i := 0; i < mCount; i++ {
					v, ok := ParseFloatBytes(fields[startIdx+i])
					if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
						valid = false
						break
					}
					valNums[i] = v
				}

				if valid {
					finalTS := ""
					if startIdx == 2 && len(fields[0]) == 10 && len(fields[1]) == 8 && fields[0][4] == '-' && fields[1][2] == ':' {
						if _, second, valid := chartClock(trimmed, "meminfo"); valid {
							finalTS = string(fields[0]) + " " + string(fields[1])
							lastHour = second / 3600
						}
					} else if startIdx > 0 {
						tsPrefix := string(bytes.Join(fields[:startIdx], []byte(" ")))
						finalTS = parseMeminfoTimestampExtended(tsPrefix, currDate, &currDate, &lastHour, &is12Hour)
					}
					if finalTS != "" && len(finalTS) >= 10 {
						currDate = finalTS[:10]
					}

					if finalTS != "" {
						if !IsTimestampInWindow(finalTS, startTimeWindow, endTimeWindow) {
							if rErr == io.EOF {
								break
							}
							continue
						}
						currentPhysicalLine := startLine + linesRead - 1
						if useReducer {
							for m := range valsBuf {
								valsBuf[m] = 0
							}
							for i := 0; i < mCount; i++ {
								v := valNums[i]
								if colIsMB[i] {
									v = math.Round((v/1024.0)*100) / 100
								}
								mIdx := colToMetricIdx[i]
								if mIdx >= 0 {
									valsBuf[mIdx] = v
									if !seenMetrics[mIdx] {
										res.headerSeenCols[defaultMeminfoMetricOrder[mIdx]] = true
										seenMetrics[mIdx] = true
									}
								}
							}

							totalMB := valsBuf[memTotalIdx]
							availMB := valsBuf[memAvailIdx]
							freeMB := valsBuf[memFreeIdx]
							if totalMB > 0 {
								usedMB := 0.0
								if availMB > 0 {
									usedMB = totalMB - availMB
								} else if freeMB > 0 {
									usedMB = totalMB - freeMB
								}
								if usedMB < 0 {
									usedMB = 0
								}
								if usedMB > totalMB {
									usedMB = totalMB
								}
								valsBuf[memUsedMBIdx] = math.Round(usedMB*100) / 100
								pct := (usedMB / totalMB) * 100.0
								if pct < 0 {
									pct = 0
								} else if pct > 100 {
									pct = 100
								}
								valsBuf[memUtilPctIdx] = math.Round(pct*10) / 10
								if !seenDerivedMem {
									res.headerSeenCols["mem_used_mb"] = true
									res.headerSeenCols["mem_util_pct"] = true
									seenDerivedMem = true
								}
							}

							swapTotal := valsBuf[swapTotalIdx]
							swapFree := valsBuf[swapFreeIdx]
							if swapTotal > 0 {
								swapUsed := swapTotal - swapFree
								if swapUsed < 0 {
									swapUsed = 0
								}
								if swapUsed > swapTotal {
									swapUsed = swapTotal
								}
								valsBuf[swapUsedMBIdx] = math.Round(swapUsed*100) / 100
								if !seenDerivedSwap {
									res.headerSeenCols["swap_used_mb"] = true
									seenDerivedSwap = true
								}
							}

							u := fastParseTSUnix(finalTS, startUnix)
							if err := cReducer.AddSample(targetIdx, finalTS, u, currentPhysicalLine, valsBuf); err != nil {
								res.err = err
								return res, err
							}
							cReducer.IncTotalPoints(1)
						} else {
							res.timestamps = append(res.timestamps, finalTS)
							res.lineNumbers = append(res.lineNumbers, currentPhysicalLine)
							clear(rowValues)

							for i, key := range colIndexToKey {
								num := valNums[i]
								if strings.HasSuffix(key, "_mb") {
									rowValues[key] = math.Round((num/1024.0)*100) / 100
								} else {
									rowValues[key] = num
								}
								res.headerSeenCols[key] = true
							}

							var totalMB, availMB, freeMB float64
							hasTotal := false
							hasAvail := false
							hasFree := false
							if v, ok := rowValues["mem_total_mb"]; ok {
								totalMB = v
								hasTotal = true
							}
							if v, ok := rowValues["mem_avail_mb"]; ok {
								availMB = v
								hasAvail = true
							}
							if v, ok := rowValues["mem_free_mb"]; ok {
								freeMB = v
								hasFree = true
							}

							if hasTotal && totalMB > 0 {
								var usedMB float64
								if hasAvail {
									usedMB = totalMB - availMB
								} else if hasFree {
									usedMB = totalMB - freeMB
								}
								if usedMB < 0 {
									usedMB = 0
								}
								if usedMB > totalMB {
									usedMB = totalMB
								}
								rowValues["mem_used_mb"] = math.Round(usedMB*100) / 100
								pct := (usedMB / totalMB) * 100.0
								if pct < 0 {
									pct = 0
								} else if pct > 100 {
									pct = 100
								}
								rowValues["mem_util_pct"] = math.Round(pct*10) / 10
								res.headerSeenCols["mem_used_mb"] = true
								res.headerSeenCols["mem_util_pct"] = true
							}

							if swapTotal, ok := rowValues["swap_total_mb"]; ok && swapTotal > 0 {
								if swapFree, ok := rowValues["swap_free_mb"]; ok {
									swapUsed := swapTotal - swapFree
									if swapUsed < 0 {
										swapUsed = 0
									}
									if swapUsed > swapTotal {
										swapUsed = swapTotal
									}
									rowValues["swap_used_mb"] = math.Round(swapUsed*100) / 100
									res.headerSeenCols["swap_used_mb"] = true
								}
							}

							for _, k := range defaultMeminfoMetricOrder {
								if v, ok := rowValues[k]; ok {
									res.systemMetrics[k] = append(res.systemMetrics[k], v)
								} else {
									res.systemMetrics[k] = append(res.systemMetrics[k], 0)
								}
							}
						}
					}

					if rErr == io.EOF {
						break
					}
					continue
				}
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	return res, nil
}

func (p *meminfoNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	fileInfo, err := os.Stat(pCtx.TargetFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat meminfo log file: %w", err)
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

	initialCols := findInitialMeminfoHeader(filePath)
	useReducer := fileSize >= 32*1024*1024 || pCtx.ForceStreaming || pCtx.BucketCount > 0
	numBuckets := pCtx.BucketCount
	if numBuckets <= 0 {
		numBuckets = 1000
	}
	var startUnix, endUnix int64
	chunkSize := int64(16 * 1024 * 1024)
	if pCtx.ChunkSizeBytes > 0 {
		chunkSize = pCtx.ChunkSizeBytes
	} else if useReducer && chunkSize > 8*1024*1024 {
		chunkSize = 8 * 1024 * 1024
	}
	maxWorkers := runtime.NumCPU()
	if pCtx.MaxWorkers > 0 {
		maxWorkers = pCtx.MaxWorkers
	} else if maxWorkers > 32 {
		maxWorkers = 32
	}

	var plans []meminfoChunkPlan
	if useReducer {
		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				return false
			}
			if trimmed[0] >= '0' && trimmed[0] <= '9' {
				return true
			}
			if trimmed[0] == '[' || bytes.HasPrefix(trimmed, []byte("MemTotal:")) || bytes.HasPrefix(trimmed, []byte("memtotal:")) {
				return true
			}
			return false
		}
		chunkRanges := PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			states, su, eu, err := scanChartChunkStates(ctx, filePath, chunkRanges, "meminfo", baseDate)
			if err != nil {
				return nil, err
			}
			startUnix, endUnix = su, eu

			plans = make([]meminfoChunkPlan, len(chunkRanges))
			for i, cr := range chunkRanges {
				if len(states[i].header) == 0 {
					states[i].header = initialCols
				}
				plans[i] = meminfoChunkPlan{
					Index:         i,
					StartOffset:   cr.StartOffset,
					EndOffset:     cr.EndOffset,
					StartLine:     cr.StartLine,
					InheritedCols: states[i].header,
					InheritedDate: states[i].date,
					LastHour:      states[i].hour,
				}
			}
		}
	}
	if len(plans) == 0 {
		var pErr error
		plans, pErr = planMeminfoChunks(ctx, filePath, fileSize, chunkSize, maxWorkers, initialCols, baseDate)
		if pErr != nil {
			return nil, pErr
		}
	}
	numWorkers := len(plans)
	chunks := make([]*meminfoChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseMeminfoChunkRange(ctx, filePath, 0, fileSize, plans[0].StartLine, plans[0].InheritedDate, pCtx.StartTime, pCtx.EndTime, plans[0].InheritedCols, plans[0].LastHour, plans[0].Is12Hour, useReducer, startUnix, endUnix, numBuckets, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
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
			go func(plan meminfoChunkPlan) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[plan.Index] = &meminfoChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseMeminfoChunkRange(ctx, filePath, plan.StartOffset, plan.EndOffset, plan.StartLine, plan.InheritedDate, pCtx.StartTime, pCtx.EndTime, plan.InheritedCols, plan.LastHour, plan.Is12Hour, useReducer, startUnix, endUnix, numBuckets, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
				if err != nil {
					cData = &meminfoChunkData{err: err}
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

	if useReducer {
		mainReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, len(defaultMeminfoMetricOrder))
		if pCtx.MaxTargets > 0 {
			mainReducer.SetMaxTargets(pCtx.MaxTargets)
		}
		if pCtx.MaxMemoryBudget > 0 {
			mainReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
		}
		globalSeenCols := make(map[string]bool)
		for _, c := range chunks {
			if c != nil {
				for k := range c.headerSeenCols {
					globalSeenCols[k] = true
				}
				if c.reducer != nil {
					if err := mainReducer.Merge(c.reducer); err != nil {
						return nil, err
					}
				}
			}
		}
		if mainReducer.replay != nil {
			return nil, errReducerReplayComplete
		}
		finalTimestamps, finalLines := mainReducer.BuildReducedTimeline(maxPoints)
		if err := mainReducer.CompleteSelectedSamples(ctx, finalTimestamps, finalLines, func(replayCtx context.Context) error {
			_, replayErr := p.ParseStream(replayCtx, pCtx)
			return replayErr
		}); err != nil {
			return nil, err
		}
		targetIdx := mainReducer.GetOrCreateTarget("system")
		if targetIdx < 0 {
			return nil, ErrResourceBudgetExceeded
		}
		metrics, _ := mainReducer.ExtractTargetSeries(targetIdx, finalTimestamps)

		var series []model.ChartSeries
		for mIdx, metricKey := range defaultMeminfoMetricOrder {
			if !globalSeenCols[metricKey] {
				continue
			}
			meta, ok := defaultMeminfoMetricMap[metricKey]
			if !ok {
				continue
			}
			vals := metrics[mIdx]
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
				LineNumbers: finalLines,
			})
		}
		rawTotal := int(mainReducer.TotalPoints())
		resp := &model.ChartDataResponse{
			Title:       "Linux 系统内存物理分布与消耗分析 (/proc/meminfo)",
			Description: "内核级多核并行零拷贝流式解析器，支持可用内存、已用占比、缓存/缓冲区、Dirty 写回、Slab 与分页表多维秒级直出",
			TotalPoints: rawTotal,
			XAxis: model.ChartXAxis{
				Label:       "时间",
				Type:        "time",
				Data:        finalTimestamps,
				LineNumbers: finalLines,
			},
			Groups: defaultMeminfoGroups,
			Series: series,
		}
		resp = FinalizeChartResponse(resp, "native:meminfo", len(chunks), maxPoints)
		resp.Downsampled = true
		resp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, 保真分桶 %d桶, 极值降采样 %d点)", len(chunks), numBuckets, len(resp.XAxis.Data))
		return resp, nil
	}

	// 合并分块结果 (带全局跨午夜时钟校准)
	var finalTimestamps []string
	var finalLineNumbers []int
	finalHeaderSeenCols := make(map[string]bool)
	finalMetrics := make(map[string][]float64)
	for _, k := range defaultMeminfoMetricOrder {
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
			for _, k := range defaultMeminfoMetricOrder {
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

	for _, metricKey := range defaultMeminfoMetricOrder {
		meta, ok := defaultMeminfoMetricMap[metricKey]
		if !ok {
			continue
		}

		// 日志中没有的指标项不要展示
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
			Color:       meta.Color,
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
	for _, g := range defaultMeminfoGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "Linux /proc/meminfo 内存全景时序分析",
		Description: "Go 原生流式 meminfo 内存全景时序解析引擎，支持物理内存核心水位、页面缓存与脏页刷盘、Slab开销、匿名页、Swap及大页 6 核心维度呈现",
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

	// 1. 运行突变检测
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
	resp = FinalizeChartResponse(resp, "meminfo", len(chunks), maxPoints)

	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
