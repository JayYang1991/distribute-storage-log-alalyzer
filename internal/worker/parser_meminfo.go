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

var defaultMeminfoMetricMap = map[string]meminfoMetricInfo{
	"mem_total_mb": {"物理内存核心水位", "总物理内存 (MB)", "MB"},
	"mem_avail_mb": {"物理内存核心水位", "可用物理内存 (MB)", "MB"},
	"mem_used_mb":  {"物理内存核心水位", "实际已用内存 (MB)", "MB"},
	"mem_free_mb":  {"物理内存核心水位", "空闲物理内存 (MB)", "MB"},
	"mem_util_pct": {"物理内存核心水位", "物理内存使用率 (%)", "%"},

	"cached_mb":    {"页面缓存与脏页刷盘", "文件页面缓存 (Cached, MB)", "MB"},
	"buffers_mb":   {"页面缓存与脏页刷盘", "块设备缓冲 (Buffers, MB)", "MB"},
	"dirty_mb":     {"页面缓存与脏页刷盘", "待刷盘脏页 (Dirty, MB)", "MB"},
	"writeback_mb": {"页面缓存与脏页刷盘", "正在回写脏页 (Writeback, MB)", "MB"},
	"shmem_mb":     {"页面缓存与脏页刷盘", "共享内存/tmpfs (Shmem, MB)", "MB"},

	"slab_mb":         {"内核与Slab内存开销", "Slab 缓存总量 (MB)", "MB"},
	"sreclaim_mb":     {"内核与Slab内存开销", "可回收 Slab (SReclaimable, MB)", "MB"},
	"sunreclaim_mb":   {"内核与Slab内存开销", "不可回收 Slab (SUnreclaim, MB)", "MB"},
	"kreclaim_mb":     {"内核与Slab内存开销", "内核可回收总计 (KReclaimable, MB)", "MB"},
	"pagetables_mb":   {"内核与Slab内存开销", "进程页表开销 (PageTables, MB)", "MB"},
	"kernel_stack_mb": {"内核与Slab内存开销", "内核栈开销 (KernelStack, MB)", "MB"},
	"vmalloc_used_mb": {"内核与Slab内存开销", "Vmalloc 开销 (VmallocUsed, MB)", "MB"},

	"anon_mb":          {"匿名页与进程内存", "匿名页内存 (AnonPages, MB)", "MB"},
	"mapped_mb":        {"匿名页与进程内存", "映射文件内存 (Mapped, MB)", "MB"},
	"active_anon_mb":   {"匿名页与进程内存", "活跃匿名页 Active(anon) (MB)", "MB"},
	"inactive_anon_mb": {"匿名页与进程内存", "非活跃匿名页 Inactive(anon) (MB)", "MB"},
	"active_file_mb":   {"匿名页与进程内存", "活跃文件页 Active(file) (MB)", "MB"},
	"inactive_file_mb": {"匿名页与进程内存", "非活跃文件页 Inactive(file) (MB)", "MB"},

	"swap_total_mb":  {"Swap交换分区监控", "Swap 总容量 (MB)", "MB"},
	"swap_used_mb":   {"Swap交换分区监控", "Swap 已用容量 (MB)", "MB"},
	"swap_free_mb":   {"Swap交换分区监控", "Swap 空闲容量 (MB)", "MB"},
	"swap_cached_mb": {"Swap交换分区监控", "Swap 换入缓存 (SwapCached, MB)", "MB"},

	"anon_huge_mb": {"大页与巨页内存", "透明大页 (AnonHugePages, MB)", "MB"},
	"huge_total":   {"大页与巨页内存", "预留巨页总数 (HugePages_Total)", "pages"},
	"huge_free":    {"大页与巨页内存", "空闲巨页数 (HugePages_Free)", "pages"},
}

// 原始 /proc/meminfo key 到规范化 key 映射
var rawKeyToCanonical = map[string]string{
	"memtotal":          "mem_total_mb",
	"memfree":           "mem_free_mb",
	"memavailable":      "mem_avail_mb",
	"buffers":           "buffers_mb",
	"cached":            "cached_mb",
	"swapcached":        "swap_cached_mb",
	"swaptotal":         "swap_total_mb",
	"swapfree":          "swap_free_mb",
	"dirty":             "dirty_mb",
	"writeback":         "writeback_mb",
	"anonpages":         "anon_mb",
	"mapped":            "mapped_mb",
	"shmem":             "shmem_mb",
	"slab":              "slab_mb",
	"sreclaimable":      "sreclaim_mb",
	"sunreclaim":        "sunreclaim_mb",
	"kreclaimable":      "kreclaim_mb",
	"pagetables":        "pagetables_mb",
	"kernelstack":       "kernel_stack_mb",
	"vmallocused":       "vmalloc_used_mb",
	"active(anon)":      "active_anon_mb",
	"inactive(anon)":    "inactive_anon_mb",
	"active(file)":      "active_file_mb",
	"inactive(file)":    "inactive_file_mb",
	"anonhugepages":     "anon_huge_mb",
	"hugepages_total":   "huge_total",
	"hugepages_free":    "huge_free",
}

var meminfoMonthMap = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var (
	meminfoTimeRegex        = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})`)
	meminfoIsoDateRegex     = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	meminfoCompactDateRegex = regexp.MustCompile(`\b(20\d{2}|19\d{2})(\d{2})(\d{2})\b`)
	meminfoCnDateRegex      = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	meminfoEnDateRegex1     = regexp.MustCompile(`(?i)(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\s+(\d{1,2})\b.*?(\d{4})`)
	meminfoEnDateRegex2     = regexp.MustCompile(`(?i)(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b.*?(\d{4})`)
)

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

// parseMeminfoTimestamp 从前导字符串中提取标准格式日期时间 "YYYY-MM-DD HH:MM:SS"
func parseMeminfoTimestamp(tsStr string, defaultDate string) string {
	tsStr = strings.TrimSpace(tsStr)
	if tsStr == "" {
		return ""
	}

	// 1. 紧凑纯数字时间戳: 14位 YYYYMMDDHHmmss 或 17位 YYYYMMDDHHmmssSSS 或 12位 YYYYMMDDHHmm
	if len(tsStr) == 14 {
		if t, err := time.Parse("20060102150405", tsStr); err == nil {
			return t.Format("2006-01-02 15:04:05")
		}
	} else if len(tsStr) == 17 {
		if t, err := time.Parse("20060102150405", tsStr[:14]); err == nil {
			return t.Format("2006-01-02 15:04:05")
		}
	} else if len(tsStr) == 12 {
		if t, err := time.Parse("200601021504", tsStr); err == nil {
			return t.Format("2006-01-02 15:04:00")
		}
	}

	// 2. 纯 Unix epoch 毫秒 (13位) 或秒数 (10位)
	if n, err := strconv.ParseInt(tsStr, 10, 64); err == nil {
		if len(tsStr) == 13 && n >= 1000000000000 && n < 4000000000000 {
			return time.UnixMilli(n).Format("2006-01-02 15:04:05")
		} else if len(tsStr) == 10 && n >= 1000000000 && n < 4000000000 {
			return time.Unix(n, 0).Format("2006-01-02 15:04:05")
		}
	}

	// 3. 包含时间 hh:mm:ss 的标准/自然格式
	tMatch := meminfoTimeRegex.FindStringSubmatch(tsStr)
	if len(tMatch) < 4 {
		return ""
	}
	hh, _ := strconv.Atoi(tMatch[1])
	mm, _ := strconv.Atoi(tMatch[2])
	ss, _ := strconv.Atoi(tMatch[3])
	timeStr := fmt.Sprintf("%02d:%02d:%02d", hh, mm, ss)

	var dateStr string
	if m := meminfoIsoDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
	} else if m := meminfoCompactDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mon >= 1 && mon <= 12 && d >= 1 && d <= 31 {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := meminfoCnDateRegex.FindStringSubmatch(tsStr); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
	} else if m := meminfoEnDateRegex1.FindStringSubmatch(tsStr); len(m) >= 4 {
		mon := meminfoMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	} else if m := meminfoEnDateRegex2.FindStringSubmatch(tsStr); len(m) >= 4 {
		d, _ := strconv.Atoi(m[1])
		mon := meminfoMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		if mon > 0 && y > 0 && d > 0 {
			dateStr = fmt.Sprintf("%04d-%02d-%02d", y, mon, d)
		}
	}

	if dateStr == "" {
		if defaultDate != "" {
			dateStr = defaultDate
		} else {
			dateStr = time.Now().Format("2006-01-02")
		}
	}
	return fmt.Sprintf("%s %s", dateStr, timeStr)
}

// tryParseMeminfoHeader 尝试解析表头 (如 "timestamp MemTotal MemFree ...", "20260602231825 MemTotal MemFree ...", "MemTotal MemFree ...")
func tryParseMeminfoHeader(line string) ([]string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 5 {
		return nil, false
	}

	memTotalIdx := -1
	for i, f := range fields {
		if strings.EqualFold(strings.TrimSuffix(f, ":"), "memtotal") {
			memTotalIdx = i
			break
		}
	}

	if memTotalIdx < 0 {
		return nil, false
	}

	// 从 MemTotal 及其之后的所有字段就是列名
	metricCols := fields[memTotalIdx:]
	return metricCols, true
}

type meminfoChunkData struct {
	timestamps     []string
	lineNumbers    []int
	systemMetrics  map[string][]float64
	headerSeenCols map[string]bool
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

func parseMeminfoChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	initialCols []string,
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

	res := &meminfoChunkData{
		timestamps:     make([]string, 0, 1024),
		systemMetrics:  make(map[string][]float64),
		headerSeenCols: make(map[string]bool),
	}
	for _, k := range defaultMeminfoMetricOrder {
		res.systemMetrics[k] = make([]float64, 0, 1024)
	}

	var (
		mCount        = 0
		colIndexToKey []string
	)

	updateHeaderCols := func(cols []string) {
		mCount = len(cols)
		colIndexToKey = make([]string, mCount)
		for i, raw := range cols {
			clean := strings.ToLower(strings.TrimSuffix(raw, ":"))
			if canon, ok := rawKeyToCanonical[clean]; ok {
				colIndexToKey[i] = canon
			} else {
				colIndexToKey[i] = clean
			}
		}
	}

	if len(initialCols) > 0 {
		updateHeaderCols(initialCols)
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

		lower := strings.ToLower(lineTrim)

		// 1. 尝试识别并更新表头定义 (支持日志中有周期性 header 打印)
		if cols, ok := tryParseMeminfoHeader(lineTrim); ok {
			updateHeaderCols(cols)
			if readErr == io.EOF {
				break
			}
			continue
		}

		// 2. 检查噪音过滤
		if isNonMeminfoNoiseLine(lower) {
			if readErr == io.EOF {
				break
			}
			continue
		}

		// 3. 尝试解析单行平铺数据行
		if mCount > 0 {
			fields := strings.Fields(lineTrim)
			if len(fields) >= mCount {
				var valFields []string
				var tsPrefix string
				if len(fields) > mCount {
					valFields = fields[len(fields)-mCount:]
					tsPrefix = strings.Join(fields[:len(fields)-mCount], " ")
				} else {
					valFields = fields
					tsPrefix = ""
				}

				valid := true
				valNums := make([]float64, mCount)
				for i, vf := range valFields {
					v, err := strconv.ParseFloat(vf, 64)
					if err != nil {
						valid = false
						break
					}
					valNums[i] = v
				}

				if valid {
					finalTS := ""
					if tsPrefix != "" {
						finalTS = parseMeminfoTimestamp(tsPrefix, currDate)
					}
					if finalTS != "" && len(finalTS) >= 10 {
						currDate = finalTS[:10]
					}

					if finalTS != "" {
						currentPhysicalLine := startLine + linesRead - 1
						res.timestamps = append(res.timestamps, finalTS)
						res.lineNumbers = append(res.lineNumbers, currentPhysicalLine)
						rowValues := make(map[string]float64)

							for i, key := range colIndexToKey {
								num := valNums[i]
								// 区分单位：以 MB 结尾的换算为 MB，pages 保持原值
								if strings.HasSuffix(key, "_mb") {
									rowValues[key] = math.Round((num/1024.0)*100) / 100
								} else {
									rowValues[key] = num
								}
								res.headerSeenCols[key] = true
							}

							// 衍生计算核心指标
							var totalMB, availMB, freeMB float64
							if v, ok := rowValues["mem_total_mb"]; ok {
								totalMB = v
							}
							if v, ok := rowValues["mem_avail_mb"]; ok {
								availMB = v
							}
							if v, ok := rowValues["mem_free_mb"]; ok {
								freeMB = v
							}

							if totalMB > 0 {
								if availMB > 0 {
									usedMB := totalMB - availMB
									if usedMB < 0 {
										usedMB = 0
									}
									rowValues["mem_used_mb"] = math.Round(usedMB*100) / 100
									rowValues["mem_util_pct"] = math.Round(((totalMB-availMB)/totalMB)*1000) / 10
								} else if freeMB > 0 {
									usedMB := totalMB - freeMB
									if usedMB < 0 {
										usedMB = 0
									}
									rowValues["mem_used_mb"] = math.Round(usedMB*100) / 100
									rowValues["mem_util_pct"] = math.Round(((totalMB-freeMB)/totalMB)*1000) / 10
								}
								res.headerSeenCols["mem_used_mb"] = true
								res.headerSeenCols["mem_util_pct"] = true
							}

							// Swap 衍生已用计算
							if swapTotal, ok := rowValues["swap_total_mb"]; ok && swapTotal > 0 {
								if swapFree, ok := rowValues["swap_free_mb"]; ok {
									swapUsed := swapTotal - swapFree
									if swapUsed < 0 {
										swapUsed = 0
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

					if readErr == io.EOF {
						break
					}
					continue
				}
			}
		}

		if readErr == io.EOF {
			break
		}
	}

	return res, nil
}

func (p *meminfoNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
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

	initialCols := findInitialMeminfoHeader(filePath)

	offsets := make([]int64, numWorkers)
	step := fileSize / int64(numWorkers)
	for w := 0; w < numWorkers; w++ {
		offsets[w] = int64(w) * step
	}
	startLines := ComputeChunkStartLines(filePath, offsets)

	chunks := make([]*meminfoChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseMeminfoChunkRange(ctx, filePath, 0, fileSize, startLines[0], baseDate, pCtx.StartTime, pCtx.EndTime, initialCols)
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
					chunks[wIdx] = &meminfoChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseMeminfoChunkRange(ctx, filePath, sOff, eOff, startLines[wIdx], baseDate, pCtx.StartTime, pCtx.EndTime, initialCols)
				if err != nil {
					cData = &meminfoChunkData{err: err}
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
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生 meminfo 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 meminfo 引擎 (多核并行 %d核并发, 高精原始 %d点)", numWorkers, rawTotal)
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
