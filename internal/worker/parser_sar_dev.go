package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"dist-log-analyzer/internal/model"
)

func init() {
	RegisterNativeParser(&sarDevNativeParser{})
}

type sarDevNativeParser struct{}

func (p *sarDevNativeParser) ID() string {
	return "native:sar_dev"
}

func (p *sarDevNativeParser) Name() string {
	return "Go 原生 sar DEV 网卡流量引擎 (内置)"
}

func (p *sarDevNativeParser) Description() string {
	return "Go 原生高性能解析 sar -n DEV 周期性网卡流量指标，自动剔除日志杂质与非目标行；按接收/发送吞吐、数据包速率(PPS)、网卡利用率等维度多分组展示"
}

func (p *sarDevNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:sar_dev" {
		return true
	}
	if rule.ID == "chart_script_sar_dev_default" && (rule.Interpreter == "" || rule.Interpreter == "native:sar_dev") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if (strings.Contains(fLower, "sar") && strings.Contains(fLower, "dev")) ||
		strings.Contains(rNameLower, "sar -n dev") ||
		strings.Contains(rNameLower, "sar dev") {
		return true
	}
	return false
}

// 6 大核心网络性能分组元数据
var defaultSarDevGroups = []model.ChartGroupMeta{
	{ID: "rx_throughput", Name: "接收吞吐", Unit: "KB/s", Description: "各网卡设备每秒接收网络数据量 (rxkB/s, rxMB/s)"},
	{ID: "tx_throughput", Name: "发送吞吐", Unit: "KB/s", Description: "各网卡设备每秒发送网络数据量 (txkB/s, txMB/s)"},
	{ID: "rx_pps", Name: "接收PPS", Unit: "pck/s", Description: "各网卡设备每秒接收数据包速率 (rxpck/s)"},
	{ID: "tx_pps", Name: "发送PPS", Unit: "pck/s", Description: "各网卡设备每秒发送数据包速率 (txpck/s)"},
	{ID: "if_util", Name: "网卡利用率", Unit: "%", Description: "网卡设备带宽利用率百分比 (%ifutil)"},
	{ID: "other_metrics", Name: "其他网络指标", Unit: "pck/s", Description: "多播数据包(rxmcst/s)、压缩包速率(rxcmp/s, txcmp/s)等网络扩展指标"},
}

type sarDevMetricInfo struct {
	Group string
	Label string
	Unit  string
}

var defaultSarDevMetricOrder = []string{
	"rxkB/s", "rxMB/s",
	"txkB/s", "txMB/s",
	"rxpck/s",
	"txpck/s",
	"%ifutil",
	"rxmcst/s",
	"rxcmp/s",
	"txcmp/s",
}

var defaultSarDevMetricMap = map[string]sarDevMetricInfo{
	"rxkB/s":   {"接收吞吐", "接收吞吐 (rxkB/s)", "KB/s"},
	"rxMB/s":   {"接收吞吐", "接收吞吐 (rxMB/s)", "MB/s"},
	"txkB/s":   {"发送吞吐", "发送吞吐 (txkB/s)", "KB/s"},
	"txMB/s":   {"发送吞吐", "发送吞吐 (txMB/s)", "MB/s"},
	"rxpck/s":  {"接收PPS", "接收数据包率 (rxpck/s)", "pck/s"},
	"txpck/s":  {"发送PPS", "发送数据包率 (txpck/s)", "pck/s"},
	"%ifutil":  {"网卡利用率", "网卡利用率 (%ifutil)", "%"},
	"rxmcst/s": {"其他网络指标", "多播包接收率 (rxmcst/s)", "pck/s"},
	"rxcmp/s":  {"其他网络指标", "压缩包接收率 (rxcmp/s)", "pck/s"},
	"txcmp/s":  {"其他网络指标", "压缩包发送率 (txcmp/s)", "pck/s"},
}

var reservedSarWords = map[string]bool{
	"linux":     true,
	"iface":     true,
	"iface:":    true,
	"average:":  true,
	"average":   true,
	"平均时间:":   true,
	"平均时间":    true,
	"time":      true,
	"time:":     true,
	"summary":   true,
	"summary:":  true,
	"total":     true,
	"kernel":    true,
	"hostname":  true,
	"device":    true,
	"network":   true,
}

// isValidInterfaceName 校验网络接口名称合法性，杜绝系统头信息、统计汇总或无效文字被误识别为网卡
func isValidInterfaceName(iface string) bool {
	if len(iface) == 0 {
		return false
	}
	lower := strings.ToLower(iface)
	if reservedSarWords[lower] {
		return false
	}
	c := iface[0]
	// Linux 网卡名通常以字母开头 (如 eth0, ens33, lo, bond0, ib0, veth123, br0, docker0 等)
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
		return false
	}
	for i := 0; i < len(iface); i++ {
		ch := iface[i]
		if ch == '[' || ch == ']' || ch == '(' || ch == ')' || ch == ':' ||
			ch == ';' || ch == ',' || ch == '{' || ch == '}' || ch == '=' || ch == '#' || ch == '/' {
			return false
		}
	}
	return true
}

// isSarDevHeaderLine 判定一行是否为 sar -n DEV 的表头行
func isSarDevHeaderLine(fields []string) bool {
	if len(fields) < 4 {
		return false
	}
	hasIface := false
	hasPckOrKB := false
	for _, f := range fields {
		fLower := strings.ToLower(f)
		if fLower == "iface" {
			hasIface = true
		} else if strings.Contains(fLower, "pck/s") || strings.Contains(fLower, "kb/s") || strings.Contains(fLower, "mb/s") || strings.Contains(fLower, "%ifutil") {
			hasPckOrKB = true
		}
	}
	return hasIface && hasPckOrKB
}

// sarDevColMapping 记录各指标在 fields 数组中的下标索引
type sarDevColMapping struct {
	ifaceCol int
	colMap   map[string]int
}

func parseSarDevHeaderMapping(fields []string) *sarDevColMapping {
	mapping := &sarDevColMapping{
		ifaceCol: -1,
		colMap:   make(map[string]int),
	}
	for idx, f := range fields {
		fLower := strings.ToLower(f)
		if fLower == "iface" {
			mapping.ifaceCol = idx
			continue
		}
		// 标准列匹配
		for standardKey := range defaultSarDevMetricMap {
			if strings.EqualFold(f, standardKey) {
				mapping.colMap[standardKey] = idx
				break
			}
		}
	}
	return mapping
}

// defaultFallbackMapping 提供缺省列映射（兼容首个表头丢失或被杂质吞没的边缘情况）
func defaultFallbackMapping(hasAMPM bool) *sarDevColMapping {
	base := 1
	if hasAMPM {
		base = 2
	}
	return &sarDevColMapping{
		ifaceCol: base, // IFACE
		colMap: map[string]int{
			"rxpck/s":  base + 1,
			"txpck/s":  base + 2,
			"rxkB/s":   base + 3,
			"txkB/s":   base + 4,
			"rxcmp/s":  base + 5,
			"txcmp/s":  base + 6,
			"rxmcst/s": base + 7,
			"%ifutil":  base + 8,
		},
	}
}

type sarDevChunkData struct {
	timestamps       []string
	timeLineNumbers  []int
	ifaceMetrics     map[string]map[string][]float64
	ifaceLineNumbers map[string][]int
	ifaceOrder       []string
	headerSeenCols   map[string]bool
	is12Hour         bool
	err              error
}

// parseSarDevChunkRange 解析指定文件字节区间内的 sar -n DEV 时序数据，具备杂质过滤能力
func parseSarDevChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
) (*sarDevChunkData, error) {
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
			return &sarDevChunkData{
				ifaceMetrics:     make(map[string]map[string][]float64),
				ifaceLineNumbers: make(map[string][]int),
				headerSeenCols:   make(map[string]bool),
			}, nil
		}
		bytesConsumed += int64(len(discarded))
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &sarDevChunkData{
		ifaceMetrics:     make(map[string]map[string][]float64),
		ifaceLineNumbers: make(map[string][]int),
		headerSeenCols:   make(map[string]bool),
	}

	ifaceSeen := make(map[string]bool)
	var (
		currentMapping        *sarDevColMapping
		currentTime           = ""
		currentBlock          = make(map[string]map[string]float64)
		currentBlockLines     = make(map[string]int)
		lastTimeLine          = 0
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

		for iface, metricVals := range currentBlock {
			if !ifaceSeen[iface] {
				ifaceSeen[iface] = true
				res.ifaceOrder = append(res.ifaceOrder, iface)
				res.ifaceMetrics[iface] = make(map[string][]float64)
				res.ifaceLineNumbers[iface] = make([]int, 0)
			}
			ifaceMap := res.ifaceMetrics[iface]
			for mKey, val := range metricVals {
				ifaceMap[mKey] = append(ifaceMap[mKey], val)
			}
			l := lastTimeLine
			if cl, ok := currentBlockLines[iface]; ok && cl > 0 {
				l = cl
			}
			res.ifaceLineNumbers[iface] = append(res.ifaceLineNumbers[iface], l)
		}

		// 为该采样时刻未上报数据的其他已发现网卡补齐 0 值，确保等长对齐
		for _, iface := range res.ifaceOrder {
			if _, ok := currentBlock[iface]; !ok {
				ifaceMap := res.ifaceMetrics[iface]
				for mKey := range defaultSarDevMetricMap {
					if res.headerSeenCols[mKey] {
						ifaceMap[mKey] = append(ifaceMap[mKey], 0.0)
					}
				}
				res.ifaceLineNumbers[iface] = append(res.ifaceLineNumbers[iface], lastTimeLine)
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

		// 1. 尝试提取基准日期 (Linux 5.15 ... 09/16/2026 ...)
		if currDate == "" && strings.HasPrefix(strings.ToLower(line), "linux") {
			fastExtractLinuxDate(line, &currDate)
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
		if len(fields) < 3 {
			continue
		}

		// 3. 表头感知与列映射构建
		if isSarDevHeaderLine(fields) {
			currentMapping = parseSarDevHeaderMapping(fields)
			for col := range currentMapping.colMap {
				res.headerSeenCols[col] = true
			}
			continue
		}

		// 4. 提取时间戳并校验是否有效
		// sar 数据行特征: 首字段必须为有效时间戳 (HH:MM:SS 或前两字段为 HH:MM:SS AM/PM)
		currentPhysicalLine := startLine + linesRead - 1
		tStr, ok := fastExtractTimestamp(line, &currDate, &lastHour)
		if !ok {
			// 过滤非 sar 时序日志行（如 syslog、系统错误、其他命令输出）
			continue
		}

		// 若在分块首部，对齐到首个完整采样时刻
		if !hasSeenFirstTimestamp {
			hasSeenFirstTimestamp = true
			currentTime = tStr
			lastTimeLine = currentPhysicalLine
		}

		// 判定时间是否跨步进入下一个采样时刻
		if tStr != currentTime {
			flushBlock()
			currentTime = tStr
			lastTimeLine = currentPhysicalLine
		}

		// 5. 提取网卡设备名称与数据列
		// 判断是否有 AM/PM 偏移
		hasAMPM := false
		if len(fields) > 1 {
			up1 := strings.ToUpper(fields[1])
			if up1 == "AM" || up1 == "PM" {
				hasAMPM = true
				res.is12Hour = true
			}
		}

		mapping := currentMapping
		if mapping == nil || mapping.ifaceCol < 0 {
			mapping = defaultFallbackMapping(hasAMPM)
		}

		if mapping.ifaceCol >= len(fields) {
			continue
		}

		iface := fields[mapping.ifaceCol]
		if !isValidInterfaceName(iface) {
			continue
		}

		// 6. 提取各指标浮点数值并验证
		// 校验第一个指标列是否能解析为浮点数，若不能说明非有效数据行（杂质过滤）
		firstValid := false
		mMap := make(map[string]float64)

		for mKey, colIdx := range mapping.colMap {
			if colIdx < len(fields) {
				valStr := fields[colIdx]
				if v, err := strconv.ParseFloat(valStr, 64); err == nil {
					mMap[mKey] = v
					firstValid = true
					res.headerSeenCols[mKey] = true
				}
			}
		}

		if firstValid {
			currentBlock[iface] = mMap
			currentBlockLines[iface] = currentPhysicalLine
		}
	}

	flushBlock()
	return res, nil
}

func (p *sarDevNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	filePath := pCtx.TargetFilePath
	fileInfo := pCtx.FileInfo
	if fileInfo == nil {
		fi, err := os.Stat(filePath)
		if err != nil {
			return nil, err
		}
		fileInfo = fi
	}

	fileSize := fileInfo.Size()
	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1500
	}

	// 探测基准日期
	baseDate := ""
	if f, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(io.LimitReader(f, 64*1024))
		for scanner.Scan() {
			line := scanner.Text()
			if fastExtractLinuxDate(line, &baseDate) {
				break
			}
		}
		f.Close()
	}
	if baseDate == "" {
		baseDate = fileInfo.ModTime().Format("2006-01-02")
	}

	// 决定多核并发数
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

	offsets := make([]int64, numWorkers)
	step := fileSize / int64(numWorkers)
	for w := 0; w < numWorkers; w++ {
		offsets[w] = int64(w) * step
	}
	startLines := ComputeChunkStartLines(filePath, offsets)

	chunks := make([]*sarDevChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseSarDevChunkRange(ctx, filePath, 0, fileSize, startLines[0], baseDate, pCtx.StartTime, pCtx.EndTime)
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
					chunks[wIdx] = &sarDevChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseSarDevChunkRange(ctx, filePath, sOff, eOff, startLines[wIdx], baseDate, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &sarDevChunkData{err: err}
				}
				chunks[wIdx] = cData
			}(idx, start, end)
		}
		wg.Wait()
	}

	// 检查并发错误
	for _, c := range chunks {
		if c != nil && c.err != nil {
			return nil, c.err
		}
	}

	// 合并各分块结果 (带全局跨午夜时钟校准)
	var finalTimestamps []string
	var finalTimeLineNumbers []int
	finalHeaderSeenCols := make(map[string]bool)
	var finalIfaceOrder []string
	ifaceSeen := make(map[string]bool)
	finalIfaceMetrics := make(map[string]map[string][]float64)
	finalIfaceLineNumbers := make(map[string][]int)
	is12HourGlobal := false

	calibrator := NewGlobalTimeCalibrator(baseDate)

	for _, c := range chunks {
		if c == nil || len(c.timestamps) == 0 {
			continue
		}
		if c.is12Hour {
			is12HourGlobal = true
		}
		for k := range c.headerSeenCols {
			finalHeaderSeenCols[k] = true
		}
		for _, iface := range c.ifaceOrder {
			if !ifaceSeen[iface] {
				ifaceSeen[iface] = true
				finalIfaceOrder = append(finalIfaceOrder, iface)
				finalIfaceMetrics[iface] = make(map[string][]float64)
				finalIfaceLineNumbers[iface] = make([]int, 0)
				for metricKey := range defaultSarDevMetricMap {
					finalIfaceMetrics[iface][metricKey] = make([]float64, 0)
				}
			}
		}
	}

	// 拼接各分块中每个网卡的指标序列与物理行号 (实施精准时间窗口过滤与时钟对齐)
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
			for _, iface := range finalIfaceOrder {
				ifaceChunkMetrics := c.ifaceMetrics[iface]
				targetIfaceMap := finalIfaceMetrics[iface]
				for metricKey := range defaultSarDevMetricMap {
					if !finalHeaderSeenCols[metricKey] {
						continue
					}
					if ifaceChunkMetrics != nil && i < len(ifaceChunkMetrics[metricKey]) {
						targetIfaceMap[metricKey] = append(targetIfaceMap[metricKey], ifaceChunkMetrics[metricKey][i])
					} else {
						targetIfaceMap[metricKey] = append(targetIfaceMap[metricKey], 0)
					}
				}
				if c.ifaceLineNumbers != nil && i < len(c.ifaceLineNumbers[iface]) {
					finalIfaceLineNumbers[iface] = append(finalIfaceLineNumbers[iface], c.ifaceLineNumbers[iface][i])
				} else {
					finalIfaceLineNumbers[iface] = append(finalIfaceLineNumbers[iface], 0)
				}
			}
		}
	}

	// 构建存在于日志中的核心网络性能分组 Series 列表
	var series []model.ChartSeries
	sort.Strings(finalIfaceOrder)

	for _, iface := range finalIfaceOrder {
		devData := finalIfaceMetrics[iface]
		for _, metricKey := range defaultSarDevMetricOrder {
			meta, ok := defaultSarDevMetricMap[metricKey]
			if !ok {
				continue
			}

			// 日志中没有的指标项不要展示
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
			if lines, okL := finalIfaceLineNumbers[iface]; okL && len(lines) >= len(vals) {
				seriesLines = lines[:len(vals)]
			}

			series = append(series, model.ChartSeries{
				Name:        fmt.Sprintf("%s %s", iface, meta.Label),
				Group:       meta.Group,
				Target:      iface,
				Metric:      metricKey,
				Unit:        meta.Unit,
				ChartType:   "line",
				Tags:        map[string]string{"iface": iface},
				Data:        vals,
				LineNumbers: seriesLines,
			})
		}
	}

	// 仅保留存在实际 Series 的活跃分组，日志中没有该维度指标的分组不予展示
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

	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultSarDevGroups {
		if activeGroups[g.Name] {
			gCopy := g
			if mList := groupMetricNames[g.Name]; len(mList) > 0 {
				gCopy.Description = fmt.Sprintf("各网卡设备%s (%s)", g.Name, strings.Join(mList, ", "))
			}
			if u := groupUnits[g.Name]; u != "" {
				gCopy.Unit = u
			}
			finalGroups = append(finalGroups, gCopy)
		}
	}

	rawTotal := len(finalTimestamps)
	resp := &model.ChartDataResponse{
		Title:       "sar DEV 网卡流量与吞吐性能时序分析",
		Description: "Go 原生流式高性能网卡流量解析引擎，支持接收/发送吞吐、接收/发送数据包速率(PPS)、网卡利用率等多维度呈现",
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
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生 sar 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 sar 引擎 (多核并行 %d核并发, %d点)", numWorkers, rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}

	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}

	// 3. 若指定了目标分组，按分组做列投影切片过滤与突变 Top 100 降序整理
	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
