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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

type ipcsNativeParser struct{}

func (p *ipcsNativeParser) ID() string {
	return "native:ipcs"
}

func (p *ipcsNativeParser) Name() string {
	return "Go 原生 ipcs 进程间通信引擎 (内置)"
}

func (p *ipcsNativeParser) Description() string {
	return "内核级高性能流式解析 ipcs 周期性时序数据，深度过滤杂质干扰，按全局总量、共享内存(段数/容量/连接)、信号量集与消息队列 4 核心维度聚合分析"
}

func (p *ipcsNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:ipcs" {
		return true
	}
	if rule.ID == "chart_script_ipcs_default" && (rule.Interpreter == "" || rule.Interpreter == "native:ipcs") {
		return true
	}

	fLower := strings.ToLower(filePath)
	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(fLower, "ipcs") || strings.Contains(rNameLower, "ipcs") || strings.Contains(rNameLower, "进程间通信") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&ipcsNativeParser{})
}

// 4 大核心性能分析分组定义
var defaultIpcsGroups = []model.ChartGroupMeta{
	{ID: "ipc_overview", Name: "IPC资源总量概览", Unit: "count/MB", Description: "全系统共享内存容量与段数、信号量集与信号量数、消息队列及积压消息总览"},
	{ID: "shared_memory", Name: "共享内存段与容量", Unit: "MB", Description: "各用户及系统总量的共享内存分配大小 (MB)、段数量及当前挂载进程连接数"},
	{ID: "semaphores", Name: "信号量集与数量", Unit: "sets/sems", Description: "各用户及系统总量的信号量集数组数量与内部信号量总数"},
	{ID: "message_queues", Name: "消息队列与积压", Unit: "msgs/KB", Description: "各用户及系统总量的消息队列数量、队列已用字节 (KB) 及消息积压条数"},
}

var (
	ipcsSummarySegsRegex   = regexp.MustCompile(`(?i)segments\s+allocated\s+(\d+)`)
	ipcsSummaryPagesRegex  = regexp.MustCompile(`(?i)pages\s+allocated\s+(\d+)`)
	ipcsSummaryArraysRegex = regexp.MustCompile(`(?i)used\s+arrays\s*=\s*(\d+)`)
	ipcsSummarySemsRegex   = regexp.MustCompile(`(?i)allocated\s+semaphores\s*=\s*(\d+)`)
	ipcsSummaryQueuesRegex = regexp.MustCompile(`(?i)allocated\s+queues\s*=\s*(\d+)`)
	ipcsSummarySpaceRegex  = regexp.MustCompile(`(?i)used\s+space\s*=\s*(\d+)`)
	ipcsSummaryMsgsRegex   = regexp.MustCompile(`(?i)used\s+headers\s*=\s*(\d+)`)
)

func isNonIpcsDateNoiseLine(lower string) bool {
	noiseKeywords := []string{
		"kernel:", "systemd", "cron", "[error]", "[warn]", "[info]", "[debug]",
		"[fatal]", "exception", "failed", "error:", "sshd", "audit", "pam_unix",
		"while true", "sleep ", "cat ", "ipcs", "grep ",
	}
	for _, kw := range noiseKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// extractIpcsTimestamp 从类似 [ date: $(date) ]、[date: ...] 或纯时间行中提取标准时序时间戳
func extractIpcsTimestamp(line string, currDate *string, lastHour *int) (string, bool) {
	lineTrim := strings.TrimSpace(line)
	lower := strings.ToLower(lineTrim)
	if isNonIpcsDateNoiseLine(lower) {
		return "", false
	}
	return ParseHeaderOrCommentTimestamp(lineTrim, currDate, lastHour, nil)
}

// fastExtractIpcsTimestampBytes 零拷贝纯字节快速提取时间戳，消除 1.3M 次正则开销
func fastExtractIpcsTimestampBytes(line []byte, currDate *string, lastHour *int) (string, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) < 19 {
		return "", false
	}
	// Case 1: [ date: YYYY-MM-DD HH:MM:SS ]
	if trimmed[0] == '[' {
		idx := bytes.Index(trimmed, []byte("date:"))
		if idx >= 0 {
			tsBytes := bytes.TrimSpace(trimmed[idx+5:])
			if len(tsBytes) > 0 && tsBytes[len(tsBytes)-1] == ']' {
				tsBytes = bytes.TrimSpace(tsBytes[:len(tsBytes)-1])
			}
			if len(tsBytes) >= 19 && tsBytes[4] == '-' && tsBytes[7] == '-' && tsBytes[10] == ' ' && tsBytes[13] == ':' && tsBytes[16] == ':' {
				tsStr := string(tsBytes[:19])
				if currDate != nil {
					*currDate = tsStr[:10]
				}
				if lastHour != nil {
					*lastHour = int(tsBytes[11]-'0')*10 + int(tsBytes[12]-'0')
				}
				return tsStr, true
			}
		}
	}
	// Case 2: standard ISO datetime "YYYY-MM-DD HH:MM:SS"
	if len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-' && trimmed[10] == ' ' && trimmed[13] == ':' && trimmed[16] == ':' {
		tsStr := string(trimmed[:19])
		if currDate != nil {
			*currDate = tsStr[:10]
		}
		if lastHour != nil {
			*lastHour = int(trimmed[11]-'0')*10 + int(trimmed[12]-'0')
		}
		return tsStr, true
	}
	// Fallback to general parser if needed
	return extractIpcsTimestamp(string(trimmed), currDate, lastHour)
}

const (
	ipcsSecNone = iota
	ipcsSecMsg
	ipcsSecShm
	ipcsSecSem
)

type ipcsRawSample struct {
	Timestamp  string
	LineNumber int

	// System overview (最终对外导出的MB/KB及数量)
	ShmTotalMb       float64
	ShmSegments      float64
	ShmTotalNattch   float64
	SemArrays        float64
	SemTotalNsems    float64
	MsgQueues        float64
	MsgTotalKb       float64
	MsgTotalMessages float64

	// 原始精确字节累加器 (杜绝小段提前四舍五入导致的系统级严重失真)
	rawShmBytes    float64
	rawShmSegments float64
	rawShmNattch   float64
	hasTableShm    bool

	rawSemArrays float64
	rawSemNsems  float64
	hasTableSem  bool

	rawMsgQueues   float64
	rawMsgBytes    float64
	rawMsgMessages float64
	hasTableMsg    bool

	// 汇总行暂存器 (支持 ipcs -u / status 汇总格式)
	summaryShmSegments float64
	summaryShmBytes    float64
	hasSummaryShm      bool

	summarySemArrays float64
	summarySemNsems  float64
	hasSummarySem    bool

	summaryMsgQueues   float64
	summaryMsgBytes    float64
	summaryMsgMessages float64
	hasSummaryMsg      bool

	// Per Owner: map[owner]value
	OwnerShmMb       map[string]float64
	OwnerShmSegments map[string]float64
	OwnerShmNattch   map[string]float64
	ownerRawShmBytes map[string]float64

	OwnerSemArrays map[string]float64
	OwnerSemNsems  map[string]float64

	OwnerMsgQueues   map[string]float64
	OwnerMsgKb       map[string]float64
	OwnerMsgMessages map[string]float64
	ownerRawMsgBytes map[string]float64
}

func newIpcsRawSample(ts string, line int) *ipcsRawSample {
	return &ipcsRawSample{
		Timestamp:        ts,
		LineNumber:       line,
		OwnerShmMb:       make(map[string]float64),
		OwnerShmSegments: make(map[string]float64),
		OwnerShmNattch:   make(map[string]float64),
		ownerRawShmBytes: make(map[string]float64),
		OwnerSemArrays:   make(map[string]float64),
		OwnerSemNsems:    make(map[string]float64),
		OwnerMsgQueues:   make(map[string]float64),
		OwnerMsgKb:       make(map[string]float64),
		OwnerMsgMessages: make(map[string]float64),
		ownerRawMsgBytes: make(map[string]float64),
	}
}

type ipcsChunkData struct {
	samples   []*ipcsRawSample
	allOwners map[string]bool
	err       error
}

type ipcsChunkPlan struct {
	Index         int
	StartOffset   int64
	EndOffset     int64
	StartLine     int
	InheritedDate string
	LastHour      int
}

func planIpcsChunks(
	ctx context.Context,
	filePath string,
	fileSize int64,
	chunkSize int64,
	maxWorkers int,
	baseDate string,
) ([]ipcsChunkPlan, error) {
	chunkSize = getEffectiveChunkSize(chunkSize)
	if maxWorkers <= 0 {
		maxWorkers = 8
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
		return []ipcsChunkPlan{{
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

	plans := []ipcsChunkPlan{{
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
		if _, ok := extractIpcsTimestamp(lineStr, &currDate, &lastHour); ok {
			if nextWorker < numWorkers && lineStartOffset >= targetOffsets[nextWorker] {
				plans[nextWorker-1].EndOffset = lineStartOffset
				plans = append(plans, ipcsChunkPlan{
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

func parseIpcsChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
	lastHourInit int,
	startTimeWindow, endTimeWindow string,
) (*ipcsChunkData, error) {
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

	res := &ipcsChunkData{
		samples:   make([]*ipcsRawSample, 0, 512),
		allOwners: make(map[string]bool),
	}

	var (
		currentSample         *ipcsRawSample
		currSection           = ipcsSecNone
		hasSeenFirstTimestamp = (startOffset == 0)
	)

	flushSample := func() {
		if currentSample == nil {
			return
		}

		// 1. 共享内存 (Shm) 聚合结算：表格行优先；若无表格行则采纳汇总行；保留完整字节累加
		if currentSample.hasTableShm {
			currentSample.ShmSegments = currentSample.rawShmSegments
			currentSample.ShmTotalMb = math.Round((currentSample.rawShmBytes/(1024.0*1024.0))*100) / 100
			currentSample.ShmTotalNattch = currentSample.rawShmNattch
			for o, b := range currentSample.ownerRawShmBytes {
				currentSample.OwnerShmMb[o] = math.Round((b/(1024.0*1024.0))*100) / 100
			}
		} else if currentSample.hasSummaryShm {
			currentSample.ShmSegments = currentSample.summaryShmSegments
			currentSample.ShmTotalMb = math.Round((currentSample.summaryShmBytes/(1024.0*1024.0))*100) / 100
		}

		// 2. 信号量集 (Sem) 聚合结算
		if currentSample.hasTableSem {
			currentSample.SemArrays = currentSample.rawSemArrays
			currentSample.SemTotalNsems = currentSample.rawSemNsems
		} else if currentSample.hasSummarySem {
			currentSample.SemArrays = currentSample.summarySemArrays
			currentSample.SemTotalNsems = currentSample.summarySemNsems
		}

		// 3. 消息队列 (Msg) 聚合结算
		if currentSample.hasTableMsg {
			currentSample.MsgQueues = currentSample.rawMsgQueues
			currentSample.MsgTotalKb = math.Round((currentSample.rawMsgBytes/1024.0)*100) / 100
			currentSample.MsgTotalMessages = currentSample.rawMsgMessages
			for o, b := range currentSample.ownerRawMsgBytes {
				currentSample.OwnerMsgKb[o] = math.Round((b/1024.0)*100) / 100
			}
		} else if currentSample.hasSummaryMsg {
			currentSample.MsgQueues = currentSample.summaryMsgQueues
			currentSample.MsgTotalKb = math.Round((currentSample.summaryMsgBytes/1024.0)*100) / 100
			currentSample.MsgTotalMessages = currentSample.summaryMsgMessages
		}

		res.samples = append(res.samples, currentSample)
		for o := range currentSample.OwnerShmMb {
			res.allOwners[o] = true
		}
		for o := range currentSample.OwnerSemArrays {
			res.allOwners[o] = true
		}
		for o := range currentSample.OwnerMsgQueues {
			res.allOwners[o] = true
		}
		currentSample = nil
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

		// 检查时间戳
		if ts, ok := extractIpcsTimestamp(line, &currDate, &lastHour); ok {
			if currentSample != nil && ts != currentSample.Timestamp {
				flushSample()
				currentSample = newIpcsRawSample(ts, currentPhysicalLine)
			} else if currentSample == nil {
				currentSample = newIpcsRawSample(ts, currentPhysicalLine)
			}
			hasSeenFirstTimestamp = true
			lowerLine := strings.ToLower(line)
			if strings.Contains(lowerLine, "shared memory") || strings.Contains(line, "共享内存") {
				currSection = ipcsSecShm
			} else if strings.Contains(lowerLine, "semaphore") || strings.Contains(line, "信号量") {
				currSection = ipcsSecSem
			} else if strings.Contains(lowerLine, "message queues") || strings.Contains(line, "消息队列") {
				currSection = ipcsSecMsg
			} else {
				currSection = ipcsSecNone
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		if !hasSeenFirstTimestamp || currentSample == nil {
			if rErr == io.EOF {
				break
			}
			continue
		}

		lower := strings.ToLower(line)

		// 快速过滤非 ipcs 杂质日志
		if isNonIpcsDateNoiseLine(lower) ||
			strings.Contains(lower, "trace") || strings.Contains(lower, "warning") ||
			strings.Contains(lower, "segmentation fault") || strings.Contains(lower, "oom-killer") {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 1. 检查段落标题切换
		if strings.Contains(lower, "message queues") || strings.Contains(line, "消息队列") {
			currSection = ipcsSecMsg
			if rErr == io.EOF {
				break
			}
			continue
		}
		if strings.Contains(lower, "shared memory") || strings.Contains(line, "共享内存") {
			currSection = ipcsSecShm
			if rErr == io.EOF {
				break
			}
			continue
		}
		if strings.Contains(lower, "semaphore arrays") || strings.Contains(lower, "semaphore status") || strings.Contains(line, "信号量") {
			currSection = ipcsSecSem
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 2. 表头行过滤
		if strings.HasPrefix(lower, "key ") || strings.HasPrefix(line, "键 ") {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 汇总模式兼容解析 (如 ipcs -u，严格拒绝 NaN 与 Inf)
		if m := ipcsSummarySegsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summaryShmSegments = v
				currentSample.hasSummaryShm = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummaryPagesRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summaryShmBytes = v * 4096.0
				currentSample.hasSummaryShm = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummaryArraysRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summarySemArrays = v
				currentSample.hasSummarySem = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummarySemsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summarySemNsems = v
				currentSample.hasSummarySem = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummaryQueuesRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summaryMsgQueues = v
				currentSample.hasSummaryMsg = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummarySpaceRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summaryMsgBytes = v
				currentSample.hasSummaryMsg = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}
		if m := ipcsSummaryMsgsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
				currentSample.summaryMsgMessages = v
				currentSample.hasSummaryMsg = true
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		fields := strings.Fields(line)

		// 4. 标准表格数据行提取 (严格校验非负有限值，累加原始精确字节)
		switch currSection {
		case ipcsSecShm:
			// 格式: key shmid owner perms bytes nattch [status]
			if len(fields) >= 6 {
				shmid, err1 := strconv.ParseInt(fields[1], 10, 64)
				bytesVal, err2 := strconv.ParseFloat(fields[4], 64)
				nattchVal, err3 := strconv.ParseFloat(fields[5], 64)
				if err1 == nil && err2 == nil && err3 == nil &&
					!math.IsNaN(bytesVal) && !math.IsInf(bytesVal, 0) && bytesVal >= 0 &&
					!math.IsNaN(nattchVal) && !math.IsInf(nattchVal, 0) && nattchVal >= 0 &&
					shmid >= 0 {
					owner := fields[2]
					currentSample.hasTableShm = true
					currentSample.rawShmSegments++
					currentSample.rawShmBytes += bytesVal
					currentSample.rawShmNattch += nattchVal

					currentSample.ownerRawShmBytes[owner] += bytesVal
					currentSample.OwnerShmSegments[owner]++
					currentSample.OwnerShmNattch[owner] += nattchVal
				}
			}
		case ipcsSecSem:
			// 格式: key semid owner perms nsems
			if len(fields) >= 5 {
				semid, err1 := strconv.ParseInt(fields[1], 10, 64)
				nsems, err2 := strconv.ParseFloat(fields[4], 64)
				if err1 == nil && err2 == nil &&
					!math.IsNaN(nsems) && !math.IsInf(nsems, 0) && nsems >= 0 &&
					semid >= 0 {
					owner := fields[2]
					currentSample.hasTableSem = true
					currentSample.rawSemArrays++
					currentSample.rawSemNsems += nsems

					currentSample.OwnerSemArrays[owner]++
					currentSample.OwnerSemNsems[owner] += nsems
				}
			}
		case ipcsSecMsg:
			// 格式: key msqid owner perms used-bytes messages
			if len(fields) >= 6 {
				msqid, err1 := strconv.ParseInt(fields[1], 10, 64)
				usedBytes, err2 := strconv.ParseFloat(fields[4], 64)
				msgs, err3 := strconv.ParseFloat(fields[5], 64)
				if err1 == nil && err2 == nil && err3 == nil &&
					!math.IsNaN(usedBytes) && !math.IsInf(usedBytes, 0) && usedBytes >= 0 &&
					!math.IsNaN(msgs) && !math.IsInf(msgs, 0) && msgs >= 0 &&
					msqid >= 0 {
					owner := fields[2]
					currentSample.hasTableMsg = true
					currentSample.rawMsgQueues++
					currentSample.rawMsgBytes += usedBytes
					currentSample.rawMsgMessages += msgs

					currentSample.OwnerMsgQueues[owner]++
					currentSample.ownerRawMsgBytes[owner] += usedBytes
					currentSample.OwnerMsgMessages[owner] += msgs
				}
			}
		}

		if rErr == io.EOF {
			break
		}
	}
	flushSample()

	return res, nil
}

type ipcsOwnerAcc struct {
	name        string
	nameBytes   []byte
	rawShmBytes float64
	shmSegments float64
	shmNattch   float64
	semArrays   float64
	semNsems    float64
	msgQueues   float64
	rawMsgBytes float64
	msgMessages float64
}

func isNonIpcsDateNoiseLineBytes(lower []byte) bool {
	if len(lower) == 0 {
		return false
	}
	c := lower[0]
	// Fast rejection: data rows (hex key 0x..., numbers, indentation, hyphens) are never system noise
	if (c >= '0' && c <= '9') || c == ' ' || c == '\t' || c == '-' {
		return false
	}
	noiseKeywords := [][]byte{
		[]byte("kernel:"), []byte("systemd"), []byte("cron"), []byte("[error]"), []byte("[warn]"), []byte("[info]"), []byte("[debug]"),
		[]byte("[fatal]"), []byte("exception"), []byte("failed"), []byte("error:"), []byte("sshd"), []byte("audit"), []byte("pam_unix"),
		[]byte("while true"), []byte("sleep "), []byte("cat "), []byte("grep "),
	}
	for _, kw := range noiseKeywords {
		if bytes.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func parseIpcsChunkFast(
	ctx context.Context,
	filePath string,
	chunk FileChunkRange,
	startUnix, endUnix int64,
	numBuckets int,
	baseDate string,
	startTimeWindow, endTimeWindow string,
	maxTargets int,
	maxMemoryBudget int64,
) (*BoundedTimeSeriesReducer, map[string]bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()

	if _, err := file.Seek(chunk.StartOffset, io.SeekStart); err != nil {
		return nil, nil, err
	}

	reader := bufio.NewReaderSize(file, 256*1024)
	lineBuf := make([]byte, 0, 4096)
	fieldsBuf := make([][]byte, 0, 32)

	cReducer := newReducerForContext(ctx, startUnix, endUnix, numBuckets, 8)
	if maxTargets > 0 {
		cReducer.SetMaxTargets(maxTargets)
	}
	if maxMemoryBudget > 0 {
		cReducer.SetMaxMemoryBudget(maxMemoryBudget)
	}
	targetSystemIdx := cReducer.GetOrCreateTarget("system")
	if targetSystemIdx < 0 {
		return nil, nil, ErrResourceBudgetExceeded
	}
	targetTotalIdx := cReducer.GetOrCreateTarget("total")
	if targetTotalIdx < 0 {
		return nil, nil, ErrResourceBudgetExceeded
	}

	allOwners := make(map[string]bool)
	ownerAccs := make([]ipcsOwnerAcc, 0, 16)

	currDate := baseDate
	lastHour := -1

	var (
		hasCurrentSample  bool
		currentTS         string
		currentSampleLine int
		currSection       = ipcsSecNone

		rawShmBytes    float64
		rawShmSegments float64
		rawShmNattch   float64
		hasTableShm    bool

		rawSemArrays float64
		rawSemNsems  float64
		hasTableSem  bool

		rawMsgQueues   float64
		rawMsgBytes    float64
		rawMsgMessages float64
		hasTableMsg    bool

		summaryShmSegments float64
		summaryShmBytes    float64
		hasSummaryShm      bool

		summarySemArrays float64
		summarySemNsems  float64
		hasSummarySem    bool

		summaryMsgQueues   float64
		summaryMsgBytes    float64
		summaryMsgMessages float64
		hasSummaryMsg      bool
	)

	systemVals := make([]float64, 8)
	ownerVals := make([]float64, 8)

	flushSample := func() error {
		if !hasCurrentSample {
			return nil
		}

		if IsTimestampInWindow(currentTS, startTimeWindow, endTimeWindow) && cReducer.wantsSample(currentTS) {
			shmTotalMb := 0.0
			shmSegments := 0.0
			shmTotalNattch := 0.0
			if hasTableShm {
				shmSegments = rawShmSegments
				shmTotalMb = math.Round((rawShmBytes/(1024.0*1024.0))*100) / 100
				shmTotalNattch = rawShmNattch
			} else if hasSummaryShm {
				shmSegments = summaryShmSegments
				shmTotalMb = math.Round((summaryShmBytes/(1024.0*1024.0))*100) / 100
			}

			semArrays := 0.0
			semTotalNsems := 0.0
			if hasTableSem {
				semArrays = rawSemArrays
				semTotalNsems = rawSemNsems
			} else if hasSummarySem {
				semArrays = summarySemArrays
				semTotalNsems = summarySemNsems
			}

			msgQueues := 0.0
			msgTotalKb := 0.0
			msgTotalMessages := 0.0
			if hasTableMsg {
				msgQueues = rawMsgQueues
				msgTotalKb = math.Round((rawMsgBytes/1024.0)*100) / 100
				msgTotalMessages = rawMsgMessages
			} else if hasSummaryMsg {
				msgQueues = summaryMsgQueues
				msgTotalKb = math.Round((summaryMsgBytes/1024.0)*100) / 100
				msgTotalMessages = summaryMsgMessages
			}

			systemVals[0] = shmTotalMb
			systemVals[1] = shmSegments
			systemVals[2] = shmTotalNattch
			systemVals[3] = semArrays
			systemVals[4] = semTotalNsems
			systemVals[5] = msgQueues
			systemVals[6] = msgTotalKb
			systemVals[7] = msgTotalMessages

			u := fastParseTSUnix(currentTS, 0)
			cReducer.totalPoints++
			if err := cReducer.AddSample(targetSystemIdx, currentTS, u, currentSampleLine, systemVals); err != nil {
				return err
			}
			if err := cReducer.AddSample(targetTotalIdx, currentTS, u, currentSampleLine, systemVals); err != nil {
				return err
			}

			for i := 0; i < len(ownerAccs); i++ {
				acc := &ownerAccs[i]
				ownerVals[0] = 0
				ownerVals[1] = 0
				ownerVals[2] = 0
				ownerVals[3] = 0
				ownerVals[4] = 0
				ownerVals[5] = 0
				ownerVals[6] = 0
				ownerVals[7] = 0

				if acc.rawShmBytes > 0 || acc.shmSegments > 0 {
					ownerVals[0] = math.Round((acc.rawShmBytes/(1024.0*1024.0))*100) / 100
					ownerVals[1] = acc.shmSegments
					ownerVals[2] = acc.shmNattch
				}
				if acc.semArrays > 0 || acc.semNsems > 0 {
					ownerVals[3] = acc.semArrays
					ownerVals[4] = acc.semNsems
				}
				if acc.rawMsgBytes > 0 || acc.msgQueues > 0 || acc.msgMessages > 0 {
					ownerVals[5] = acc.msgQueues
					ownerVals[6] = math.Round((acc.rawMsgBytes/1024.0)*100) / 100
					ownerVals[7] = acc.msgMessages
				}
				oIdx := cReducer.GetOrCreateTarget(acc.name)
				if oIdx < 0 {
					return ErrResourceBudgetExceeded
				}
				if err := cReducer.AddSample(oIdx, currentTS, u, currentSampleLine, ownerVals); err != nil {
					return err
				}
			}

		}
		// Reset for next sample
		hasCurrentSample = false
		hasTableShm = false
		rawShmBytes = 0
		rawShmSegments = 0
		rawShmNattch = 0
		hasSummaryShm = false
		summaryShmSegments = 0
		summaryShmBytes = 0

		hasTableSem = false
		rawSemArrays = 0
		rawSemNsems = 0
		hasSummarySem = false
		summarySemArrays = 0
		summarySemNsems = 0

		hasTableMsg = false
		rawMsgQueues = 0
		rawMsgBytes = 0
		rawMsgMessages = 0
		hasSummaryMsg = false
		summaryMsgQueues = 0
		summaryMsgBytes = 0
		summaryMsgMessages = 0

		ownerAccs = ownerAccs[:0]
		return nil
	}

	getOrCreateOwnerAccBytes := func(ownerBytes []byte) *ipcsOwnerAcc {
		for i := range ownerAccs {
			if bytes.Equal(ownerAccs[i].nameBytes, ownerBytes) {
				return &ownerAccs[i]
			}
		}
		ownerStr := string(ownerBytes)
		// Charge retained unique owners once. The per-snapshot accumulator slice is
		// reused; charging every flush would incorrectly bound total allocations.
		if !allOwners[ownerStr] && (len(allOwners) >= cReducer.MaxTargets-2 || !cReducer.reserve(int64(256+2*len(ownerBytes)))) {
			return nil
		}
		allOwners[ownerStr] = true
		ownerAccs = append(ownerAccs, ipcsOwnerAcc{
			name:      ownerStr,
			nameBytes: append([]byte(nil), ownerBytes...),
		})
		return &ownerAccs[len(ownerAccs)-1]
	}

	getOrCreateOwnerAcc := func(owner string) *ipcsOwnerAcc { return getOrCreateOwnerAccBytes([]byte(owner)) }

	var bytesConsumed int64
	linesRead := 0

	for {
		linesRead++
		if linesRead&0x7FF == 0 && ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if chunk.EndOffset > 0 && chunk.StartOffset+bytesConsumed >= chunk.EndOffset {
			break
		}

		lineBytes, nConsumed, rErr := ReadPhysicalLine(reader, lineBuf)
		if rErr != nil && rErr != io.EOF {
			return nil, nil, rErr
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
		if trimmed[0] == '[' || (len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-') || bytes.Contains(trimmed, []byte("------")) {
			if ts, ok := fastExtractIpcsTimestampBytes(trimmed, &currDate, &lastHour); ok {
				if hasCurrentSample && ts != currentTS {
					if err := flushSample(); err != nil {
						return nil, nil, err
					}
					hasCurrentSample = false
				}
				if !hasCurrentSample {
					hasCurrentSample = true
					currentTS = ts
					currentSampleLine = currentPhysicalLine
				}
				if bytes.Contains(trimmed, []byte("Shared Memory")) || bytes.Contains(trimmed, []byte("共享内存")) {
					currSection = ipcsSecShm
				} else if bytes.Contains(trimmed, []byte("Semaphore")) || bytes.Contains(trimmed, []byte("信号量")) {
					currSection = ipcsSecSem
				} else if bytes.Contains(trimmed, []byte("Message Queues")) || bytes.Contains(trimmed, []byte("消息队列")) {
					currSection = ipcsSecMsg
				} else {
					currSection = ipcsSecNone
				}
				if rErr == io.EOF {
					break
				}
				continue
			}
		}

		if !hasCurrentSample {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 快速路径：表格数据行首字符必然为十六进制或十进制数字 (0x... 或 1-9)，直接解析并跳过所有正则与子串搜索
		c0 := trimmed[0]
		if (c0 >= '0' && c0 <= '9') && (len(trimmed) < 19 || trimmed[4] != '-') {
			if !IsTimestampInWindow(currentTS, startTimeWindow, endTimeWindow) || !cReducer.wantsSample(currentTS) {
				if rErr == io.EOF {
					break
				}
				continue
			}

			fieldsBuf = FastSplitFields(trimmed, fieldsBuf[:0])
			switch currSection {
			case ipcsSecShm:
				if len(fieldsBuf) >= 6 {
					bytesVal, ok2 := ParseFloatBytes(fieldsBuf[4])
					nattchVal, ok3 := ParseFloatBytes(fieldsBuf[5])
					if ok2 && ok3 &&
						!math.IsNaN(bytesVal) && !math.IsInf(bytesVal, 0) && bytesVal >= 0 &&
						!math.IsNaN(nattchVal) && !math.IsInf(nattchVal, 0) && nattchVal >= 0 {
						ownerBytes := fieldsBuf[2]
						hasTableShm = true
						rawShmSegments++
						rawShmBytes += bytesVal
						rawShmNattch += nattchVal

						acc := getOrCreateOwnerAccBytes(ownerBytes)
						if acc == nil {
							return nil, nil, ErrResourceBudgetExceeded
						}
						acc.shmSegments++
						acc.rawShmBytes += bytesVal
						acc.shmNattch += nattchVal
					}
				}
			case ipcsSecSem:
				if len(fieldsBuf) >= 5 {
					nsems, ok2 := ParseFloatBytes(fieldsBuf[4])
					if ok2 && !math.IsNaN(nsems) && !math.IsInf(nsems, 0) && nsems >= 0 {
						ownerBytes := fieldsBuf[2]
						hasTableSem = true
						rawSemArrays++
						rawSemNsems += nsems

						acc := getOrCreateOwnerAccBytes(ownerBytes)
						if acc == nil {
							return nil, nil, ErrResourceBudgetExceeded
						}
						acc.semArrays++
						acc.semNsems += nsems
					}
				}
			case ipcsSecMsg:
				if len(fieldsBuf) >= 6 {
					usedBytes, ok2 := ParseFloatBytes(fieldsBuf[4])
					msgs, ok3 := ParseFloatBytes(fieldsBuf[5])
					if ok2 && ok3 &&
						!math.IsNaN(usedBytes) && !math.IsInf(usedBytes, 0) && usedBytes >= 0 &&
						!math.IsNaN(msgs) && !math.IsInf(msgs, 0) && msgs >= 0 {
						ownerBytes := fieldsBuf[2]
						hasTableMsg = true
						rawMsgQueues++
						rawMsgBytes += usedBytes
						rawMsgMessages += msgs

						acc := getOrCreateOwnerAccBytes(ownerBytes)
						if acc == nil {
							return nil, nil, ErrResourceBudgetExceeded
						}
						acc.msgQueues++
						acc.rawMsgBytes += usedBytes
						acc.msgMessages += msgs
					}
				}
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 过滤表头与杂质
		if bytes.HasPrefix(trimmed, []byte("key ")) || bytes.HasPrefix(trimmed, []byte("键 ")) {
			if rErr == io.EOF {
				break
			}
			continue
		}
		if isNonIpcsDateNoiseLineBytes(trimmed) {
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 1. 段落标题切换
		if bytes.Contains(trimmed, []byte("Message Queues")) || bytes.Contains(trimmed, []byte("消息队列")) {
			currSection = ipcsSecMsg
			if rErr == io.EOF {
				break
			}
			continue
		}
		if bytes.Contains(trimmed, []byte("Shared Memory")) || bytes.Contains(trimmed, []byte("共享内存")) {
			currSection = ipcsSecShm
			if rErr == io.EOF {
				break
			}
			continue
		}
		if bytes.Contains(trimmed, []byte("Semaphore")) || bytes.Contains(trimmed, []byte("信号量")) {
			currSection = ipcsSecSem
			if rErr == io.EOF {
				break
			}
			continue
		}

		if !IsTimestampInWindow(currentTS, startTimeWindow, endTimeWindow) || !cReducer.wantsSample(currentTS) {
			if rErr == io.EOF {
				break
			}
			continue
		}
		// 2. 汇总行模式 (零拷贝零正则极速匹配)
		if bytes.Contains(trimmed, []byte("allocated")) || bytes.Contains(trimmed, []byte("arrays")) || bytes.Contains(trimmed, []byte("used space")) || bytes.Contains(trimmed, []byte("used headers")) {
			fieldsBuf = FastSplitFields(trimmed, fieldsBuf[:0])
			if len(fieldsBuf) >= 2 {
				lastField := fieldsBuf[len(fieldsBuf)-1]
				if v, ok := ParseFloatBytes(lastField); ok && v >= 0 {
					if bytes.Contains(trimmed, []byte("segments allocated")) || bytes.Contains(trimmed, []byte("Segments allocated")) {
						summaryShmSegments = v
						hasSummaryShm = true
					} else if bytes.Contains(trimmed, []byte("pages allocated")) || bytes.Contains(trimmed, []byte("Pages allocated")) {
						summaryShmBytes = v * 4096.0
						hasSummaryShm = true
					} else if bytes.Contains(trimmed, []byte("used arrays")) || bytes.Contains(trimmed, []byte("Used arrays")) {
						summarySemArrays = v
						hasSummarySem = true
					} else if bytes.Contains(trimmed, []byte("allocated semaphores")) || bytes.Contains(trimmed, []byte("Allocated semaphores")) {
						summarySemNsems = v
						hasSummarySem = true
					} else if bytes.Contains(trimmed, []byte("allocated queues")) || bytes.Contains(trimmed, []byte("Allocated queues")) {
						summaryMsgQueues = v
						hasSummaryMsg = true
					} else if bytes.Contains(trimmed, []byte("used space")) || bytes.Contains(trimmed, []byte("Used space")) {
						summaryMsgBytes = v
						hasSummaryMsg = true
					} else if bytes.Contains(trimmed, []byte("used headers")) || bytes.Contains(trimmed, []byte("Used headers")) {
						summaryMsgMessages = v
						hasSummaryMsg = true
					}
				}
			}
			if rErr == io.EOF {
				break
			}
			continue
		}

		// 3. 表格数据行解析
		fieldsBuf = FastSplitFields(trimmed, fieldsBuf[:0])
		switch currSection {
		case ipcsSecShm:
			if len(fieldsBuf) >= 6 {
				bytesVal, ok2 := ParseFloatBytes(fieldsBuf[4])
				nattchVal, ok3 := ParseFloatBytes(fieldsBuf[5])
				if ok2 && ok3 &&
					!math.IsNaN(bytesVal) && !math.IsInf(bytesVal, 0) && bytesVal >= 0 &&
					!math.IsNaN(nattchVal) && !math.IsInf(nattchVal, 0) && nattchVal >= 0 {
					owner := string(fieldsBuf[2])
					hasTableShm = true
					rawShmSegments++
					rawShmBytes += bytesVal
					rawShmNattch += nattchVal

					acc := getOrCreateOwnerAcc(owner)
					if acc == nil {
						return nil, nil, ErrResourceBudgetExceeded
					}
					acc.shmSegments++
					acc.rawShmBytes += bytesVal
					acc.shmNattch += nattchVal
					allOwners[owner] = true
				}
			}
		case ipcsSecSem:
			if len(fieldsBuf) >= 5 {
				nsems, ok2 := ParseFloatBytes(fieldsBuf[4])
				if ok2 && !math.IsNaN(nsems) && !math.IsInf(nsems, 0) && nsems >= 0 {
					owner := string(fieldsBuf[2])
					hasTableSem = true
					rawSemArrays++
					rawSemNsems += nsems

					acc := getOrCreateOwnerAcc(owner)
					if acc == nil {
						return nil, nil, ErrResourceBudgetExceeded
					}
					acc.semArrays++
					acc.semNsems += nsems
					allOwners[owner] = true
				}
			}
		case ipcsSecMsg:
			if len(fieldsBuf) >= 6 {
				usedBytes, ok2 := ParseFloatBytes(fieldsBuf[4])
				msgs, ok3 := ParseFloatBytes(fieldsBuf[5])
				if ok2 && ok3 &&
					!math.IsNaN(usedBytes) && !math.IsInf(usedBytes, 0) && usedBytes >= 0 &&
					!math.IsNaN(msgs) && !math.IsInf(msgs, 0) && msgs >= 0 {
					owner := string(fieldsBuf[2])
					hasTableMsg = true
					rawMsgQueues++
					rawMsgBytes += usedBytes
					rawMsgMessages += msgs

					acc := getOrCreateOwnerAcc(owner)
					if acc == nil {
						return nil, nil, ErrResourceBudgetExceeded
					}
					acc.msgQueues++
					acc.rawMsgBytes += usedBytes
					acc.msgMessages += msgs
					allOwners[owner] = true
				}
			}
		}

		if rErr == io.EOF {
			break
		}
	}

	if err := flushSample(); err != nil {
		return nil, nil, err
	}
	return cReducer, allOwners, nil
}

func (p *ipcsNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	ctx = withChartReducerBudget(ctx, pCtx.MaxMemoryBudget)
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	filePath := pCtx.TargetFilePath
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("无法读取 ipcs 日志文件: %w", err)
	}

	fileSize := fileInfo.Size()
	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1200
	}

	baseDate := time.Now().Format("2006-01-02")

	// 尝试时序范围探测与有界归约器快速路径
	var sTS, eTS string
	var probeStartTS, probeEndTS int64
	sTS, eTS, probeStartTS, probeEndTS, pErr := ProbeLogTimeRange(filePath, fileSize, func(line []byte) (string, int64, bool) {
		trimmed := BytesTrim(line)
		if len(trimmed) == 0 {
			return "", 0, false
		}
		if trimmed[0] == '[' || (len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-') || bytes.Contains(trimmed, []byte("------")) {
			var cDate string
			var lHour int = -1
			if ts, ok := fastExtractIpcsTimestampBytes(trimmed, &cDate, &lHour); ok {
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
		globalReducer := newReducerForContext(ctx, probeStartTS, probeEndTS, numBuckets, 8)
		if pCtx.MaxTargets > 0 {
			globalReducer.SetMaxTargets(pCtx.MaxTargets)
		}
		if pCtx.MaxMemoryBudget > 0 {
			globalReducer.SetMaxMemoryBudget(pCtx.MaxMemoryBudget)
		}
		if idx := globalReducer.GetOrCreateTarget("system"); idx < 0 {
			return nil, ErrResourceBudgetExceeded
		}
		if idx := globalReducer.GetOrCreateTarget("total"); idx < 0 {
			return nil, ErrResourceBudgetExceeded
		}

		isSampleBoundary := func(line []byte) bool {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				return false
			}
			if trimmed[0] == '[' {
				return true
			}
			if len(trimmed) >= 19 && trimmed[4] == '-' && trimmed[7] == '-' {
				return true
			}
			return bytes.Contains(trimmed, []byte("Shared Memory")) || bytes.Contains(trimmed, []byte("共享内存"))
		}

		maxWorkers := runtime.NumCPU()
		if pCtx.MaxWorkers > 0 {
			maxWorkers = pCtx.MaxWorkers
		} else if maxWorkers > 64 {
			maxWorkers = 64
		}
		chunkSize := int64(8 * 1024 * 1024)
		if pCtx.ChunkSizeBytes > 0 {
			chunkSize = pCtx.ChunkSizeBytes
		}
		chunkRanges := PlanSampleChunkRanges(filePath, fileSize, chunkSize, maxWorkers, isSampleBoundary)
		if len(chunkRanges) > 0 {
			type chunkRes struct {
				reducer   *BoundedTimeSeriesReducer
				allOwners map[string]bool
				err       error
			}
			results := make([]chunkRes, len(chunkRanges))
			var wg sync.WaitGroup
			for i, cr := range chunkRanges {
				wg.Add(1)
				go func(idx int, c FileChunkRange) {
					defer wg.Done()
					r, owners, err := parseIpcsChunkFast(ctx, filePath, c, probeStartTS, probeEndTS, numBuckets, baseDate, pCtx.StartTime, pCtx.EndTime, pCtx.MaxTargets, pCtx.MaxMemoryBudget)
					results[idx] = chunkRes{reducer: r, allOwners: owners, err: err}
				}(i, cr)
			}
			wg.Wait()

			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			globalOwnersMap := make(map[string]bool)
			for _, res := range results {
				if res.err != nil {
					return nil, res.err
				}
				if res.reducer != nil {
					if err := globalReducer.Merge(res.reducer); err != nil {
						return nil, err
					}
				}
				for o := range res.allOwners {
					globalOwnersMap[o] = true
				}
			}

			ownerList := make([]string, 0, len(globalOwnersMap))
			for o := range globalOwnersMap {
				ownerList = append(ownerList, o)
			}
			sort.Strings(ownerList)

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

			targetSystemIdx := globalReducer.GetOrCreateTarget("system")
			if targetSystemIdx < 0 {
				return nil, ErrResourceBudgetExceeded
			}
			targetTotalIdx := globalReducer.GetOrCreateTarget("total")
			if targetTotalIdx < 0 {
				return nil, ErrResourceBudgetExceeded
			}

			systemSeries, _ := globalReducer.ExtractTargetSeries(targetSystemIdx, globalTimestamps)
			totalSeries, _ := globalReducer.ExtractTargetSeries(targetTotalIdx, globalTimestamps)

			shmTotalMbVals := systemSeries[0]
			shmSegsVals := systemSeries[1]
			shmNattchVals := systemSeries[2]
			semArraysVals := systemSeries[3]
			semTotalNsemsVals := systemSeries[4]
			msgQueuesVals := systemSeries[5]
			msgTotalKbVals := systemSeries[6]
			msgTotalMsgsVals := systemSeries[7]

			var series []model.ChartSeries
			overviewGroup := "IPC资源总量概览"
			series = append(series,
				model.ChartSeries{Name: "共享内存总量 (MB)", Group: overviewGroup, Target: "system", Metric: "shm_total_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Data: shmTotalMbVals},
				model.ChartSeries{Name: "共享内存段总数", Group: overviewGroup, Target: "system", Metric: "shm_segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Data: shmSegsVals},
				model.ChartSeries{Name: "共享内存连接总数", Group: overviewGroup, Target: "system", Metric: "shm_total_nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Data: shmNattchVals},
				model.ChartSeries{Name: "信号量集总数", Group: overviewGroup, Target: "system", Metric: "sem_arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Data: semArraysVals},
				model.ChartSeries{Name: "信号量总数", Group: overviewGroup, Target: "system", Metric: "sem_total_nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Data: semTotalNsemsVals},
				model.ChartSeries{Name: "消息队列总数", Group: overviewGroup, Target: "system", Metric: "msg_queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Data: msgQueuesVals},
				model.ChartSeries{Name: "消息队列占用量 (KB)", Group: overviewGroup, Target: "system", Metric: "msg_total_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Data: msgTotalKbVals},
				model.ChartSeries{Name: "消息队列消息总数", Group: overviewGroup, Target: "system", Metric: "msg_total_messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Data: msgTotalMsgsVals},
			)

			shmGroup := "共享内存段与容量"
			series = append(series,
				model.ChartSeries{Name: "total 共享内存容量 (MB)", Group: shmGroup, Target: "total", Metric: "shm_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Data: totalSeries[0]},
				model.ChartSeries{Name: "total 共享内存段数", Group: shmGroup, Target: "total", Metric: "segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Data: totalSeries[1]},
				model.ChartSeries{Name: "total 进程连接数", Group: shmGroup, Target: "total", Metric: "nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Data: totalSeries[2]},
			)
			for _, owner := range ownerList {
				oIdx := globalReducer.GetOrCreateTarget(owner)
				oSeries, _ := globalReducer.ExtractTargetSeries(oIdx, globalTimestamps)
				series = append(series,
					model.ChartSeries{Name: fmt.Sprintf("%s 共享内存容量 (MB)", owner), Group: shmGroup, Target: owner, Metric: "shm_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[0]},
					model.ChartSeries{Name: fmt.Sprintf("%s 共享内存段数", owner), Group: shmGroup, Target: owner, Metric: "segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[1]},
					model.ChartSeries{Name: fmt.Sprintf("%s 进程连接数", owner), Group: shmGroup, Target: owner, Metric: "nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[2]},
				)
			}

			semGroup := "信号量集与数量"
			series = append(series,
				model.ChartSeries{Name: "total 信号量集数量", Group: semGroup, Target: "total", Metric: "arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Data: totalSeries[3]},
				model.ChartSeries{Name: "total 信号量总数", Group: semGroup, Target: "total", Metric: "nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Data: totalSeries[4]},
			)
			for _, owner := range ownerList {
				oIdx := globalReducer.GetOrCreateTarget(owner)
				oSeries, _ := globalReducer.ExtractTargetSeries(oIdx, globalTimestamps)
				series = append(series,
					model.ChartSeries{Name: fmt.Sprintf("%s 信号量集数量", owner), Group: semGroup, Target: owner, Metric: "arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[3]},
					model.ChartSeries{Name: fmt.Sprintf("%s 信号量总数", owner), Group: semGroup, Target: owner, Metric: "nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[4]},
				)
			}

			msgGroup := "消息队列与积压"
			series = append(series,
				model.ChartSeries{Name: "total 消息队列数量", Group: msgGroup, Target: "total", Metric: "queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Data: totalSeries[5]},
				model.ChartSeries{Name: "total 队列空间占用 (KB)", Group: msgGroup, Target: "total", Metric: "used_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Data: totalSeries[6]},
				model.ChartSeries{Name: "total 消息积压总数", Group: msgGroup, Target: "total", Metric: "messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Data: totalSeries[7]},
			)
			for _, owner := range ownerList {
				oIdx := globalReducer.GetOrCreateTarget(owner)
				oSeries, _ := globalReducer.ExtractTargetSeries(oIdx, globalTimestamps)
				series = append(series,
					model.ChartSeries{Name: fmt.Sprintf("%s 消息队列数量", owner), Group: msgGroup, Target: owner, Metric: "queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[5]},
					model.ChartSeries{Name: fmt.Sprintf("%s 队列空间占用 (KB)", owner), Group: msgGroup, Target: owner, Metric: "used_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[6]},
					model.ChartSeries{Name: fmt.Sprintf("%s 消息积压总数", owner), Group: msgGroup, Target: owner, Metric: "messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: oSeries[7]},
				)
			}

			for i := range series {
				series[i].LineNumbers = globalLineNumbers
			}

			activeGroups := make(map[string]bool)
			for _, s := range series {
				activeGroups[s.Group] = true
			}
			var finalGroups []model.ChartGroupMeta
			for _, g := range defaultIpcsGroups {
				if activeGroups[g.Name] {
					finalGroups = append(finalGroups, g)
				}
			}

			var allRawAnomalies []model.ChartAnomaly
			for i, ts := range globalTimestamps {
				line := globalLineNumbers[i]
				if shmSegsVals[i] > 50 && shmNattchVals[i] == 0 {
					allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
						Time:       ts,
						Index:      i,
						Metric:     "共享内存段数 (total)",
						Value:      shmSegsVals[i],
						Severity:   "WARNING",
						Reason:     fmt.Sprintf("共享内存段多达 %.0f 个但连接数为 0，疑似存在未释放的孤儿共享内存段泄露", shmSegsVals[i]),
						LineNumber: line,
					})
				}
				if semArraysVals[i] > 500 || semTotalNsemsVals[i] > 5000 {
					allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
						Time:       ts,
						Index:      i,
						Metric:     "信号量集数量 (total)",
						Value:      semArraysVals[i],
						Severity:   "CRITICAL",
						Reason:     fmt.Sprintf("信号量集多达 %.0f 组 (共 %.0f 个信号量)，存在逼近系统 semmni 导致 ENOSPC 拒绝服务风险", semArraysVals[i], semTotalNsemsVals[i]),
						LineNumber: line,
					})
				}
				if msgTotalMsgsVals[i] > 1000 || msgTotalKbVals[i] > 51200 {
					allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
						Time:       ts,
						Index:      i,
						Metric:     "消息队列积压总数 (total)",
						Value:      msgTotalMsgsVals[i],
						Severity:   "WARNING",
						Reason:     fmt.Sprintf("消息队列积压消息 %.0f 条 (占用 %.1f MB)，疑似消费端处理停滞或阻塞", msgTotalMsgsVals[i], msgTotalKbVals[i]/1024.0),
						LineNumber: line,
					})
				}
			}

			groupSeriesMap := make(map[string][]model.ChartSeries)
			for _, s := range series {
				groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
			}
			for _, gMeta := range finalGroups {
				if gSeries, ok := groupSeriesMap[gMeta.Name]; ok && len(gSeries) > 0 {
					gAnomalies := DetectAnomalies(globalTimestamps, gSeries)
					allRawAnomalies = append(allRawAnomalies, gAnomalies...)
				}
			}

			resp := &model.ChartDataResponse{
				Title:       "Linux ipcs 进程间通信多维时序分析",
				Description: "Go 原生流式 IPC 解析引擎，深度过滤杂质干扰，按全局总量、共享内存、信号量集与消息队列多维呈现",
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

	plans, pErr := planIpcsChunks(ctx, filePath, fileSize, 16*1024*1024, 8, baseDate)
	if pErr != nil {
		return nil, pErr
	}
	numWorkers := len(plans)
	chunks := make([]*ipcsChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseIpcsChunkRange(ctx, filePath, 0, fileSize, plans[0].StartLine, plans[0].InheritedDate, plans[0].LastHour, pCtx.StartTime, pCtx.EndTime)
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
			go func(plan ipcsChunkPlan) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[plan.Index] = &ipcsChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseIpcsChunkRange(ctx, filePath, plan.StartOffset, plan.EndOffset, plan.StartLine, plan.InheritedDate, plan.LastHour, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &ipcsChunkData{err: err}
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

	// 汇总所有样本与所有 owner
	var allSamples []*ipcsRawSample
	globalOwnersMap := make(map[string]bool)

	for _, c := range chunks {
		if c == nil || len(c.samples) == 0 {
			continue
		}
		allSamples = append(allSamples, c.samples...)
		for o := range c.allOwners {
			globalOwnersMap[o] = true
		}
	}

	ownerList := make([]string, 0, len(globalOwnersMap))
	for o := range globalOwnersMap {
		ownerList = append(ownerList, o)
	}
	sort.Strings(ownerList)

	calibrator := NewGlobalTimeCalibrator(baseDate)
	var timestamps []string
	var finalLineNumbers []int
	var filteredSamples []*ipcsRawSample
	for _, s := range allSamples {
		s.Timestamp = calibrator.Calibrate(s.Timestamp)
		if pCtx.StartTime != "" && s.Timestamp < pCtx.StartTime {
			continue
		}
		if pCtx.EndTime != "" && s.Timestamp > pCtx.EndTime {
			continue
		}
		timestamps = append(timestamps, s.Timestamp)
		finalLineNumbers = append(finalLineNumbers, s.LineNumber)
		filteredSamples = append(filteredSamples, s)
	}
	allSamples = filteredSamples

	// 构建各组 Series
	var series []model.ChartSeries

	// ----------------------------------------------------
	// Group 1: IPC资源总量概览 (Target: system)
	// ----------------------------------------------------
	shmTotalMbVals := make([]float64, len(allSamples))
	shmSegsVals := make([]float64, len(allSamples))
	shmNattchVals := make([]float64, len(allSamples))
	semArraysVals := make([]float64, len(allSamples))
	semTotalNsemsVals := make([]float64, len(allSamples))
	msgQueuesVals := make([]float64, len(allSamples))
	msgTotalKbVals := make([]float64, len(allSamples))
	msgTotalMsgsVals := make([]float64, len(allSamples))

	for i, s := range allSamples {
		shmTotalMbVals[i] = s.ShmTotalMb
		shmSegsVals[i] = s.ShmSegments
		shmNattchVals[i] = s.ShmTotalNattch
		semArraysVals[i] = s.SemArrays
		semTotalNsemsVals[i] = s.SemTotalNsems
		msgQueuesVals[i] = s.MsgQueues
		msgTotalKbVals[i] = s.MsgTotalKb
		msgTotalMsgsVals[i] = s.MsgTotalMessages
	}

	overviewGroup := "IPC资源总量概览"
	series = append(series,
		model.ChartSeries{Name: "共享内存总量 (MB)", Group: overviewGroup, Target: "system", Metric: "shm_total_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Data: shmTotalMbVals},
		model.ChartSeries{Name: "共享内存段总数", Group: overviewGroup, Target: "system", Metric: "shm_segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Data: shmSegsVals},
		model.ChartSeries{Name: "共享内存连接总数", Group: overviewGroup, Target: "system", Metric: "shm_total_nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Data: shmNattchVals},
		model.ChartSeries{Name: "信号量集总数", Group: overviewGroup, Target: "system", Metric: "sem_arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Data: semArraysVals},
		model.ChartSeries{Name: "信号量总数", Group: overviewGroup, Target: "system", Metric: "sem_total_nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Data: semTotalNsemsVals},
		model.ChartSeries{Name: "消息队列总数", Group: overviewGroup, Target: "system", Metric: "msg_queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Data: msgQueuesVals},
		model.ChartSeries{Name: "消息队列占用量 (KB)", Group: overviewGroup, Target: "system", Metric: "msg_total_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Data: msgTotalKbVals},
		model.ChartSeries{Name: "消息队列消息总数", Group: overviewGroup, Target: "system", Metric: "msg_total_messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Data: msgTotalMsgsVals},
	)

	// ----------------------------------------------------
	// Group 2: 共享内存段与容量 (Targets: total, owner...)
	// ----------------------------------------------------
	shmGroup := "共享内存段与容量"
	series = append(series,
		model.ChartSeries{Name: "total 共享内存容量 (MB)", Group: shmGroup, Target: "total", Metric: "shm_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Data: shmTotalMbVals},
		model.ChartSeries{Name: "total 共享内存段数", Group: shmGroup, Target: "total", Metric: "segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Data: shmSegsVals},
		model.ChartSeries{Name: "total 进程连接数", Group: shmGroup, Target: "total", Metric: "nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Data: shmNattchVals},
	)
	for _, owner := range ownerList {
		ownerMbVals := make([]float64, len(allSamples))
		ownerSegsVals := make([]float64, len(allSamples))
		ownerNattchVals := make([]float64, len(allSamples))
		for i, s := range allSamples {
			ownerMbVals[i] = s.OwnerShmMb[owner]
			ownerSegsVals[i] = s.OwnerShmSegments[owner]
			ownerNattchVals[i] = s.OwnerShmNattch[owner]
		}
		series = append(series,
			model.ChartSeries{Name: fmt.Sprintf("%s 共享内存容量 (MB)", owner), Group: shmGroup, Target: owner, Metric: "shm_mb", Unit: "MB", Color: "#0284c7", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerMbVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 共享内存段数", owner), Group: shmGroup, Target: owner, Metric: "segments", Unit: "segments", Color: "#06b6d4", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerSegsVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 进程连接数", owner), Group: shmGroup, Target: owner, Metric: "nattch", Unit: "attachments", Color: "#10b981", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerNattchVals},
		)
	}

	// ----------------------------------------------------
	// Group 3: 信号量集与数量 (Targets: total, owner...)
	// ----------------------------------------------------
	semGroup := "信号量集与数量"
	series = append(series,
		model.ChartSeries{Name: "total 信号量集数量", Group: semGroup, Target: "total", Metric: "arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Data: semArraysVals},
		model.ChartSeries{Name: "total 信号量总数", Group: semGroup, Target: "total", Metric: "nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Data: semTotalNsemsVals},
	)
	for _, owner := range ownerList {
		ownerArraysVals := make([]float64, len(allSamples))
		ownerNsemsVals := make([]float64, len(allSamples))
		for i, s := range allSamples {
			ownerArraysVals[i] = s.OwnerSemArrays[owner]
			ownerNsemsVals[i] = s.OwnerSemNsems[owner]
		}
		series = append(series,
			model.ChartSeries{Name: fmt.Sprintf("%s 信号量集数量", owner), Group: semGroup, Target: owner, Metric: "arrays", Unit: "arrays", Color: "#f59e0b", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerArraysVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 信号量总数", owner), Group: semGroup, Target: owner, Metric: "nsems", Unit: "semaphores", Color: "#ea580c", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerNsemsVals},
		)
	}

	// ----------------------------------------------------
	// Group 4: 消息队列与积压 (Targets: total, owner...)
	// ----------------------------------------------------
	msgGroup := "消息队列与积压"
	series = append(series,
		model.ChartSeries{Name: "total 消息队列数量", Group: msgGroup, Target: "total", Metric: "queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Data: msgQueuesVals},
		model.ChartSeries{Name: "total 队列空间占用 (KB)", Group: msgGroup, Target: "total", Metric: "used_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Data: msgTotalKbVals},
		model.ChartSeries{Name: "total 消息积压总数", Group: msgGroup, Target: "total", Metric: "messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Data: msgTotalMsgsVals},
	)
	for _, owner := range ownerList {
		ownerQueuesVals := make([]float64, len(allSamples))
		ownerKbVals := make([]float64, len(allSamples))
		ownerMsgsVals := make([]float64, len(allSamples))
		for i, s := range allSamples {
			ownerQueuesVals[i] = s.OwnerMsgQueues[owner]
			ownerKbVals[i] = s.OwnerMsgKb[owner]
			ownerMsgsVals[i] = s.OwnerMsgMessages[owner]
		}
		series = append(series,
			model.ChartSeries{Name: fmt.Sprintf("%s 消息队列数量", owner), Group: msgGroup, Target: owner, Metric: "queues", Unit: "queues", Color: "#8b5cf6", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerQueuesVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 队列空间占用 (KB)", owner), Group: msgGroup, Target: owner, Metric: "used_kb", Unit: "KB", Color: "#ec4899", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerKbVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 消息积压总数", owner), Group: msgGroup, Target: owner, Metric: "messages", Unit: "messages", Color: "#ef4444", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerMsgsVals},
		)
	}

	// 为每个 series 赋予物理行号
	for i := range series {
		series[i].LineNumbers = finalLineNumbers
	}

	// 仅保留存在实际 Series 的活跃分组
	activeGroups := make(map[string]bool)
	for _, s := range series {
		activeGroups[s.Group] = true
	}
	var finalGroups []model.ChartGroupMeta
	for _, g := range defaultIpcsGroups {
		if activeGroups[g.Name] {
			finalGroups = append(finalGroups, g)
		}
	}

	rawTotal := len(timestamps)
	resp := &model.ChartDataResponse{
		Title:       "Linux ipcs 进程间通信多维时序分析",
		Description: "Go 原生流式 IPC 解析引擎，深度过滤杂质干扰，按全局总量、共享内存、信号量集与消息队列多维呈现",
		XAxis: model.ChartXAxis{
			Label:       "采样时间",
			Type:        "time",
			Data:        timestamps,
			LineNumbers: finalLineNumbers,
		},
		Groups:      finalGroups,
		Series:      series,
		TotalPoints: rawTotal,
	}

	// 1. 业务特征级异常检测 (共享内存无连接泄露、信号量耗尽风险、消息队列严重积压)
	var allRawAnomalies []model.ChartAnomaly
	for i, s := range allSamples {
		ts := s.Timestamp
		// 共享内存孤儿泄露检测 (段数较多且挂载连接为0)
		if s.ShmSegments > 50 && s.ShmTotalNattch == 0 {
			allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
				Time:       ts,
				Index:      i,
				Metric:     "共享内存段数 (total)",
				Value:      s.ShmSegments,
				Severity:   "WARNING",
				Reason:     fmt.Sprintf("共享内存段多达 %.0f 个但连接数为 0，疑似存在未释放的孤儿共享内存段泄露", s.ShmSegments),
				LineNumber: s.LineNumber,
			})
		}
		// 信号量数组接近上限检测
		if s.SemArrays > 500 || s.SemTotalNsems > 5000 {
			allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
				Time:       ts,
				Index:      i,
				Metric:     "信号量集数量 (total)",
				Value:      s.SemArrays,
				Severity:   "CRITICAL",
				Reason:     fmt.Sprintf("信号量集多达 %.0f 组 (共 %.0f 个信号量)，存在逼近系统 semmni 导致 ENOSPC 拒绝服务风险", s.SemArrays, s.SemTotalNsems),
				LineNumber: s.LineNumber,
			})
		}
		// 消息队列堆积检测
		if s.MsgTotalMessages > 1000 || s.MsgTotalKb > 51200 {
			allRawAnomalies = append(allRawAnomalies, model.ChartAnomaly{
				Time:       ts,
				Index:      i,
				Metric:     "消息队列积压总数 (total)",
				Value:      s.MsgTotalMessages,
				Severity:   "WARNING",
				Reason:     fmt.Sprintf("消息队列积压消息 %.0f 条 (占用 %.1f MB)，疑似消费端处理停滞或阻塞", s.MsgTotalMessages, s.MsgTotalKb/1024.0),
				LineNumber: s.LineNumber,
			})
		}
	}

	// 结合通用统计突变检测
	groupSeriesMap := make(map[string][]model.ChartSeries)
	for _, s := range series {
		groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
	}
	for _, gMeta := range finalGroups {
		if gSeries, ok := groupSeriesMap[gMeta.Name]; ok && len(gSeries) > 0 {
			gAnomalies := DetectAnomalies(timestamps, gSeries)
			allRawAnomalies = append(allRawAnomalies, gAnomalies...)
		}
	}
	resp.Anomalies = allRawAnomalies

	// 2. 极值降采样 (保证 100% 突变保留)
	resp = FinalizeChartResponse(resp, "ipcs", numWorkers, maxPoints)

	// 3. 目标分组过滤下推 (支持按 Group ID 或 Group Name 投影)
	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
