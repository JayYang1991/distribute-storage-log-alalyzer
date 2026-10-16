package indexer

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// RuleHitData 记录规则命中信息
type RuleHitData struct {
	RuleID   string
	RuleName string
	Desc     string
	Rule     *model.Rule
}

// InfoRecord 记录单条高熵前序 INFO 日志
type InfoRecord struct {
	Line int64
	Time string
	Text string
}

// LogFilterDelegate 抽象的多级过滤与分析委托接口 (由上层业务模块实现，解除循环依赖)
type LogFilterDelegate interface {
	IsNoise(relPath, content string) bool
	MatchFault(relPath, content string) (bool, *RuleHitData)
	ExtractParams(clusterID, content string)
	DetectLevel(lineBytes []byte) string
	ParseTimestamp(lineStr string) (string, time.Time, bool)
}

// ChunkedPipelineOptions 并发分块切片执行选项
type ChunkedPipelineOptions struct {
	MinChunkSize       int64 // 最小切片大小 (默认 2MB)
	MaxWorkers         int   // 最大工作线程数 (默认 runtime.NumCPU())
	MaxEvents          int   // 最大返回事件数 (默认 150)
	MaxLineLength      int   // 单行最大字节数 (默认 1MB)
	TailLines          int   // 尾部快速采样行数 (0 为全量扫描)
	TargetLevels       map[string]bool
	StartTime          time.Time
	EndTime            time.Time
	HasStartTime       bool
	HasEndTime         bool
	DrainSimThreshold  float64
	DrainMaxDepth      int
	DrainAllowedLevels map[string]bool
	PreprocessRules    []*model.PreprocessRule
	IsContinuationLine func([]byte) bool // 判断是否为多行异常堆栈的延续行
}

// ChunkPipelineResult 分块并行流水线执行结果
type ChunkPipelineResult struct {
	Stats        model.SingleFileAIScanStats
	Clusters     []*Cluster
	LineRuleHits map[int64]*RuleHitData
	InfoRecords  []InfoRecord
}

// FileChunkRange 描述单个分块在文件中的物理字节区间与起始行号
type FileChunkRange struct {
	Index       int
	StartOffset int64
	EndOffset   int64
	StartLine   int64
}

// PlanChunkRangesWithHeaderAlignment 规划自适应物理分块，并在换行与多行日志首行边界语义对齐
func PlanChunkRangesWithHeaderAlignment(
	filePath string,
	fileSize int64,
	minChunkSize int64,
	maxWorkers int,
	isContinuation func([]byte) bool,
) ([]FileChunkRange, error) {
	if minChunkSize <= 0 {
		minChunkSize = 2 * 1024 * 1024 // 默认 2MB 分块下限，防止微切片损耗
	}
	if maxWorkers <= 0 {
		maxWorkers = runtime.NumCPU()
	}

	// 若文件小于 4MB，直接返回单分块，避免调度开销
	if fileSize < 4*1024*1024 {
		return []FileChunkRange{
			{
				Index:       0,
				StartOffset: 0,
				EndOffset:   fileSize,
				StartLine:   1,
			},
		}, nil
	}

	numWorkers := maxWorkers
	if int64(numWorkers) > fileSize/minChunkSize {
		numWorkers = int(fileSize / minChunkSize)
	}
	if numWorkers < 1 {
		numWorkers = 1
	}
	if numWorkers == 1 {
		return []FileChunkRange{
			{
				Index:       0,
				StartOffset: 0,
				EndOffset:   fileSize,
				StartLine:   1,
			},
		}, nil
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	step := fileSize / int64(numWorkers)
	alignedOffsets := make([]int64, numWorkers)
	alignedOffsets[0] = 0

	readBuf := make([]byte, 64*1024)

	// 对中间切分点进行换行与日志 Header 语义对齐
	for w := 1; w < numWorkers; w++ {
		targetOffset := int64(w) * step
		if _, err := file.Seek(targetOffset, io.SeekStart); err != nil {
			alignedOffsets[w] = targetOffset
			continue
		}

		reader := bufio.NewReader(file)
		currOffset := targetOffset

		// 1. 跳过当前未读完的一行，滑动到第一个 \n 之后
		discarded, dErr := reader.ReadBytes('\n')
		currOffset += int64(len(discarded))
		if dErr != nil {
			alignedOffsets[w] = fileSize
			continue
		}

		// 2. 检查接下来的行是否为堆栈延续行；若是，继续向后滑动到新的一条日志 Header
		if isContinuation != nil {
			for {
				peekBytes, _ := reader.Peek(64)
				if len(peekBytes) == 0 {
					break
				}
				if isContinuation(peekBytes) {
					lineBytes, lErr := reader.ReadBytes('\n')
					currOffset += int64(len(lineBytes))
					if lErr != nil {
						break
					}
				} else {
					break
				}
			}
		}

		if currOffset > fileSize {
			currOffset = fileSize
		}
		alignedOffsets[w] = currOffset
	}

	// 快速计算各对齐分块的起始行号 (使用 256KB 缓存高效扫描 \n)
	startLines := make([]int64, numWorkers)
	startLines[0] = 1

	if _, err := file.Seek(0, io.SeekStart); err == nil {
		scanOffset := int64(0)
		currLine := int64(1)
		for w := 1; w < numWorkers; w++ {
			target := alignedOffsets[w]
			for scanOffset < target {
				toRead := int64(len(readBuf))
				if target-scanOffset < toRead {
					toRead = target - scanOffset
				}
				n, rErr := file.Read(readBuf[:toRead])
				if n > 0 {
					currLine += int64(bytes.Count(readBuf[:n], []byte{'\n'}))
					scanOffset += int64(n)
				}
				if rErr != nil {
					break
				}
			}
			startLines[w] = currLine
		}
	}

	ranges := make([]FileChunkRange, numWorkers)
	for w := 0; w < numWorkers; w++ {
		end := fileSize
		if w < numWorkers-1 {
			end = alignedOffsets[w+1]
		}
		ranges[w] = FileChunkRange{
			Index:       w,
			StartOffset: alignedOffsets[w],
			EndOffset:   end,
			StartLine:   startLines[w],
		}
	}

	return ranges, nil
}

type workerOutput struct {
	stats        model.SingleFileAIScanStats
	miner        *DrainMiner
	lineRuleHits map[int64]*RuleHitData
	infoRecords  []InfoRecord
	err          error
}

// SeekTailOffset 逆向快速采样扫描文件末尾 N 行的起始字节偏移
func SeekTailOffset(f *os.File, tailLines int) int64 {
	if tailLines <= 0 || f == nil {
		return 0
	}
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return 0
	}
	size := fi.Size()
	offset := size
	linesFound := 0

	bufSize := 32 * 1024
	buf := make([]byte, bufSize)

	for offset > 0 {
		readSize := int64(bufSize)
		if offset < readSize {
			readSize = offset
		}
		offset -= readSize

		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return 0
		}
		n, err := f.Read(buf[:readSize])
		if err != nil || n == 0 {
			break
		}

		for i := n - 1; i >= 0; i-- {
			if offset+int64(i) == size-1 && buf[i] == '\n' {
				continue
			}
			if buf[i] == '\n' {
				linesFound++
				if linesFound == tailLines {
					targetPos := offset + int64(i) + 1
					_, _ = f.Seek(targetPos, io.SeekStart)
					return targetPos
				}
			}
		}
	}

	_, _ = f.Seek(0, io.SeekStart)
	return 0
}

// ExecuteChunkedPipeline 通用多核分块执行引擎 (提供 48+ 核心 Map-Reduce 无锁并行加速)
func ExecuteChunkedPipeline(
	ctx context.Context,
	filePath string,
	relPath string,
	opts ChunkedPipelineOptions,
	delegate LogFilterDelegate,
) (*ChunkPipelineResult, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("读取日志文件属性失败: %w", err)
	}
	fileSize := fi.Size()

	var ranges []FileChunkRange
	if opts.TailLines > 0 {
		f, fErr := os.Open(filePath)
		if fErr != nil {
			return nil, fmt.Errorf("读取日志文件失败: %w", fErr)
		}
		tailOffset := SeekTailOffset(f, opts.TailLines)
		f.Close()
		ranges = []FileChunkRange{
			{
				Index:       0,
				StartOffset: tailOffset,
				EndOffset:   fileSize,
				StartLine:   1,
			},
		}
	} else {
		var pErr error
		ranges, pErr = PlanChunkRangesWithHeaderAlignment(filePath, fileSize, opts.MinChunkSize, opts.MaxWorkers, opts.IsContinuationLine)
		if pErr != nil {
			return nil, fmt.Errorf("规划日志多核分块失败: %w", pErr)
		}
	}

	numRanges := len(ranges)
	outputs := make([]workerOutput, numRanges)
	var wg sync.WaitGroup

	for i := 0; i < numRanges; i++ {
		wg.Add(1)
		go func(cr FileChunkRange) {
			defer wg.Done()

			select {
			case <-ctx.Done():
				outputs[cr.Index] = workerOutput{err: ctx.Err()}
				return
			default:
			}

			out, wErr := processChunkRange(ctx, filePath, relPath, cr, opts, delegate)
			if wErr != nil {
				outputs[cr.Index] = workerOutput{err: wErr}
			} else {
				outputs[cr.Index] = *out
			}
		}(ranges[i])
	}

	wg.Wait()

	// 检查是否有不可恢复的错误
	for _, out := range outputs {
		if out.err != nil {
			return nil, out.err
		}
	}

	// ----------------- Reduce 归并阶段 -----------------
	finalResult := &ChunkPipelineResult{
		Stats: model.SingleFileAIScanStats{
			FilePath: relPath,
		},
		LineRuleHits: make(map[int64]*RuleHitData),
	}

	simThresh := opts.DrainSimThreshold
	if simThresh <= 0 {
		simThresh = 0.55
	}
	maxDepth := opts.DrainMaxDepth
	if maxDepth <= 0 {
		maxDepth = 4
	}
	finalMiner := NewDrainMiner(simThresh, maxDepth)
	if len(opts.DrainAllowedLevels) > 0 {
		finalMiner.SetAllowedLevels(opts.DrainAllowedLevels)
	}
	if len(opts.PreprocessRules) > 0 {
		finalMiner.SetPreprocessRules(opts.PreprocessRules)
	}

	// 1. 汇总累加计数与合并各 Worker 私有数据
	for _, out := range outputs {
		finalResult.Stats.TotalLinesScanned += out.stats.TotalLinesScanned
		finalResult.Stats.MatchedLevelLines += out.stats.MatchedLevelLines
		finalResult.Stats.SuppressedNoises += out.stats.SuppressedNoises
		finalResult.Stats.MatchedKnownFaults += out.stats.MatchedKnownFaults

		for line, hit := range out.lineRuleHits {
			finalResult.LineRuleHits[line] = hit
		}

		if len(out.infoRecords) > 0 {
			finalResult.InfoRecords = append(finalResult.InfoRecords, out.infoRecords...)
		}

		// 树状合并聚类簇
		if out.miner != nil {
			finalMiner.Merge(out.miner)
		}
	}

	// 2. 聚类簇按照首现物理行号升序排列保全时序因果链
	clusters := finalMiner.GetClusters()
	sort.Slice(clusters, func(i, j int) bool {
		return clusters[i].SampleLine < clusters[j].SampleLine
	})

	if opts.MaxEvents > 0 && len(clusters) > opts.MaxEvents {
		clusters = clusters[:opts.MaxEvents]
	}
	finalResult.Clusters = clusters

	// 3. 保留前序 INFO 列表排序
	if len(finalResult.InfoRecords) > 0 {
		sort.Slice(finalResult.InfoRecords, func(i, j int) bool {
			return finalResult.InfoRecords[i].Line < finalResult.InfoRecords[j].Line
		})
		if len(finalResult.InfoRecords) > 50 {
			finalResult.InfoRecords = finalResult.InfoRecords[len(finalResult.InfoRecords)-50:]
		}
	}

	return finalResult, nil
}

type pipelineLogBlock struct {
	firstLine int64
	lastLine  int64
	level     string
	lines     []string
}

func processChunkRange(
	ctx context.Context,
	filePath string,
	relPath string,
	cr FileChunkRange,
	opts ChunkedPipelineOptions,
	delegate LogFilterDelegate,
) (*workerOutput, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if cr.StartOffset > 0 {
		if _, err := file.Seek(cr.StartOffset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	// 构造分块的有界读取器
	chunkLength := cr.EndOffset - cr.StartOffset
	limitedReader := io.LimitReader(file, chunkLength)
	scanner := bufio.NewScanner(limitedReader)

	bufSize := 64 * 1024
	maxLine := opts.MaxLineLength
	if maxLine <= 0 {
		maxLine = 1024 * 1024
	}
	scanner.Buffer(make([]byte, bufSize), maxLine)

	simThresh := opts.DrainSimThreshold
	if simThresh <= 0 {
		simThresh = 0.55
	}
	maxDepth := opts.DrainMaxDepth
	if maxDepth <= 0 {
		maxDepth = 4
	}
	localMiner := NewDrainMiner(simThresh, maxDepth)
	if len(opts.DrainAllowedLevels) > 0 {
		localMiner.SetAllowedLevels(opts.DrainAllowedLevels)
	}
	if len(opts.PreprocessRules) > 0 {
		localMiner.SetPreprocessRules(opts.PreprocessRules)
	}

	out := &workerOutput{
		miner:        localMiner,
		lineRuleHits: make(map[int64]*RuleHitData),
		infoRecords:  make([]InfoRecord, 0, 50),
	}

	currentLine := cr.StartLine - 1
	var currentBlock *pipelineLogBlock

	flushBlock := func() {
		if currentBlock == nil {
			return
		}
		out.stats.MatchedLevelLines++
		fullContent := strings.Join(currentBlock.lines, "\n")

		// 1. 误报过滤
		if delegate != nil && delegate.IsNoise(relPath, fullContent) {
			out.stats.SuppressedNoises++
			currentBlock = nil
			return
		}

		// 2. 故障规则匹配
		if delegate != nil {
			if hit, ruleData := delegate.MatchFault(relPath, fullContent); hit && ruleData != nil {
				out.stats.MatchedKnownFaults++
				out.lineRuleHits[currentBlock.firstLine] = ruleData
			}
		}

		// 3. Drain 模式挖掘
		cluster := localMiner.AddLogWithLineSpan(fullContent, relPath, currentBlock.firstLine, currentBlock.lastLine)
		if cluster != nil && delegate != nil {
			delegate.ExtractParams(cluster.ID, fullContent)
		}
		currentBlock = nil
	}

	checkCancelCount := 0

	for scanner.Scan() {
		currentLine++
		checkCancelCount++
		if checkCancelCount%10000 == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}
		}

		lineBytes := scanner.Bytes()
		out.stats.TotalLinesScanned++

		// 多行堆栈延续行检查
		if currentBlock != nil && opts.IsContinuationLine != nil && opts.IsContinuationLine(lineBytes) {
			lineStr := string(lineBytes)
			if len(currentBlock.lines) < 25 {
				currentBlock.lines = append(currentBlock.lines, lineStr)
			} else if len(currentBlock.lines) == 25 {
				currentBlock.lines = append(currentBlock.lines, "\t... [堆栈过长已自动折叠省略] ...")
			}
			currentBlock.lastLine = currentLine
			continue
		}

		// 提交上一日志 Block
		flushBlock()

		// 级别探测
		lineLevel := "INFO"
		if delegate != nil {
			lineLevel = delegate.DetectLevel(lineBytes)
		}

		// 收集前序 INFO 采样
		if lineLevel == "INFO" && delegate != nil {
			lineStr := string(lineBytes)
			ts, _, _ := delegate.ParseTimestamp(lineStr)
			if len(out.infoRecords) < 50 {
				out.infoRecords = append(out.infoRecords, InfoRecord{
					Line: currentLine,
					Time: ts,
					Text: lineStr,
				})
			} else {
				out.infoRecords = append(out.infoRecords[1:], InfoRecord{
					Line: currentLine,
					Time: ts,
					Text: lineStr,
				})
			}
		}

		if len(opts.TargetLevels) > 0 && !opts.TargetLevels[lineLevel] {
			continue
		}

		lineStr := string(lineBytes)

		// 时间窗口过滤
		if (opts.HasStartTime || opts.HasEndTime) && delegate != nil {
			if _, t, ok := delegate.ParseTimestamp(lineStr); ok && !t.IsZero() {
				if opts.HasStartTime && t.Before(opts.StartTime) {
					continue
				}
				if opts.HasEndTime && t.After(opts.EndTime) {
					continue
				}
			}
		}

		currentBlock = &pipelineLogBlock{
			firstLine: currentLine,
			lastLine:  currentLine,
			level:     lineLevel,
			lines:     []string{lineStr},
		}
	}

	flushBlock()

	if err := scanner.Err(); err != nil && err != io.EOF {
		return nil, err
	}

	return out, nil
}
