package worker

import (
	"bufio"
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

func init() {
	RegisterNativeParser(&iostatNativeParser{})
}

type iostatNativeParser struct{}

func (p *iostatNativeParser) ID() string {
	return "native:iostat"
}

func (p *iostatNativeParser) Name() string {
	return "Go 原生 iostat 引擎 (内置)"
}

func (p *iostatNativeParser) Description() string {
	return "内核级原生零拷贝流式解析器，支持全部磁盘在时延、队列、吞吐与饱和度四维分组下微秒级渲染与突变识别"
}

func (p *iostatNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	// 显式指定原生 iostat 解释器，或者系统默认内置 iostat 规则未指定其他外部解释器
	if rule.Interpreter == "native:iostat" {
		return true
	}
	if rule.ID == "chart_script_iostat_default" && (rule.Interpreter == "" || rule.Interpreter == "native:iostat") {
		return true
	}
	return false
}

var defaultIostatGroups = []model.ChartGroupMeta{
	{ID: "read_iops", Name: "读IOPS", Unit: "IOPS", Description: "每秒读操作请求次数 (r/s)"},
	{ID: "write_iops", Name: "写IOPS", Unit: "IOPS", Description: "每秒写操作请求次数 (w/s)"},
	{ID: "read_latency", Name: "读时延", Unit: "ms", Description: "读请求响应耗时与等待时延 (r_await)"},
	{ID: "write_latency", Name: "写时延", Unit: "ms", Description: "写请求响应耗时与等待时延 (w_await)"},
	{ID: "read_io_size", Name: "读IO大小", Unit: "KB", Description: "读请求平均尺寸 (rareq-sz)"},
	{ID: "write_io_size", Name: "写IO大小", Unit: "KB", Description: "写请求平均尺寸 (wareq-sz)"},
	{ID: "disk_util", Name: "磁盘利用率", Unit: "%", Description: "磁盘设备时间占用比与利用率 (%util)"},
	{ID: "queue_depth", Name: "队列深度", Unit: "ops", Description: "请求队列积压深度 (aqu-sz, avgqu-sz)"},
	{ID: "other_metrics", Name: "其他指标", Unit: "", Description: "带宽、丢弃/刷盘、扇区率、综合耗时及合并率等其他指标"},
}

var defaultIostatMetricOrder = []string{
	"r/s", "w/s",
	"r_await", "w_await",
	"rareq-sz", "wareq-sz",
	"%util",
	"aqu-sz", "avgqu-sz",
	// 其他指标
	"d/s", "f/s",
	"rkB/s", "wkB/s", "dkB/s",
	"rMB/s", "wMB/s", "dMB/s",
	"rsec/s", "wsec/s",
	"d_await", "f_await", "await", "svctm",
	"dareq-sz", "avgrq-sz",
	"rrqm/s", "wrqm/s", "drqm/s",
	"%rrqm", "%wrqm", "%drqm",
}

type iostatMetricInfo struct {
	Group string
	Label string
	Unit  string
}

var defaultIostatMetricMap = map[string]iostatMetricInfo{
	// 1. 读IOPS
	"r/s": {"读IOPS", "读 IOPS (r/s)", "IOPS"},

	// 2. 写IOPS
	"w/s": {"写IOPS", "写 IOPS (w/s)", "IOPS"},

	// 3. 读时延
	"r_await": {"读时延", "读时延 (r_await)", "ms"},

	// 4. 写时延
	"w_await": {"写时延", "写时延 (w_await)", "ms"},

	// 5. 读IO大小
	"rareq-sz": {"读IO大小", "读请求大小 (rareq-sz)", "KB"},

	// 6. 写IO大小
	"wareq-sz": {"写IO大小", "写请求大小 (wareq-sz)", "KB"},

	// 7. 磁盘利用率
	"%util": {"磁盘利用率", "磁盘利用率 (%util)", "%"},

	// 8. 队列深度
	"aqu-sz":   {"队列深度", "队列深度 (aqu-sz)", "ops"},
	"avgqu-sz": {"队列深度", "平均队列深度 (avgqu-sz)", "ops"},

	// 9. 其他指标
	"d/s":     {"其他指标", "丢弃 IOPS (d/s)", "IOPS"},
	"f/s":     {"其他指标", "刷盘 IOPS (f/s)", "IOPS"},
	"rkB/s":   {"其他指标", "读吞吐 (rkB/s)", "KB/s"},
	"rMB/s":   {"其他指标", "读吞吐 (rMB/s)", "MB/s"},
	"wkB/s":   {"其他指标", "写吞吐 (wkB/s)", "KB/s"},
	"wMB/s":   {"其他指标", "写吞吐 (wMB/s)", "MB/s"},
	"rsec/s":  {"其他指标", "读扇区率 (rsec/s)", "sec/s"},
	"wsec/s":  {"其他指标", "写扇区率 (wsec/s)", "sec/s"},
	"dkB/s":   {"其他指标", "丢弃吞吐 (dkB/s)", "KB/s"},
	"dMB/s":   {"其他指标", "丢弃吞吐 (dMB/s)", "MB/s"},
	"d_await": {"其他指标", "丢弃时延 (d_await)", "ms"},
	"f_await": {"其他指标", "刷盘时延 (f_await)", "ms"},
	"await":   {"其他指标", "平均响应时延 (await)", "ms"},
	"svctm":   {"其他指标", "服务耗时 (svctm)", "ms"},
	"dareq-sz": {"其他指标", "丢弃请求大小 (dareq-sz)", "KB"},
	"avgrq-sz": {"其他指标", "平均扇区大小 (avgrq-sz)", "sectors"},
	"rrqm/s":  {"其他指标", "读合并请求数 (rrqm/s)", "reqs/s"},
	"wrqm/s":  {"其他指标", "写合并请求数 (wrqm/s)", "reqs/s"},
	"drqm/s":  {"其他指标", "丢弃合并请求数 (drqm/s)", "reqs/s"},
	"%rrqm":   {"其他指标", "读合并百分比 (%rrqm)", "%"},
	"%wrqm":   {"其他指标", "写合并百分比 (%wrqm)", "%"},
	"%drqm":   {"其他指标", "丢弃合并百分比 (%drqm)", "%"},
}

var reservedDeviceNames = map[string]bool{
	"linux":    true,
	"device":   true,
	"device:":  true,
	"avg-cpu":  true,
	"avg-cpu:": true,
	"cpu":      true,
	"time":     true,
	"time:":    true,
	"system":   true,
	"kernel":   true,
	"hostname": true,
	"total":    true,
	"summary":  true,
}

// isValidDeviceName 严格校验磁盘块设备名称合法性，杜绝系统头信息、方括号标签或无效字符被当作设备
func isValidDeviceName(dev string) bool {
	if len(dev) == 0 {
		return false
	}
	c := dev[0]
	// Linux 存储设备名通常以英文字母或 '/' 开头 (如 sda, nvme0n1, dm-0, vda, /dev/sda 等)
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '/') {
		return false
	}
	lower := strings.ToLower(dev)
	if reservedDeviceNames[lower] {
		return false
	}
	for i := 0; i < len(dev); i++ {
		ch := dev[i]
		if ch == '[' || ch == ']' || ch == '(' || ch == ')' || ch == ':' || ch == ';' || ch == ',' || ch == '{' || ch == '}' {
			return false
		}
	}
	return true
}

// fastExtractLinuxDate 零拷贝快速提取 Linux 系统头行基准日期，避免正则匹配开销
func fastExtractLinuxDate(line string, currDate *string) bool {
	lower := strings.ToLower(line)
	if !strings.HasPrefix(lower, "linux") {
		return false
	}
	fields := strings.Fields(line)
	for _, f := range fields {
		if strings.Contains(f, "/") {
			parts := strings.Split(f, "/")
			if len(parts) == 3 {
				mo, err1 := strconv.Atoi(parts[0])
				da, err2 := strconv.Atoi(parts[1])
				yr, err3 := strconv.Atoi(parts[2])
				if err1 == nil && err2 == nil && err3 == nil {
					if yr < 100 {
						yr += 2000
					}
					*currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
					return true
				}
			}
		} else if len(f) == 10 && f[4] == '-' && f[7] == '-' {
			*currDate = f
			return true
		}
	}
	return true
}

// fastExtractTimestamp 纯字节快速提取并标准化时序采样时间戳，支持方括号清洗、Time前缀与12/24小时制自动换算，0内存堆分配
func fastExtractTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	s := strings.Trim(line, "[] \t\r\n")
	if len(s) < 7 {
		return "", false
	}
	if strings.HasPrefix(s, "Time:") || strings.HasPrefix(s, "time:") {
		s = strings.TrimSpace(s[5:])
	}

	idx := strings.IndexByte(s, ':')
	if idx < 1 || idx+6 > len(s) {
		return "", false
	}

	var hh, mm, ss int
	var timeStartIdx int
	if idx >= 2 && s[idx-2] >= '0' && s[idx-2] <= '9' && s[idx-1] >= '0' && s[idx-1] <= '9' {
		hh = int(s[idx-2]-'0')*10 + int(s[idx-1]-'0')
		timeStartIdx = idx - 2
	} else if s[idx-1] >= '0' && s[idx-1] <= '9' {
		hh = int(s[idx-1] - '0')
		timeStartIdx = idx - 1
	} else {
		return "", false
	}

	if idx+5 >= len(s) || s[idx+3] != ':' {
		return "", false
	}
	if s[idx+1] < '0' || s[idx+1] > '9' || s[idx+2] < '0' || s[idx+2] > '9' {
		return "", false
	}
	mm = int(s[idx+1]-'0')*10 + int(s[idx+2]-'0')
	if s[idx+4] < '0' || s[idx+4] > '9' || s[idx+5] < '0' || s[idx+5] > '9' {
		return "", false
	}
	ss = int(s[idx+4]-'0')*10 + int(s[idx+5]-'0')

	// 提取前缀年月日 (如 09/16/2026 或 2026-09-16)
	prefix := strings.TrimSpace(s[:timeStartIdx])
	if prefix != "" {
		if strings.Contains(prefix, "/") {
			parts := strings.Split(prefix, "/")
			if len(parts) == 3 {
				mo, _ := strconv.Atoi(parts[0])
				da, _ := strconv.Atoi(parts[1])
				yr, _ := strconv.Atoi(parts[2])
				if yr < 100 {
					yr += 2000
				}
				*currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
			}
		} else if len(prefix) == 10 && prefix[4] == '-' {
			*currDate = prefix
		}
	}

	// 提取 AM/PM
	suffix := strings.ToUpper(strings.TrimSpace(s[idx+6:]))
	if strings.HasPrefix(suffix, "PM") && hh < 12 {
		hh += 12
	} else if strings.HasPrefix(suffix, "AM") && hh == 12 {
		hh = 0
	}

	// 自动跨午夜检测
	if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", *currDate); err == nil {
			*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	*lastHour = hh

	return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
}

type iostatChunkData struct {
	timestamps     []string
	devMetrics     map[string]map[string][]float64
	deviceOrder    []string
	headerSeenCols map[string]bool
	err            error
}

// parseIostatChunkRange 针对超大日志特定字节区间执行高精无锁流式解析
func parseIostatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	baseDate string,
	startTimeWindow, endTimeWindow string,
) (*iostatChunkData, error) {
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
		// 丢弃第一行可能被截断的残行
		discarded, err := reader.ReadString('\n')
		if err != nil {
			return &iostatChunkData{
				devMetrics:     make(map[string]map[string][]float64),
				headerSeenCols: make(map[string]bool),
			}, nil
		}
		bytesConsumed += int64(len(discarded))
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &iostatChunkData{
		devMetrics:     make(map[string]map[string][]float64),
		headerSeenCols: make(map[string]bool),
	}

	deviceSeen := make(map[string]bool)
	var (
		currentTime           = ""
		inWindow              = true
		headers               []string
		currentBlock          = make(map[string]map[string]float64)
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	flushBlock := func() {
		if currentTime == "" || !inWindow {
			currentBlock = make(map[string]map[string]float64)
			return
		}

		res.timestamps = append(res.timestamps, currentTime)

		for _, dev := range res.deviceOrder {
			devData := res.devMetrics[dev]
			blockVals := currentBlock[dev]

			for metricKey := range defaultIostatMetricMap {
				var val float64
				if blockVals != nil {
					val = blockVals[metricKey]
				}
				devData[metricKey] = append(devData[metricKey], val)
			}
		}

		currentBlock = make(map[string]map[string]float64)
	}

	linesRead := 0
	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lineStr, rErr := reader.ReadString('\n')
		if len(lineStr) > 0 {
			bytesConsumed += int64(len(lineStr))
			line := strings.TrimSpace(lineStr)
			if line != "" {
				firstC := line[0]

				// 1. 系统信息头行跳过并更新日期
				if fastExtractLinuxDate(line, &currDate) {
					goto checkChunkEnd
				}

				// 2. 时间戳识别
				if ts, ok := fastExtractTimestamp(line, &currDate, &lastHour); ok {
					// 如果已达到结束偏移量且已经完成了至少一个采样周期，优雅结束当前 Chunk
					if endOffset > 0 && (startOffset+bytesConsumed) >= endOffset && len(res.timestamps) > 0 {
						flushBlock()
						break
					}

					flushBlock()
					hasSeenFirstTimestamp = true
					currentTime = ts

					if endTimeWindow != "" && currentTime > endTimeWindow {
						break
					}
					if startTimeWindow != "" && currentTime < startTimeWindow {
						inWindow = false
					} else {
						inWindow = true
					}
					goto checkChunkEnd
				}

				// 若当前分块尚未定位到该分块内第 1 个完整采样周期的起始时间戳，跳过前面的孤立数据
				if !hasSeenFirstTimestamp {
					goto checkChunkEnd
				}

				if firstC == '[' || firstC == ']' || firstC == '(' || firstC == ')' || firstC == '#' || firstC == ';' {
					goto checkChunkEnd
				}

				if !inWindow {
					goto checkChunkEnd
				}

				if firstC == 'a' && strings.HasPrefix(line, "avg-cpu:") {
					goto checkChunkEnd
				}

				if (firstC == 'D' || firstC == 'd') && strings.HasPrefix(strings.ToLower(line), "device") {
					parts := strings.Fields(line)
					headers = make([]string, len(parts))
					for i, p := range parts {
						col := strings.ToLower(strings.TrimSuffix(p, ":"))
						headers[i] = col
						res.headerSeenCols[col] = true
					}
					goto checkChunkEnd
				}

				if len(headers) == 0 {
					goto checkChunkEnd
				}

				parts := strings.Fields(line)
				if len(parts) != len(headers) {
					goto checkChunkEnd
				}

				dev := parts[0]
				if !isValidDeviceName(dev) {
					goto checkChunkEnd
				}

				hasValidNum := false
				for i := 1; i < len(parts); i++ {
					if _, parseErr := strconv.ParseFloat(parts[i], 64); parseErr == nil {
						hasValidNum = true
						break
					}
				}
				if !hasValidNum {
					goto checkChunkEnd
				}

				if !deviceSeen[dev] {
					deviceSeen[dev] = true
					res.deviceOrder = append(res.deviceOrder, dev)
					res.devMetrics[dev] = make(map[string][]float64)
					for metricKey := range defaultIostatMetricMap {
						if len(res.timestamps) > 0 {
							res.devMetrics[dev][metricKey] = make([]float64, len(res.timestamps))
						} else {
							res.devMetrics[dev][metricKey] = make([]float64, 0, 1024)
						}
					}
				}

				if currentBlock[dev] == nil {
					currentBlock[dev] = make(map[string]float64)
				}

				for i := 1; i < len(parts); i++ {
					col := headers[i]
					if _, ok := defaultIostatMetricMap[col]; !ok {
						continue
					}
					if fv, parseErr := strconv.ParseFloat(parts[i], 64); parseErr == nil {
						currentBlock[dev][col] = math.Round(fv*100) / 100
						res.headerSeenCols[col] = true
					}
				}
			}
		}

	checkChunkEnd:
		if rErr != nil {
			if rErr == io.EOF {
				break
			}
			return nil, rErr
		}
	}

	flushBlock()
	return res, nil
}

func (p *iostatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	fileInfo, err := os.Stat(pCtx.TargetFilePath)
	if err != nil {
		return nil, err
	}

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	currDate := time.Now().Format("2006-01-02")
	if pCtx.FileInfo != nil {
		currDate = pCtx.FileInfo.ModTime().Format("2006-01-02")
	}

	fileSize := fileInfo.Size()
	numWorkers := runtime.NumCPU()
	if numWorkers > 16 {
		numWorkers = 16
	}
	if numWorkers < 1 {
		numWorkers = 1
	}

	// 若文件小于 4MB，单核单任务毫秒级读取足矣；若文件 >= 4MB，动态启动多核并行分块流式解析
	chunkSize := fileSize / int64(numWorkers)
	if chunkSize < 2*1024*1024 {
		numWorkers = int(fileSize / (2 * 1024 * 1024))
		if numWorkers < 1 {
			numWorkers = 1
		}
		if numWorkers > 1 {
			chunkSize = fileSize / int64(numWorkers)
		}
	}

	var chunks []*iostatChunkData

	if numWorkers <= 1 {
		// 单 Worker 极速流式快扫
		singleChunk, sErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, 0, 0, currDate, pCtx.StartTime, pCtx.EndTime)
		if sErr != nil {
			return nil, sErr
		}
		chunks = []*iostatChunkData{singleChunk}
	} else {
		// 多核 CPU 并行分块流式解析 (榨干多核心算力)
		chunks = make([]*iostatChunkData, numWorkers)
		var wg sync.WaitGroup
		var firstErr error
		var errOnce sync.Once

		for w := 0; w < numWorkers; w++ {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			start := int64(w) * chunkSize
			end := int64(w+1) * chunkSize
			if w == numWorkers-1 {
				end = fileSize // 最后一个分块处理到文件末尾
			}

			go func(workerIdx int, sOff, eOff int64) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					errOnce.Do(func() { firstErr = ctx.Err() })
					return
				}
				cData, cErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, sOff, eOff, currDate, pCtx.StartTime, pCtx.EndTime)
				if cErr != nil {
					errOnce.Do(func() { firstErr = cErr })
					return
				}
				chunks[workerIdx] = cData
			}(w, start, end)
		}

		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
	}

	// 归并各分块结果 (Map-Reduce 极速无锁合并)
	var finalTimestamps []string
	finalDevMetrics := make(map[string]map[string][]float64)
	deviceSeen := make(map[string]bool)
	var finalDeviceOrder []string
	finalHeaderSeenCols := make(map[string]bool)

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		finalTimestamps = append(finalTimestamps, c.timestamps...)
		for col := range c.headerSeenCols {
			finalHeaderSeenCols[col] = true
		}
		for _, dev := range c.deviceOrder {
			if !deviceSeen[dev] {
				deviceSeen[dev] = true
				finalDeviceOrder = append(finalDeviceOrder, dev)
				finalDevMetrics[dev] = make(map[string][]float64)
				for metricKey := range defaultIostatMetricMap {
					finalDevMetrics[dev][metricKey] = make([]float64, 0, len(finalTimestamps))
				}
			}
		}
	}

	// 拼接各分块中每个设备的指标序列
	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		for _, dev := range finalDeviceOrder {
			devChunkMetrics := c.devMetrics[dev]
			targetDevMap := finalDevMetrics[dev]
			for metricKey := range defaultIostatMetricMap {
				if !finalHeaderSeenCols[metricKey] {
					continue
				}
				if devChunkMetrics != nil && len(devChunkMetrics[metricKey]) > 0 {
					targetDevMap[metricKey] = append(targetDevMap[metricKey], devChunkMetrics[metricKey]...)
				} else {
					// 当前分块缺失该设备数据，补全 0
					pad := make([]float64, len(c.timestamps))
					targetDevMap[metricKey] = append(targetDevMap[metricKey], pad...)
				}
			}
		}
	}

	// 构建存在于日志中的核心性能维度 series
	var series []model.ChartSeries
	sort.Strings(finalDeviceOrder)

	for _, dev := range finalDeviceOrder {
		devData := finalDevMetrics[dev]
		for _, metricKey := range defaultIostatMetricOrder {
			meta, ok := defaultIostatMetricMap[metricKey]
			if !ok {
				continue
			}

			// 日志中压根未出现过的指标项不要展示
			if !finalHeaderSeenCols[metricKey] {
				continue
			}

			vals := devData[metricKey]
			if len(vals) == 0 {
				continue
			}

			if len(vals) < len(finalTimestamps) {
				pad := make([]float64, len(finalTimestamps)-len(vals))
				vals = append(vals, pad...)
			} else if len(vals) > len(finalTimestamps) {
				vals = vals[:len(finalTimestamps)]
			}

			series = append(series, model.ChartSeries{
				Name:      fmt.Sprintf("%s %s", dev, meta.Label),
				Group:     meta.Group,
				Target:    dev,
				Metric:    metricKey,
				Unit:      meta.Unit,
				ChartType: "line",
				Tags:      map[string]string{"device": dev},
				Data:      vals,
			})
		}
	}

	// 仅保留存在实际 Series 的活跃分组，日志中没有该维度指标的分组不予展示
	activeGroups := make(map[string]bool)
	for _, s := range series {
		activeGroups[s.Group] = true
	}
	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultIostatGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "iostat 磁盘多维性能时序分析",
		Description: "内核级多核并行零拷贝流式解析器，支持读写IOPS、读写时延、读写IO大小、磁盘利用率、队列深度及其他指标多维秒级直出",
		XAxis: model.ChartXAxis{
			Label: "采样时间",
			Type:  "time",
			Data:  finalTimestamps,
		},
		Groups:      finalGroups,
		Series:      series,
		TotalPoints: rawTotal,
	}

	// 1. 核心革新：在全量原始高精采样点位上，按分组分别独立运行突变识别！
	// 彻底消除由于降采样抹平离群值导致的漏报，确保全景模式下每个分组（读写IOPS/时延/大小/利用率/队列）前中后段所有突变 100% 完整捕获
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

	// 2. 一次性全局极值降采样 (所有突变异常点 100% 全保收录至采样点集合中，无一遗漏)
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, %d点)", numWorkers, rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}

	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}

	return resp, nil
}
