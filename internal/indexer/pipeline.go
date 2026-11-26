package indexer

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
	"strings"
	"sync"
	"sync/atomic"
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
	ClusterMap   map[string]string // Phase 3a: chunk:clusterID -> finalClusterID 映射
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

// countLinesInFile 统计文件中指定字节区间内的物理行数 (支持 context 取消并准确传播 I/O 错误)
func countLinesInFile(ctx context.Context, f *os.File, startOffset, endOffset int64) (int64, error) {
	if startOffset >= endOffset || f == nil {
		return 0, nil
	}
	if ctx != nil {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
	}
	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return 0, err
	}
	limited := io.LimitReader(f, endOffset-startOffset)
	buf := make([]byte, 256*1024)
	var lines int64
	var lastByte byte = '\n'
	for {
		if ctx != nil {
			select {
			case <-ctx.Done():
				return lines, ctx.Err()
			default:
			}
		}
		n, err := limited.Read(buf)
		if n > 0 {
			lines += int64(bytes.Count(buf[:n], []byte{'\n'}))
			lastByte = buf[n-1]
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return lines, err
		}
	}
	if lastByte != '\n' {
		lines++
	}
	return lines, nil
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
	var tailStartLine int64 = 1
	var totalPhysicalLines int64 = 0

	if opts.TailLines > 0 {
		f, fErr := os.Open(filePath)
		if fErr != nil {
			return nil, fmt.Errorf("读取日志文件失败: %w", fErr)
		}
		tailOffset := SeekTailOffset(f, opts.TailLines)
		var precedingLines int64 = 0
		if tailOffset > 0 {
			var pErr error
			precedingLines, pErr = countLinesInFile(ctx, f, 0, tailOffset)
			if pErr != nil {
				f.Close()
				return nil, fmt.Errorf("统计前序物理行数失败: %w", pErr)
			}
		}
		tailLinesInFile, tErr := countLinesInFile(ctx, f, tailOffset, fileSize)
		f.Close()
		if tErr != nil {
			return nil, fmt.Errorf("统计尾部物理行数失败: %w", tErr)
		}

		tailStartLine = precedingLines + 1
		totalPhysicalLines = precedingLines + tailLinesInFile
		ranges = []FileChunkRange{
			{
				Index:       0,
				StartOffset: tailOffset,
				EndOffset:   fileSize,
				StartLine:   tailStartLine,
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
		ClusterMap:   make(map[string]string),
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
	finalMiner.SetMaxClusters(1000)
	if len(opts.DrainAllowedLevels) > 0 {
		finalMiner.SetAllowedLevels(opts.DrainAllowedLevels)
	}
	if len(opts.PreprocessRules) > 0 {
		finalMiner.SetPreprocessRules(opts.PreprocessRules)
	}

	// 1. 汇总累加计数与合并各 Worker 私有数据
	for chunkIdx, out := range outputs {
		finalResult.Stats.TotalLinesScanned += out.stats.TotalLinesScanned
		finalResult.Stats.MatchedLevelLines += out.stats.MatchedLevelLines
		finalResult.Stats.SuppressedNoises += out.stats.SuppressedNoises
		finalResult.Stats.MatchedKnownFaults += out.stats.MatchedKnownFaults

		for line, hit := range out.lineRuleHits {
			if len(finalResult.LineRuleHits) < 2000 {
				finalResult.LineRuleHits[line] = hit
			}
		}

		if len(out.infoRecords) > 0 {
			finalResult.InfoRecords = append(finalResult.InfoRecords, out.infoRecords...)
		}

		// 树状合并聚类簇并记录映射关系
		if out.miner != nil {
			chunkMapping := finalMiner.MergeWithMapping(out.miner)
			for localID, finalID := range chunkMapping {
				finalResult.ClusterMap[fmt.Sprintf("%d:%s", chunkIdx, localID)] = finalID
			}
		}
	}

	if finalMiner.GetTruncatedClusters() > 0 {
		finalResult.Stats.IsTruncated = true
		finalResult.Stats.CoverageWarnings = append(finalResult.Stats.CoverageWarnings,
			fmt.Sprintf("聚类模式已达容量上限 (%d)，已自动截断 %d 个低危聚类", finalMiner.maxClusters, finalMiner.GetTruncatedClusters()))
	}

	if opts.TailLines > 0 {
		finalResult.Stats.FileTotalLines = totalPhysicalLines
		finalResult.Stats.ScannedStartLine = tailStartLine
		finalResult.Stats.ScannedEndLine = totalPhysicalLines
		finalResult.Stats.TotalLines = totalPhysicalLines
	} else {
		finalResult.Stats.FileTotalLines = finalResult.Stats.TotalLinesScanned
		finalResult.Stats.ScannedStartLine = 1
		finalResult.Stats.ScannedEndLine = finalResult.Stats.TotalLinesScanned
		finalResult.Stats.TotalLines = finalResult.Stats.TotalLinesScanned
	}

	// 2. 聚类簇按照全包特征综合打分与多样性保留，排序保全时序因果链
	clusters := finalMiner.GetClusters()
	totalClustersCount := len(clusters)

	selectedClusters := RankAndSelectClusters(clusters, opts.MaxEvents, finalResult.LineRuleHits, delegate, relPath)
	finalResult.Clusters = selectedClusters

	finalResult.Stats.TotalClusters = totalClustersCount
	finalResult.Stats.SelectedClusters = len(selectedClusters)
	finalResult.Stats.OmittedClusters = totalClustersCount - len(selectedClusters)
	if finalResult.Stats.OmittedClusters > 0 {
		finalResult.Stats.IsTruncated = true
	}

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

// RankAndSelectClusters 在流式多核聚类完成后，依据全包全局特征执行高保真优先级排序与多样性保留
// 确保已知确诊故障、FATAL/CRITICAL 高危、罕见单发严重报错、突发雪崩以及尾部最新事件均不被截断丢弃
func RankAndSelectClusters(
	clusters []*Cluster,
	maxEvents int,
	lineRuleHits map[int64]*RuleHitData,
	delegate LogFilterDelegate,
	relPath string,
) []*Cluster {
	if maxEvents <= 0 || len(clusters) <= maxEvents {
		sort.Slice(clusters, func(i, j int) bool {
			if clusters[i].SampleLine != clusters[j].SampleLine {
				return clusters[i].SampleLine < clusters[j].SampleLine
			}
			return clusters[i].ID < clusters[j].ID
		})
		return clusters
	}

	var minLine int64 = 0
	var maxLine int64 = 0
	for _, c := range clusters {
		if minLine == 0 || (c.SampleLine > 0 && c.SampleLine < minLine) {
			minLine = c.SampleLine
		}
		if c.LastLine > maxLine {
			maxLine = c.LastLine
		}
		if c.SampleLine > maxLine {
			maxLine = c.SampleLine
		}
	}
	lineSpan := maxLine - minLine

	type scoredCluster struct {
		cluster *Cluster
		score   float64
	}

	scored := make([]scoredCluster, len(clusters))
	templatePatternCounts := make(map[string]int)

	for i, c := range clusters {
		var s float64 = 0

		// 1. 已知确诊故障匹配 (首要保证)
		isKnownFault := false
		if lineRuleHits != nil && lineRuleHits[c.SampleLine] != nil {
			isKnownFault = true
		} else if delegate != nil {
			if hit, _ := delegate.MatchFault(relPath, c.Sample); hit {
				isKnownFault = true
			}
		}
		if isKnownFault {
			s += 100000.0
		}

		// 2. 日志级别严重度
		uLvl := strings.ToUpper(c.Level)
		switch uLvl {
		case "FATAL", "CRITICAL", "CRIT", "FTL", "EMERG":
			s += 50000.0
		case "ERROR", "ERR":
			s += 20000.0
		case "WARN", "WARNING", "WRN":
			s += 5000.0
		default:
			s += 1000.0
		}

		// 3. 罕见严重单发/低频故障 (Uncommon severe failures)
		if (uLvl == "FATAL" || uLvl == "CRITICAL" || uLvl == "ERROR" || uLvl == "ERR") && c.Count <= 2 {
			s += 10000.0
		}

		// 4. 高频爆发/激增计数
		if c.Count > 1 {
			boost := math.Log10(float64(c.Count)+1) * 3000.0
			s += boost
		}

		// 5. 首发与近期事件保留 (Earliest alongside recent)
		if lineSpan > 0 {
			relPos := float64(c.SampleLine-minLine) / float64(lineSpan)
			if relPos <= 0.15 {
				s += 8000.0 * (1.0 - relPos)
			}
			lastPos := relPos
			if c.LastLine > 0 && c.LastLine >= minLine {
				lastPos = float64(c.LastLine-minLine) / float64(lineSpan)
			}
			if relPos >= 0.80 || lastPos >= 0.80 {
				s += 12000.0
			}
		}

		// 6. 模板多样性惩罚 (Bounded diversity)
		tplKey := strings.Join(c.Tokens, " ")
		templatePatternCounts[tplKey]++
		cnt := templatePatternCounts[tplKey]
		if cnt > 2 && !isKnownFault && uLvl != "FATAL" && uLvl != "CRITICAL" {
			s -= float64(cnt-2) * 2000.0
		}

		scored[i] = scoredCluster{cluster: c, score: s}
	}

	sort.Slice(scored, func(i, j int) bool {
		if math.Abs(scored[i].score-scored[j].score) > 0.001 {
			return scored[i].score > scored[j].score
		}
		if scored[i].cluster.SampleLine != scored[j].cluster.SampleLine {
			return scored[i].cluster.SampleLine < scored[j].cluster.SampleLine
		}
		return scored[i].cluster.ID < scored[j].cluster.ID
	})

	selected := make([]*Cluster, maxEvents)
	for i := 0; i < maxEvents; i++ {
		selected[i] = scored[i].cluster
	}

	sort.Slice(selected, func(i, j int) bool {
		if selected[i].SampleLine != selected[j].SampleLine {
			return selected[i].SampleLine < selected[j].SampleLine
		}
		return selected[i].ID < selected[j].ID
	})

	return selected
}

type pipelineLogBlock struct {
	firstLine         int64
	lastLine          int64
	sampleEndLine     int64
	startByte         int64
	endByte           int64
	sampleEndByte     int64
	isSampleTruncated bool
	capturedLines     int
	level             string
	lines             []string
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

	var lastAdvance int
	scanLinesTrackingBytes := func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		if atEOF && len(data) == 0 {
			return 0, nil, nil
		}
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			advance = i + 1
			lastAdvance = advance
			token = data[0:i]
			if len(token) > 0 && token[len(token)-1] == '\r' {
				token = token[:len(token)-1]
			}
			return advance, token, nil
		}
		if atEOF {
			advance = len(data)
			lastAdvance = advance
			token = data
			if len(token) > 0 && token[len(token)-1] == '\r' {
				token = token[:len(token)-1]
			}
			return advance, token, nil
		}
		return 0, nil, nil
	}
	scanner.Split(scanLinesTrackingBytes)

	simThresh := opts.DrainSimThreshold
	if simThresh <= 0 {
		simThresh = 0.55
	}
	maxDepth := opts.DrainMaxDepth
	if maxDepth <= 0 {
		maxDepth = 4
	}
	localMiner := NewDrainMiner(simThresh, maxDepth)
	localMiner.SetMaxClusters(1000)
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
	currentByteOffset := cr.StartOffset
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
				if len(out.lineRuleHits) < 1000 {
					out.lineRuleHits[currentBlock.firstLine] = ruleData
				}
			}
		}

		// 3. Drain 模式挖掘
		cluster := localMiner.AddLogWithLineSpanOffsetsAndTruncation(
			fullContent,
			relPath,
			currentBlock.firstLine,
			currentBlock.lastLine,
			currentBlock.startByte,
			currentBlock.endByte,
			currentBlock.sampleEndLine,
			currentBlock.sampleEndByte,
			currentBlock.isSampleTruncated,
			currentBlock.capturedLines,
		)
		if cluster != nil && delegate != nil {
			// Phase 3a: 注入带分块序号前缀的 key，杜绝多核分块局部 clusterID 碰撞与变元统计污染
			delegate.ExtractParams(fmt.Sprintf("%d:%s", cr.Index, cluster.ID), fullContent)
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
		consumed := int64(lastAdvance)
		lineStartByte := currentByteOffset
		lineEndByte := currentByteOffset + int64(len(lineBytes))
		currentByteOffset += consumed
		out.stats.TotalLinesScanned++

		// 多行堆栈延续行检查
		if currentBlock != nil && opts.IsContinuationLine != nil && opts.IsContinuationLine(lineBytes) {
			lineStr := string(lineBytes)
			if len(currentBlock.lines) < 25 {
				currentBlock.lines = append(currentBlock.lines, lineStr)
				currentBlock.sampleEndLine = currentLine
				currentBlock.sampleEndByte = lineEndByte
				currentBlock.capturedLines++
			} else if len(currentBlock.lines) == 25 {
				currentBlock.lines = append(currentBlock.lines, "\t... [堆栈过长已自动折叠省略] ...")
				currentBlock.isSampleTruncated = true
			}
			currentBlock.lastLine = currentLine
			currentBlock.endByte = lineEndByte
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
			firstLine:         currentLine,
			lastLine:          currentLine,
			sampleEndLine:     currentLine,
			startByte:         lineStartByte,
			endByte:           lineEndByte,
			sampleEndByte:     lineEndByte,
			capturedLines:     1,
			isSampleTruncated: false,
			level:             lineLevel,
			lines:             []string{lineStr},
		}
	}

	flushBlock()

	if err := scanner.Err(); err != nil && err != io.EOF {
		return nil, err
	}

	return out, nil
}

// SearchLineMatcher 跨模块通用的日志单行多条件匹配器 (支持多关键词 AND/OR、正则表达式、大小写敏感、全词匹配与时间过滤)
type SearchLineMatcher struct {
	Terms               [][]byte
	Regs                []*regexp.Regexp
	Operator            string
	StartTime           time.Time
	EndTime             time.Time
	HasStartTime        bool
	HasEndTime          bool
	CaseSensitive       bool
	IsRegex             bool
	WholeWord           bool
	ExcludedNoTimeCount int64 // 因用户显式指定时间过滤，排除的时间戳未知候选记录数
}

// NewSearchLineMatcher 根据 SearchQuery 构建通用的单行日志匹配器
func NewSearchLineMatcher(q *model.SearchQuery) (*SearchLineMatcher, error) {
	if q == nil {
		return &SearchLineMatcher{Operator: "AND"}, nil
	}
	lm := &SearchLineMatcher{
		Operator:      q.NormalizedOperator(),
		CaseSensitive: q.CaseSensitive,
		IsRegex:       q.IsRegex,
		WholeWord:     q.WholeWord,
	}

	if q.StartTime != "" {
		if t, ok := ParseLogTimeToTime(q.StartTime); ok {
			lm.StartTime = t
			lm.HasStartTime = true
		}
	}
	if q.EndTime != "" {
		if t, ok := ParseLogTimeToTime(q.EndTime); ok {
			lm.EndTime = t
			lm.HasEndTime = true
		}
	}

	terms := q.NormalizedTerms()
	for _, term := range terms {
		if lm.IsRegex {
			pattern := term
			if lm.WholeWord {
				pattern = `\b(?:` + pattern + `)\b`
			}
			if !lm.CaseSensitive {
				pattern = "(?i)" + pattern
			}
			r, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("无效正则表达式 [%s]: %w", term, err)
			}
			lm.Regs = append(lm.Regs, r)
		} else {
			lm.Terms = append(lm.Terms, []byte(term))
		}
	}

	return lm, nil
}

// Match 判断指定字节流日志行是否符合检索条件
func (lm *SearchLineMatcher) Match(lineBytes []byte) bool {
	return lm.MatchWithRef(lineBytes, time.Time{})
}

// MatchWithRef 判断指定字节流日志行是否符合检索条件，并基于参考时间 (如文件 ModTime) 为无年份时间戳 (如 syslog) 推测年份
func (lm *SearchLineMatcher) MatchWithRef(lineBytes []byte, refTime time.Time) bool {
	// 1. 时间范围过滤
	if lm.HasStartTime || lm.HasEndTime {
		t, _, ok := ExtractSearchTimestampWithRef(string(lineBytes), refTime)
		if !ok {
			// 明确时间未知处理策略：当用户显式指定时间范围过滤时，未识别时间的记录不视为在时间窗口内，防止前缀日志或非时间日志绕过过滤
			// 仅当该行日志满足关键词/正则等其他检索条件时，累加 ExcludedNoTimeCount 统计
			if lm.MatchTermsOnly(lineBytes) {
				atomic.AddInt64(&lm.ExcludedNoTimeCount, 1)
			}
			return false
		}
		if lm.HasStartTime && t.Before(lm.StartTime) {
			return false
		}
		if lm.HasEndTime && t.After(lm.EndTime) {
			return false
		}
	}

	return lm.MatchTermsOnly(lineBytes)
}

// MatchTermsOnly 仅针对关键词/正则表达式进行内容匹配 (不执行时间范围过滤)
func (lm *SearchLineMatcher) MatchTermsOnly(lineBytes []byte) bool {
	// 1. 空关键词，全部匹配
	if len(lm.Terms) == 0 && len(lm.Regs) == 0 {
		return true
	}

	// 2. 多词匹配计算
	if lm.Operator == "OR" {
		if lm.IsRegex {
			for _, r := range lm.Regs {
				if r.Match(lineBytes) {
					return true
				}
			}
			return false
		}
		for _, tb := range lm.Terms {
			if lm.matchSingleTerm(lineBytes, tb) {
				return true
			}
		}
		return false
	}

	// AND (默认)
	if lm.IsRegex {
		for _, r := range lm.Regs {
			if !r.Match(lineBytes) {
				return false
			}
		}
		return true
	}
	for _, tb := range lm.Terms {
		if !lm.matchSingleTerm(lineBytes, tb) {
			return false
		}
	}
	return true
}

// MatchLineText 字符串版匹配入口
func (lm *SearchLineMatcher) MatchLineText(line string) bool {
	return lm.Match([]byte(line))
}

func (lm *SearchLineMatcher) matchSingleTerm(lineBytes, termBytes []byte) bool {
	if len(termBytes) == 0 {
		return true
	}
	if lm.WholeWord {
		return BytesContainsWholeWord(lineBytes, termBytes, lm.CaseSensitive)
	}
	if lm.CaseSensitive {
		return bytes.Contains(lineBytes, termBytes)
	}
	return BytesContainsFoldASCII(lineBytes, termBytes)
}

// BytesContainsFoldASCII 快速 ASCII 忽略大小写子串匹配
func BytesContainsFoldASCII(s, substr []byte) bool {
	if len(substr) == 0 {
		return true
	}
	if len(s) < len(substr) {
		return false
	}
	c0 := substr[0]
	c0Alt := c0
	if c0 >= 'a' && c0 <= 'z' {
		c0Alt = c0 - 32
	} else if c0 >= 'A' && c0 <= 'Z' {
		c0Alt = c0 + 32
	}

	maxI := len(s) - len(substr)
	for i := 0; i <= maxI; i++ {
		b := s[i]
		if b == c0 || b == c0Alt {
			matched := true
			for j := 1; j < len(substr); j++ {
				sb := s[i+j]
				tb := substr[j]
				if sb != tb {
					if sb >= 'A' && sb <= 'Z' {
						sb += 32
					}
					if tb >= 'A' && tb <= 'Z' {
						tb += 32
					}
					if sb != tb {
						matched = false
						break
					}
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}

// BytesContainsWholeWord 检查 s 中是否包含全词匹配的 substr (支持大小写敏感控制与单词边界 \b)
func BytesContainsWholeWord(s, substr []byte, caseSensitive bool) bool {
	n := len(substr)
	if n == 0 {
		return true
	}
	m := len(s)
	if m < n {
		return false
	}

	c0 := substr[0]
	c0Alt := c0
	if !caseSensitive {
		if c0 >= 'a' && c0 <= 'z' {
			c0Alt = c0 - 32
		} else if c0 >= 'A' && c0 <= 'Z' {
			c0Alt = c0 + 32
		}
	}

	maxI := m - n
	for i := 0; i <= maxI; i++ {
		b := s[i]
		var hitFirst bool
		if caseSensitive {
			hitFirst = (b == c0)
		} else {
			hitFirst = (b == c0 || b == c0Alt)
		}

		if hitFirst {
			if i > 0 && isWordByte(s[i-1]) {
				continue
			}

			matched := true
			for j := 1; j < n; j++ {
				sb := s[i+j]
				tb := substr[j]
				if caseSensitive {
					if sb != tb {
						matched = false
						break
					}
				} else {
					if sb != tb {
						if sb >= 'A' && sb <= 'Z' {
							sb += 32
						}
						if tb >= 'A' && tb <= 'Z' {
							tb += 32
						}
						if sb != tb {
							matched = false
							break
						}
					}
				}
			}

			if matched {
				if i+n < m && isWordByte(s[i+n]) {
					continue
				}
				return true
			}
		}
	}
	return false
}

// ParseLogTimeToTime 解析日志常见时间戳格式为 time.Time (支持完整时区 Z, ±HH:MM, ±HHMM, 空格时区, 纳秒小数等)
func ParseLogTimeToTime(tsStr string) (time.Time, bool) {
	tsStr = strings.TrimSpace(tsStr)
	if tsStr == "" {
		return time.Time{}, false
	}
	// 将逗号小数秒 (如 15:04:05,123) 统一为点号
	if strings.Contains(tsStr, ",") {
		tsStr = strings.Replace(tsStr, ",", ".", 1)
	}

	layouts := []string{
		// 1. 带空格分隔符 + 显式时区 (Z, ±HH:MM, ±HHMM, ±HH, 时区名)
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999Z07:00",
		"2006-01-02 15:04:05.999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05.999999-0700",
		"2006-01-02 15:04:05.999-0700",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05.999999999 -0700",
		"2006-01-02 15:04:05.999 -0700",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05.999999999 -07:00",
		"2006-01-02 15:04:05.999 -07:00",
		"2006-01-02 15:04:05 -07:00",
		// 确定性绝对零偏移命名时区 UTC / GMT (严禁使用泛用 MST layout，防止将 PST/CST 等静默赋予零偏移)
		"2006-01-02 15:04:05.999999999 UTC",
		"2006-01-02 15:04:05.999 UTC",
		"2006-01-02 15:04:05 UTC",
		"2006-01-02 15:04:05.999999999 GMT",
		"2006-01-02 15:04:05.999 GMT",
		"2006-01-02 15:04:05 GMT",

		// 2. ISO 8601 / RFC 3339 (T 分隔符)
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05.999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05.999",
		"2006-01-02T15:04:05",

		// 3. 无时区标准格式 (默认 UTC)
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05.999",
		"2006-01-02 15:04:05",

		// 4. YYYY/MM/DD 斜杠格式
		"2006/01/02 15:04:05.999999999Z07:00",
		"2006/01/02 15:04:05.999Z07:00",
		"2006/01/02 15:04:05Z07:00",
		"2006/01/02 15:04:05.999999999",
		"2006/01/02 15:04:05.999",
		"2006/01/02 15:04:05",
		"2006/01/02 15:04:05 -0700",
		"2006/01/02 15:04:05 -07:00",

		// 5. Syslog / CLF 格式
		"02/Jan/2006:15:04:05 -0700",
		"Jan 02 15:04:05.999999",
		"Jan 02 15:04:05.999",
		"Jan 02 15:04:05",
		"Jan  2 15:04:05.999999",
		"Jan  2 15:04:05.999",
		"Jan  2 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, tsStr); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// InferYearFromRefTime 当解析出的时间戳缺少显式年份 (Year == 0，如 syslog "Nov 26 17:33:52") 时，
// 基于参考时间 (如日志文件的 ModTime) 推测年份；若候选时间明显晚于参考时间 (+48h 容错)，则回退至前一年以处理跨年日志。
func InferYearFromRefTime(t, refTime time.Time) time.Time {
	if t.IsZero() || t.Year() != 0 || refTime.IsZero() {
		return t
	}
	ref := refTime.In(t.Location())
	year := ref.Year()
	candidate := time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	if candidate.Month() != t.Month() || candidate.After(ref.Add(48*time.Hour)) {
		year--
		candidate = time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	}
	return candidate
}

// ParseLogTimeToTimeWithRef 解析日志时间戳，并在缺少显式年份时基于参考时间推测年份
func ParseLogTimeToTimeWithRef(tsStr string, refTime time.Time) (time.Time, bool) {
	t, ok := ParseLogTimeToTime(tsStr)
	if !ok {
		return time.Time{}, false
	}
	if t.Year() == 0 && !refTime.IsZero() {
		t = InferYearFromRefTime(t, refTime)
	}
	return t, true
}

// MatchLogLevel 比较日志级别是否匹配目标过滤级别 (支持 ERR vs ERROR, WARN vs WARNING 等兼容)
func MatchLogLevel(lineLevel, targetLevel string) bool {
	uLevel := strings.ToUpper(strings.TrimSpace(lineLevel))
	tLevel := strings.ToUpper(strings.TrimSpace(targetLevel))
	if tLevel == "" || tLevel == "ALL" {
		return true
	}
	if uLevel == tLevel {
		return true
	}
	if tLevel == "ERROR" && uLevel == "ERR" {
		return true
	}
	if tLevel == "WARN" && (uLevel == "WARNING" || uLevel == "WRN") {
		return true
	}
	return false
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func matchTimezoneLength(s string) int {
	if len(s) == 0 {
		return 0
	}
	prefixSpaces := 0
	if s[0] == ' ' {
		prefixSpaces = 1
	}
	rem := s[prefixSpaces:]
	if len(rem) == 0 {
		return 0
	}

	// 1. "Z" 或 "z"
	if rem[0] == 'Z' || rem[0] == 'z' {
		if len(rem) == 1 || !isWordChar(rem[1]) {
			return prefixSpaces + 1
		}
		return 0
	}

	// 2. "+08:00", "-0500", "+08"
	if rem[0] == '+' || rem[0] == '-' {
		// 格式 A: +HH:MM (len 6: [0]=+/-, [1..2]=digit, [3]=:, [4..5]=digit)
		if len(rem) >= 6 && isDigit(rem[1]) && isDigit(rem[2]) && rem[3] == ':' && isDigit(rem[4]) && isDigit(rem[5]) {
			if len(rem) == 6 || !isWordChar(rem[6]) {
				return prefixSpaces + 6
			}
		}
		// 格式 B: +HHMM (len 5: [0]=+/-, [1..4]=digit)
		if len(rem) >= 5 && isDigit(rem[1]) && isDigit(rem[2]) && isDigit(rem[3]) && isDigit(rem[4]) {
			if len(rem) == 5 || !isWordChar(rem[5]) {
				return prefixSpaces + 5
			}
		}
		// 格式 C: +HH (len 3: [0]=+/-, [1..2]=digit)
		if len(rem) >= 3 && isDigit(rem[1]) && isDigit(rem[2]) {
			if len(rem) == 3 || !isWordChar(rem[3]) {
				return prefixSpaces + 3
			}
		}
		return 0
	}

	// 3. 常见时区缩写白名单 (仅在有前置空格时，避免将 INFO/WARN/ERROR/DEBUG 等日志级别误识别为时区)
	if prefixSpaces > 0 && len(rem) >= 3 {
		wordLen := 0
		for wordLen < len(rem) && rem[wordLen] >= 'A' && rem[wordLen] <= 'Z' {
			wordLen++
		}
		if (wordLen == 3 || wordLen == 4) && (wordLen == len(rem) || !isWordChar(rem[wordLen])) {
			tzName := rem[:wordLen]
			if isAllowedNamedTimezone(tzName) || isAmbiguousNamedTimezone(tzName) {
				return prefixSpaces + wordLen
			}
		}
	}

	return 0
}

// 确定性绝对零偏移命名时区
func isAllowedNamedTimezone(tz string) bool {
	switch tz {
	case "UTC", "GMT":
		return true
	default:
		return false
	}
}

// 包含地域歧义或需要本地映射的缩写时区 (如 PST, CST, EST, MST)。在第一阶段采取保守策略：完整截取为时区后缀，但 ParseLogTimeToTime 因未配置确定性映射返回时间未知，绝不静默使用零偏移产生 8 小时误差
func isAmbiguousNamedTimezone(tz string) bool {
	switch tz {
	case "PST", "PDT", "CST", "CDT", "EST", "EDT", "MST", "MDT":
		return true
	default:
		return false
	}
}

const validNamedTzPattern = `UTC|GMT|PST|PDT|CST|CDT|EST|EDT|MST|MDT`

var searchTimeRegexList = []*regexp.Regexp{
	// 1. 标准 YYYY-MM-DD 或 YYYY/MM/DD 格式 (严格限制时区后缀为 Z, ±HH:MM, ±HHMM, ±HH 或已知标准时区白名单，严禁使用宽泛的任意大写单词，防止误匹配 INFO/WARN/ERROR)
	regexp.MustCompile(`\b\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:\s*(?:Z|[+-]\d{2}(?::?\d{2})?|` + validNamedTzPattern + `))?\b`),
	// 2. Syslog 格式 (如 Oct 17 01:00:00)
	regexp.MustCompile(`\b[A-Za-z]{3}\s+\d{1,2}\s+\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:\s*(?:Z|[+-]\d{2}(?::?\d{2})?|` + validNamedTzPattern + `))?\b`),
}

// ExtractSearchTimestamp 从日志行文本中提取并解析时间戳 (兼顾行首高性能快路径与带前缀的深层正则提取，完整保留时区与小数秒)
func ExtractSearchTimestamp(line string) (time.Time, string, bool) {
	return ExtractSearchTimestampWithRef(line, time.Time{})
}

// ExtractSearchTimestampWithRef 从日志行文本中提取并解析时间戳，并在缺少显式年份时基于参考时间推测年份
func ExtractSearchTimestampWithRef(line string, refTime time.Time) (time.Time, string, bool) {
	if len(line) < 15 {
		return time.Time{}, "", false
	}

	// 1. 高性能 Fast Path: 绝大多数日志以 YYYY-MM-DD 或 YYYY/MM/DD 开头
	if len(line) >= 19 {
		b := line[:19]
		if (b[4] == '-' || b[4] == '/') && (b[7] == '-' || b[7] == '/') &&
			(b[10] == ' ' || b[10] == 'T') && b[13] == ':' && b[16] == ':' &&
			isDigit(b[0]) && isDigit(b[1]) && isDigit(b[2]) && isDigit(b[3]) &&
			isDigit(b[5]) && isDigit(b[6]) && isDigit(b[8]) && isDigit(b[9]) &&
			isDigit(b[11]) && isDigit(b[12]) && isDigit(b[14]) && isDigit(b[15]) &&
			isDigit(b[17]) && isDigit(b[18]) {
			end := 19
			if end < len(line) && (line[end] == '.' || line[end] == ',') {
				end++
				for end < len(line) && isDigit(line[end]) {
					end++
				}
			}
			// 完整保留时区信息 (Z, ±HH:MM, ±HHMM, ±HH, 空格时区等)
			if tzLen := matchTimezoneLength(line[end:]); tzLen > 0 {
				end += tzLen
			}
			tsStr := line[:end]
			if t, ok := ParseLogTimeToTimeWithRef(tsStr, refTime); ok {
				return t, tsStr, true
			}
		}
	}

	// 2. 带前缀日志兼容提取: 限制在前 200 个字符内扫描，防止整行过长消耗性能
	searchScanLimit := len(line)
	if searchScanLimit > 200 {
		searchScanLimit = 200
	}
	scanHeader := line[:searchScanLimit]

	for _, reg := range searchTimeRegexList {
		if loc := reg.FindStringIndex(scanHeader); loc != nil {
			tsStr := scanHeader[loc[0]:loc[1]]
			if t, ok := ParseLogTimeToTimeWithRef(tsStr, refTime); ok {
				return t, tsStr, true
			}
		}
	}

	return time.Time{}, "", false
}
