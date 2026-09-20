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
	ipcsTimeRegex    = regexp.MustCompile(`(?i)(?:^|[\s\[])(\d{1,2}):(\d{2}):(\d{2})(?:\s*(AM|PM))?`)
	ipcsIsoDateRegex = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})`)
	ipcsCnDateRegex  = regexp.MustCompile(`(\d{4})\s*年\s*(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	ipcsEnDateRegex1 = regexp.MustCompile(`(?i)(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+(\d{1,2})\b.*?(\d{4})`)
	ipcsEnDateRegex2 = regexp.MustCompile(`(?i)(\d{1,2})\s+(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\b.*?(\d{4})`)
	ipcsMonthMap     = map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}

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

	tMatch := ipcsTimeRegex.FindStringSubmatch(lineTrim)
	if len(tMatch) == 0 {
		return "", false
	}

	hh, _ := strconv.Atoi(tMatch[1])
	mm, _ := strconv.Atoi(tMatch[2])
	ss, _ := strconv.Atoi(tMatch[3])
	ampm := strings.ToUpper(tMatch[4])

	if ampm == "PM" && hh < 12 {
		hh += 12
	} else if ampm == "AM" && hh == 12 {
		hh = 0
	}

	if m := ipcsIsoDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := ipcsCnDateRegex.FindStringSubmatch(lineTrim); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := ipcsEnDateRegex1.FindStringSubmatch(lineTrim); len(m) == 4 {
		mo := ipcsMonthMap[strings.ToLower(m[1])]
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	} else if m := ipcsEnDateRegex2.FindStringSubmatch(lineTrim); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo := ipcsMonthMap[strings.ToLower(m[2])]
		y, _ := strconv.Atoi(m[3])
		*currDate = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	}

	if *lastHour >= 0 && hh < *lastHour && (*lastHour-hh) >= 12 {
		if d, err := time.Parse("2006-01-02", *currDate); err == nil {
			*currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	*lastHour = hh

	return fmt.Sprintf("%s %02d:%02d:%02d", *currDate, hh, mm, ss), true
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

	// System overview
	ShmTotalMb       float64
	ShmSegments      float64
	ShmTotalNattch   float64
	SemArrays        float64
	SemTotalNsems    float64
	MsgQueues        float64
	MsgTotalKb       float64
	MsgTotalMessages float64

	// Per Owner: map[owner]value
	OwnerShmMb       map[string]float64
	OwnerShmSegments map[string]float64
	OwnerShmNattch   map[string]float64

	OwnerSemArrays   map[string]float64
	OwnerSemNsems    map[string]float64

	OwnerMsgQueues   map[string]float64
	OwnerMsgKb       map[string]float64
	OwnerMsgMessages map[string]float64
}

func newIpcsRawSample(ts string, line int) *ipcsRawSample {
	return &ipcsRawSample{
		Timestamp:        ts,
		LineNumber:       line,
		OwnerShmMb:       make(map[string]float64),
		OwnerShmSegments: make(map[string]float64),
		OwnerShmNattch:   make(map[string]float64),
		OwnerSemArrays:   make(map[string]float64),
		OwnerSemNsems:    make(map[string]float64),
		OwnerMsgQueues:   make(map[string]float64),
		OwnerMsgKb:       make(map[string]float64),
		OwnerMsgMessages: make(map[string]float64),
	}
}

type ipcsChunkData struct {
	samples    []*ipcsRawSample
	allOwners  map[string]bool
	err        error
}

func parseIpcsChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	baseDate string,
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

	res := &ipcsChunkData{
		samples:   make([]*ipcsRawSample, 0, 512),
		allOwners: make(map[string]bool),
	}

	var (
		currentSample         *ipcsRawSample
		currSection           = ipcsSecNone
		hasSeenFirstTimestamp = (startOffset == 0)
		pastEndOffset         = false
	)

	flushSample := func() {
		if currentSample == nil {
			return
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
		lineBytes, isPrefix, err := reader.ReadLine()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		bytesConsumed += int64(len(lineBytes)) + 1
		for isPrefix {
			extra, extraPrefix, rErr := reader.ReadLine()
			if rErr != nil {
				break
			}
			bytesConsumed += int64(len(extra))
			isPrefix = extraPrefix
		}

		line := strings.TrimSpace(string(lineBytes))
		if len(line) == 0 {
			continue
		}

		// 检查时间戳
		currentPhysicalLine := startLine + linesRead - 1
		if ts, ok := extractIpcsTimestamp(line, &currDate, &lastHour); ok {
			if endOffset > 0 && startOffset+bytesConsumed >= endOffset {
				pastEndOffset = true
			}
			if pastEndOffset && currentSample != nil {
				// 已越过本分块终点且遇到了下一个时间戳，安全结束本分块
				flushSample()
				break
			}

			flushSample()
			hasSeenFirstTimestamp = true
			currentSample = newIpcsRawSample(ts, currentPhysicalLine)
			currSection = ipcsSecNone
			continue
		}

		if !hasSeenFirstTimestamp || currentSample == nil {
			continue
		}

		lower := strings.ToLower(line)

		// 快速过滤非 ipcs 杂质日志
		if isNonIpcsDateNoiseLine(lower) ||
			strings.Contains(lower, "trace") || strings.Contains(lower, "warning") ||
			strings.Contains(lower, "segmentation fault") || strings.Contains(lower, "oom-killer") {
			continue
		}

		// 1. 检查段落标题切换
		if strings.Contains(lower, "message queues") || strings.Contains(line, "消息队列") {
			currSection = ipcsSecMsg
			continue
		}
		if strings.Contains(lower, "shared memory") || strings.Contains(line, "共享内存") {
			currSection = ipcsSecShm
			continue
		}
		if strings.Contains(lower, "semaphore arrays") || strings.Contains(lower, "semaphore status") || strings.Contains(line, "信号量") {
			currSection = ipcsSecSem
			continue
		}

		// 2. 表头行过滤
		if strings.HasPrefix(lower, "key ") || strings.HasPrefix(line, "键 ") {
			continue
		}

		// 3. 汇总模式兼容解析 (如 ipcs -u)
		if m := ipcsSummarySegsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.ShmSegments = v
			}
			continue
		}
		if m := ipcsSummaryPagesRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.ShmTotalMb = math.Round((v*4096.0/(1024.0*1024.0))*100) / 100
			}
			continue
		}
		if m := ipcsSummaryArraysRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.SemArrays = v
			}
			continue
		}
		if m := ipcsSummarySemsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.SemTotalNsems = v
			}
			continue
		}
		if m := ipcsSummaryQueuesRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.MsgQueues = v
			}
			continue
		}
		if m := ipcsSummarySpaceRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.MsgTotalKb = math.Round((v/1024.0)*100) / 100
			}
			continue
		}
		if m := ipcsSummaryMsgsRegex.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				currentSample.MsgTotalMessages = v
			}
			continue
		}

		fields := strings.Fields(line)

		// 4. 标准表格数据行提取
		switch currSection {
		case ipcsSecShm:
			// 格式: key shmid owner perms bytes nattch [status]
			if len(fields) >= 6 {
				shmid, err1 := strconv.ParseInt(fields[1], 10, 64)
				bytesVal, err2 := strconv.ParseFloat(fields[4], 64)
				nattchVal, err3 := strconv.ParseFloat(fields[5], 64)
				if err1 == nil && err2 == nil && err3 == nil && shmid >= 0 && bytesVal >= 0 && nattchVal >= 0 {
					owner := fields[2]
					mbVal := math.Round((bytesVal/(1024.0*1024.0))*100) / 100

					currentSample.ShmSegments++
					currentSample.ShmTotalMb = math.Round((currentSample.ShmTotalMb+mbVal)*100) / 100
					currentSample.ShmTotalNattch += nattchVal

					currentSample.OwnerShmMb[owner] = math.Round((currentSample.OwnerShmMb[owner]+mbVal)*100) / 100
					currentSample.OwnerShmSegments[owner]++
					currentSample.OwnerShmNattch[owner] += nattchVal
				}
			}
		case ipcsSecSem:
			// 格式: key semid owner perms nsems
			if len(fields) >= 5 {
				semid, err1 := strconv.ParseInt(fields[1], 10, 64)
				nsems, err2 := strconv.ParseFloat(fields[4], 64)
				if err1 == nil && err2 == nil && semid >= 0 && nsems >= 0 {
					owner := fields[2]

					currentSample.SemArrays++
					currentSample.SemTotalNsems += nsems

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
				if err1 == nil && err2 == nil && err3 == nil && msqid >= 0 && usedBytes >= 0 && msgs >= 0 {
					owner := fields[2]
					kbVal := math.Round((usedBytes/1024.0)*100) / 100

					currentSample.MsgQueues++
					currentSample.MsgTotalKb = math.Round((currentSample.MsgTotalKb+kbVal)*100) / 100
					currentSample.MsgTotalMessages += msgs

					currentSample.OwnerMsgQueues[owner]++
					currentSample.OwnerMsgKb[owner] = math.Round((currentSample.OwnerMsgKb[owner]+kbVal)*100) / 100
					currentSample.OwnerMsgMessages[owner] += msgs
				}
			}
		}
	}
	flushSample()

	return res, nil
}

func (p *ipcsNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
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
	chunkSize := int64(16 * 1024 * 1024)
	numWorkers := 1
	if fileSize > chunkSize {
		numWorkers = runtime.NumCPU()
		if numWorkers > 8 {
			numWorkers = 8
		}
	}

	offsets := make([]int64, numWorkers)
	step := fileSize / int64(numWorkers)
	for idx := 0; idx < numWorkers; idx++ {
		offsets[idx] = int64(idx) * step
	}
	startLines := ComputeChunkStartLines(filePath, offsets)

	chunks := make([]*ipcsChunkData, numWorkers)
	if numWorkers == 1 {
		cData, err := parseIpcsChunkRange(ctx, filePath, 0, fileSize, startLines[0], baseDate, pCtx.StartTime, pCtx.EndTime)
		if err != nil {
			return nil, err
		}
		chunks[0] = cData
	} else {
		var wg sync.WaitGroup
		for idx := 0; idx < numWorkers; idx++ {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			start := int64(idx) * step
			end := int64(idx+1) * step
			if idx == numWorkers-1 {
				end = fileSize
			}
			wg.Add(1)
			go func(wIdx int, sOff, eOff int64) {
				defer wg.Done()
				if ctx != nil && ctx.Err() != nil {
					chunks[wIdx] = &ipcsChunkData{err: ctx.Err()}
					return
				}
				cData, err := parseIpcsChunkRange(ctx, filePath, sOff, eOff, startLines[wIdx], baseDate, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					cData = &ipcsChunkData{err: err}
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
		model.ChartSeries{Name: "共享内存总量 (MB)", Group: overviewGroup, Target: "system", Metric: "shm_total_mb", Unit: "MB", ChartType: "line", Data: shmTotalMbVals},
		model.ChartSeries{Name: "共享内存段总数", Group: overviewGroup, Target: "system", Metric: "shm_segments", Unit: "segments", ChartType: "line", Data: shmSegsVals},
		model.ChartSeries{Name: "共享内存连接总数", Group: overviewGroup, Target: "system", Metric: "shm_total_nattch", Unit: "attachments", ChartType: "line", Data: shmNattchVals},
		model.ChartSeries{Name: "信号量集总数", Group: overviewGroup, Target: "system", Metric: "sem_arrays", Unit: "arrays", ChartType: "line", Data: semArraysVals},
		model.ChartSeries{Name: "信号量总数", Group: overviewGroup, Target: "system", Metric: "sem_total_nsems", Unit: "semaphores", ChartType: "line", Data: semTotalNsemsVals},
		model.ChartSeries{Name: "消息队列总数", Group: overviewGroup, Target: "system", Metric: "msg_queues", Unit: "queues", ChartType: "line", Data: msgQueuesVals},
		model.ChartSeries{Name: "消息队列占用量 (KB)", Group: overviewGroup, Target: "system", Metric: "msg_total_kb", Unit: "KB", ChartType: "line", Data: msgTotalKbVals},
		model.ChartSeries{Name: "消息队列消息总数", Group: overviewGroup, Target: "system", Metric: "msg_total_messages", Unit: "messages", ChartType: "line", Data: msgTotalMsgsVals},
	)

	// ----------------------------------------------------
	// Group 2: 共享内存段与容量 (Targets: total, owner...)
	// ----------------------------------------------------
	shmGroup := "共享内存段与容量"
	series = append(series,
		model.ChartSeries{Name: "total 共享内存容量 (MB)", Group: shmGroup, Target: "total", Metric: "shm_mb", Unit: "MB", ChartType: "line", Data: shmTotalMbVals},
		model.ChartSeries{Name: "total 共享内存段数", Group: shmGroup, Target: "total", Metric: "segments", Unit: "segments", ChartType: "line", Data: shmSegsVals},
		model.ChartSeries{Name: "total 进程连接数", Group: shmGroup, Target: "total", Metric: "nattch", Unit: "attachments", ChartType: "line", Data: shmNattchVals},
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
			model.ChartSeries{Name: fmt.Sprintf("%s 共享内存容量 (MB)", owner), Group: shmGroup, Target: owner, Metric: "shm_mb", Unit: "MB", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerMbVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 共享内存段数", owner), Group: shmGroup, Target: owner, Metric: "segments", Unit: "segments", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerSegsVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 进程连接数", owner), Group: shmGroup, Target: owner, Metric: "nattch", Unit: "attachments", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerNattchVals},
		)
	}

	// ----------------------------------------------------
	// Group 3: 信号量集与数量 (Targets: total, owner...)
	// ----------------------------------------------------
	semGroup := "信号量集与数量"
	series = append(series,
		model.ChartSeries{Name: "total 信号量集数量", Group: semGroup, Target: "total", Metric: "arrays", Unit: "arrays", ChartType: "line", Data: semArraysVals},
		model.ChartSeries{Name: "total 信号量总数", Group: semGroup, Target: "total", Metric: "nsems", Unit: "semaphores", ChartType: "line", Data: semTotalNsemsVals},
	)
	for _, owner := range ownerList {
		ownerArraysVals := make([]float64, len(allSamples))
		ownerNsemsVals := make([]float64, len(allSamples))
		for i, s := range allSamples {
			ownerArraysVals[i] = s.OwnerSemArrays[owner]
			ownerNsemsVals[i] = s.OwnerSemNsems[owner]
		}
		series = append(series,
			model.ChartSeries{Name: fmt.Sprintf("%s 信号量集数量", owner), Group: semGroup, Target: owner, Metric: "arrays", Unit: "arrays", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerArraysVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 信号量总数", owner), Group: semGroup, Target: owner, Metric: "nsems", Unit: "semaphores", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerNsemsVals},
		)
	}

	// ----------------------------------------------------
	// Group 4: 消息队列与积压 (Targets: total, owner...)
	// ----------------------------------------------------
	msgGroup := "消息队列与积压"
	series = append(series,
		model.ChartSeries{Name: "total 消息队列数量", Group: msgGroup, Target: "total", Metric: "queues", Unit: "queues", ChartType: "line", Data: msgQueuesVals},
		model.ChartSeries{Name: "total 队列空间占用 (KB)", Group: msgGroup, Target: "total", Metric: "used_kb", Unit: "KB", ChartType: "line", Data: msgTotalKbVals},
		model.ChartSeries{Name: "total 消息积压总数", Group: msgGroup, Target: "total", Metric: "messages", Unit: "messages", ChartType: "line", Data: msgTotalMsgsVals},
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
			model.ChartSeries{Name: fmt.Sprintf("%s 消息队列数量", owner), Group: msgGroup, Target: owner, Metric: "queues", Unit: "queues", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerQueuesVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 队列空间占用 (KB)", owner), Group: msgGroup, Target: owner, Metric: "used_kb", Unit: "KB", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerKbVals},
			model.ChartSeries{Name: fmt.Sprintf("%s 消息积压总数", owner), Group: msgGroup, Target: owner, Metric: "messages", Unit: "messages", ChartType: "line", Tags: map[string]string{"owner": owner}, Data: ownerMsgsVals},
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
	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生 ipcs 引擎 (多核并行 %d核并发, 降采样全景 %d点)", numWorkers, len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生 ipcs 引擎 (多核并行 %d核并发, 高精原始 %d点)", numWorkers, rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}

	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}

	// 3. 目标分组过滤下推 (支持按 Group ID 或 Group Name 投影)
	if pCtx.TargetGroup != "" && pCtx.TargetGroup != "__all__" {
		resp = filterResponseByGroup(resp, pCtx.TargetGroup)
	}

	return resp, nil
}
