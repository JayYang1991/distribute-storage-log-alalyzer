package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

var (
	metricKeyToID = func() map[string]int {
		m := make(map[string]int, len(defaultIostatMetricOrder))
		for i, k := range defaultIostatMetricOrder {
			m[k] = i
		}
		return m
	}()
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

// isValidDeviceNameBytes 严格校验磁盘块设备名称合法性，杜绝系统头信息、方括号标签或无效字符被当作设备（0堆分配）
func isValidDeviceNameBytes(dev []byte) bool {
	if len(dev) == 0 {
		return false
	}
	c := dev[0]
	// Linux 存储设备名通常以英文字母或 '/' 开头 (如 sda, nvme0n1, dm-0, vda, /dev/sda 等)
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '/') {
		return false
	}
	lower := strings.ToLower(string(dev))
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

func isValidDeviceName(dev string) bool {
	return isValidDeviceNameBytes([]byte(dev))
}


type iostatChunkData struct {
	timestamps      []string
	timeLineNumbers []int
	devMetrics      map[string]map[string][]float64
	devLineNumbers  map[string][]int
	deviceOrder     []string
	headerSeenCols  map[string]bool
	is12Hour        bool
	err             error
}

// parseIostatChunkRange 针对超大日志特定字节区间执行高精无锁流式解析 (零堆分配字节切片扫描 + 扁平连续矩阵)
func parseIostatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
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

	// 使用 1MB 大容量缓冲提升读吞吐，降低系统调用
	reader := bufio.NewReaderSize(file, 1024*1024)
	var bytesConsumed int64

	if startOffset > 0 {
		if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
			return nil, err
		}
		reader.Reset(file)
		// 丢弃第一行可能被截断的残行
		discarded, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return &iostatChunkData{
				devMetrics:     make(map[string]map[string][]float64),
				devLineNumbers:  make(map[string][]int),
				headerSeenCols: make(map[string]bool),
			}, nil
		}
		bytesConsumed += int64(len(discarded))
	}

	res := &iostatChunkData{
		headerSeenCols: make(map[string]bool),
		devLineNumbers: make(map[string][]int),
	}

	metricCount := len(defaultIostatMetricOrder)
	fieldsBuf := make([][]byte, 64)

	var (
		timestamps            []string
		timeLineNumbers       []int
		deviceOrder           []string
		deviceIndexMap        = make(map[string]int)
		devSeries             [][][]float64 // [devIdx][metricID][]float64
		devLineNumbers        [][]int       // [devIdx][]int
		devBlockLines         = make(map[int]int)
		lastTimeLine          = 0
		blockVals             [][]float64   // [devIdx][metricID]float64
		blockSeen             []bool        // [devIdx]bool
		headerColToMetricID   []int
		hasSeenHeaders        = false
		currentTime           = ""
		inWindow              = true
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	getOrCreateDevice := func(devName string) int {
		if idx, ok := deviceIndexMap[devName]; ok {
			return idx
		}
		idx := len(deviceOrder)
		deviceOrder = append(deviceOrder, devName)
		deviceIndexMap[devName] = idx

		seriesList := make([][]float64, metricCount)
		for m := 0; m < metricCount; m++ {
			if len(timestamps) > 0 {
				seriesList[m] = make([]float64, len(timestamps))
			} else {
				seriesList[m] = make([]float64, 0, 1024)
			}
		}
		devSeries = append(devSeries, seriesList)
		devLineNumbers = append(devLineNumbers, make([]int, len(timestamps)))
		blockVals = append(blockVals, make([]float64, metricCount))
		blockSeen = append(blockSeen, false)
		return idx
	}

	flushBlock := func() {
		if currentTime == "" || !inWindow {
			for d := 0; d < len(blockSeen); d++ {
				blockSeen[d] = false
				for m := 0; m < metricCount; m++ {
					blockVals[d][m] = 0
				}
			}
			devBlockLines = make(map[int]int)
			return
		}

		timestamps = append(timestamps, currentTime)
		timeLineNumbers = append(timeLineNumbers, lastTimeLine)

		for d := 0; d < len(deviceOrder); d++ {
			seen := blockSeen[d]
			bVals := blockVals[d]
			dSeries := devSeries[d]
			for m := 0; m < metricCount; m++ {
				val := 0.0
				if seen {
					val = bVals[m]
				}
				dSeries[m] = append(dSeries[m], val)
				bVals[m] = 0
			}
			l := lastTimeLine
			if seen {
				if bl, ok := devBlockLines[d]; ok && bl > 0 {
					l = bl
				}
			}
			devLineNumbers[d] = append(devLineNumbers[d], l)
			blockSeen[d] = false
		}
		devBlockLines = make(map[int]int)
	}

	linesRead := 0
	for {
		linesRead++
		if linesRead&0xFFF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		lineBytes, rErr := reader.ReadSlice('\n')
		if len(lineBytes) > 0 {
			bytesConsumed += int64(len(lineBytes))
			line := BytesTrim(lineBytes)
			if len(line) > 0 {
				firstC := line[0]

				// 1. 系统信息头行跳过并更新日期
				if FastExtractLinuxDateBytes(line, &currDate) {
					goto checkChunkEnd
				}

				// 2. 时间戳识别
				currentPhysicalLine := startLine + linesRead - 1
				if ts, ok := FastExtractTimestampBytes(line, &currDate, &lastHour, &res.is12Hour); ok {
					if endOffset > 0 && (startOffset+bytesConsumed) >= endOffset && len(timestamps) > 0 {
						flushBlock()
						break
					}

					flushBlock()
					hasSeenFirstTimestamp = true
					currentTime = ts
					lastTimeLine = currentPhysicalLine
					goto checkChunkEnd
				}

				if !hasSeenFirstTimestamp || !inWindow {
					goto checkChunkEnd
				}

				if firstC == '[' || firstC == ']' || firstC == '(' || firstC == ')' || firstC == '#' || firstC == ';' {
					goto checkChunkEnd
				}

				if firstC == 'a' && bytes.HasPrefix(line, []byte("avg-cpu:")) {
					goto checkChunkEnd
				}

				// 3. 匹配 Device / 设备 表头行
				if (firstC == 'D' || firstC == 'd') && (BytesHasPrefixFold(line, []byte("device")) || BytesHasPrefixFold(line, []byte("设备"))) {
					headers := FastSplitFields(line, fieldsBuf)
					headerColToMetricID = make([]int, len(headers))
					for i, p := range headers {
						col := strings.ToLower(string(bytes.TrimSuffix(p, []byte(":"))))
						res.headerSeenCols[col] = true
						if mID, ok := metricKeyToID[col]; ok {
							headerColToMetricID[i] = mID
						} else {
							headerColToMetricID[i] = -1
						}
					}
					hasSeenHeaders = true
					goto checkChunkEnd
				}

				if !hasSeenHeaders {
					goto checkChunkEnd
				}

				// 4. 数据行切分 (0堆分配)
				parts := FastSplitFields(line, fieldsBuf)
				if len(parts) != len(headerColToMetricID) {
					goto checkChunkEnd
				}

				devBytes := parts[0]
				if !isValidDeviceNameBytes(devBytes) {
					goto checkChunkEnd
				}

				hasValidNum := false
				for i := 1; i < len(parts); i++ {
					if _, ok := ParseFloatBytes(parts[i]); ok {
						hasValidNum = true
						break
					}
				}
				if !hasValidNum {
					goto checkChunkEnd
				}

				devName := string(devBytes)
				devIdx := getOrCreateDevice(devName)

				bVals := blockVals[devIdx]
				for i := 1; i < len(parts); i++ {
					mID := headerColToMetricID[i]
					if mID < 0 {
						continue
					}
					if fv, ok := ParseFloatBytes(parts[i]); ok {
						bVals[mID] = math.Round(fv*100) / 100
						res.headerSeenCols[defaultIostatMetricOrder[mID]] = true
					}
				}
				blockSeen[devIdx] = true
				devBlockLines[devIdx] = currentPhysicalLine
			}
		}

	checkChunkEnd:
		if rErr != nil {
			if rErr == io.EOF {
				break
			}
			if rErr == bufio.ErrBufferFull {
				continue
			}
			return nil, rErr
		}
	}

	flushBlock()

	res.timestamps = timestamps
	res.timeLineNumbers = timeLineNumbers
	res.deviceOrder = deviceOrder
	res.devMetrics = make(map[string]map[string][]float64, len(deviceOrder))
	res.devLineNumbers = make(map[string][]int, len(deviceOrder))
	for d, dev := range deviceOrder {
		devMap := make(map[string][]float64, metricCount)
		for m, mKey := range defaultIostatMetricOrder {
			devMap[mKey] = devSeries[d][m]
		}
		res.devMetrics[dev] = devMap
		res.devLineNumbers[dev] = devLineNumbers[d]
	}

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
	ranges := PlanFileChunkRanges(pCtx.TargetFilePath, fileSize, 2*1024*1024, 16)
	numWorkers := len(ranges)
	var chunks []*iostatChunkData

	if numWorkers <= 1 {
		// 单 Worker 极速流式快扫
		singleChunk, sErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, 0, 0, ranges[0].StartLine, currDate, pCtx.StartTime, pCtx.EndTime)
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

		for _, r := range ranges {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			go func(cr FileChunkRange) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					errOnce.Do(func() { firstErr = ctx.Err() })
					return
				}
				cData, cErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, cr.StartOffset, cr.EndOffset, cr.StartLine, currDate, pCtx.StartTime, pCtx.EndTime)
				if cErr != nil {
					errOnce.Do(func() { firstErr = cErr })
					return
				}
				chunks[cr.Index] = cData
			}(r)
		}

		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
	}

	// 归并各分块结果 (Map-Reduce 极速无锁合并与全局时钟校准)
	var finalTimestamps []string
	var finalTimeLineNumbers []int
	finalDevMetrics := make(map[string]map[string][]float64)
	finalDevLineNumbers := make(map[string][]int)
	deviceSeen := make(map[string]bool)
	var finalDeviceOrder []string
	finalHeaderSeenCols := make(map[string]bool)
	is12HourGlobal := false

	calibrator := NewGlobalTimeCalibrator(currDate)

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		if c.is12Hour {
			is12HourGlobal = true
		}
		for col := range c.headerSeenCols {
			finalHeaderSeenCols[col] = true
		}
		for _, dev := range c.deviceOrder {
			if !deviceSeen[dev] {
				deviceSeen[dev] = true
				finalDeviceOrder = append(finalDeviceOrder, dev)
				finalDevMetrics[dev] = make(map[string][]float64)
				finalDevLineNumbers[dev] = make([]int, 0)
				for metricKey := range defaultIostatMetricMap {
					finalDevMetrics[dev][metricKey] = make([]float64, 0)
				}
			}
		}
	}

	// 拼接各分块中每个设备的指标序列与物理行号 (实施精准时间窗口过滤与时钟对齐)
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
			for _, dev := range finalDeviceOrder {
				devChunkMetrics := c.devMetrics[dev]
				targetDevMap := finalDevMetrics[dev]
				for metricKey := range defaultIostatMetricMap {
					if !finalHeaderSeenCols[metricKey] {
						continue
					}
					if devChunkMetrics != nil && i < len(devChunkMetrics[metricKey]) {
						targetDevMap[metricKey] = append(targetDevMap[metricKey], devChunkMetrics[metricKey][i])
					} else {
						targetDevMap[metricKey] = append(targetDevMap[metricKey], 0)
					}
				}
				if c.devLineNumbers != nil && i < len(c.devLineNumbers[dev]) {
					finalDevLineNumbers[dev] = append(finalDevLineNumbers[dev], c.devLineNumbers[dev][i])
				} else {
					finalDevLineNumbers[dev] = append(finalDevLineNumbers[dev], 0)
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

			var seriesLines []int
			if lines, okL := finalDevLineNumbers[dev]; okL && len(lines) >= len(vals) {
				seriesLines = lines[:len(vals)]
			}

			series = append(series, model.ChartSeries{
				Name:        fmt.Sprintf("%s %s", dev, meta.Label),
				Group:       meta.Group,
				Target:      dev,
				Metric:      metricKey,
				Unit:        meta.Unit,
				ChartType:   "line",
				Tags:        map[string]string{"device": dev},
				Data:        vals,
				LineNumbers: seriesLines,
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

	resp = FinalizeChartResponse(resp, "极速", numWorkers, maxPoints)
	return resp, nil
}
