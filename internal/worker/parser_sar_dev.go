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
	Color string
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
	"rxkB/s":   {"接收吞吐", "接收吞吐 (rxkB/s)", "KB/s", "#0284c7"},
	"rxMB/s":   {"接收吞吐", "接收吞吐 (rxMB/s)", "MB/s", "#0284c7"},
	"txkB/s":   {"发送吞吐", "发送吞吐 (txkB/s)", "KB/s", "#f59e0b"},
	"txMB/s":   {"发送吞吐", "发送吞吐 (txMB/s)", "MB/s", "#f59e0b"},
	"rxpck/s":  {"接收PPS", "接收数据包率 (rxpck/s)", "pck/s", "#06b6d4"},
	"txpck/s":  {"发送PPS", "发送数据包率 (txpck/s)", "pck/s", "#f97316"},
	"%ifutil":  {"网卡利用率", "网卡利用率 (%ifutil)", "%", "#8b5cf6"},
	"rxmcst/s": {"其他网络指标", "多播包接收率 (rxmcst/s)", "pck/s", "#10b981"},
	"rxcmp/s":  {"其他网络指标", "压缩包接收率 (rxcmp/s)", "pck/s", "#14b8a6"},
	"txcmp/s":  {"其他网络指标", "压缩包发送率 (txcmp/s)", "pck/s", "#eab308"},
}

var reservedSarWords = map[string]bool{
	"linux":    true,
	"iface":    true,
	"iface:":   true,
	"average:": true,
	"average":  true,
	"平均时间:":    true,
	"平均时间":     true,
	"time":     true,
	"time:":    true,
	"summary":  true,
	"summary:": true,
	"total":    true,
	"kernel":   true,
	"hostname": true,
	"device":   true,
	"network":  true,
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

type sarDevChunkPlan struct {
	Index         int
	StartOffset   int64
	EndOffset     int64
	StartLine     int
	InheritedDate string
	InheritedMap  *sarDevColMapping
	Is12Hour      bool
}

func planSarDevChunks(ctx context.Context, filePath string, fileSize int64, chunkSize int64, maxWorkers int, defaultDate string, initialMapping *sarDevColMapping) []sarDevChunkPlan {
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

	fallbackPlan := []sarDevChunkPlan{{
		Index:         0,
		StartOffset:   0,
		EndOffset:     fileSize,
		StartLine:     1,
		InheritedDate: defaultDate,
		InheritedMap:  initialMapping,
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
	currMapping := initialMapping
	currTimestamp := ""

	plans := make([]sarDevChunkPlan, 0, numWorkers)
	plans = append(plans, sarDevChunkPlan{
		Index:         0,
		StartOffset:   0,
		StartLine:     1,
		InheritedDate: currDate,
		InheritedMap:  currMapping,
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
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, sarDevChunkPlan{
					Index:         nextWorker,
					StartOffset:   lineStartOffset,
					StartLine:     lineStartLine,
					InheritedDate: currDate,
					InheritedMap:  currMapping,
					Is12Hour:      is12Hour,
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
		if len(fields) >= 4 {
			strFields := make([]string, len(fields))
			for fi, f := range fields {
				strFields[fi] = string(f)
			}
			if isSarDevHeaderLine(strFields) {
				currMapping = parseSarDevHeaderMapping(strFields)
				if plans[0].InheritedMap == nil {
					plans[0].InheritedMap = currMapping
				}
				if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
					plans[nextWorker-1].EndOffset = lineStartOffset
					plans = append(plans, sarDevChunkPlan{
						Index:         nextWorker,
						StartOffset:   lineStartOffset,
						StartLine:     lineStartLine,
						InheritedDate: currDate,
						InheritedMap:  currMapping,
						Is12Hour:      is12Hour,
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
				plans = append(plans, sarDevChunkPlan{
					Index:         nextWorker,
					StartOffset:   lineStartOffset,
					StartLine:     lineStartLine,
					InheritedDate: currDate,
					InheritedMap:  currMapping,
					Is12Hour:      is12Hour,
				})
				nextWorker++
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	plans[len(plans)-1].EndOffset = fileSize
	if plans[0].InheritedMap == nil && currMapping != nil {
		plans[0].InheritedMap = currMapping
	}
	return plans
}

// parseSarDevChunkRange 解析指定文件字节区间内的 sar -n DEV 时序数据，具备杂质过滤能力
func parseSarDevChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	matcher *DeviceMatcher,
	initialMapping *sarDevColMapping,
) (*sarDevChunkData, error) {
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

	var reader *bufio.Reader
	var bytesConsumed int64
	linesRead := 0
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
			discarded, consumed, err := ReadPhysicalLine(reader, lineBuf)
			if err != nil {
				return &sarDevChunkData{
					ifaceMetrics:     make(map[string]map[string][]float64),
					ifaceLineNumbers: make(map[string][]int),
					headerSeenCols:   make(map[string]bool),
				}, nil
			}
			bytesConsumed += consumed
			_ = discarded
			linesRead++
		}
	} else {
		reader = bufio.NewReaderSize(file, 256*1024)
	}

	res := &sarDevChunkData{
		ifaceMetrics:     make(map[string]map[string][]float64),
		ifaceLineNumbers: make(map[string][]int),
		headerSeenCols:   make(map[string]bool),
	}

	if initialMapping != nil {
		for col := range initialMapping.colMap {
			res.headerSeenCols[col] = true
		}
	}

	ifaceSeen := make(map[string]bool)
	var (
		currentMapping        = initialMapping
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

		prevCount := len(res.timestamps) - 1

		for iface, metricVals := range currentBlock {
			if !ifaceSeen[iface] {
				ifaceSeen[iface] = true
				res.ifaceOrder = append(res.ifaceOrder, iface)
				res.ifaceMetrics[iface] = make(map[string][]float64)
				res.ifaceLineNumbers[iface] = make([]int, 0)
				// 对此前已记录的时刻前序补齐 0，确保时序严格对齐
				if prevCount > 0 {
					for mKey := range defaultSarDevMetricMap {
						res.ifaceMetrics[iface][mKey] = make([]float64, prevCount)
					}
					for k := 0; k < prevCount; k++ {
						res.ifaceLineNumbers[iface] = append(res.ifaceLineNumbers[iface], 0)
					}
				}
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
		currentTime = ""
	}

	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if endOffset > 0 && endOffset < fileSize && startOffset+bytesConsumed >= endOffset {
			flushBlock()
			break
		}

		lineBytes, consumed, err := ReadPhysicalLine(reader, lineBuf)
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		bytesConsumed += consumed

		line := strings.TrimSpace(string(lineBytes))
		if line == "" {
			continue
		}

		// 1. 尝试提取基准日期 (Linux 5.15 ... 09/16/2026 ...)
		if strings.HasPrefix(strings.ToLower(line), "linux") {
			if fastExtractLinuxDate(line, &currDate) {
				lastHour = -1
			}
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
			if endOffset > 0 && endOffset < fileSize && startOffset+bytesConsumed >= endOffset && len(res.timestamps) > 0 {
				return res, nil
			}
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
		if matcher != nil && matcher.IsActive() && !matcher.Matches(iface) {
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
					if !math.IsNaN(v) && !math.IsInf(v, 0) {
						mMap[mKey] = v
						firstValid = true
						res.headerSeenCols[mKey] = true
					}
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

func isValidInterfaceNameBytes(iface []byte) bool {
	if len(iface) == 0 {
		return false
	}
	c := iface[0]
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
	if BytesEqualFold(iface, []byte("linux")) ||
		BytesEqualFold(iface, []byte("iface")) ||
		BytesEqualFold(iface, []byte("average")) ||
		BytesEqualFold(iface, []byte("average:")) ||
		BytesEqualFold(iface, []byte("time")) ||
		BytesEqualFold(iface, []byte("summary")) ||
		BytesEqualFold(iface, []byte("total")) ||
		BytesEqualFold(iface, []byte("kernel")) ||
		BytesEqualFold(iface, []byte("hostname")) ||
		BytesEqualFold(iface, []byte("device")) ||
		BytesEqualFold(iface, []byte("network")) {
		return false
	}
	return true
}

func fastExtractHour(trimmed []byte) (int, bool) {
	if bytes.HasPrefix(trimmed, []byte("Time:")) {
		trimmed = bytes.TrimSpace(trimmed[5:])
	} else if bytes.HasPrefix(trimmed, []byte("time:")) {
		trimmed = bytes.TrimSpace(trimmed[5:])
	}
	if len(trimmed) < 8 {
		return 0, false
	}
	if trimmed[2] != ':' || trimmed[5] != ':' {
		return 0, false
	}
	h0 := trimmed[0]
	h1 := trimmed[1]
	if h0 < '0' || h0 > '9' || h1 < '0' || h1 > '9' {
		return 0, false
	}
	hh := int(h0-'0')*10 + int(h1-'0')
	if len(trimmed) >= 11 {
		if (trimmed[9] == 'P' || trimmed[9] == 'p') && (trimmed[10] == 'M' || trimmed[10] == 'm') {
			if hh < 12 {
				hh += 12
			}
		} else if (trimmed[9] == 'A' || trimmed[9] == 'a') && (trimmed[10] == 'M' || trimmed[10] == 'm') {
			if hh == 12 {
				hh = 0
			}
		}
	}
	return hh, true
}

type sarChunkDayInfo struct {
	firstHour      int
	lastHour       int
	midnightsCount int
}

func ComputeSarChunkDays(filePath string, chunks []FileChunkRange) ([]int, int, error) {
	n := len(chunks)
	infos := make([]sarChunkDayInfo, n)
	for i := range infos {
		infos[i].firstHour = -1
		infos[i].lastHour = -1
	}

	var wg sync.WaitGroup
	for i, c := range chunks {
		wg.Add(1)
		go func(idx int, chunk FileChunkRange) {
			defer wg.Done()
			f, err := os.Open(filePath)
			if err != nil {
				return
			}
			defer f.Close()

			if _, err := f.Seek(chunk.StartOffset, io.SeekStart); err != nil {
				return
			}
			reader := bufio.NewReaderSize(f, 256*1024)
			lineBuf := make([]byte, 0, 1024)
			var bytesRead int64
			fHour := -1
			lHour := -1
			midnights := 0

			for {
				if chunk.EndOffset > 0 && chunk.StartOffset+bytesRead >= chunk.EndOffset {
					break
				}
				line, consumed, err := ReadPhysicalLine(reader, lineBuf)
				if err != nil && err != io.EOF {
					break
				}
				bytesRead += consumed
				if len(line) == 0 && err == io.EOF {
					break
				}
				trimmed := BytesTrim(line)
				if len(trimmed) >= 8 {
					if hh, ok := fastExtractHour(trimmed); ok {
						if fHour == -1 {
							fHour = hh
						}
						if lHour >= 0 && hh < lHour && (lHour-hh) >= 12 {
							midnights++
						}
						lHour = hh
					}
				}
				if err == io.EOF {
					break
				}
			}
			infos[idx] = sarChunkDayInfo{
				firstHour:      fHour,
				lastHour:       lHour,
				midnightsCount: midnights,
			}
		}(i, c)
	}
	wg.Wait()

	startDays := make([]int, n)
	curDay := 0
	for i := 0; i < n; i++ {
		if i > 0 {
			prevL := infos[i-1].lastHour
			currF := infos[i].firstHour
			if prevL >= 0 && currF >= 0 {
				if currF < prevL && (prevL-currF) >= 12 {
					curDay++
				}
			}
		}
		startDays[i] = curDay
		curDay += infos[i].midnightsCount
	}
	return startDays, curDay, nil
}

func isSarDevHeaderLineBytes(fields [][]byte) bool {
	if len(fields) < 4 {
		return false
	}
	hasIface := false
	hasPckOrKB := false
	for _, f := range fields {
		if BytesEqualFold(f, []byte("iface")) {
			hasIface = true
		} else if bytes.Contains(f, []byte("pck/s")) || bytes.Contains(f, []byte("kb/s")) || bytes.Contains(f, []byte("mb/s")) || bytes.Contains(f, []byte("kB/s")) || bytes.Contains(f, []byte("MB/s")) || bytes.Contains(f, []byte("%ifutil")) {
			hasPckOrKB = true
		}
	}
	return hasIface && hasPckOrKB
}

type sarDevColMappingFast struct {
	ifaceCol   int
	valueCount int
	metricCols [10]int
}

func parseSarDevHeaderMappingFast(fields [][]byte) *sarDevColMappingFast {
	m := &sarDevColMappingFast{
		ifaceCol: -1,
	}
	for i := 0; i < 10; i++ {
		m.metricCols[i] = -1
	}
	for idx, f := range fields {
		if BytesEqualFold(f, []byte("iface")) {
			m.ifaceCol = idx
			continue
		}
		for mIdx, standardKey := range defaultSarDevMetricOrder {
			if BytesEqualFold(f, []byte(standardKey)) {
				m.metricCols[mIdx] = idx
				break
			}
		}
	}
	m.valueCount = len(fields) - m.ifaceCol - 1
	return m
}

func defaultFallbackMappingFast(hasAMPM bool) *sarDevColMappingFast {
	base := 1
	if hasAMPM {
		base = 2
	}
	m := &sarDevColMappingFast{
		ifaceCol:   base,
		valueCount: 8,
	}
	for i := 0; i < 10; i++ {
		m.metricCols[i] = -1
	}
	m.metricCols[0] = base + 3 // rxkB/s
	m.metricCols[1] = -1       // rxMB/s
	m.metricCols[2] = base + 4 // txkB/s
	m.metricCols[3] = -1       // txMB/s
	m.metricCols[4] = base + 1 // rxpck/s
	m.metricCols[5] = base + 2 // txpck/s
	m.metricCols[6] = base + 8 // %ifutil
	m.metricCols[7] = base + 7 // rxmcst/s
	m.metricCols[8] = base + 5 // rxcmp/s
	m.metricCols[9] = base + 6 // txcmp/s
	return m
}

type sarDevChunkFastResult struct {
	reducer     *BoundedTimeSeriesReducer
	seenMetrics [10]bool
	is12Hour    bool
	err         error
}

func parseSarDevChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	initialMapping *sarDevColMappingFast,
	matcher *DeviceMatcher,
	maxTargets int,
	maxMemoryBudget int64,
) (sarDevChunkFastResult, error) {
	var res sarDevChunkFastResult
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
	var valsBuf [10]float64

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 10)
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

	var clockCache chartTimestampCache
	var is12Hour bool
	currMapping := initialMapping
	if state := chartStateFromContext(ctx); state != nil && len(state.header) > 0 {
		fields := make([][]byte, len(state.header))
		for i, f := range state.header {
			fields[i] = []byte(f)
		}
		currMapping = parseSarDevHeaderMappingFast(fields)
	}

	type targetCacheEntry struct {
		nameBytes []byte
		idx       int
	}
	var targetCache [32]targetCacheEntry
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

		// 2. Average / 平均时间 / 注释过滤
		if BytesHasPrefixFold(trimmed, []byte("average")) || BytesHasPrefixFold(trimmed, []byte("平均时间")) || trimmed[0] == '#' {
			if rErr == io.EOF {
				break
			}
			continue
		}

		fieldsBuf = FastSplitFields(trimmed, fieldsBuf)
		if len(fieldsBuf) < 3 {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 表头感知 (前置快速检查：仅包含 IFACE 时才解析表头)
		if (bytes.Contains(trimmed, []byte("IFACE")) || bytes.Contains(trimmed, []byte("iface"))) && isSarDevHeaderLineBytes(fieldsBuf) {
			currMapping = parseSarDevHeaderMappingFast(fieldsBuf)
			for m := 0; m < 10; m++ {
				if currMapping.metricCols[m] >= 0 {
					res.seenMetrics[m] = true
				}
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 4. 时间戳检测
		valueCount := 8
		if currMapping != nil {
			valueCount = currMapping.valueCount
		}
		clockFields := len(fieldsBuf) - valueCount - 1
		tStr, ok := clockCache.extract(trimmed, fieldsBuf, clockFields, &currDate, &lastHour, &is12Hour)
		if !ok {
			if rErr == io.EOF {
				break
			}
			continue
		}

		currentPhysicalLine := chunk.StartLine + linesRead - 1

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

		hasAMPM := false
		if len(fieldsBuf) > 1 {
			if BytesEqualFold(fieldsBuf[1], []byte("am")) || BytesEqualFold(fieldsBuf[1], []byte("pm")) {
				hasAMPM = true
				res.is12Hour = true
			}
		}

		mapping := currMapping
		if mapping == nil || mapping.ifaceCol < 0 {
			mapping = defaultFallbackMappingFast(hasAMPM)
		}

		ifaceCol := len(fieldsBuf) - mapping.valueCount - 1
		offset := ifaceCol - mapping.ifaceCol
		if ifaceCol < 1 || ifaceCol >= len(fieldsBuf) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		ifaceBytes := fieldsBuf[ifaceCol]
		if !isValidInterfaceNameBytes(ifaceBytes) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		if matcher != nil && matcher.IsActive() {
			if !matcher.Matches(string(ifaceBytes)) {
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		hasValidMetric := false
		for m := 0; m < 10; m++ {
			cIdx := mapping.metricCols[m]
			if cIdx >= 0 {
				cIdx += offset
			}
			if cIdx >= 0 && cIdx < len(fieldsBuf) {
				if v, okF := ParseFloatBytes(fieldsBuf[cIdx]); okF {
					valsBuf[m] = v
					hasValidMetric = true
					res.seenMetrics[m] = true
				} else {
					valsBuf[m] = 0
				}
			} else {
				valsBuf[m] = 0
			}
		}

		if hasValidMetric {
			targetIdx := -1
			for i := 0; i < targetCacheCount; i++ {
				if bytes.Equal(targetCache[i].nameBytes, ifaceBytes) {
					targetIdx = targetCache[i].idx
					break
				}
			}
			if targetIdx < 0 {
				ifaceStr := string(ifaceBytes)
				targetIdx = cReducer.GetOrCreateTarget(ifaceStr)
				if targetIdx < 0 {
					res.err = ErrResourceBudgetExceeded
					return res, ErrResourceBudgetExceeded
				}
				if targetCacheCount < len(targetCache) {
					targetCache[targetCacheCount] = targetCacheEntry{
						nameBytes: append([]byte(nil), ifaceBytes...),
						idx:       targetIdx,
					}
					targetCacheCount++
				}
			}
			if err := cReducer.AddSample(targetIdx, currentTS, currentUnix, currentPhysicalLine, valsBuf[:]); err != nil {
				res.err = err
				return res, err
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

	return res, nil
}

func (p *sarDevNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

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

	// 探测基准日期与初始表头列映射
	baseDate := ""
	var initialMapping *sarDevColMapping
	var initialMappingFast *sarDevColMappingFast
	if f, err := os.Open(filePath); err == nil {
		scanner := bufio.NewScanner(io.LimitReader(f, 256*1024))
		for scanner.Scan() {
			line := scanner.Text()
			lineB := scanner.Bytes()
			if baseDate == "" {
				fastExtractLinuxDate(line, &baseDate)
			}
			if initialMapping == nil {
				fields := strings.Fields(line)
				if isSarDevHeaderLine(fields) {
					initialMapping = parseSarDevHeaderMapping(fields)
				}
			}
			if initialMappingFast == nil {
				fBytes := FastSplitFields(lineB, nil)
				if isSarDevHeaderLineBytes(fBytes) {
					initialMappingFast = parseSarDevHeaderMappingFast(fBytes)
				}
			}
			if baseDate != "" && initialMapping != nil && initialMappingFast != nil {
				break
			}
		}
		f.Close()
	}
	if baseDate == "" {
		baseDate = fileInfo.ModTime().Format("2006-01-02")
	}

	useReducer := fileSize >= 32*1024*1024 || pCtx.ForceStreaming || pCtx.BucketCount > 0
	if useReducer {
		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) < 8 {
				return false
			}
			if bytes.Contains(trimmed, []byte("IFACE")) || bytes.Contains(trimmed, []byte("iface")) {
				return true
			}
			return false
		}

		chunkSize := int64(8 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		maxWorkers := runtime.NumCPU()
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 64 {
			maxWorkers = 64
		}
		chunkRanges := PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			chunkStates, startUnix, endUnix, contextErr := scanChartChunkStates(ctx, filePath, chunkRanges, "sar_dev", baseDate)
			if contextErr != nil {
				return nil, contextErr
			}

			numBuckets := maxPoints
			if numBuckets < 500 {
				numBuckets = 500
			}
			globalReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 10)
			if pCtx.MaxTargets > 0 {
				globalReducer.SetMaxTargets(pCtx.MaxTargets)
			}
			if pCtx.MaxMemoryBudget > 0 {
				globalReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
			}

			results := make([]sarDevChunkFastResult, len(chunkRanges))
			deviceMatcher, _ := CompileDeviceMatcher(pCtx.DeviceIncludePattern, pCtx.DeviceExcludePattern)
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				go func(idx int, c FileChunkRange) {
					defer wg.Done()
					workerDate := chunkStates[idx].date
					r, err := parseSarDevChunkFast(context.WithValue(ctx, chartChunkStateKey{}, &chunkStates[idx]), filePath, c, startUnix, endUnix, numBuckets, workerDate, pCtx.StartTime, pCtx.EndTime, initialMappingFast, deviceMatcher, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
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
				for _, iface := range finalTargetOrder {
					tIdx := globalReducer.GetOrCreateTarget(iface)
					if tIdx < 0 {
						return nil, ErrResourceBudgetExceeded
					}
					tSeries, tLines := globalReducer.ExtractTargetSeries(tIdx, globalTimestamps)
					for mIdx, metricKey := range defaultSarDevMetricOrder {
						if !globalSeenMetrics[mIdx] {
							continue
						}
						meta, ok := defaultSarDevMetricMap[metricKey]
						if !ok {
							continue
						}
						series = append(series, model.ChartSeries{
							Name:        fmt.Sprintf("%s %s", iface, meta.Label),
							Group:       meta.Group,
							Target:      iface,
							Metric:      metricKey,
							Unit:        meta.Unit,
							Color:       meta.Color,
							ChartType:   "line",
							Tags:        map[string]string{"iface": iface},
							Data:        tSeries[mIdx],
							LineNumbers: tLines,
						})
					}
				}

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

				rawTotal := int(globalReducer.TotalPoints())
				if rawTotal < len(globalTimestamps) {
					rawTotal = len(globalTimestamps)
				}
				resp := &model.ChartDataResponse{
					Title:       "sar DEV 网卡流量与吞吐性能时序分析",
					Description: "Go 原生流式高性能网卡流量解析引擎，支持接收/发送吞吐、接收/发送数据包速率(PPS)、网卡利用率等多维度呈现",
					XAxis: model.ChartXAxis{
						Label:       "采样时间",
						Type:        "time",
						Data:        globalTimestamps,
						LineNumbers: globalLineNumbers,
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

				resp = FinalizeChartResponse(resp, "sar", len(chunkRanges), maxPoints)

				if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
					resp = filterResponseByGroup(resp, pCtx.TargetGroup)
				}

				return resp, nil
			}
		}
	}

	plans := planSarDevChunks(ctx, filePath, fileSize, 16*1024*1024, 16, baseDate, initialMapping)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	numWorkers := len(plans)
	chunks := make([]*sarDevChunkData, numWorkers)
	deviceMatcher, _ := CompileDeviceMatcher(pCtx.DeviceIncludePattern, pCtx.DeviceExcludePattern)

	if numWorkers == 1 {
		p := plans[0]
		cData, err := parseSarDevChunkRange(ctx, filePath, 0, fileSize, p.StartLine, p.InheritedDate, pCtx.StartTime, pCtx.EndTime, deviceMatcher, p.InheritedMap)
		if err != nil {
			return nil, err
		}
		chunks[0] = cData
	} else {
		var wg sync.WaitGroup
		for _, p := range plans {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wg.Add(1)
			go func(cp sarDevChunkPlan) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[cp.Index] = &sarDevChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseSarDevChunkRange(ctx, filePath, cp.StartOffset, cp.EndOffset, cp.StartLine, cp.InheritedDate, pCtx.StartTime, pCtx.EndTime, deviceMatcher, cp.InheritedMap)
				if err != nil {
					cData = &sarDevChunkData{err: err}
				}
				chunks[cp.Index] = cData
			}(p)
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
				Color:       meta.Color,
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
		TimeFormat: func() string {
			if is12HourGlobal {
				return "12h"
			}
			return "24h"
		}(),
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
	resp = FinalizeChartResponse(resp, "sar", numWorkers, maxPoints)

	// 3. 若指定了目标分组，按分组做列投影切片过滤与突变 Top 100 降序整理
	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
