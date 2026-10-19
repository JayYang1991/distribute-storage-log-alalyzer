package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

// SingleFileEvent 表示经清洗、消噪、聚类后的单文件核心异常事件
type SingleFileEvent = model.SingleFileEvent

var (
	timestampRegex = regexp.MustCompile(`^\[?(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:?\d{2}|Z)?)\]?`)
	ipRegex        = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(?::\d+)?\b`)
	uuidRegex      = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	numberRegex    = regexp.MustCompile(`\b\d+\b`)
)

// GenerateEvidenceIDWithArchive 生成确定性物理证据溯源 ID (结合归档标识、规范路径哈希、版本指纹与采样物理行号跨度)
func GenerateEvidenceIDWithArchive(archiveID, relPath string, startLine, sampleEndLine int64, fileVersion string) string {
	cleanPath := filepath.Clean(relPath)
	h := sha256.New()
	if archiveID != "" {
		h.Write([]byte(archiveID))
		h.Write([]byte("|"))
	}
	h.Write([]byte(cleanPath))
	sum := h.Sum(nil)
	pathHash := hex.EncodeToString(sum[:4])

	ver := fileVersion
	if len(ver) > 8 {
		ver = ver[:8]
	}
	if ver == "" {
		ver = "v1"
	}
	if sampleEndLine <= 0 {
		sampleEndLine = startLine
	}
	return fmt.Sprintf("ev_%s_%s_L%d_L%d", pathHash, ver, startLine, sampleEndLine)
}

// GenerateEvidenceID 生成确定性物理证据溯源 ID (兼容包装)
func GenerateEvidenceID(relPath string, startLine, sampleEndLine int64, fileVersion string) string {
	return GenerateEvidenceIDWithArchive("", relPath, startLine, sampleEndLine, fileVersion)
}

// ParseLogTimeToTime 解析日志时间戳 (公共导出，复用 indexer 部署无关解析器，完整保留 offset 与 UTC 确定性)
func ParseLogTimeToTime(tsStr string) (time.Time, bool) {
	return parseLogTimeToTime(tsStr)
}

func parseLogTimeToTime(tsStr string) (time.Time, bool) {
	if tsStr == "" {
		return time.Time{}, false
	}
	tsStr = strings.Trim(tsStr, "[]")
	if t, ok := indexer.ParseLogTimeToTime(tsStr); ok {
		return t, true
	}
	t, _, ok := indexer.ExtractSearchTimestamp(tsStr)
	return t, ok
}

// seekTailOffset 针对日志文件倒序寻找倒数第 tailLines 行的起始偏移 (复用 indexer 核心抽象)
func seekTailOffset(f *os.File, tailLines int) int64 {
	return indexer.SeekTailOffset(f, tailLines)
}

func isMultilineContinuation(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	if b[0] == '\t' || (len(b) >= 2 && b[0] == ' ' && b[1] == ' ') {
		return true
	}
	trimmed := bytes.TrimSpace(b)
	if bytes.HasPrefix(trimmed, []byte("at ")) ||
		bytes.HasPrefix(trimmed, []byte("Caused by:")) ||
		bytes.HasPrefix(trimmed, []byte("Suppressed:")) ||
		bytes.HasPrefix(trimmed, []byte("... ")) ||
		bytes.HasPrefix(trimmed, []byte("goroutine ")) ||
		bytes.HasPrefix(trimmed, []byte("panic:")) ||
		bytes.HasPrefix(trimmed, []byte("Traceback (most recent call last):")) ||
		bytes.HasPrefix(trimmed, []byte("File \"")) ||
		bytes.HasPrefix(trimmed, []byte("During handling of the above exception")) {
		return true
	}
	if !timestampRegex.Match(trimmed) && !hasExplicitLogLevel(trimmed) {
		return true
	}
	return false
}

func hasExplicitLogLevel(b []byte) bool {
	header := b
	if len(header) > 80 {
		header = header[:80]
	}
	return bytes.Contains(header, []byte("[FATAL]")) || bytes.Contains(header, []byte("[fatal]")) ||
		bytes.Contains(header, []byte("[CRIT")) || bytes.Contains(header, []byte("[crit")) ||
		bytes.Contains(header, []byte("[ERROR]")) || bytes.Contains(header, []byte("[error]")) ||
		bytes.Contains(header, []byte("[ERR]")) || bytes.Contains(header, []byte("[err]")) ||
		bytes.Contains(header, []byte("[WARN")) || bytes.Contains(header, []byte("[warn")) ||
		bytes.Contains(header, []byte("[INFO]")) || bytes.Contains(header, []byte("[info]")) ||
		bytes.Contains(header, []byte("[DEBUG]")) || bytes.Contains(header, []byte("[debug]")) ||
		bytes.Contains(header, []byte("[TRACE]")) || bytes.Contains(header, []byte("[trace]")) ||
		bytes.Contains(header, []byte("ERROR:")) || bytes.Contains(header, []byte("ERR:")) ||
		bytes.Contains(header, []byte("WARN:")) || bytes.Contains(header, []byte("INFO:")) ||
		bytes.Contains(header, []byte("FATAL:"))
}

type logBlock struct {
	firstLine int64
	lastLine  int64
	level     string
	lines     []string
}

type singleFileFilterDelegate struct {
	relPath      string
	noiseIndex   *NoiseIndex
	faultIndex   *FaultRuleIndex
	paramManager *ClusterParamManager
}

func (d *singleFileFilterDelegate) IsNoise(relPath, content string) bool {
	if d.noiseIndex != nil {
		hit, _ := d.noiseIndex.Match(relPath, content)
		return hit
	}
	return false
}

func (d *singleFileFilterDelegate) MatchFault(relPath, content string) (bool, *indexer.RuleHitData) {
	if d.faultIndex != nil {
		if hit, rule, desc := d.faultIndex.Match(relPath, content); hit {
			ruleID := ""
			ruleName := ""
			if rule != nil {
				ruleID = rule.ID
				ruleName = rule.Name
			}
			return true, &indexer.RuleHitData{
				RuleID:   ruleID,
				RuleName: ruleName,
				Desc:     desc,
				Rule:     rule,
			}
		}
	}
	return false, nil
}

func (d *singleFileFilterDelegate) ExtractParams(clusterID, content string) {
	if d.paramManager != nil {
		d.paramManager.GetOrCreate(clusterID).ExtractParamsFromLine(content)
	}
}

func (d *singleFileFilterDelegate) DetectLevel(lineBytes []byte) string {
	return detectLogLevelBytes(lineBytes)
}

func (d *singleFileFilterDelegate) ParseTimestamp(lineStr string) (string, time.Time, bool) {
	if m := timestampRegex.FindStringSubmatch(lineStr); len(m) > 1 {
		t, ok := parseLogTimeToTime(m[1])
		return m[1], t, ok
	}
	return "", time.Time{}, false
}

// ScanAndFilterSingleFile 流式扫描单个日志文件 (默认全量向后兼容接口)
func ScanAndFilterSingleFile(
	ctx context.Context,
	fullPath string,
	relPath string,
	targetLevels []string,
	noiseIndex *NoiseIndex,
	maxEvents int,
) (*model.SingleFileAIScanStats, []SingleFileEvent, error) {
	return ScanAndFilterSingleFileWithOptions(ctx, fullPath, relPath, targetLevels, noiseIndex, maxEvents, model.SingleFileAIScanOptions{})
}

// ScanAndFilterSingleFileWithOptions 支持时间窗口过滤、尾部采样与多行异常堆栈折叠的高性能分析器
func ScanAndFilterSingleFileWithOptions(
	ctx context.Context,
	fullPath string,
	relPath string,
	targetLevels []string,
	noiseIndex *NoiseIndex,
	maxEvents int,
	opts model.SingleFileAIScanOptions,
) (*model.SingleFileAIScanStats, []SingleFileEvent, error) {
	startTime := time.Now()

	if maxEvents <= 0 {
		maxEvents = 150
	}

	// 构建日志级别匹配表
	levelSet := make(map[string]bool)
	if len(targetLevels) == 0 {
		levelSet["WARN"] = true
		levelSet["WARNING"] = true
		levelSet["ERROR"] = true
		levelSet["CRITICAL"] = true
		levelSet["FATAL"] = true
		levelSet["EMERG"] = true
	} else {
		for _, lvl := range targetLevels {
			upper := strings.ToUpper(strings.TrimSpace(lvl))
			levelSet[upper] = true
			if upper == "WARN" {
				levelSet["WARNING"] = true
			}
			if upper == "ERROR" {
				levelSet["ERR"] = true
			}
		}
	}

	// 时间窗口解析与合法性校验 (严防非法或逆向时间过滤参数)
	var startT, endT time.Time
	hasStartT, hasEndT := false, false
	if opts.StartTime != "" {
		var ok bool
		startT, ok = parseLogTimeToTime(opts.StartTime)
		if !ok {
			return nil, nil, fmt.Errorf("无效的起始时间过滤参数: %s", opts.StartTime)
		}
		hasStartT = true
	}
	if opts.EndTime != "" {
		var ok bool
		endT, ok = parseLogTimeToTime(opts.EndTime)
		if !ok {
			return nil, nil, fmt.Errorf("无效的结束时间过滤参数: %s", opts.EndTime)
		}
		hasEndT = true
	}
	if hasStartT && hasEndT && endT.Before(startT) {
		return nil, nil, fmt.Errorf("结束时间过滤 (%s) 不能早于起始时间 (%s)", opts.EndTime, opts.StartTime)
	}

	var faultIndex *FaultRuleIndex
	if len(opts.FaultRules) > 0 {
		faultIndex = NewFaultRuleIndex(opts.FaultRules)
	}

	// Phase 2: 高熵 INFO 环形缓冲池与参数感知提取器
	ringBuffer := NewInfoRingBuffer(50)
	paramManager := NewClusterParamManager()

	delegate := &singleFileFilterDelegate{
		relPath:      relPath,
		noiseIndex:   noiseIndex,
		faultIndex:   faultIndex,
		paramManager: paramManager,
	}

	maxWorkers := opts.MaxScanCPU
	if maxWorkers <= 0 {
		maxWorkers = 4
	}
	gomax := runtime.GOMAXPROCS(0)
	if maxWorkers > gomax {
		maxWorkers = gomax
	}
	if maxWorkers > 4 {
		maxWorkers = 4
	}
	if maxWorkers < 1 {
		maxWorkers = 1
	}

	pipelineOpts := indexer.ChunkedPipelineOptions{
		MinChunkSize:       2 * 1024 * 1024,
		MaxWorkers:         maxWorkers,
		MaxEvents:          maxEvents,
		MaxLineLength:      1024 * 1024,
		TailLines:          opts.TailLines,
		TargetLevels:       levelSet,
		StartTime:          startT,
		EndTime:            endT,
		HasStartTime:       hasStartT,
		HasEndTime:         hasEndT,
		DrainSimThreshold:  0.55,
		DrainMaxDepth:      4,
		DrainAllowedLevels: levelSet,
		IsContinuationLine: isMultilineContinuation,
	}

	pipelineRes, err := indexer.ExecuteChunkedPipeline(ctx, fullPath, relPath, pipelineOpts, delegate)
	if err != nil {
		return nil, nil, fmt.Errorf("读取或分析日志文件失败: %w", err)
	}

	stats := &pipelineRes.Stats
	stats.FilePath = relPath

	// Phase 3a: 依据全局最终聚类映射汇总结构化变元分布，彻底解决跨分块局部 clusterID 碰撞
	if len(pipelineRes.ClusterMap) > 0 {
		paramManager = paramManager.RemapAndMerge(pipelineRes.ClusterMap)
	}

	// 稳定物理文件版本指纹
	fileVersion := ""
	if fi, fErr := os.Stat(fullPath); fErr == nil {
		fileVersion = fmt.Sprintf("v_%d_%d", fi.Size(), fi.ModTime().UnixNano())
	}
	stats.FileVersion = fileVersion

	for _, ir := range pipelineRes.InfoRecords {
		ringBuffer.Add(ir.Line, ir.Time, ir.Text)
	}

	rawClusters := pipelineRes.Clusters
	if len(rawClusters) > maxEvents {
		rawClusters = rawClusters[:maxEvents]
	}

	resultEvents := make([]SingleFileEvent, 0, len(rawClusters))
	for _, c := range rawClusters {
		ts := c.FirstSeen
		if ts == "" {
			if m := timestampRegex.FindStringSubmatch(c.Sample); len(m) > 1 {
				ts = m[1]
			}
		}
		lvl := c.Level
		if lvl == "" || lvl == "INFO" {
			lvl = detectLogLevelBytes([]byte(c.Sample))
		}

		templatePattern := strings.Join(c.Tokens, " ")

		// 计算突发速率与异常类型
		var velocity float64 = 0
		anomalyType := "PERIODIC" // 默认常态分布

		t1, ok1 := parseLogTimeToTime(c.FirstSeen)
		t2, ok2 := parseLogTimeToTime(c.LastSeen)
		if ok1 && ok2 && !t1.IsZero() && !t2.IsZero() {
			diffSec := t2.Sub(t1).Seconds()
			if diffSec > 0 {
				velocity = math.Round((float64(c.Count)/(diffSec/60.0))*10) / 10
			} else {
				velocity = float64(c.Count) * 60.0
			}

			// 突变分类规则：
			// 1. 若在短时间内 (<= 2分钟) 爆发 >= 5 次，或速率 >= 10 次/分：判定为突发雪崩 (SURGE)
			if (diffSec <= 120 && c.Count >= 5) || velocity >= 10.0 {
				anomalyType = "SURGE"
			} else if stats.TotalLinesScanned > 0 && float64(c.SampleLine)/float64(stats.TotalLinesScanned) >= 0.7 && c.Count <= 5 {
				// 2. 若发生位置在末尾 30% 且频次较小：判定为首发涌现 (EMERGING)
				anomalyType = "EMERGING"
			}
		} else {
			if stats.TotalLinesScanned > 0 && float64(c.SampleLine)/float64(stats.TotalLinesScanned) >= 0.7 {
				anomalyType = "EMERGING"
			}
		}

		var matchedRule *model.Rule
		var matchedDesc string
		if info, ok := pipelineRes.LineRuleHits[c.SampleLine]; ok && info != nil {
			matchedRule = info.Rule
			matchedDesc = info.Desc
		} else if faultIndex != nil {
			if hit, r, d := faultIndex.Match(relPath, c.Sample); hit {
				matchedRule = r
				matchedDesc = d
			}
		}

		// Phase 2: 获取聚类提取的物理实体与数值长尾统计
		entities, paramStats := paramManager.GetOrCreate(c.ID).GetSummary()

		sampleEnd := c.SampleEndLine
		if sampleEnd < c.SampleLine {
			sampleEnd = c.SampleLine + int64(strings.Count(c.Sample, "\n"))
		}

		ev := SingleFileEvent{
			EvidenceID:        GenerateEvidenceIDWithArchive(opts.ArchiveID, relPath, c.SampleLine, sampleEnd, fileVersion),
			LineNumber:        c.SampleLine,
			LastLine:          c.LastLine,
			SampleEndLine:     sampleEnd,
			StartByte:         c.StartByte,
			EndByte:           c.EndByte,
			FileVersion:       fileVersion,
			Level:             lvl,
			Timestamp:         ts,
			EndTimestamp:      c.LastSeen,
			Content:           strings.TrimSpace(c.Sample),
			Template:          templatePattern,
			Count:             int(c.Count),
			BurstVelocity:     velocity,
			AnomalyType:       anomalyType,
			IsStackTruncated:  c.IsSampleTruncated,
			CapturedLineCount: c.CapturedLineCount,
			AffectedEntities:  entities,
			ParamMetrics:      paramStats,
		}
		if matchedRule != nil {
			ev.IsKnownFault = true
			ev.RuleID = matchedRule.ID
			ev.RuleName = matchedRule.Name
			ev.Description = matchedDesc
			ev.Suggestion = matchedRule.Suggestion
			ev.Layer = matchedRule.Layer
			ev.Role = matchedRule.Role
		}
		resultEvents = append(resultEvents, ev)
	}

	// Phase 2 & Phase 3: 优先针对首发/高危转折点执行有界二次反向扫描抓取高熵 INFO 诱因
	var firstIncidentLine int64
	var firstIncidentTime time.Time
	for _, ev := range resultEvents {
		isHighRisk := ev.Level == "ERROR" || ev.Level == "CRITICAL" || ev.Level == "FATAL" || ev.AnomalyType == "SURGE" || ev.AnomalyType == "EMERGING" || ev.IsKnownFault
		if isHighRisk {
			firstIncidentLine = ev.LineNumber
			if t, ok := parseLogTimeToTime(ev.Timestamp); ok {
				firstIncidentTime = t
			}
			break
		}
	}
	if firstIncidentLine == 0 && len(resultEvents) > 0 {
		firstIncidentLine = resultEvents[0].LineNumber
		if t, ok := parseLogTimeToTime(resultEvents[0].Timestamp); ok {
			firstIncidentTime = t
		}
	}
	if firstIncidentLine > 0 {
		fileSaliency, sErr := ExtractPreIncidentWindowFromFile(ctx, fullPath, firstIncidentLine, firstIncidentTime, 60.0, 15, relPath, fileVersion, opts.ArchiveID)
		if sErr != nil {
			if errors.Is(sErr, context.Canceled) || errors.Is(sErr, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
				return nil, nil, sErr
			}
		}
		if sErr == nil && len(fileSaliency) > 0 {
			stats.SaliencyInfoEvents = fileSaliency
		} else if sErr == nil {
			// 内存环形缓存兜底
			stats.SaliencyInfoEvents = ringBuffer.ExtractPreIncidentWindow(firstIncidentTime, firstIncidentLine, 60.0, 15)
			for i := range stats.SaliencyInfoEvents {
				if stats.SaliencyInfoEvents[i].EvidenceID == "" {
					stats.SaliencyInfoEvents[i].EvidenceID = GenerateEvidenceIDWithArchive(opts.ArchiveID, relPath, stats.SaliencyInfoEvents[i].LineNumber, stats.SaliencyInfoEvents[i].LineNumber, fileVersion)
				}
			}
		}
		if firstIncidentLine > 1000 {
			stats.CoverageWarnings = append(stats.CoverageWarnings, fmt.Sprintf("故障突变前序反向扫描已达到最大追溯上限 (1000行)，早于 L%d 的前序日志已被裁切", firstIncidentLine-1000))
		}
	}

	stats.FilteredCoreLines = len(resultEvents)
	if stats.MatchedLevelLines > 0 {
		rate := float64(stats.SuppressedNoises) / float64(stats.MatchedLevelLines) * 100.0
		stats.NoiseSuppressionRate = math.Round(rate*10) / 10
	}
	stats.DurationMs = time.Since(startTime).Milliseconds()

	// 填充前端驼峰命名兼容字段
	if stats.FileTotalLines > 0 {
		stats.TotalLines = stats.FileTotalLines
	} else {
		stats.TotalLines = stats.TotalLinesScanned
	}
	stats.MatchedWarnError = stats.MatchedLevelLines
	stats.SuppressedNoise = stats.SuppressedNoises
	stats.MatchedKnownFault = stats.MatchedKnownFaults
	stats.ClusterCount = stats.FilteredCoreLines
	stats.ScanDurationMs = stats.DurationMs

	return stats, resultEvents, nil
}

// SelectPromptEvents 确定性挑选最高优先级的核心异常事件，严格限制组数上限 (默认 25) 并彻底去重
func SelectPromptEvents(events []SingleFileEvent, maxGroups int) []SingleFileEvent {
	if maxGroups <= 0 {
		maxGroups = 25
	}
	if len(events) <= maxGroups {
		seen := make(map[string]bool)
		deduped := make([]SingleFileEvent, 0, len(events))
		for _, ev := range events {
			key := fmt.Sprintf("%d:%s", ev.LineNumber, ev.Template)
			if !seen[key] {
				seen[key] = true
				deduped = append(deduped, ev)
			}
		}
		sort.Slice(deduped, func(i, j int) bool {
			if deduped[i].LineNumber != deduped[j].LineNumber {
				return deduped[i].LineNumber < deduped[j].LineNumber
			}
			return deduped[i].EvidenceID < deduped[j].EvidenceID
		})
		return deduped
	}

	var maxLine int64 = 1
	for _, ev := range events {
		if ev.LineNumber > maxLine {
			maxLine = ev.LineNumber
		}
		if ev.LastLine > maxLine {
			maxLine = ev.LastLine
		}
	}

	type scoredEvent struct {
		event SingleFileEvent
		score float64
	}

	scored := make([]scoredEvent, len(events))
	templateCounts := make(map[string]int)

	for i, ev := range events {
		var s float64 = 0

		// 1. 已知确诊故障首要保证
		if ev.IsKnownFault {
			s += 100000.0
		}

		// 2. 严重级别
		uLvl := strings.ToUpper(ev.Level)
		switch uLvl {
		case "FATAL", "CRITICAL", "EMERG", "FTL", "CRIT":
			s += 50000.0
		case "ERROR", "ERR":
			s += 20000.0
		case "WARN", "WARNING", "WRN":
			s += 5000.0
		default:
			s += 1000.0
		}

		// 3. 突发类型
		if ev.AnomalyType == "SURGE" {
			s += 15000.0
		} else if ev.AnomalyType == "EMERGING" {
			s += 8000.0
		}

		// 4. 数值尖峰毛刺
		if ev.ParamMetrics != nil && ev.ParamMetrics.SpikeCount > 0 {
			s += 6000.0
		}

		// 5. 频次爆发
		if ev.Count > 1 {
			s += math.Log10(float64(ev.Count)+1) * 3000.0
		}

		// 6. 罕见严重单发/低频故障
		if (uLvl == "FATAL" || uLvl == "CRITICAL" || uLvl == "ERROR" || uLvl == "ERR") && ev.Count <= 2 {
			s += 10000.0
		}

		// 7. 首发与近期事件 (Earliest alongside recent)
		if maxLine > 0 {
			relPos := float64(ev.LineNumber) / float64(maxLine)
			if relPos <= 0.15 {
				s += 7000.0 * (1.0 - relPos)
			}
			if relPos >= 0.80 || (ev.LastLine > 0 && float64(ev.LastLine)/float64(maxLine) >= 0.80) {
				s += 10000.0
			}
		}

		// 8. 模板多样性与同质去重惩罚
		key := ev.Template
		if key == "" {
			key = ev.Content
		}
		templateCounts[key]++
		cnt := templateCounts[key]
		if cnt > 1 && !ev.IsKnownFault && uLvl != "FATAL" && uLvl != "CRITICAL" {
			s -= float64(cnt-1) * 4000.0
		}

		scored[i] = scoredEvent{event: ev, score: s}
	}

	sort.Slice(scored, func(i, j int) bool {
		if math.Abs(scored[i].score-scored[j].score) > 0.001 {
			return scored[i].score > scored[j].score
		}
		if scored[i].event.LineNumber != scored[j].event.LineNumber {
			return scored[i].event.LineNumber < scored[j].event.LineNumber
		}
		return scored[i].event.EvidenceID < scored[j].event.EvidenceID
	})

	selected := make([]SingleFileEvent, 0, maxGroups)
	seenLines := make(map[int64]bool)
	seenEvidence := make(map[string]bool)

	for _, se := range scored {
		if len(selected) >= maxGroups {
			break
		}
		if seenLines[se.event.LineNumber] {
			continue
		}
		if se.event.EvidenceID != "" && seenEvidence[se.event.EvidenceID] {
			continue
		}
		seenLines[se.event.LineNumber] = true
		if se.event.EvidenceID != "" {
			seenEvidence[se.event.EvidenceID] = true
		}
		selected = append(selected, se.event)
	}

	sort.Slice(selected, func(i, j int) bool {
		if selected[i].LineNumber != selected[j].LineNumber {
			return selected[i].LineNumber < selected[j].LineNumber
		}
		return selected[i].EvidenceID < selected[j].EvidenceID
	})

	return selected
}

// inferSampleEndLine 推断物理采样的实际结束行号 (仅依据连续样本内真实换行符，绝不回退至非连续历史复发的 LastLine)
func inferSampleEndLine(startLine, sampleEndLine int64, content string) int64 {
	if sampleEndLine > startLine {
		return sampleEndLine
	}
	if n := strings.Count(content, "\n"); n > 0 {
		return startLine + int64(n)
	}
	return startLine
}

// clipRuneLength 将字符串截断为指定最大字符数，并在截断时追加省略提示
func clipRuneLength(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

// SingleFilePromptBudget supplies the actual output and additional prompt costs
// used by the caller's preflight guard. Legacy callers use the model defaults.
type SingleFilePromptBudget struct {
	ContextWindow  int
	OutputTokens   int
	OverheadTokens int
}

// RenderSingleFilePromptWithBudget 支持大模型 Token 规格感知与自适应预算裁切的单文件 Prompt 装配器
func RenderSingleFilePromptWithBudget(
	relPath string,
	stats *model.SingleFileAIScanStats,
	events []SingleFileEvent,
	terms []model.AIGlossaryTerm,
	workflows []model.AIWorkflowDefinition,
	modelName string,
	tokenMgr *TokenSpecManager,
	budgets ...SingleFilePromptBudget,
) string {
	if tokenMgr == nil {
		tokenMgr = GetDefaultTokenSpecManager()
	}

	spec := tokenMgr.GetModelSpec(modelName)
	totalContext := spec.ContextWindow
	if len(budgets) > 0 && budgets[0].ContextWindow > 0 {
		totalContext = budgets[0].ContextWindow
	}
	if totalContext <= 0 {
		totalContext = 16384
	}
	outputReserve := spec.MaxOutputTokens
	if outputReserve <= 0 {
		outputReserve = 2048
	}
	reserve := 64
	if len(budgets) > 0 {
		outputReserve = budgets[0].OutputTokens
		reserve = budgets[0].OverheadTokens
	}

	sysPrompt := RenderSingleFileSystemPromptForBudget(totalContext)
	sysTokens := tokenMgr.EstimateTokens(sysPrompt)

	// Include the same output, tool prompt and safety margin as the preflight guard.
	promptBudget := totalContext - outputReserve - sysTokens - reserve
	if promptBudget < 0 {
		promptBudget = 0
	}
	if promptBudget > 32768 {
		promptBudget = 32768
	}

	// 1. 单样本长文本预截断保护 (保留真实行号、行跨度与唯一证据 ID)
	sampleTruncated := false
	clippedEvents := make([]SingleFileEvent, len(events))
	for i, ev := range events {
		cEv := ev
		runes := []rune(cEv.Content)
		if len(runes) > 200 {
			cEv.Content = fmt.Sprintf("%s ...[截断: 原始超长 %d 字符已折叠]", string(runes[:200]), len(runes))
			sampleTruncated = true
		}
		clippedEvents[i] = cEv
	}

	// 2. 初始选择上限 25 组
	maxGroups := 25
	if maxGroups > len(clippedEvents) {
		maxGroups = len(clippedEvents)
	}

	// 知识库/规则/前序诱因配额限制 (严防 100KB 超大术语表或超大规则描述溢出)
	maxGlossaryTerms := 5
	maxSaliencyEvents := 10
	eventContentMaxRunes := 250

	selectedEvents := SelectPromptEvents(clippedEvents, maxGroups)

	// 3. 多阶段自适应压缩循环：不仅递减事件数 (25->20->15->10->5->3->2->1->0)，
	// 且在超预算时逐步裁剪 Saliency INFO、Glossary 术语与事件文本
	var prompt string
	for {
		prompt = buildPromptTextWithLimits(
			relPath,
			stats,
			selectedEvents,
			terms,
			workflows,
			len(events),
			sampleTruncated,
			maxGlossaryTerms,
			maxSaliencyEvents,
			eventContentMaxRunes,
			totalContext,
		)
		estTokens := tokenMgr.EstimateTokens(prompt)
		if estTokens <= promptBudget {
			break
		}

		// 递减梯队
		if maxGroups > 10 {
			maxGroups -= 5
		} else if maxGroups > 5 {
			maxGroups = 5
		} else if maxGroups > 3 {
			maxGroups = 3
		} else if maxGroups > 2 {
			maxGroups = 2
		} else if maxGroups > 1 {
			maxGroups = 1
		} else if maxGroups == 1 {
			maxGroups = 0
		} else {
			// maxGroups 已压缩至 0，但仍超出预算 (如 tiny context + 超大背景信息)
			if maxSaliencyEvents > 3 {
				maxSaliencyEvents = 3
			} else if maxGlossaryTerms > 2 {
				maxGlossaryTerms = 2
			} else if maxSaliencyEvents > 0 {
				maxSaliencyEvents = 0
			} else if maxGlossaryTerms > 0 {
				maxGlossaryTerms = 0
			} else if eventContentMaxRunes > 80 {
				eventContentMaxRunes = 80
			} else {
				// 已达绝对极限，退出以供上游 Pre-LLM Guard 截击
				break
			}
		}

		if maxGroups > 0 {
			selectedEvents = SelectPromptEvents(clippedEvents, maxGroups)
			if eventContentMaxRunes <= 80 {
				for i := range selectedEvents {
					selectedEvents[i].Content = clipRuneLength(selectedEvents[i].Content, 80)
				}
			}
		} else {
			selectedEvents = nil
		}
	}

	if stats != nil {
		// 严防覆盖 pipeline 的原始聚类统计指标，必须完整继承 initial reduction
		initialTotal := stats.TotalClusters
		if initialTotal < len(events) {
			initialTotal = len(events)
		}
		stats.TotalClusters = initialTotal
		stats.SelectedClusters = len(selectedEvents)
		stats.OmittedClusters = initialTotal - len(selectedEvents)
		if stats.OmittedClusters < 0 {
			stats.OmittedClusters = 0
		}
		stats.IsTruncated = stats.OmittedClusters > 0 || sampleTruncated
	}

	return prompt
}

// RenderSingleFilePrompt 装配单组件日志专用的高纯度深度分析 Prompt (向后兼容封装)
func RenderSingleFilePrompt(
	relPath string,
	stats *model.SingleFileAIScanStats,
	events []SingleFileEvent,
	terms []model.AIGlossaryTerm,
	workflows []model.AIWorkflowDefinition,
) string {
	return RenderSingleFilePromptWithBudget(relPath, stats, events, terms, workflows, "", nil)
}

func escapeLogContentForPrompt(s string) string {
	s = strings.ReplaceAll(s, "```", "'''")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "###", "---")
	s = strings.ReplaceAll(s, "</think>", "[/think]")
	s = strings.ReplaceAll(s, "<think>", "[think]")
	return s
}

func buildPromptText(
	relPath string,
	stats *model.SingleFileAIScanStats,
	selectedEvents []SingleFileEvent,
	terms []model.AIGlossaryTerm,
	workflows []model.AIWorkflowDefinition,
	totalEventsCount int,
	sampleTruncated bool,
) string {
	return buildPromptTextWithLimits(relPath, stats, selectedEvents, terms, workflows, totalEventsCount, sampleTruncated, 5, 10, 250, 0)
}

func buildPromptTextWithLimits(
	relPath string,
	stats *model.SingleFileAIScanStats,
	selectedEvents []SingleFileEvent,
	terms []model.AIGlossaryTerm,
	workflows []model.AIWorkflowDefinition,
	totalEventsCount int,
	sampleTruncated bool,
	maxGlossaryTerms int,
	maxSaliencyEvents int,
	eventContentMaxRunes int,
	totalContext int,
) string {
	var sb strings.Builder

	sb.WriteString("你是一位分布式系统架构师与系统内核专家级 SRE 工程师。\n")
	if len(selectedEvents) < totalEventsCount {
		sb.WriteString("请针对指定的单个关键日志文件，在通过误报白名单过滤已知良性噪声并识别已知故障后，对其提炼出的核心真实异常进行深入的根因推演与集群风险评估。\n\n")
	} else {
		sb.WriteString("请针对指定的单个关键日志文件，在通过误报白名单过滤已知良性噪声并识别已知故障后，对其提炼出的全部真实 WARN/ERROR 级别异常进行深入的根因推演与集群风险评估。\n\n")
	}

	sb.WriteString("### 一、扫描与消噪事实背景 (Observed Scan Facts)\n")
	sb.WriteString(fmt.Sprintf("- 目标日志文件: `%s`\n", relPath))
	if stats != nil {
		if stats.FileTotalLines > 0 && stats.FileTotalLines > stats.TotalLinesScanned {
			sb.WriteString(fmt.Sprintf("- 累计扫描物理行数: %d 行 (文件总物理行数: %d 行，本次采样区间: L%d-L%d，耗时 %d ms)\n",
				stats.TotalLinesScanned, stats.FileTotalLines, stats.ScannedStartLine, stats.ScannedEndLine, stats.DurationMs))
		} else {
			sb.WriteString(fmt.Sprintf("- 累计扫描物理行数: %d 行 (耗时 %d ms)\n", stats.TotalLinesScanned, stats.DurationMs))
		}
		sb.WriteString(fmt.Sprintf("- 检出告警级别原始行: %d 行\n", stats.MatchedLevelLines))
		sb.WriteString(fmt.Sprintf("- 误报白名单过滤良性噪声: %d 行 (**有效消噪率: %.1f%%**)\n", stats.SuppressedNoises, stats.NoiseSuppressionRate))
		if stats.MatchedKnownFaults > 0 {
			sb.WriteString(fmt.Sprintf("- 规则引擎匹配已知特征模式: %d 处 (**高置信规则线索**)\n", stats.MatchedKnownFaults))
		}
		if len(stats.SaliencyInfoEvents) > 0 {
			sb.WriteString(fmt.Sprintf("- 逆向抓取故障突变前序高熵 INFO 诱因: %d 条\n", len(stats.SaliencyInfoEvents)))
		}
	}
	clusterTotal := totalEventsCount
	if stats != nil && stats.TotalClusters > clusterTotal {
		clusterTotal = stats.TotalClusters
	}
	sb.WriteString(fmt.Sprintf("- 最终提炼核心异常聚类: %d 类真实故障特征\n\n", clusterTotal))

	// 提取并展示已匹配的已知故障特征规则
	var knownFaults []SingleFileEvent
	for _, ev := range selectedEvents {
		if ev.IsKnownFault {
			knownFaults = append(knownFaults, ev)
		}
	}
	if len(knownFaults) > 0 {
		sb.WriteString("### 二、已匹配的已知故障特征规则 (规则库高置信排查假说，请结合时序线索交叉求证)\n")
		sb.WriteString("> 提示: 规则命中属于高置信排查线索，为候选假说，非数学绝对确诊，需与底层连续物理采样及关联事件交叉验证：\n")
		for idx, kf := range knownFaults {
			roleStr := "未知"
			if strings.EqualFold(kf.Role, "origin") {
				roleStr = "候选起因 (Origin)"
			} else if strings.EqualFold(kf.Role, "symptom") {
				roleStr = "次生反压 (Symptom)"
			}
			layerStr := ""
			if kf.Layer > 0 {
				layerStr = fmt.Sprintf(" | L%d 分层", kf.Layer)
			}
			endLine := inferSampleEndLine(kf.LineNumber, kf.SampleEndLine, kf.Content)
			lineSpan := fmt.Sprintf("L%d", kf.LineNumber)
			if endLine > kf.LineNumber {
				lineSpan = fmt.Sprintf("L%d-L%d", kf.LineNumber, endLine)
			}
			repeatStr := ""
			if kf.Count > 1 {
				if kf.LastLine > kf.LineNumber {
					repeatStr = fmt.Sprintf(" (发生 %d 次，末次重现于 L%d)", kf.Count, kf.LastLine)
				} else {
					repeatStr = fmt.Sprintf(" (发生 %d 次)", kf.Count)
				}
			}

			evIDStr := ""
			if kf.EvidenceID != "" {
				evIDStr = fmt.Sprintf(" [证据: %s]", kf.EvidenceID)
			}

			sb.WriteString(fmt.Sprintf("%d. ⚡ **[%s]** 规则: **【%s】** `[%s%s]` 位置: `%s`%s%s\n",
				idx+1, kf.Level, kf.RuleName, roleStr, layerStr, lineSpan, evIDStr, repeatStr))
			if kf.Description != "" {
				desc := clipRuneLength(kf.Description, 250)
				sb.WriteString(fmt.Sprintf("   - 故障模式描述: %s\n", escapeLogContentForPrompt(desc)))
			}
			if kf.Suggestion != "" {
				sugg := clipRuneLength(kf.Suggestion, 250)
				sb.WriteString(fmt.Sprintf("   - 建议排查方向: %s\n", escapeLogContentForPrompt(sugg)))
			}
		}
		sb.WriteString("\n")
	}

	// Phase 2: 故障突变前序诱因时序线索 (Pre-Incident Saliency Window)
	if stats != nil && len(stats.SaliencyInfoEvents) > 0 {
		if maxSaliencyEvents > 0 {
			sb.WriteString("### 三、故障突变前序时序线索 (Pre-Incident Saliency Window [最多 60s/1000行])\n")
			sb.WriteString("> 以下日志在日志级别上为正常 INFO，在异常突增前出现（时序先发性不代表因果必然性，请结合机理推演其是否为变更/拓扑震荡/I/O诱因）：\n")
			limit := len(stats.SaliencyInfoEvents)
			if limit > maxSaliencyEvents {
				limit = maxSaliencyEvents
			}
			saliencySlice := stats.SaliencyInfoEvents
			if len(saliencySlice) > limit {
				saliencySlice = saliencySlice[len(saliencySlice)-limit:]
			}
			for idx, sie := range saliencySlice {
				timeStr := sie.Timestamp
				if timeStr == "" {
					timeStr = "时序点"
				}
				content := clipRuneLength(sie.Content, 150)
				evIDStr := ""
				if sie.EvidenceID != "" {
					evIDStr = fmt.Sprintf(" [证据: %s]", sie.EvidenceID)
				}
				sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]** `L%d`%s: %s\n",
					idx+1, timeStr, sie.Category, sie.LineNumber, evIDStr, escapeLogContentForPrompt(content)))
			}
			if len(stats.SaliencyInfoEvents) > limit {
				sb.WriteString(fmt.Sprintf("*(因上下文预算，其余 %d 条前序 INFO 诱因已省略)*\n", len(stats.SaliencyInfoEvents)-limit))
			}
			sb.WriteString("\n")
		} else {
			sb.WriteString("### 三、故障突变前序时序线索 (Pre-Incident Saliency Window)\n")
			sb.WriteString("*(因上下文预算，前序 INFO 诱因已全部省略)*\n\n")
		}
	}

	// 匹配专业术语 (施加最大条数与单条字符限制，防止 100KB 超大知识库溢出)
	allText := relPath + " "
	for _, ev := range selectedEvents {
		allText += ev.Content + " "
	}
	if len(selectedEvents) == 0 && len(terms) > 0 {
		for _, t := range terms {
			allText += t.Term + " "
		}
	}
	allTextUpper := strings.ToUpper(allText)

	var matchedTerms []model.AIGlossaryTerm
	termSet := make(map[string]bool)
	for _, t := range terms {
		if MatchGlossaryTerm(allTextUpper, t) && !termSet[t.Term] {
			termSet[t.Term] = true
			matchedTerms = append(matchedTerms, t)
		}
	}
	if len(matchedTerms) > 0 {
		if maxGlossaryTerms > 0 {
			sb.WriteString("### 四、相关企业专有领域知识 (领域术语基线)\n")
			limit := len(matchedTerms)
			if limit > maxGlossaryTerms {
				limit = maxGlossaryTerms
			}
			for i := 0; i < limit; i++ {
				t := matchedTerms[i]
				def := clipRuneLength(t.Definition, 150)
				impact := clipRuneLength(t.FailureImpact, 150)
				sb.WriteString(fmt.Sprintf("- **%s** (%s) [%s]: %s (异常影响: %s)\n",
					t.Term, t.FullName, t.Module, escapeLogContentForPrompt(def), escapeLogContentForPrompt(impact)))
			}
			if len(matchedTerms) > limit {
				sb.WriteString("*(因上下文预算，其余专业领域术语已省略)*\n")
			}
			sb.WriteString("\n")
		} else {
			sb.WriteString("### 四、相关企业专有领域知识 (领域术语基线)\n")
			sb.WriteString("*(因上下文预算，相关专业领域术语已全部省略)*\n\n")
		}
	}

	sb.WriteString("### 五、提炼后的核心真实异常时序轨迹 (已消噪与模板聚类去重)\n")
	if len(selectedEvents) == 0 {
		sb.WriteString("*(经误报白名单过滤后，在当前扫描采样区间与规则下未检出高危真实异常日志。这仅代表当前日志样本特征，不代表系统绝对无隐患)*\n\n")
	} else {
		if len(selectedEvents) < clusterTotal {
			sb.WriteString(fmt.Sprintf("*(提示: 已智能精选并模式折叠前 %d 类最关键的核心异常事件注入上下文推演，全部 %d 类聚类事件可在界面事件表中下钻)*\n\n", len(selectedEvents), clusterTotal))
		}

		for i, ev := range selectedEvents {
			timeStr := ev.Timestamp
			if timeStr == "" {
				timeStr = "时序点"
			}
			endLine := inferSampleEndLine(ev.LineNumber, ev.SampleEndLine, ev.Content)
			lineSpan := fmt.Sprintf("L%d", ev.LineNumber)
			if endLine > ev.LineNumber {
				lineSpan = fmt.Sprintf("L%d-L%d", ev.LineNumber, endLine)
			}
			repeatStr := ""
			if ev.Count > 1 {
				if ev.LastLine > ev.LineNumber {
					repeatStr = fmt.Sprintf(" *(发生 %d 次，末次重现于 L%d)*", ev.Count, ev.LastLine)
				} else {
					repeatStr = fmt.Sprintf(" *(发生 %d 次)*", ev.Count)
				}
			}
			templateStr := ""
			if ev.Template != "" && ev.Template != ev.Content {
				templateStr = fmt.Sprintf("\n   - 聚类模式模板: `%s`", escapeLogContentForPrompt(clipRuneLength(ev.Template, 150)))
			}

			// Phase 2: 物理实体与关键耗时指标展示
			entityStr := ""
			if len(ev.AffectedEntities) > 0 {
				entityStr = fmt.Sprintf("\n   - 涉及物理实体: `%s`", strings.Join(ev.AffectedEntities, "`, `"))
			}
			metricStr := ""
			if ev.ParamMetrics != nil {
				spikeInfo := ""
				if ev.ParamMetrics.SpikeCount > 0 {
					spikeInfo = fmt.Sprintf(", 💥 触发长尾毛刺(>=1s) %d 次", ev.ParamMetrics.SpikeCount)
				}
				p95Label := "P95"
				if ev.ParamMetrics.IsP95Approx {
					p95Label = "P95(近似估计)"
				}
				metricStr = fmt.Sprintf("\n   - 关键耗时分布: Min: %.1fms, Avg: %.1fms, %s: %.1fms, Max: %.1fms (样本量 %d 次%s)",
					ev.ParamMetrics.Min, ev.ParamMetrics.Avg, p95Label, ev.ParamMetrics.P95, ev.ParamMetrics.Max, ev.ParamMetrics.Count, spikeInfo)
			}

			anomalyBadge := ""
			if ev.AnomalyType == "SURGE" {
				if ev.BurstVelocity > 0 {
					anomalyBadge = fmt.Sprintf(" **[💥 突发雪崩 | 速率: %.1f次/分]**", ev.BurstVelocity)
				} else {
					anomalyBadge = " **[💥 突发雪崩]**"
				}
			} else if ev.AnomalyType == "EMERGING" {
				anomalyBadge = " **[🌱 首发涌现]**"
			} else if ev.AnomalyType == "PERIODIC" {
				anomalyBadge = " **[🔄 常态偶发]**"
			}

			knownFaultBadge := ""
			if ev.IsKnownFault && ev.RuleName != "" {
				knownFaultBadge = fmt.Sprintf(" **[🎯 匹配特征: %s]**", ev.RuleName)
			}

			contentDisplay := ev.Content
			if !strings.Contains(contentDisplay, "[截断:") && eventContentMaxRunes > 0 && len([]rune(contentDisplay)) > eventContentMaxRunes {
				contentDisplay = clipRuneLength(contentDisplay, eventContentMaxRunes)
			}
			if ev.IsKnownFault {
				contentDisplay = fmt.Sprintf("⚡ [已知特征模式: 【%s】(详见第二节)] %s", ev.RuleName, contentDisplay)
			}

			evIDStr := ""
			if ev.EvidenceID != "" {
				evIDStr = fmt.Sprintf(" [证据: %s]", ev.EvidenceID)
			}

			sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]**%s%s `%s`%s: `%s`%s%s%s%s\n",
				i+1, timeStr, ev.Level, knownFaultBadge, anomalyBadge, lineSpan, evIDStr, escapeLogContentForPrompt(contentDisplay), repeatStr, templateStr, entityStr, metricStr))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 六、专家任务要求与输出格式规范\n")
	if totalContext > 0 && totalContext <= 1024 {
		sb.WriteString("请按三大核心章节输出结构化 Markdown：\n")
		sb.WriteString("#### 1. 【单组件时序状态演进与转折点 (Observed Timeline)】\n")
		sb.WriteString("据实推演状态转移轨迹与转折点，严格标注出处 [证据: ID] 或 [出处: L...]。\n")
		sb.WriteString("#### 2. 【根本原因深入剖析与候选假说排序 (Ranked RCA Hypotheses)】\n")
		sb.WriteString("区分事实与假说，排序候选根因并列出支持/反对证据；允许声明证据不足。\n")
		sb.WriteString("#### 3. 【波及风险、缺失信息与下一步只读排查命令 (Risk, Missing Info & Read-Only Checks)】\n")
		sb.WriteString("评估集群波及风险、列出缺失信息并提供只读排查命令。\n\n")
	} else {
		sb.WriteString("请严格按照以下三大核心章节输出结构化 Markdown 报告（必须保证三大核心章节完整交付，严禁章节截断）：\n\n")
		sb.WriteString("#### 1. 【单组件时序状态演进与转折点 (Observed Timeline)】\n")
		sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹。\n")
		sb.WriteString("- 提炼关键时序突变转折点（若观测到的明显转折点不足，请据实说明，严禁凭空编造），并严格标注出处 [证据: ID] 或 [出处: L...]。\n")
		sb.WriteString("- 重点评估【故障突变前序时序线索】中的 INFO 变更/拓扑/I/O 日志是否与后续告警存在真实因果链条。\n\n")
		sb.WriteString("#### 2. 【根本原因深入剖析与候选假说排序 (Ranked RCA Hypotheses)】\n")
		sb.WriteString("明确区分观测到的事实与假说推断，对可能的一个或多个候选根因进行置信度排序（如第一候选假说、替代假说），分别列出其支持性物理证据与反对性证据；结合领域术语与物理实体深入剖析底层内核机理（控制在 350 字以内）。若当前单文件证据不足以确立单一绝对根因，应明确指出证据不足及未决不确定性。\n\n")
		sb.WriteString("#### 3. 【波及风险、缺失信息与下一步只读排查命令 (Risk, Missing Info & Read-Only Checks)】\n")
		sb.WriteString("说明该单点异常对分布式集群可能造成的波及风险（如多数派受损、选主震荡、反压雪崩）；明确列出当前单文件缺失的关键诊断信息；给出下一步只读排查观测命令（优先使用 Linux 标准命令，参数使用标准占位符）；涉及任何可逆操作需附带安全评估与回滚建议。\n\n")
	}

	return sb.String()
}

// RenderSingleFileSystemPrompt 渲染单文件 AI 分析专用系统提示词 (SRE 微观推演角色、事实锚定、输出规范)
func RenderSingleFileSystemPrompt() string {
	return RenderSingleFileSystemPromptForBudget(0)
}

// RenderSingleFileSystemPromptForBudget 根据模型总上下文自适应渲染系统提示词 (在 Tiny Context 下自动精炼，保障微小上下文可收敛)
func RenderSingleFileSystemPromptForBudget(totalContext int) string {
	if totalContext > 0 && totalContext <= 2048 {
		var sb strings.Builder
		sb.WriteString("你是一位分布式存储与系统内核专家级 SRE 工程师。\n")
		sb.WriteString("【准则】严禁捏造事实；区分事实与推断假说；关键证据必须标注[证据: ID]或[出处: L...]；允许证据不足；禁止编造未验证私有CLI命令，使用标准占位符。\n")
		sb.WriteString("【输出规范】严格按以下三大核心章节输出结构化Markdown：\n")
		sb.WriteString("#### 1. 【单组件时序状态演进与转折点 (Observed Timeline)】(据实提炼时序突变转折点并标注出处)\n")
		sb.WriteString("#### 2. 【根本原因深入剖析与候选假说排序 (Ranked RCA Hypotheses)】(候选假说排序、支持/反对证据与机理，允许证据不足)\n")
		sb.WriteString("#### 3. 【波及风险、缺失信息与下一步只读排查命令 (Risk, Missing Info & Read-Only Checks)】(波及风险、缺失信息与只读排查命令)\n")
		return sb.String()
	}

	var sb strings.Builder
	sb.WriteString("你是一位专精于企业自研分布式存储与分布式系统单组件微观时序诊断的顶级 SRE 内核专家。\n\n")

	sb.WriteString("【核心准则与诊断信任原则】\n")
	sb.WriteString("1. 严禁捏造事实：所有推演必须完全基于提供的单文件扫描事实、时序聚合聚类与领域术语基线，明确区分“观测到的事实”与“推断的假说”，严禁主观凭空臆测不存在的报错或指标。\n")
	sb.WriteString("2. 假说排序与因果审慎：规则引擎匹配属于高置信排查假说，时间先发性不代表因果必然性。支持多候选根因置信度排序（如主假说与备选假说），并明确列出支持性与反面证据。若证据不足以确立单一绝对真因，必须客观声明“证据不足，存在未决不确定性”，严禁强制断言单一确诊。\n")
	sb.WriteString("3. 可验证证据引用：在时序推演与根因分析中，凡涉及关键日志与推演依据，必须严格标注可验证出处，优先使用 [证据: ID] 或兼容标注真实行号范围 [出处: L...]。\n")
	sb.WriteString("4. 严禁虚假健康推断：单文件未检出告警仅代表当前扫描切片特征，不等于全组件或系统绝对健康，严禁做出“无告警即健康”的武断推论。\n")
	sb.WriteString("5. 突变特征敏感：重点剖析【💥 突发雪崩】、【🌱 首发涌现】等异常突变标签的时序转折点，据实推演从诱因到恶化的内在转移机理，绝不捏造虚假转折点。\n")
	sb.WriteString("6. 单向推进与章节完整交付：三大核心章节严格单向推进，各节精炼紧凑，严禁冗长铺陈耗尽单次输出上限导致后文截断，确保三大章节完整交付闭环。\n")
	sb.WriteString("7. 诱因审慎贯通：重视故障前序高熵 INFO 诱因（如变更、拓扑抖动、洗盘 scrub、I/O 慢），结合底层协议与内核机理推演其是否为第一推动力，明确影响边界。\n")
	sb.WriteString("8. 命令真实性与占位符规范：\n")
	sb.WriteString("   - 严禁捏造虚构私有 CLI 命令：仅允许输出标准 Linux 系统命令（如 dmesg, journalctl, systemctl, smartctl, ss, lsof 等）或官方标准工具（如 ceph, kubectl）；若为私有组件，必须退化为通用排查手段并声明为示例伪代码；\n")
	sb.WriteString("   - 强制使用标准占位符：严禁编造假想的具体 IP、磁盘路径或节点名，未确认的参数必须统一使用 <disk_device 如 /dev/sdX>, <target_ip>, <osd_id> 等标准占位符，并先附带一条查看该参数真实值的只读探测命令（如 lsblk, ip addr）；\n")
	sb.WriteString("   - 操作风险安全约束：优先推荐只读观测命令，涉及重启、格式化、kill 等高危操作必须强制附带前置备份与回滚方案。\n\n")

	sb.WriteString("【输出规范与结构约束】\n")
	sb.WriteString("请严格按照以下章节输出纯净、高质量的结构化 Markdown 深度推演报告：\n")
	sb.WriteString("#### 1. 【单组件时序状态演进与转折点 (Observed Timeline)】\n")
	sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹，提炼关键时序突变转折点，并标明出处 [证据: ID] 或 [出处: L...]。\n\n")
	sb.WriteString("#### 2. 【根本原因深入剖析与候选假说排序 (Ranked RCA Hypotheses)】\n")
	sb.WriteString("对可能的一个或多个候选根因进行置信度排序，列出支持性与反面证据，并结合领域术语剖析机理。若证据不足需明确声明未决不确定性。\n\n")
	sb.WriteString("#### 3. 【波及风险、缺失信息与下一步只读排查命令 (Risk, Missing Info & Read-Only Checks)】\n")
	sb.WriteString("评估单点故障在集群内的扩散风险；列出当前缺失的关键诊断信息；给出下一步只读观测命令与安全建议。\n")

	return sb.String()
}

// detectLogLevelBytes 快速检测日志级别，优先检测行首结构化标准标签 [INFO]/[WARN]/[ERR]
func detectLogLevelBytes(b []byte) string {
	header := b
	if len(header) > 160 {
		header = header[:160]
	}

	if bytes.Contains(header, []byte("[FATAL]")) || bytes.Contains(header, []byte("[fatal]")) ||
		bytes.Contains(header, []byte("[PANIC]")) || bytes.Contains(header, []byte("[EMERG]")) {
		return "FATAL"
	}
	if bytes.Contains(header, []byte("[CRIT]")) || bytes.Contains(header, []byte("[CRITICAL]")) ||
		bytes.Contains(header, []byte("[crit]")) || bytes.Contains(header, []byte("[critical]")) {
		return "CRITICAL"
	}
	if bytes.Contains(header, []byte("[ERROR]")) || bytes.Contains(header, []byte("[error]")) ||
		bytes.Contains(header, []byte("[ERR]")) || bytes.Contains(header, []byte("[err]")) {
		return "ERROR"
	}
	if bytes.Contains(header, []byte("[WARN]")) || bytes.Contains(header, []byte("[warn]")) ||
		bytes.Contains(header, []byte("[WARNING]")) || bytes.Contains(header, []byte("[warning]")) {
		return "WARN"
	}
	if bytes.Contains(header, []byte("[INFO]")) || bytes.Contains(header, []byte("[info]")) ||
		bytes.Contains(header, []byte("[NOTICE]")) || bytes.Contains(header, []byte("[notice]")) {
		return "INFO"
	}

	if bytes.Contains(header, []byte("FATAL:")) {
		return "FATAL"
	}
	if bytes.Contains(header, []byte("CRIT:")) || bytes.Contains(header, []byte("CRITICAL:")) ||
		bytes.Contains(header, []byte("crit:")) || bytes.Contains(header, []byte("critical:")) {
		return "CRITICAL"
	}
	if bytes.Contains(header, []byte("ERROR:")) || bytes.Contains(header, []byte("ERR:")) || bytes.Contains(header, []byte("error:")) {
		return "ERROR"
	}
	if bytes.Contains(header, []byte("WARN:")) || bytes.Contains(header, []byte("WARNING:")) || bytes.Contains(header, []byte("warning:")) {
		return "WARN"
	}
	if bytes.Contains(header, []byte("INFO:")) || bytes.Contains(header, []byte("info:")) || bytes.Contains(header, []byte("NOTICE:")) {
		return "INFO"
	}

	if bytes.Contains(b, []byte("FATAL")) || bytes.Contains(b, []byte("fatal")) || bytes.Contains(b, []byte("EMERG")) || bytes.Contains(b, []byte("PANIC")) {
		return "FATAL"
	}
	if bytes.Contains(b, []byte("CRIT")) || bytes.Contains(b, []byte("critical")) || bytes.Contains(b, []byte("CRITICAL")) {
		return "CRITICAL"
	}
	if bytes.Contains(b, []byte("ERROR")) || bytes.Contains(b, []byte("Error")) || bytes.Contains(b, []byte("error")) {
		return "ERROR"
	}
	if bytes.Contains(b, []byte("WARN")) || bytes.Contains(b, []byte("warning")) || bytes.Contains(b, []byte("WARNING")) || bytes.Contains(b, []byte("Warn")) {
		return "WARN"
	}
	return "INFO"
}
