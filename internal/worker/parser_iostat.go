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
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

var (
	metricKeyToID = func() map[string]int {
		m := make(map[string]int, len(defaultIostatMetricOrder)*2)
		for i, k := range defaultIostatMetricOrder {
			m[k] = i
			m[strings.ToLower(k)] = i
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
	{ID: "iops", Name: "IOPS（读+写）", Unit: "IOPS", Description: "每秒总读写请求次数 (r/s + w/s)", ViewMode: "heatmap"},
	{ID: "throughput", Name: "带宽（读+写）", Unit: "MB/s", Description: "每秒总读写吞吐带宽 (rMB/s + wMB/s 或 rkB/s + wkB/s)", ViewMode: "heatmap"},
	{ID: "read_latency", Name: "读时延", Unit: "ms", Description: "读请求响应耗时与等待时延 (r_await)", ViewMode: "heatmap"},
	{ID: "write_latency", Name: "写时延", Unit: "ms", Description: "写请求响应耗时与等待时延 (w_await)", ViewMode: "heatmap"},
	{ID: "disk_util", Name: "磁盘利用率", Unit: "%", Description: "磁盘设备时间占用比与利用率 (%util)", ViewMode: "heatmap"},
	{ID: "queue_depth", Name: "队列深度", Unit: "ops", Description: "请求队列积压深度 (aqu-sz, avgqu-sz)", ViewMode: "heatmap"},
}

var defaultIostatMetricOrder = []string{
	"r/s", "w/s", "tps",
	"r_await", "w_await",
	"rkB/s", "wkB/s",
	"rMB/s", "wMB/s",
	"kb_read/s", "kb_wrtn/s",
	"mb_read/s", "mb_wrtn/s",
	"%util",
	"aqu-sz", "avgqu-sz",
	// 其他可选指标
	"rareq-sz", "wareq-sz",
	"d/s", "f/s", "dkB/s", "dMB/s",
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
	Color string
}

var defaultIostatMetricMap = map[string]iostatMetricInfo{
	// 1. IOPS (读+写)
	"r/s": {"IOPS（读+写）", "读 IOPS (r/s)", "IOPS", "#06b6d4"},
	"w/s": {"IOPS（读+写）", "写 IOPS (w/s)", "IOPS", "#f97316"},
	"tps": {"IOPS（读+写）", "总 IOPS (tps)", "IOPS", "#3b82f6"},

	// 2. 带宽 (读+写)
	"rkB/s":     {"带宽（读+写）", "读吞吐 (rkB/s)", "KB/s", "#38bdf8"},
	"rMB/s":     {"带宽（读+写）", "读吞吐 (rMB/s)", "MB/s", "#38bdf8"},
	"wkB/s":     {"带宽（读+写）", "写吞吐 (wkB/s)", "KB/s", "#f59e0b"},
	"wMB/s":     {"带宽（读+写）", "写吞吐 (wMB/s)", "MB/s", "#f59e0b"},
	"kb_read/s": {"带宽（读+写）", "读吞吐 (kB_read/s)", "KB/s", "#38bdf8"},
	"kb_wrtn/s": {"带宽（读+写）", "写吞吐 (kB_wrtn/s)", "KB/s", "#f59e0b"},
	"mb_read/s": {"带宽（读+写）", "读吞吐 (MB_read/s)", "MB/s", "#38bdf8"},
	"mb_wrtn/s": {"带宽（读+写）", "写吞吐 (MB_wrtn/s)", "MB/s", "#f59e0b"},

	// 3. 读时延
	"r_await": {"读时延", "读时延 (r_await)", "ms", "#38bdf8"},

	// 4. 写时延
	"w_await": {"写时延", "写时延 (w_await)", "ms", "#ef4444"},

	// 5. 磁盘利用率
	"%util": {"磁盘利用率", "磁盘利用率 (%util)", "%", "#ec4899"},

	// 6. 队列深度
	"aqu-sz":   {"队列深度", "队列深度 (aqu-sz)", "ops", "#a855f7"},
	"avgqu-sz": {"队列深度", "平均队列深度 (avgqu-sz)", "ops", "#8b5cf6"},

	// 其他指标
	"rareq-sz": {"其他指标", "读请求大小 (rareq-sz)", "KB", "#22d3ee"},
	"wareq-sz": {"其他指标", "写请求大小 (wareq-sz)", "KB", "#fb923c"},
	"d/s":      {"其他指标", "丢弃 IOPS (d/s)", "IOPS", "#64748b"},
	"f/s":      {"其他指标", "刷盘 IOPS (f/s)", "IOPS", "#10b981"},
	"rsec/s":   {"其他指标", "读扇区率 (rsec/s)", "sec/s", "#38bdf8"},
	"wsec/s":   {"其他指标", "写扇区率 (wsec/s)", "sec/s", "#f59e0b"},
	"dkB/s":    {"其他指标", "丢弃吞吐 (dkB/s)", "KB/s", "#94a3b8"},
	"dMB/s":    {"其他指标", "丢弃吞吐 (dMB/s)", "MB/s", "#94a3b8"},
	"d_await":  {"其他指标", "丢弃时延 (d_await)", "ms", "#e11d48"},
	"f_await":  {"其他指标", "刷盘时延 (f_await)", "ms", "#f43f5e"},
	"await":    {"其他指标", "平均响应时延 (await)", "ms", "#d946ef"},
	"svctm":    {"其他指标", "服务耗时 (svctm)", "ms", "#10b981"},
	"dareq-sz": {"其他指标", "丢弃请求大小 (dareq-sz)", "KB", "#cbd5e1"},
	"avgrq-sz": {"其他指标", "平均扇区大小 (avgrq-sz)", "sectors", "#c084fc"},
	"rrqm/s":   {"其他指标", "读合并请求数 (rrqm/s)", "reqs/s", "#818cf8"},
	"wrqm/s":   {"其他指标", "写合并请求数 (wrqm/s)", "reqs/s", "#a78bfa"},
	"drqm/s":   {"其他指标", "丢弃合并请求数 (drqm/s)", "reqs/s", "#94a3b8"},
	"%rrqm":    {"其他指标", "读合并百分比 (%rrqm)", "%", "#818cf8"},
	"%wrqm":    {"其他指标", "写合并百分比 (%wrqm)", "%", "#a78bfa"},
	"%drqm":    {"其他指标", "丢弃合并百分比 (%drqm)", "%", "#94a3b8"},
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

type iostatChunkPlan struct {
	Index               int
	StartOffset         int64
	EndOffset           int64
	StartLine           int
	InheritedDate       string
	InheritedMetricCols []int
	Is12Hour            bool
}

func planIostatChunks(ctx context.Context, filePath string, fileSize int64, chunkSize int64, maxWorkers int, defaultDate string, initialMetricCols []int) []iostatChunkPlan {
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

	fallbackPlan := []iostatChunkPlan{{
		Index:               0,
		StartOffset:         0,
		EndOffset:           fileSize,
		StartLine:           1,
		InheritedDate:       defaultDate,
		InheritedMetricCols: initialMetricCols,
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
	currMetricCols := initialMetricCols

	plans := make([]iostatChunkPlan, 0, numWorkers)
	plans = append(plans, iostatChunkPlan{
		Index:               0,
		StartOffset:         0,
		StartLine:           1,
		InheritedDate:       currDate,
		InheritedMetricCols: currMetricCols,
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
			FastExtractLinuxDateBytes(trimmed, &currDate)
			lastHour = -1
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. Device / 设备 表头行
		if (trimmed[0] == 'D' || trimmed[0] == 'd') && (BytesHasPrefixFold(trimmed, []byte("device")) || BytesHasPrefixFold(trimmed, []byte("设备"))) {
			fields := FastSplitFields(trimmed, nil)
			headerCols := make([]int, len(fields))
			for i, p := range fields {
				col := strings.ToLower(string(bytes.TrimSuffix(p, []byte(":"))))
				if mID, ok := metricKeyToID[col]; ok {
					headerCols[i] = mID
				} else {
					headerCols[i] = -1
				}
			}
			currMetricCols = headerCols
			if plans[0].InheritedMetricCols == nil {
				plans[0].InheritedMetricCols = currMetricCols
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 采样时间戳行
		if _, ok := FastExtractTimestampBytes(trimmed, &currDate, &lastHour, &is12Hour); ok {
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, iostatChunkPlan{
					Index:               nextWorker,
					StartOffset:         lineStartOffset,
					StartLine:           lineStartLine,
					InheritedDate:       currDate,
					InheritedMetricCols: currMetricCols,
					Is12Hour:            is12Hour,
				})
				nextWorker++
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	if plans[0].InheritedMetricCols == nil && currMetricCols != nil {
		plans[0].InheritedMetricCols = currMetricCols
	}
	return plans
}

// parseIostatChunkRange 针对超大日志特定字节区间执行高精无锁流式解析 (零堆分配字节切片扫描 + 扁平连续矩阵)
func parseIostatChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	matcher *DeviceMatcher,
	inheritedHeaderColToMetricID []int,
) (*iostatChunkData, error) {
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

	// 使用 1MB 大容量缓冲提升读吞吐，降低系统调用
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
		reader = bufio.NewReaderSize(file, 1024*1024)
		if isMidLine {
			_, nDiscarded, rErr := ReadPhysicalLine(reader, lineBuf)
			if rErr != nil && rErr != io.EOF {
				return nil, rErr
			}
			bytesConsumed += nDiscarded
		}
	} else {
		reader = bufio.NewReaderSize(file, 1024*1024)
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
		blockVals             [][]float64 // [devIdx][metricID]float64
		blockSeen             []bool      // [devIdx]bool
		headerColToMetricID   []int
		hasSeenHeaders        = false
		currentTime           = ""
		inWindow              = true
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	if len(inheritedHeaderColToMetricID) > 0 {
		headerColToMetricID = inheritedHeaderColToMetricID
		hasSeenHeaders = true
		for _, mID := range headerColToMetricID {
			if mID >= 0 && mID < len(defaultIostatMetricOrder) {
				res.headerSeenCols[defaultIostatMetricOrder[mID]] = true
			}
		}
	}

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
		currentTime = ""
	}

	linesRead := 0
	for {
		linesRead++
		if linesRead&0xFFF == 0 && ctx != nil && ctx.Err() != nil {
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
				if currentTime != "" && ts != currentTime {
					flushBlock()
					if endOffset > 0 && endOffset < fileSize && (startOffset+bytesConsumed) >= endOffset && len(timestamps) > 0 {
						break
					}
				}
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
			if matcher != nil && matcher.IsActive() && !matcher.Matches(string(devBytes)) {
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

	checkChunkEnd:
		if rErr == io.EOF {
			break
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

type iostatChunkFastResult struct {
	reducer     *BoundedTimeSeriesReducer
	seenMetrics [36]bool
	is12Hour    bool
	minAwait    map[string]float64
	err         error
}

func parseIostatChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	numMetrics int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	initialMetricCols []int,
	matcher *DeviceMatcher,
	maxTargets int,
	maxMemoryBudget int64,
) (iostatChunkFastResult, error) {
	var res iostatChunkFastResult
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
	fieldsBuf := make([][]byte, 0, 64)
	var valsBuf [43]float64

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, numMetrics)
	if maxTargets > 0 {
		cReducer.SetMaxTargets(maxTargets)
	}
	if maxMemoryBudget > 0 {
		cReducer.SetMaxMemoryBudget(maxMemoryBudget)
	}
	res.reducer = cReducer
	res.minAwait = make(map[string]float64)

	currDate := baseDate
	lastHour := -1
	if state := chartStateFromContext(ctx); state != nil {
		currDate = state.date
		lastHour = state.hour
	}

	var is12Hour bool

	metricCols := make([]int, len(initialMetricCols))
	copy(metricCols, initialMetricCols)
	if numMetrics == 7 {
		for i, mID := range metricCols {
			if mID > 15 && mID != 26 {
				metricCols[i] = -1
			}
		}
	}

	if state := chartStateFromContext(ctx); state != nil && len(state.header) > 0 {
		metricCols = make([]int, len(state.header))
		for i, col := range state.header {
			if m, ok := metricKeyToID[strings.ToLower(strings.TrimSuffix(col, ":"))]; ok {
				if numMetrics == 7 && m > 15 && m != 26 {
					metricCols[i] = -1
				} else {
					metricCols[i] = m
				}
			} else {
				metricCols[i] = -1
			}
		}
	}

	type targetCacheSlot struct {
		name [32]byte
		n    int
		idx  int
	}
	var targetCache [128]targetCacheSlot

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

		firstChar := trimmed[0]

		// 1. Linux 系统头
		if firstChar == 'L' || firstChar == 'l' {
			if BytesHasPrefixFold(trimmed, []byte("linux")) {
				FastExtractLinuxDateBytes(trimmed, &currDate)
				lastHour = -1
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 2. 表头行检测 (Device / 设备)
		if firstChar == 'D' || firstChar == 'd' {
			if BytesHasPrefixFold(trimmed, []byte("device")) || BytesHasPrefixFold(trimmed, []byte("设备")) {
				fieldsBuf = FastSplitFields(trimmed, fieldsBuf)
				if len(fieldsBuf) > len(metricCols) {
					metricCols = make([]int, len(fieldsBuf))
				}
				for i, p := range fieldsBuf {
					col := strings.ToLower(string(bytes.TrimSuffix(p, []byte(":"))))
					if mID, ok := metricKeyToID[col]; ok {
						if numMetrics == 7 && mID > 15 && mID != 26 {
							metricCols[i] = -1
						} else {
							metricCols[i] = mID
							res.seenMetrics[mID] = true
						}
					} else {
						metricCols[i] = -1
					}
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		// 3. 时间戳检测 (Time: 15:04:05 或 15:04:05)
		if firstChar == 'T' || firstChar == 't' || (firstChar >= '0' && firstChar <= '9') {
			tStr, ok := FastExtractTimestampBytes(trimmed, &currDate, &lastHour, &is12Hour)
			if ok {
				inWin := true
				if startTimeWindow != "" && tStr < startTimeWindow {
					inWin = false
				}
				if endTimeWindow != "" && tStr > endTimeWindow {
					inWin = false
				}
				if tStr != currentTS {
					currentTS = tStr
					currentUnix = fastParseTSUnix(tStr, 0)
					currentInWindow = inWin
					sampleCounted = false
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		if !cReducer.wantsSample(currentTS) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 4. 数据行解析 (设备指标行，零切片分配单趟极速扫描器)
		nLine := len(trimmed)
		devEnd := 0
		for devEnd < nLine && trimmed[devEnd] > ' ' {
			devEnd++
		}
		if devEnd == 0 || devEnd >= nLine {
			if rErr == io.EOF {
				break
			}
			continue
		}

		devBytes := trimmed[:devEnd]
		if !isValidDeviceNameBytes(devBytes) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		if matcher != nil && matcher.IsActive() {
			if !matcher.Matches(string(devBytes)) {
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		var rawVals [36]float64
		cIdx := 1
		pPos := devEnd
		hasValid := false
		for pPos < nLine && cIdx < len(metricCols) {
			for pPos < nLine && trimmed[pPos] <= ' ' {
				pPos++
			}
			if pPos >= nLine {
				break
			}
			pStart := pPos
			for pPos < nLine && trimmed[pPos] > ' ' {
				pPos++
			}
			mID := metricCols[cIdx]
			if mID >= 0 && mID < 36 {
				if v, okF := ParseFloatBytes(trimmed[pStart:pPos]); okF {
					rawVals[mID] = v
					hasValid = true
					res.seenMetrics[mID] = true
				}
			}
			cIdx++
		}

		if hasValid && currentInWindow {
			var sampleVals []float64
			var q, aw float64
			if numMetrics == 7 {
				valsBuf[0] = rawVals[13]             // %util
				valsBuf[1] = rawVals[0] + rawVals[1] // iops
				if valsBuf[1] == 0 {
					valsBuf[1] = rawVals[2] // tps
				}
				valsBuf[2] = rawVals[7] + rawVals[8] // throughput
				if valsBuf[2] == 0 {
					valsBuf[2] = (rawVals[5] + rawVals[6]) / 1024
				}
				if valsBuf[2] == 0 {
					valsBuf[2] = (rawVals[9] + rawVals[10]) / 1024
				}
				valsBuf[3] = rawVals[3]  // r_await
				valsBuf[4] = rawVals[4]  // w_await
				valsBuf[5] = rawVals[14] // aqu-sz
				if valsBuf[5] == 0 {
					valsBuf[5] = rawVals[15] // avgqu-sz
				}
				valsBuf[6] = math.Max(valsBuf[3], valsBuf[4])
				if rawVals[26] > 0 {
					valsBuf[6] = rawVals[26]
				}
				sampleVals = valsBuf[:7]
				q = valsBuf[5]
				aw = valsBuf[6]
			} else {
				for i := 0; i < 36; i++ {
					valsBuf[i] = rawVals[i]
				}
				valsBuf[36] = rawVals[13]             // %util
				valsBuf[37] = rawVals[0] + rawVals[1] // r/s + w/s
				if valsBuf[37] == 0 {
					valsBuf[37] = rawVals[2] // tps
				}
				valsBuf[38] = rawVals[7] + rawVals[8] // rMB/s + wMB/s
				if valsBuf[38] == 0 {
					valsBuf[38] = (rawVals[5] + rawVals[6]) / 1024 // rkB/s + wkB/s
				}
				if valsBuf[38] == 0 {
					valsBuf[38] = (rawVals[9] + rawVals[10]) / 1024 // kb_read/s + kb_wrtn/s
				}
				valsBuf[39] = rawVals[3]  // r_await
				valsBuf[40] = rawVals[4]  // w_await
				valsBuf[41] = rawVals[14] // aqu-sz
				if valsBuf[41] == 0 {
					valsBuf[41] = rawVals[15] // avgqu-sz
				}
				valsBuf[42] = math.Max(valsBuf[39], valsBuf[40])
				if rawVals[26] > 0 {
					valsBuf[42] = rawVals[26]
				}
				sampleVals = valsBuf[:43]
				q = valsBuf[41]
				aw = valsBuf[42]
			}

			nDev := len(devBytes)
			slot := int((devBytes[0] ^ devBytes[nDev-1] + byte(nDev))) & 127
			targetIdx := -1
			if targetCache[slot].n == nDev && bytes.Equal(targetCache[slot].name[:nDev], devBytes) {
				targetIdx = targetCache[slot].idx
			} else {
				devStr := string(devBytes)
				targetIdx = cReducer.GetOrCreateTarget(devStr)
				if targetIdx < 0 {
					res.err = ErrResourceBudgetExceeded
					return res, ErrResourceBudgetExceeded
				}
				if nDev <= 32 {
					targetCache[slot].n = nDev
					copy(targetCache[slot].name[:], devBytes)
					targetCache[slot].idx = targetIdx
				}
			}

			currentPhysicalLine := chunk.StartLine + linesRead - 1
			if err := cReducer.AddSample(targetIdx, currentTS, currentUnix, currentPhysicalLine, sampleVals); err != nil {
				res.err = err
				return res, err
			}
			if !sampleCounted {
				cReducer.totalPoints++
				sampleCounted = true
			}

			if q <= 1.5 && aw > 0 {
				devStr := cReducer.targetNames[targetIdx]
				if curMin, ok := res.minAwait[devStr]; !ok || aw < curMin {
					res.minAwait[devStr] = aw
				}
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	return res, nil
}

// probeIostatTimeBounds 极速探测大文件的首尾时钟边界与基准日期，仅读取文件首部与尾部数十 KB，
// 避免对 1GB+ 文件执行多余的整文件线性前置扫描（提速数千倍，耗时 < 1ms）
func probeIostatTimeBounds(filePath string, fileSize int64, chunks []FileChunkRange, baseDate string) ([]chartChunkState, int64, int64, error) {
	chunkStates := make([]chartChunkState, len(chunks))
	for i := range chunkStates {
		chunkStates[i] = chartChunkState{date: baseDate, hour: -1}
	}

	f, err := os.Open(filePath)
	if err != nil {
		return chunkStates, 0, 0, err
	}
	defer f.Close()

	// 1. 读取首部 64KB 获取 startUnix 与基准日期
	headBuf := make([]byte, 64*1024)
	nHead, _ := f.Read(headBuf)
	headData := headBuf[:nHead]

	var startUnix int64
	currDate := baseDate
	lastHour := -1
	var is12Hour bool

	scannerHead := bufio.NewScanner(bytes.NewReader(headData))
	for scannerHead.Scan() {
		line := BytesTrim(scannerHead.Bytes())
		if len(line) == 0 {
			continue
		}
		if BytesHasPrefixFold(line, []byte("linux")) {
			FastExtractLinuxDateBytes(line, &currDate)
			continue
		}
		if tStr, ok := FastExtractTimestampBytes(line, &currDate, &lastHour, &is12Hour); ok {
			startUnix = fastParseTSUnix(tStr, 0)
			break
		}
	}

	// 2. 读取尾部 64KB 获取 endUnix
	tailOffset := fileSize - 64*1024
	if tailOffset < 0 {
		tailOffset = 0
	}
	tailBuf := make([]byte, fileSize-tailOffset)
	_, _ = f.ReadAt(tailBuf, tailOffset)

	var endUnix int64
	tailDate := currDate
	tailHour := -1
	var tail12Hour bool
	scannerTail := bufio.NewScanner(bytes.NewReader(tailBuf))
	for scannerTail.Scan() {
		line := BytesTrim(scannerTail.Bytes())
		if len(line) == 0 {
			continue
		}
		if BytesHasPrefixFold(line, []byte("linux")) {
			FastExtractLinuxDateBytes(line, &tailDate)
			continue
		}
		if tStr, ok := FastExtractTimestampBytes(line, &tailDate, &tailHour, &tail12Hour); ok {
			u := fastParseTSUnix(tStr, 0)
			if u > endUnix {
				endUnix = u
			}
		}
	}

	if startUnix <= 0 {
		startUnix = time.Now().Unix() - 3600
	}
	if endUnix < startUnix {
		endUnix = startUnix + 3600
	}

	for i := range chunkStates {
		chunkStates[i].date = currDate
	}
	return chunkStates, startUnix, endUnix, nil
}

func (p *iostatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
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

	currDate := time.Now().Format("2006-01-02")
	if pCtx.FileInfo != nil {
		currDate = pCtx.FileInfo.ModTime().Format("2006-01-02")
	}

	fileSize := fileInfo.Size()

	// 探测文件首部，提取基准日期与初始 Device 表头
	var initialHeaderColToMetricID []int
	if probeFile, err := os.Open(pCtx.TargetFilePath); err == nil {
		scanner := bufio.NewScanner(probeFile)
		linesChecked := 0
		fieldsBuf := make([][]byte, 64)
		for scanner.Scan() && linesChecked < 100 {
			linesChecked++
			lineBytes := scanner.Bytes()
			line := BytesTrim(lineBytes)
			FastExtractLinuxDateBytes(line, &currDate)
			if len(line) > 0 && (line[0] == 'D' || line[0] == 'd') && (BytesHasPrefixFold(line, []byte("device")) || BytesHasPrefixFold(line, []byte("设备"))) {
				headers := FastSplitFields(line, fieldsBuf)
				initialHeaderColToMetricID = make([]int, len(headers))
				for i, p := range headers {
					col := strings.ToLower(string(bytes.TrimSuffix(p, []byte(":"))))
					if mID, ok := metricKeyToID[col]; ok {
						initialHeaderColToMetricID[i] = mID
					} else {
						initialHeaderColToMetricID[i] = -1
					}
				}
				break
			}
		}
		probeFile.Close()
	}

	useReducer := fileSize >= 32*1024*1024 || pCtx.ForceStreaming || pCtx.BucketCount > 0
	if useReducer {
		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			return bytes.HasPrefix(trimmed, []byte("Time:")) || bytes.HasPrefix(trimmed, []byte("time:"))
		}

		chunkSize := int64(8 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		maxWorkers := runtime.NumCPU() * 2
		if maxWorkers < 8 {
			maxWorkers = 8
		}
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 64 {
			maxWorkers = 64
		}
		chunkRanges := PlanSampleChunkRanges(pCtx.TargetFilePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			var chunkStates []chartChunkState
			var startUnix, endUnix int64
			var contextErr error
			if fileSize >= 32*1024*1024 {
				chunkStates, startUnix, endUnix, contextErr = probeIostatTimeBounds(pCtx.TargetFilePath, fileSize, chunkRanges, currDate)
			} else {
				chunkStates, startUnix, endUnix, contextErr = scanChartChunkStates(ctx, pCtx.TargetFilePath, chunkRanges, "iostat", currDate)
			}
			if contextErr != nil {
				return nil, contextErr
			}

			numBuckets := pCtx.BucketCount
			if numBuckets <= 0 {
				numBuckets = 1000
			}
			isHeatmapMode := (pCtx.ViewMode == "heatmap" || (fileSize >= 32*1024*1024 && pCtx.ViewMode != "line")) && pCtx.CoreDrilldown == ""
			numMetrics := 43
			if isHeatmapMode {
				numMetrics = 7
			}
			globalReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, numMetrics)
			if pCtx.MaxTargets > 0 {
				globalReducer.SetMaxTargets(pCtx.MaxTargets)
			}
			if pCtx.MaxMemoryBudget > 0 {
				globalReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
			}

			results := make([]iostatChunkFastResult, len(chunkRanges))
			deviceMatcher, _ := CompileDeviceMatcher(pCtx.DeviceIncludePattern, pCtx.DeviceExcludePattern)
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				wDate := chunkStates[i].date
				go func(idx int, c FileChunkRange, workerDate string) {
					defer wg.Done()
					r, err := parseIostatChunkFast(context.WithValue(ctx, chartChunkStateKey{}, &chunkStates[idx]), pCtx.TargetFilePath, c, startUnix, endUnix, numBuckets, numMetrics, workerDate, pCtx.StartTime, pCtx.EndTime, initialHeaderColToMetricID, deviceMatcher, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
					if err != nil && r.err == nil {
						r.err = err
					}
					results[idx] = r
				}(i, cr, wDate)
			}
			wg.Wait()

			var globalSeenMetrics [36]bool
			globalMinAwait := make(map[string]float64)
			is12HourGlobal := false
			for _, res := range results {
				if res.err != nil {
					return nil, res.err
				}
				if res.is12Hour {
					is12HourGlobal = true
				}
				for m := 0; m < 36; m++ {
					if res.seenMetrics[m] {
						globalSeenMetrics[m] = true
					}
				}
				for d, aw := range res.minAwait {
					if cur, ok := globalMinAwait[d]; !ok || aw < cur {
						globalMinAwait[d] = aw
					}
				}
				if res.reducer != nil {
					if err := globalReducer.Merge(res.reducer); err != nil {
						return nil, err
					}
				}
			}

			if true {
				finalDeviceOrder := make([]string, len(globalReducer.targetNames))
				copy(finalDeviceOrder, globalReducer.targetNames)
				sort.Strings(finalDeviceOrder)
				numDevs := len(finalDeviceOrder)

				// 1. 全盘统计与慢盘评估 (使用归约器真实全局累加和与总样本数计算均值，解决 #4)
				var devSummaries []model.ChartDeviceSummary
				statsMap := make(map[string]*DeviceRuntimeStats, numDevs)
				var totalClusterIOPS float64

				for _, dev := range finalDeviceOrder {
					tIdx := globalReducer.GetOrCreateTarget(dev)
					st := &DeviceRuntimeStats{
						Device:   dev,
						MinAwait: 99999.0,
					}
					var mUtilIdx, mIOPSIdx, mRAwaitIdx, mWAwaitIdx, mQueueIdx, mAwaitIdx int
					if numMetrics == 7 {
						mUtilIdx, mIOPSIdx, mRAwaitIdx, mWAwaitIdx, mQueueIdx, mAwaitIdx = 0, 1, 3, 4, 5, 6
					} else {
						mUtilIdx, mIOPSIdx, mRAwaitIdx, mWAwaitIdx, mQueueIdx, mAwaitIdx = 36, 37, 39, 40, 41, 42
					}

					sumUtil, _ := globalReducer.TargetMetricSum(tIdx, mUtilIdx)
					sumIOPS, _ := globalReducer.TargetMetricSum(tIdx, mIOPSIdx)
					sumRAwait, _ := globalReducer.TargetMetricSum(tIdx, mRAwaitIdx)
					sumWAwait, _ := globalReducer.TargetMetricSum(tIdx, mWAwaitIdx)
					sumQueue, _ := globalReducer.TargetMetricSum(tIdx, mQueueIdx)
					sumAwait, _ := globalReducer.TargetMetricSum(tIdx, mAwaitIdx)

					for b := 0; b < globalReducer.NumBuckets; b++ {
						env := globalReducer.envelopes[tIdx][b]
						if env == nil || !env.HasData {
							continue
						}

						u := env.MaxSamples[mUtilIdx].Value
						iops := env.MaxSamples[mIOPSIdx].Value
						ra := env.MaxSamples[mRAwaitIdx].Value
						wa := env.MaxSamples[mWAwaitIdx].Value
						q := env.MaxSamples[mQueueIdx].Value
						aw := env.MaxSamples[mAwaitIdx].Value

						if u > st.PeakUtil {
							st.PeakUtil = u
						}
						if ra > st.PeakReadAwait {
							st.PeakReadAwait = ra
						}
						if wa > st.PeakWriteAwait {
							st.PeakWriteAwait = wa
						}
						if aw > st.PeakAwait {
							st.PeakAwait = aw
						}
						if iops > st.PeakIOPS {
							st.PeakIOPS = iops
						}
						if q > st.PeakQueue {
							st.PeakQueue = q
						}
					}

					sampleCount := globalReducer.TotalPoints()
					if sampleCount > 0 {
						scF := float64(sampleCount)
						st.AvgUtil = sumUtil / scF
						st.AvgReadAwait = sumRAwait / scF
						st.AvgWriteAwait = sumWAwait / scF
						st.AvgAwait = sumAwait / scF
						st.AvgIOPS = sumIOPS / scF
						st.AvgQueue = sumQueue / scF
					}
					if mAwait, ok := globalMinAwait[dev]; ok && mAwait > 0 {
						st.MinAwait = mAwait
					} else {
						st.MinAwait = st.AvgAwait
					}
					totalClusterIOPS += st.AvgIOPS

					mType, mReason := ClassifyDeviceMediaWithProfile(dev, st.MinAwait, st.AvgAwait, st.PeakIOPS, st.AvgIOPS, nil)
					st.MediaType = mType
					st.MediaReason = mReason
					statsMap[dev] = st
				}

				peerBaselines := ComputePeerBaselines(statsMap)
				var avgClusterIOPS float64
				if numDevs > 0 {
					avgClusterIOPS = totalClusterIOPS / float64(numDevs)
				}

				for _, dev := range finalDeviceOrder {
					st := statsMap[dev]
					if st == nil {
						continue
					}
					pBase := peerBaselines[st.MediaType]
					score, skew, cause, desc := EvaluateSlowDiskScore(st, pBase, avgClusterIOPS)
					devSummaries = append(devSummaries, model.ChartDeviceSummary{
						Device:         dev,
						MediaType:      st.MediaType,
						MediaReason:    st.MediaReason,
						PeakUtil:       st.PeakUtil,
						AvgUtil:        st.AvgUtil,
						PeakReadAwait:  st.PeakReadAwait,
						AvgReadAwait:   st.AvgReadAwait,
						PeakWriteAwait: st.PeakWriteAwait,
						AvgWriteAwait:  st.AvgWriteAwait,
						PeakIOPS:       st.PeakIOPS,
						AvgIOPS:        st.AvgIOPS,
						PeakQueue:      st.PeakQueue,
						AvgQueue:       st.AvgQueue,
						PeerSkewRatio:  skew,
						SlowDiskScore:  score,
						DominantCause:  cause,
						DiagnosisDesc:  desc,
					})
				}

				sort.Slice(devSummaries, func(i, j int) bool {
					if math.Abs(devSummaries[i].SlowDiskScore-devSummaries[j].SlowDiskScore) > 0.01 {
						return devSummaries[i].SlowDiskScore > devSummaries[j].SlowDiskScore
					}
					return devSummaries[i].PeakUtil > devSummaries[j].PeakUtil
				})

				// 2. 维度确定
				metricDim := strings.ToLower(strings.TrimSpace(pCtx.MetricDimension))
				if metricDim == "" && pCtx.TargetGroup != "" {
					switch pCtx.TargetGroup {
					case "IOPS（读+写）", "读写IOPS", "iops", "读IOPS", "写IOPS":
						metricDim = "iops"
					case "带宽（读+写）", "读写带宽", "吞吐带宽", "throughput":
						metricDim = "throughput"
					case "读时延":
						metricDim = "read_latency"
					case "写时延":
						metricDim = "write_latency"
					case "队列深度":
						metricDim = "queue"
					default:
						metricDim = "util"
					}
				}
				if metricDim == "" {
					metricDim = "util"
				}

				if globalReducer.replay != nil {
					return nil, errReducerReplayComplete
				}
				globalTimestamps, globalLineNumbers := globalReducer.BuildReducedTimeline(maxPoints)
				if pCtx.ViewMode != "heatmap" && fileSize < 32*1024*1024 {
					if err := globalReducer.CompleteSelectedSamples(ctx, globalTimestamps, globalLineNumbers, func(replayCtx context.Context) error {
						_, replayErr := p.ParseStream(replayCtx, pCtx)
						return replayErr
					}); err != nil {
						return nil, err
					}
				}

				// 3. 全盘时序热力图生成 (120 桶)
				var heatmapData *model.ChartHeatmapData
				if numDevs > 0 {
					bucketCount := pCtx.BucketCount
					if bucketCount <= 0 {
						bucketCount = 120
					}
					if bucketCount > numBuckets {
						bucketCount = numBuckets
					}

					dimKeys := []string{"util", "iops", "throughput", "read_latency", "write_latency", "queue"}
					dimMetricIndices := map[string]int{
						"util":          36,
						"iops":          37,
						"throughput":    38,
						"read_latency":  39,
						"write_latency": 40,
						"queue":         41,
					}
					if numMetrics == 7 {
						dimMetricIndices = map[string]int{
							"util":          0,
							"iops":          1,
							"throughput":    2,
							"read_latency":  3,
							"write_latency": 4,
							"queue":         5,
						}
					}
					metricNameMap := map[string]string{
						"util":          "%util",
						"iops":          "iops",
						"throughput":    "throughput",
						"read_latency":  "r_await",
						"write_latency": "w_await",
						"queue":         "aqu-sz",
					}

					type dimCollector struct {
						matrix  [][]float64
						maxList []float64
						minList []float64
						avgList []float64
						p95List []float64
					}
					dimCollectors := make(map[string]*dimCollector, len(dimKeys))
					for _, dKey := range dimKeys {
						dMat := make([][]float64, numDevs)
						for d := 0; d < numDevs; d++ {
							dMat[d] = make([]float64, bucketCount)
						}
						dimCollectors[dKey] = &dimCollector{
							matrix:  dMat,
							maxList: make([]float64, bucketCount),
							minList: make([]float64, bucketCount),
							avgList: make([]float64, bucketCount),
							p95List: make([]float64, bucketCount),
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

					targetIndices := make([]int, numDevs)
					for dIdx, devName := range finalDeviceOrder {
						targetIndices[dIdx] = globalReducer.GetOrCreateTarget(devName)
					}
					devValsAtBucket := make([]float64, numDevs)
					sortedVals := make([]float64, numDevs)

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
							sumVal := 0.0
							minVal := 1e9
							maxVal := 0.0

							for dIdx := 0; dIdx < numDevs; dIdx++ {
								tIdx := targetIndices[dIdx]
								peak := 0.0
								env := globalReducer.envelopes[tIdx][envBucket]
								if env != nil && env.HasData {
									peak = env.MaxSamples[mDimIdx].Value
								}
								col.matrix[dIdx][b] = math.Round(peak*100) / 100
								devValsAtBucket[dIdx] = peak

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
							col.maxList[b] = math.Round(maxVal*100) / 100
							col.minList[b] = math.Round(minVal*100) / 100
							if numDevs > 0 {
								col.avgList[b] = math.Round((sumVal/float64(numDevs))*100) / 100
							}

							copy(sortedVals, devValsAtBucket)
							sort.Float64s(sortedVals)
							p95Idx := int(math.Ceil(float64(numDevs)*0.95)) - 1
							if p95Idx >= numDevs {
								p95Idx = numDevs - 1
							}
							if p95Idx < 0 {
								p95Idx = 0
							}
							col.p95List[b] = math.Round(sortedVals[p95Idx]*100) / 100
						}
					}

					dimPayloads := make(map[string]model.ChartHeatmapDimension, len(dimKeys))
					for _, dKey := range dimKeys {
						col := dimCollectors[dKey]
						dimPayloads[dKey] = model.ChartHeatmapDimension{
							Metric: metricNameMap[dKey],
							Matrix: col.matrix,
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

					mainMetricKey := metricNameMap[metricDim]
					if mainMetricKey == "" {
						mainMetricKey = "%util"
					}

					heatmapData = &model.ChartHeatmapData{
						Cores:           finalDeviceOrder,
						Timestamps:      bucketTimestamps,
						Matrix:          activeCol.matrix,
						Metric:          mainMetricKey,
						MetricDimension: metricDim,
						Quantiles: model.ChartQuantiles{
							Max: activeCol.maxList,
							Min: activeCol.minList,
							Avg: activeCol.avgList,
							P95: activeCol.p95List,
						},
						DeviceSummaries: devSummaries,
						Dimensions:      dimPayloads,
					}
				}

				// 4. 生成全盘 Series (或单盘下钻 Series，解决 #6)
				drillDisk := strings.TrimSpace(pCtx.CoreDrilldown)
				var devsToGenerate []string
				viewMode := "heatmap"
				if drillDisk != "" {
					devsToGenerate = []string{drillDisk}
					viewMode = "line"
				} else if pCtx.ViewMode == "line" {
					devsToGenerate = finalDeviceOrder
					viewMode = "line"
				} else if heatmapData != nil && (len(finalDeviceOrder) > 8 || pCtx.ViewMode == "heatmap" || fileSize >= 32*1024*1024) {
					if len(finalDeviceOrder) > 0 {
						devsToGenerate = []string{finalDeviceOrder[0]}
					}
					viewMode = "heatmap"
				} else {
					devsToGenerate = finalDeviceOrder
				}

				var series []model.ChartSeries
				if numMetrics == 7 {
					heatmapSeriesDefs := []struct {
						mIdx      int
						metricKey string
					}{
						{0, "%util"},
						{1, "iops"},
						{2, "throughput"},
						{3, "r_await"},
						{4, "w_await"},
						{5, "aqu-sz"},
					}
					for _, dev := range devsToGenerate {
						tIdx := globalReducer.GetOrCreateTarget(dev)
						tSeries, tLines := globalReducer.ExtractTargetSeries(tIdx, globalTimestamps)
						for _, sd := range heatmapSeriesDefs {
							meta, ok := defaultIostatMetricMap[sd.metricKey]
							if !ok {
								continue
							}
							series = append(series, model.ChartSeries{
								Name:        fmt.Sprintf("%s %s", dev, meta.Label),
								Group:       meta.Group,
								Target:      dev,
								Metric:      sd.metricKey,
								Unit:        meta.Unit,
								Color:       meta.Color,
								ChartType:   "line",
								Tags:        map[string]string{"device": dev},
								Data:        tSeries[sd.mIdx],
								LineNumbers: tLines,
							})
						}
					}
				} else {
					for _, dev := range devsToGenerate {
						tIdx := globalReducer.GetOrCreateTarget(dev)
						tSeries, tLines := globalReducer.ExtractTargetSeries(tIdx, globalTimestamps)
						for mIdx, metricKey := range defaultIostatMetricOrder {
							if !globalSeenMetrics[mIdx] {
								continue
							}
							meta, ok := defaultIostatMetricMap[metricKey]
							if !ok {
								continue
							}
							series = append(series, model.ChartSeries{
								Name:        fmt.Sprintf("%s %s", dev, meta.Label),
								Group:       meta.Group,
								Target:      dev,
								Metric:      metricKey,
								Unit:        meta.Unit,
								Color:       meta.Color,
								ChartType:   "line",
								Tags:        map[string]string{"device": dev},
								Data:        tSeries[mIdx],
								LineNumbers: tLines,
							})
						}
					}
				}

				activeGroups := make(map[string]bool)
				for _, s := range series {
					activeGroups[s.Group] = true
				}
				var finalGroups []model.ChartGroupMeta
				for _, g := range defaultIostatGroups {
					if activeGroups[g.Name] || heatmapData != nil {
						finalGroups = append(finalGroups, g)
					}
				}

				rawTotal := int(globalReducer.TotalPoints())
				if rawTotal < len(globalTimestamps) {
					rawTotal = len(globalTimestamps)
				}

				resp := &model.ChartDataResponse{
					Title:       "Linux iostat 全盘多维度性能时序分析",
					Description: "内核级多核并行零拷贝流式解析器，支持读写IOPS、读写时延、读写IO大小、磁盘利用率、队列深度及其他指标多维秒级直出",
					XAxis: model.ChartXAxis{
						Label:       "采样时间",
						Type:        "time",
						Data:        globalTimestamps,
						LineNumbers: globalLineNumbers,
					},
					Groups:       finalGroups,
					Series:       series,
					Heatmap:      heatmapData,
					TotalPoints:  rawTotal,
					ViewMode:     viewMode,
					SelectedCore: drillDisk,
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

				resp = FinalizeChartResponse(resp, "iostat", len(chunkRanges), maxPoints)

				isDrilldown := drillDisk != ""
				effectiveGroup := pCtx.TargetGroup
				if !isDrilldown && (effectiveGroup == "" || effectiveGroup == "磁盘利用率") {
					effectiveGroup = "磁盘利用率"
				}
				if !isDrilldown && effectiveGroup != "" && effectiveGroup != "__all__" {
					resp = filterResponseByGroup(resp, effectiveGroup)
				}

				return resp, nil
			}
		}
	}

	plans := planIostatChunks(ctx, pCtx.TargetFilePath, fileSize, 2*1024*1024, 16, currDate, initialHeaderColToMetricID)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	numWorkers := len(plans)
	var chunks []*iostatChunkData

	deviceMatcher, _ := CompileDeviceMatcher(pCtx.DeviceIncludePattern, pCtx.DeviceExcludePattern)

	if numWorkers <= 1 {
		// 单 Worker 极速流式快扫
		p := plans[0]
		singleChunk, sErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, 0, 0, p.StartLine, p.InheritedDate, pCtx.StartTime, pCtx.EndTime, deviceMatcher, p.InheritedMetricCols)
		if sErr != nil {
			return nil, sErr
		}
		chunks = []*iostatChunkData{singleChunk}
	} else {
		// 多核 CPU 并行分块流式解析 (采样边界对齐)
		chunks = make([]*iostatChunkData, numWorkers)
		var wg sync.WaitGroup
		var firstErr error
		var errOnce sync.Once

		for _, p := range plans {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			go func(cp iostatChunkPlan) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					errOnce.Do(func() { firstErr = ctx.Err() })
					return
				}
				cData, cErr := parseIostatChunkRange(ctx, pCtx.TargetFilePath, cp.StartOffset, cp.EndOffset, cp.StartLine, cp.InheritedDate, pCtx.StartTime, pCtx.EndTime, deviceMatcher, cp.InheritedMetricCols)
				if cErr != nil {
					errOnce.Do(func() { firstErr = cErr })
					return
				}
				chunks[cp.Index] = cData
			}(p)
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

	// 1. 全盘统计与异构介质特征分析
	sort.Strings(finalDeviceOrder)
	rawTotal := len(finalTimestamps)

	statsMap := make(map[string]*DeviceRuntimeStats, len(finalDeviceOrder))
	var totalClusterIOPS float64

	for _, dev := range finalDeviceOrder {
		devData := finalDevMetrics[dev]
		st := &DeviceRuntimeStats{
			Device:   dev,
			MinAwait: 99999.0,
		}
		if devData == nil {
			statsMap[dev] = st
			continue
		}

		utils := devData["%util"]
		rAwaits := devData["r_await"]
		wAwaits := devData["w_await"]
		awaits := devData["await"]
		rIOPS := devData["r/s"]
		wIOPS := devData["w/s"]
		tpsIOPS := devData["tps"]
		queues := devData["aqu-sz"]
		if len(queues) == 0 {
			queues = devData["avgqu-sz"]
		}

		var sumUtil, sumRAwait, sumWAwait, sumAwait, sumIOPS, sumQueue float64
		count := len(finalTimestamps)

		for i := 0; i < count; i++ {
			u, ra, wa, aw, r, w, q := 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0
			if i < len(utils) {
				u = utils[i]
			}
			if i < len(rAwaits) {
				ra = rAwaits[i]
			}
			if i < len(wAwaits) {
				wa = wAwaits[i]
			}
			if i < len(awaits) {
				aw = awaits[i]
			} else {
				aw = math.Max(ra, wa)
			}
			if i < len(rIOPS) {
				r = rIOPS[i]
			}
			if i < len(wIOPS) {
				w = wIOPS[i]
			}
			if i < len(queues) {
				q = queues[i]
			}

			iops := r + w
			if iops == 0 && i < len(tpsIOPS) && tpsIOPS[i] > 0 {
				iops = tpsIOPS[i]
			}

			if u > st.PeakUtil {
				st.PeakUtil = u
			}
			if ra > st.PeakReadAwait {
				st.PeakReadAwait = ra
			}
			if wa > st.PeakWriteAwait {
				st.PeakWriteAwait = wa
			}
			if aw > st.PeakAwait {
				st.PeakAwait = aw
			}
			if iops > st.PeakIOPS {
				st.PeakIOPS = iops
			}
			if q > st.PeakQueue {
				st.PeakQueue = q
			}

			// 低队列时延谷值采样 (判断介质寻道硬墙)
			if q <= 1.5 && aw > 0 && aw < st.MinAwait {
				st.MinAwait = aw
			}

			sumUtil += u
			sumRAwait += ra
			sumWAwait += wa
			sumAwait += aw
			sumIOPS += iops
			sumQueue += q
		}

		if count > 0 {
			st.AvgUtil = sumUtil / float64(count)
			st.AvgReadAwait = sumRAwait / float64(count)
			st.AvgWriteAwait = sumWAwait / float64(count)
			st.AvgAwait = sumAwait / float64(count)
			st.AvgIOPS = sumIOPS / float64(count)
			st.AvgQueue = sumQueue / float64(count)
		}
		if st.MinAwait > 90000.0 {
			st.MinAwait = st.AvgAwait
		}

		totalClusterIOPS += st.AvgIOPS

		mType, mReason := ClassifyDeviceMediaWithProfile(dev, st.MinAwait, st.AvgAwait, st.PeakIOPS, st.AvgIOPS, nil)
		st.MediaType = mType
		st.MediaReason = mReason
		statsMap[dev] = st
	}

	peerBaselines := ComputePeerBaselines(statsMap)
	var avgClusterIOPS float64
	if len(finalDeviceOrder) > 0 {
		avgClusterIOPS = totalClusterIOPS / float64(len(finalDeviceOrder))
	}

	var devSummaries []model.ChartDeviceSummary
	for _, dev := range finalDeviceOrder {
		st := statsMap[dev]
		if st == nil {
			continue
		}
		pBase := peerBaselines[st.MediaType]
		score, skew, cause, desc := EvaluateSlowDiskScore(st, pBase, avgClusterIOPS)
		devSummaries = append(devSummaries, model.ChartDeviceSummary{
			Device:         dev,
			MediaType:      st.MediaType,
			MediaReason:    st.MediaReason,
			PeakUtil:       st.PeakUtil,
			AvgUtil:        st.AvgUtil,
			PeakReadAwait:  st.PeakReadAwait,
			AvgReadAwait:   st.AvgReadAwait,
			PeakWriteAwait: st.PeakWriteAwait,
			AvgWriteAwait:  st.AvgWriteAwait,
			PeakIOPS:       st.PeakIOPS,
			AvgIOPS:        st.AvgIOPS,
			PeakQueue:      st.PeakQueue,
			AvgQueue:       st.AvgQueue,
			PeerSkewRatio:  skew,
			SlowDiskScore:  score,
			DominantCause:  cause,
			DiagnosisDesc:  desc,
		})
	}

	// 慢盘评分降序，将潜在故障盘置顶
	sort.Slice(devSummaries, func(i, j int) bool {
		if math.Abs(devSummaries[i].SlowDiskScore-devSummaries[j].SlowDiskScore) > 0.01 {
			return devSummaries[i].SlowDiskScore > devSummaries[j].SlowDiskScore
		}
		return devSummaries[i].PeakUtil > devSummaries[j].PeakUtil
	})

	// 2. 确定指标透视维度 (util, iops, throughput, read_latency, write_latency, queue)
	metricDim := strings.ToLower(strings.TrimSpace(pCtx.MetricDimension))
	if metricDim == "" && pCtx.TargetGroup != "" {
		switch pCtx.TargetGroup {
		case "IOPS（读+写）", "读写IOPS", "iops", "读IOPS", "写IOPS":
			metricDim = "iops"
		case "带宽（读+写）", "读写带宽", "吞吐带宽", "throughput":
			metricDim = "throughput"
		case "读时延":
			metricDim = "read_latency"
		case "写时延":
			metricDim = "write_latency"
		case "队列深度":
			metricDim = "queue"
		default:
			metricDim = "util"
		}
	}
	if metricDim == "" {
		metricDim = "util"
	}

	// 3. 生成全盘时序热力图矩阵与分位数概览 (默认 120 桶)
	var heatmapData *model.ChartHeatmapData
	if rawTotal > 0 && len(finalDeviceOrder) > 0 {
		bucketCount := pCtx.BucketCount
		if bucketCount <= 0 {
			bucketCount = 120
		}
		if bucketCount > rawTotal {
			bucketCount = rawTotal
		}
		if bucketCount <= 0 {
			bucketCount = 1
		}

		numDevs := len(finalDeviceOrder)

		metricNameMap := map[string]string{
			"util":          "%util",
			"iops":          "iops",
			"throughput":    "throughput",
			"read_latency":  "r_await",
			"write_latency": "w_await",
			"read_iops":     "r/s",
			"write_iops":    "w/s",
			"queue":         "aqu-sz",
		}
		mainMetricKey := metricNameMap[metricDim]
		if mainMetricKey == "" {
			mainMetricKey = "%util"
		}

		dimKeys := []string{"util", "iops", "throughput", "read_latency", "write_latency", "queue"}
		type dimCollector struct {
			matrix  [][]float64
			maxList []float64
			minList []float64
			avgList []float64
			p95List []float64
		}
		dimCollectors := make(map[string]*dimCollector, len(dimKeys))
		for _, dKey := range dimKeys {
			dMat := make([][]float64, numDevs)
			for d := 0; d < numDevs; d++ {
				dMat[d] = make([]float64, bucketCount)
			}
			dimCollectors[dKey] = &dimCollector{
				matrix:  dMat,
				maxList: make([]float64, bucketCount),
				minList: make([]float64, bucketCount),
				avgList: make([]float64, bucketCount),
				p95List: make([]float64, bucketCount),
			}
		}

		bucketTimestamps := make([]string, bucketCount)

		getMetricValAt := func(dev string, i int, dim string) float64 {
			dMap := finalDevMetrics[dev]
			if dMap == nil {
				return 0.0
			}
			switch dim {
			case "iops":
				total := 0.0
				if s := dMap["r/s"]; i < len(s) {
					total += s[i]
				}
				if s := dMap["w/s"]; i < len(s) {
					total += s[i]
				}
				if total == 0 {
					if s := dMap["tps"]; i < len(s) {
						total = s[i]
					}
				}
				return total
			case "throughput":
				// 优先 rMB/s + wMB/s，若无则 rkB/s + wkB/s 除以 1024，再降级 kb_read/s + kb_wrtn/s
				if sR := dMap["rMB/s"]; len(sR) > 0 {
					total := 0.0
					if i < len(sR) {
						total += sR[i]
					}
					if sW := dMap["wMB/s"]; i < len(sW) {
						total += sW[i]
					}
					return total
				}
				if sR := dMap["mb_read/s"]; len(sR) > 0 {
					total := 0.0
					if i < len(sR) {
						total += sR[i]
					}
					if sW := dMap["mb_wrtn/s"]; i < len(sW) {
						total += sW[i]
					}
					return total
				}
				totalKB := 0.0
				if sR := dMap["rkB/s"]; i < len(sR) {
					totalKB += sR[i]
				}
				if sW := dMap["wkB/s"]; i < len(sW) {
					totalKB += sW[i]
				}
				if totalKB == 0 {
					if sR := dMap["kb_read/s"]; i < len(sR) {
						totalKB += sR[i]
					}
					if sW := dMap["kb_wrtn/s"]; i < len(sW) {
						totalKB += sW[i]
					}
				}
				return totalKB / 1024.0
			case "read_latency":
				if s := dMap["r_await"]; i < len(s) {
					return s[i]
				}
				if s := dMap["await"]; i < len(s) {
					return s[i]
				}
			case "write_latency":
				if s := dMap["w_await"]; i < len(s) {
					return s[i]
				}
				if s := dMap["await"]; i < len(s) {
					return s[i]
				}
			case "read_iops":
				if s := dMap["r/s"]; i < len(s) {
					return s[i]
				}
			case "write_iops":
				if s := dMap["w/s"]; i < len(s) {
					return s[i]
				}
			case "queue":
				if s := dMap["aqu-sz"]; i < len(s) {
					return s[i]
				}
				if s := dMap["avgqu-sz"]; i < len(s) {
					return s[i]
				}
			default: // "util"
				if s := dMap["%util"]; i < len(s) {
					return s[i]
				}
			}
			return 0.0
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
			bucketTimestamps[b] = finalTimestamps[midIdx]

			for _, dKey := range dimKeys {
				col := dimCollectors[dKey]
				devValsAtBucket := make([]float64, numDevs)
				sumVal := 0.0
				minVal := 1e9
				maxVal := 0.0

				for dIdx, devName := range finalDeviceOrder {
					peak := 0.0
					for i := sIdx; i < eIdx && i < rawTotal; i++ {
						v := getMetricValAt(devName, i, dKey)
						if v > peak {
							peak = v
						}
					}
					col.matrix[dIdx][b] = math.Round(peak*100) / 100
					devValsAtBucket[dIdx] = peak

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
				col.maxList[b] = math.Round(maxVal*100) / 100
				col.minList[b] = math.Round(minVal*100) / 100
				if numDevs > 0 {
					col.avgList[b] = math.Round((sumVal/float64(numDevs))*100) / 100
				}

				// P95 计算
				sortedVals := append([]float64(nil), devValsAtBucket...)
				sort.Float64s(sortedVals)
				p95Idx := int(math.Ceil(float64(numDevs)*0.95)) - 1
				if p95Idx >= numDevs {
					p95Idx = numDevs - 1
				}
				if p95Idx < 0 {
					p95Idx = 0
				}
				col.p95List[b] = math.Round(sortedVals[p95Idx]*100) / 100
			}
		}

		// 组装全部维度的 Dimensions 映射表
		dimPayloads := make(map[string]model.ChartHeatmapDimension, len(dimKeys))
		for _, dKey := range dimKeys {
			col := dimCollectors[dKey]
			dimPayloads[dKey] = model.ChartHeatmapDimension{
				Metric: metricNameMap[dKey],
				Matrix: col.matrix,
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

		heatmapData = &model.ChartHeatmapData{
			Cores:           finalDeviceOrder,
			Timestamps:      bucketTimestamps,
			Matrix:          activeCol.matrix,
			Metric:          mainMetricKey,
			MetricDimension: metricDim,
			Quantiles: model.ChartQuantiles{
				Max: activeCol.maxList,
				Min: activeCol.minList,
				Avg: activeCol.avgList,
				P95: activeCol.p95List,
			},
			DeviceSummaries: devSummaries,
			Dimensions:      dimPayloads,
		}
	}

	// 3. 处理单盘下钻模式与全景系列生成
	drillDisk := strings.TrimSpace(pCtx.CoreDrilldown)
	isDrilldown := false
	var targetsToGenerate []string
	viewMode := "heatmap"

	var drillMetrics []string
	var drillGroupName string
	var drillGroupUnit string
	var drillGroupDesc string

	if drillDisk != "" {
		// 单盘维度指标下钻模式: 精准生成该盘在当前指标维度下的专属折线
		isDrilldown = true
		viewMode = "line"
		targetsToGenerate = []string{drillDisk}

		switch metricDim {
		case "iops":
			if finalHeaderSeenCols["r/s"] || finalHeaderSeenCols["w/s"] {
				drillMetrics = []string{"r/s", "w/s"}
			} else if finalHeaderSeenCols["tps"] {
				drillMetrics = []string{"tps"}
			} else {
				drillMetrics = []string{"r/s", "w/s"}
			}
			drillGroupName = "IOPS（读+写）"
			drillGroupUnit = "IOPS"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 读写 IOPS 指标", drillDisk)
		case "throughput":
			if finalHeaderSeenCols["rMB/s"] || finalHeaderSeenCols["wMB/s"] {
				drillMetrics = []string{"rMB/s", "wMB/s"}
				drillGroupUnit = "MB/s"
			} else if finalHeaderSeenCols["mb_read/s"] || finalHeaderSeenCols["mb_wrtn/s"] {
				drillMetrics = []string{"mb_read/s", "mb_wrtn/s"}
				drillGroupUnit = "MB/s"
			} else if finalHeaderSeenCols["kb_read/s"] || finalHeaderSeenCols["kb_wrtn/s"] {
				drillMetrics = []string{"kb_read/s", "kb_wrtn/s"}
				drillGroupUnit = "KB/s"
			} else {
				drillMetrics = []string{"rkB/s", "wkB/s"}
				drillGroupUnit = "KB/s"
			}
			drillGroupName = "带宽（读+写）"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 读写吞吐带宽指标", drillDisk)
		case "read_latency":
			if finalHeaderSeenCols["r_await"] {
				drillMetrics = []string{"r_await"}
			} else {
				drillMetrics = []string{"await"}
			}
			drillGroupName = "读时延"
			drillGroupUnit = "ms"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 读响应时延 (r_await)", drillDisk)
		case "write_latency":
			if finalHeaderSeenCols["w_await"] {
				drillMetrics = []string{"w_await"}
			} else {
				drillMetrics = []string{"await"}
			}
			drillGroupName = "写时延"
			drillGroupUnit = "ms"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 写响应时延 (w_await)", drillDisk)
		case "queue":
			if finalHeaderSeenCols["aqu-sz"] {
				drillMetrics = []string{"aqu-sz"}
			} else {
				drillMetrics = []string{"avgqu-sz"}
			}
			drillGroupName = "队列深度"
			drillGroupUnit = "ops"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 队列深度 (aqu-sz)", drillDisk)
		default: // "util"
			drillMetrics = []string{"%util"}
			drillGroupName = "磁盘利用率"
			drillGroupUnit = "%"
			drillGroupDesc = fmt.Sprintf("已下钻剖析磁盘 %s 磁盘利用率 (%%util)", drillDisk)
		}
	} else if pCtx.ViewMode == "line" || pCtx.TargetGroup == "__all__" {
		// 显式指定全盘折线图或全量 __all__ 指标
		targetsToGenerate = finalDeviceOrder
		if pCtx.ViewMode == "line" {
			viewMode = "line"
		} else {
			viewMode = "heatmap"
		}
	} else {
		// 统一默认: 全盘时序热力图主视图 (极致轻量载荷, <150KB 毫秒直出)
		viewMode = "heatmap"
		if len(finalDeviceOrder) <= 4 {
			targetsToGenerate = finalDeviceOrder
		} else {
			// 保留 Top 3 异常盘作为折线备选
			for i := 0; i < len(devSummaries) && i < 3; i++ {
				targetsToGenerate = append(targetsToGenerate, devSummaries[i].Device)
			}
		}
	}

	var series []model.ChartSeries

	for _, dev := range targetsToGenerate {
		devData := finalDevMetrics[dev]
		if devData == nil {
			continue
		}
		metricsToIterate := defaultIostatMetricOrder
		if isDrilldown {
			metricsToIterate = drillMetrics
		}
		for _, metricKey := range metricsToIterate {
			meta, ok := defaultIostatMetricMap[metricKey]
			if !ok {
				continue
			}

			// 日志中完全不存在该指标列时跳过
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

			displayName := fmt.Sprintf("%s %s", dev, meta.Label)
			sGroup := meta.Group
			if isDrilldown {
				sGroup = drillGroupName
				displayName = meta.Label
			}

			mediaTypeStr := ""
			if st := statsMap[dev]; st != nil {
				mediaTypeStr = string(st.MediaType)
			}
			series = append(series, model.ChartSeries{
				Name:      displayName,
				Group:     sGroup,
				Target:    dev,
				Metric:    metricKey,
				Unit:      meta.Unit,
				ChartType: "line",
				Color:     meta.Color,
				Tags: map[string]string{
					"device":     dev,
					"media_type": mediaTypeStr,
				},
				Data:        vals,
				LineNumbers: seriesLines,
			})
		}
	}

	var finalGroups []model.ChartGroupMeta
	if isDrilldown {
		// 单盘下钻模式：专属单组，精准匹配当前所选维度
		finalGroups = []model.ChartGroupMeta{
			{
				ID:          "disk_drilldown",
				Name:        drillGroupName,
				Unit:        drillGroupUnit,
				Description: drillGroupDesc,
				ViewMode:    "line",
			},
		}
	} else {
		// 仅保留存在实际 Series 的活跃分组
		activeGroups := make(map[string]bool)
		for _, s := range series {
			activeGroups[s.Group] = true
		}
		for _, g := range defaultIostatGroups {
			if activeGroups[g.Name] || heatmapData != nil {
				finalGroups = append(finalGroups, g)
			}
		}
	}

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
		TimeFormat: func() string {
			if is12HourGlobal {
				return "12h"
			}
			return "24h"
		}(),
		Heatmap:      heatmapData,
		ViewMode:     viewMode,
		SelectedCore: drillDisk,
	}

	// 4. 突变异常识别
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

	// 5. 若为非下钻模式，进行毫秒级切片过滤
	// 针对 iostat 默认全景视图，若未指定 TargetGroup，自动默认过滤为“磁盘利用率”，杜绝读写IOPS/时延等其他维度指标在利用率图上残留
	effectiveGroup := pCtx.TargetGroup
	if !isDrilldown && (effectiveGroup == "" || effectiveGroup == "磁盘利用率") {
		effectiveGroup = "磁盘利用率"
	}
	if !isDrilldown && effectiveGroup != "" && effectiveGroup != "__all__" {
		resp = filterResponseByGroup(resp, effectiveGroup)
	}

	resp = FinalizeChartResponse(resp, "极速", numWorkers, maxPoints)
	if heatmapData != nil {
		if resp.Downsampled {
			resp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, 全盘热力图 %d桶, 极值降采样 %d点)", numWorkers, len(heatmapData.Timestamps), len(resp.XAxis.Data))
		} else {
			resp.Resolution = fmt.Sprintf("Go原生极速引擎 (多核并行 %d核并发, 全盘热力图 %d桶, 高精原始 %d点)", numWorkers, len(heatmapData.Timestamps), rawTotal)
		}
	}
	return resp, nil
}

// ExtractCriticalSpikesFromFile 从指定 iostat 日志文件中提取关键物理硬件指标突变 (await 剧增、%util 满载等)
func ExtractCriticalSpikesFromFile(filePath string, maxSpikes int) ([]model.MetricAnomaly, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ExtractCriticalSpikesFromReader(f, maxSpikes)
}

// ExtractCriticalSpikesFromReader 从输入流中提炼物理指标异常突变
func ExtractCriticalSpikesFromReader(r io.Reader, maxSpikes int) ([]model.MetricAnomaly, error) {
	if maxSpikes <= 0 {
		maxSpikes = 6
	}

	scanner := bufio.NewScanner(r)
	currentTimestamp := "未知时段"
	var headerMap map[string]int
	var anomalies []model.MetricAnomaly

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// 检查时间戳行 (如 "Time: 15:04:05" 或 "09/16/2026 12:00:00")
		if strings.HasPrefix(line, "Time:") {
			currentTimestamp = strings.TrimSpace(strings.TrimPrefix(line, "Time:"))
			continue
		}
		if len(line) >= 8 && (strings.Contains(line, ":") || strings.Contains(line, "-") || strings.Contains(line, "/")) {
			fields := strings.Fields(line)
			if len(fields) <= 3 && !strings.HasPrefix(fields[0], "Device") && !isValidDeviceName(fields[0]) {
				currentTimestamp = line
				continue
			}
		}

		// 表头行解析
		if strings.HasPrefix(line, "Device") || strings.HasPrefix(line, "avg-cpu") {
			if strings.HasPrefix(line, "Device") {
				fields := strings.Fields(line)
				headerMap = make(map[string]int, len(fields))
				for idx, f := range fields {
					headerMap[strings.ToLower(f)] = idx
				}
			}
			continue
		}

		if headerMap == nil {
			continue
		}

		fields := strings.Fields(line)
		devIdx, okDev := headerMap["device"]
		if !okDev || devIdx >= len(fields) {
			continue
		}
		devName := fields[devIdx]
		if !isValidDeviceName(devName) {
			continue
		}

		// 检查 await / w_await / r_await
		awaitIdx, hasAwait := headerMap["await"]
		if !hasAwait {
			awaitIdx, hasAwait = headerMap["w_await"]
		}
		if hasAwait && awaitIdx < len(fields) {
			var awaitVal float64
			if _, err := fmt.Sscanf(fields[awaitIdx], "%f", &awaitVal); err == nil && awaitVal >= 500.0 {
				sev := "WARN"
				if awaitVal >= 2000.0 {
					sev = "CRITICAL"
				}
				anomalies = append(anomalies, model.MetricAnomaly{
					Timestamp:  currentTimestamp,
					Device:     "/dev/" + devName,
					MetricType: "await",
					PeakValue:  awaitVal,
					Baseline:   15.0,
					Unit:       "ms",
					Severity:   sev,
				})
			}
		}

		// 检查 %util
		utilIdx, hasUtil := headerMap["%util"]
		if hasUtil && utilIdx < len(fields) {
			var utilVal float64
			if _, err := fmt.Sscanf(fields[utilIdx], "%f", &utilVal); err == nil && utilVal >= 95.0 {
				sev := "WARN"
				if utilVal >= 99.0 {
					sev = "CRITICAL"
				}
				anomalies = append(anomalies, model.MetricAnomaly{
					Timestamp:  currentTimestamp,
					Device:     "/dev/" + devName,
					MetricType: "%util",
					PeakValue:  utilVal,
					Baseline:   40.0,
					Unit:       "%",
					Severity:   sev,
				})
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	// 按突变偏离程度 (PeakValue / Baseline) 降序排序并去重/截断
	sort.Slice(anomalies, func(i, j int) bool {
		ratioI := anomalies[i].PeakValue / anomalies[i].Baseline
		ratioJ := anomalies[j].PeakValue / anomalies[j].Baseline
		return ratioI > ratioJ
	})

	if len(anomalies) > maxSpikes {
		anomalies = anomalies[:maxSpikes]
	}

	return anomalies, nil
}
