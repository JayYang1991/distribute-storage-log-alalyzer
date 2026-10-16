package ai

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

// SingleFileEvent 表示经清洗、消噪、聚类后的单文件核心异常事件
type SingleFileEvent = model.SingleFileEvent

var (
	timestampRegex = regexp.MustCompile(`^\[?(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?)\]?`)
	ipRegex        = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(?::\d+)?\b`)
	uuidRegex      = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	numberRegex    = regexp.MustCompile(`\b\d+\b`)
)

func parseLogTimeToTime(tsStr string) (time.Time, bool) {
	if tsStr == "" {
		return time.Time{}, false
	}
	tsStr = strings.Trim(tsStr, "[]")
	layouts := []string{
		"2006-01-02 15:04:05.000000",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.000000Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05",
		"2006/01/02 15:04:05",
		time.RFC3339,
		time.RFC3339Nano,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, tsStr); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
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

	// 时间窗口解析
	var startT, endT time.Time
	hasStartT, hasEndT := false, false
	if opts.StartTime != "" {
		startT, hasStartT = parseLogTimeToTime(opts.StartTime)
	}
	if opts.EndTime != "" {
		endT, hasEndT = parseLogTimeToTime(opts.EndTime)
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

	pipelineOpts := indexer.ChunkedPipelineOptions{
		MinChunkSize:       2 * 1024 * 1024,
		MaxWorkers:         runtime.NumCPU(),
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

		ev := SingleFileEvent{
			LineNumber:       c.SampleLine,
			LastLine:         c.LastLine,
			Level:            lvl,
			Timestamp:        ts,
			EndTimestamp:     c.LastSeen,
			Content:          strings.TrimSpace(c.Sample),
			Template:         templatePattern,
			Count:            int(c.Count),
			BurstVelocity:    velocity,
			AnomalyType:      anomalyType,
			AffectedEntities: entities,
			ParamMetrics:     paramStats,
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

	// Phase 2: 逆向抓取首发转折点前 60s 高熵 INFO 诱因窗口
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
		stats.SaliencyInfoEvents = ringBuffer.ExtractPreIncidentWindow(firstIncidentTime, firstIncidentLine, 60.0, 15)
	}

	stats.FilteredCoreLines = len(resultEvents)
	if stats.MatchedLevelLines > 0 {
		rate := float64(stats.SuppressedNoises) / float64(stats.MatchedLevelLines) * 100.0
		stats.NoiseSuppressionRate = math.Round(rate*10) / 10
	}
	stats.DurationMs = time.Since(startTime).Milliseconds()

	// 填充前端驼峰命名兼容字段
	stats.TotalLines = stats.TotalLinesScanned
	stats.MatchedWarnError = stats.MatchedLevelLines
	stats.SuppressedNoise = stats.SuppressedNoises
	stats.MatchedKnownFault = stats.MatchedKnownFaults
	stats.ClusterCount = stats.FilteredCoreLines
	stats.ScanDurationMs = stats.DurationMs

	return stats, resultEvents, nil
}

// RenderSingleFilePrompt 装配单组件日志专用的高纯度深度分析 Prompt
func RenderSingleFilePrompt(
	relPath string,
	stats *model.SingleFileAIScanStats,
	events []SingleFileEvent,
	terms []model.AIGlossaryTerm,
	workflows []model.AIWorkflowDefinition,
) string {
	var sb strings.Builder

	sb.WriteString("你是一位分布式系统架构师与系统内核专家级 SRE 工程师。\n")
	sb.WriteString("请针对指定的单个关键日志文件，在通过误报白名单过滤已知良性噪声并识别已知故障后，对其提炼出的全部真实 WARN/ERROR 级别异常进行深入的根因推演与集群风险评估。\n\n")

	sb.WriteString("### 一、扫描与白名单消噪战报事实背景\n")
	sb.WriteString(fmt.Sprintf("- 目标日志文件: `%s`\n", relPath))
	sb.WriteString(fmt.Sprintf("- 累计扫描物理行数: %d 行 (耗时 %d ms)\n", stats.TotalLinesScanned, stats.DurationMs))
	sb.WriteString(fmt.Sprintf("- 检出告警级别原始行: %d 行\n", stats.MatchedLevelLines))
	sb.WriteString(fmt.Sprintf("- 误报白名单过滤良性噪声: %d 行 (**有效消噪率: %.1f%%**)\n", stats.SuppressedNoises, stats.NoiseSuppressionRate))
	if stats.MatchedKnownFaults > 0 {
		sb.WriteString(fmt.Sprintf("- 规则引擎匹配已知确诊故障: %d 处 (**高置信规则命中**)\n", stats.MatchedKnownFaults))
	}
	if len(stats.SaliencyInfoEvents) > 0 {
		sb.WriteString(fmt.Sprintf("- 逆向抓取故障突变前序高熵 INFO 诱因: %d 条\n", len(stats.SaliencyInfoEvents)))
	}
	sb.WriteString(fmt.Sprintf("- 最终提炼核心异常聚类: %d 类真实故障特征\n\n", len(events)))

	// 提取并展示已识别的确凿已知故障
	var knownFaults []SingleFileEvent
	for _, ev := range events {
		if ev.IsKnownFault {
			knownFaults = append(knownFaults, ev)
		}
	}
	if len(knownFaults) > 0 {
		sb.WriteString("### 二、已通过规则引擎识别的确凿已知故障 (规则库 100% 确诊，请作为根因推演与因果链首要依据)\n")
		for idx, kf := range knownFaults {
			roleStr := "未知"
			if strings.EqualFold(kf.Role, "origin") {
				roleStr = "原发起因 (Origin)"
			} else if strings.EqualFold(kf.Role, "symptom") {
				roleStr = "次生反压 (Symptom)"
			}
			layerStr := ""
			if kf.Layer > 0 {
				layerStr = fmt.Sprintf(" | L%d 分层", kf.Layer)
			}
			lineSpan := fmt.Sprintf("L%d", kf.LineNumber)
			if kf.LastLine > kf.LineNumber {
				lineSpan = fmt.Sprintf("L%d-L%d", kf.LineNumber, kf.LastLine)
			}
			repeatStr := ""
			if kf.Count > 1 {
				repeatStr = fmt.Sprintf(" (发生 %d 次)", kf.Count)
			}

			sb.WriteString(fmt.Sprintf("%d. ⚡ **[%s]** 规则: **【%s】** `[%s%s]` 位置: `%s`%s\n",
				idx+1, kf.Level, kf.RuleName, roleStr, layerStr, lineSpan, repeatStr))
			if kf.Description != "" {
				sb.WriteString(fmt.Sprintf("   - 故障描述结论: %s\n", kf.Description))
			}
			if kf.Suggestion != "" {
				sb.WriteString(fmt.Sprintf("   - 专家排查线索: %s\n", kf.Suggestion))
			}
		}
		sb.WriteString("\n")
	}

	// Phase 2: 故障突变前序诱因时序线索 (Pre-Incident Saliency Window)
	if len(stats.SaliencyInfoEvents) > 0 {
		sb.WriteString("### 三、故障突变前序诱因时序线索 (Pre-Incident Saliency Window - 逆向回溯转折点前 60s 高熵 INFO)\n")
		sb.WriteString("> 以下日志在日志级别上虽标记为正常 INFO，但在异常突增前爆发，通常包含变更、运维操作、拓扑震荡、资源或 I/O 夯塞的原发诱因：\n")
		for idx, sie := range stats.SaliencyInfoEvents {
			timeStr := sie.Timestamp
			if timeStr == "" {
				timeStr = "时序点"
			}
			sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]** `L%d`: %s\n",
				idx+1, timeStr, sie.Category, sie.LineNumber, sie.Content))
		}
		sb.WriteString("\n")
	}

	// 匹配专业术语
	allText := relPath + " "
	for _, ev := range events {
		allText += ev.Content + " "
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
		sb.WriteString("### 四、相关企业专有领域知识 (领域术语基线)\n")
		for _, t := range matchedTerms {
			sb.WriteString(fmt.Sprintf("- **%s** (%s) [%s]: %s (异常影响: %s)\n",
				t.Term, t.FullName, t.Module, t.Definition, t.FailureImpact))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 五、提炼后的核心真实异常时序轨迹 (已消噪与模板聚类去重)\n")
	if len(events) == 0 {
		sb.WriteString("*(经误报白名单过滤后，该单文件中未检出任何高危真实异常日志。该组件运行健康稳定)*\n\n")
	} else {
		// 智能精炼、模式折叠与优先采样机制：若事件数超过 25 类，优先保留确诊故障、突发雪崩与首发涌现，并折叠高度同质化的重复模式
		selectedEvents := events
		if len(events) > 25 {
			var priorityEvents []SingleFileEvent
			var normalEvents []SingleFileEvent
			templateCounts := make(map[string]int)
			for _, ev := range events {
				key := ev.Template
				if key == "" {
					key = ev.Content
				}
				templateCounts[key]++
				// 若同类模板模式已收录 >= 2 条，后续同质条目平滑折叠，避免诱发大模型自回归解码复读
				if templateCounts[key] > 2 && !ev.IsKnownFault && ev.AnomalyType != "SURGE" {
					continue
				}
				if ev.IsKnownFault || ev.AnomalyType == "SURGE" || ev.AnomalyType == "EMERGING" {
					priorityEvents = append(priorityEvents, ev)
				} else {
					normalEvents = append(normalEvents, ev)
				}
			}
			selectedEvents = append(selectedEvents, priorityEvents...)
			remainQuota := 25 - len(selectedEvents)
			if remainQuota > 0 && len(normalEvents) > 0 {
				if remainQuota > len(normalEvents) {
					remainQuota = len(normalEvents)
				}
				selectedEvents = append(selectedEvents, normalEvents[:remainQuota]...)
			}
			sb.WriteString(fmt.Sprintf("*(提示: 已智能精选并模式折叠前 %d 类最关键的核心异常事件注入上下文推演，全部 %d 类聚类事件可在界面事件表中下钻)*\n\n", len(selectedEvents), len(events)))
		}

		for i, ev := range selectedEvents {
			timeStr := ev.Timestamp
			if timeStr == "" {
				timeStr = "时序点"
			}
			lineSpan := fmt.Sprintf("L%d", ev.LineNumber)
			if ev.LastLine > ev.LineNumber {
				lineSpan = fmt.Sprintf("L%d-L%d", ev.LineNumber, ev.LastLine)
			}
			repeatStr := ""
			if ev.Count > 1 {
				repeatStr = fmt.Sprintf(" *(发生 %d 次)*", ev.Count)
			}
			templateStr := ""
			if ev.Template != "" && ev.Template != ev.Content {
				templateStr = fmt.Sprintf("\n   - 聚类模式模板: `%s`", ev.Template)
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
				metricStr = fmt.Sprintf("\n   - 关键耗时分布: Min: %.1fms, Avg: %.1fms, P95: %.1fms, Max: %.1fms (采样 %d 次%s)",
					ev.ParamMetrics.Min, ev.ParamMetrics.Avg, ev.ParamMetrics.P95, ev.ParamMetrics.Max, ev.ParamMetrics.Count, spikeInfo)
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
				knownFaultBadge = fmt.Sprintf(" **[🎯 已知故障: %s]**", ev.RuleName)
			}

			sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]**%s%s `%s`: `%s`%s%s%s%s\n",
				i+1, timeStr, ev.Level, knownFaultBadge, anomalyBadge, lineSpan, ev.Content, repeatStr, templateStr, entityStr, metricStr))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 六、专家任务要求与输出格式规范\n")
	sb.WriteString("请严格按照以下三大核心章节输出结构化 Markdown 报告（必须保证三大核心章节完整交付，严禁章节截断）：\n\n")
	sb.WriteString("#### 1. 【单组件时序状态恶化推演】\n")
	sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹。\n")
	sb.WriteString("- 严格限定提炼 3 个最具代表性的核心时序突变转折点（以紧凑列表形式清晰呈现，列完 3 个点后立即进入下一节，严禁过度堆砌）。\n")
	sb.WriteString("- 必须指出关键异常在日志中的行号引用 [出处: L...]。\n")
	sb.WriteString("- 特别要求：必须将【故障突变前序诱因时序线索】中的变更/运维操作/拓扑/生命周期/存储 I/O 慢等高熵 INFO 诱因与后续告警建立因果链条，揭示第一推动力。\n\n")
	sb.WriteString("#### 2. 【根本原因深入剖析 (RCA)】\n")
	sb.WriteString("明确指出最底层的物理或逻辑根因（如磁盘I/O夯死、多数派复制断开、Socket连接超时、死锁等），并结合领域术语、确凿已知故障、涉及物理实体与 P95/毛刺耗时指标深入剖析底层内核机理（控制在 300 字以内）。\n\n")
	sb.WriteString("#### 3. 【对分布式集群系统的波及风险评估】\n")
	sb.WriteString("说明该单点组件的异常是否可能引发集群服务可用性下降、节点脑裂/失联、级联雪崩或性能反压扩散风险，并给出处置建议（若涉及命令，必须遵守真实性与变量占位符规范）。\n\n")

	return sb.String()
}

// RenderSingleFileSystemPrompt 渲染单文件 AI 分析专用系统提示词 (SRE 微观推演角色、事实锚定、输出规范)
func RenderSingleFileSystemPrompt() string {
	var sb strings.Builder
	sb.WriteString("你是一位专精于企业自研分布式存储与分布式系统单组件微观时序诊断的顶级 SRE 内核专家。\n\n")

	sb.WriteString("【核心准则与防幻觉铁律】\n")
	sb.WriteString("1. 严禁捏造事实：所有分析必须完全基于提供的单文件扫描事实、时序聚合聚类与领域术语基线，严禁主观凭空臆测不存在的报错或指标。\n")
	sb.WriteString("2. 优先采信已知故障：若事实中包含规则引擎已识别的确凿已知故障，必须将其作为因果溯源与根因定性的确定性基石，不得将原发故障误判为次生反压。\n")
	sb.WriteString("3. 行号出处引用：在时序推演与根因分析中，凡涉及关键异常日志，必须严格标注其在文件中的真实行号范围，例如 [出处: L102-L105]。\n")
	sb.WriteString("4. 突变特征敏感：重点剖析【💥 突发雪崩】、【🌱 首发涌现】等异常突变标签的时序转折点，阐明从诱因到恶化的内在转移机理。\n")
	sb.WriteString("5. 单向推进与定量闭环准则：三大核心章节为严格单向状态演进，严禁回退复述；各节必须遵循定量交付边界：\n")
	sb.WriteString("   - 【时序恶化推演】：严格限定提炼 3 个最具代表性的突变转折点，每个转折点用 2~3 句话说明并标注行号出处，列完 3 个转折点后立即结束本节并转入下一节；\n")
	sb.WriteString("   - 【根本原因剖析】：直接定性 1 个最根本的物理或逻辑根因，机理剖析控制在 300 字以内；\n")
	sb.WriteString("   - 【集群波及评估】：评估波及范围并给出处置方向，输出完成后立即闭合输出，严禁无意义的段落延展。\n")
	sb.WriteString("6. 章节完整交付铁律：必须完整交付全部三大章节（1. 时序状态恶化推演、2. 根本原因深入剖析 RCA、3. 集群波及风险评估）。严禁在第一章节铺陈冗长大表格而耗尽单次输出长度导致后文截断；时序转折点精炼紧凑，保障全篇完整收敛。\n")
	sb.WriteString("7. 诱因因果贯通铁律：必须重视故障突变前序窗口的高熵 INFO 日志（如变更、拓扑抖动、洗盘 scrub、I/O 慢），推演其如何作为第一推动力诱发后续报错，并结合物理实体与 P95/毛刺耗时明确故障影响边界。\n")
	sb.WriteString("8. 命令真实性与占位符规范：\n")
	sb.WriteString("   - 严禁捏造虚构私有 CLI 命令：仅允许输出标准 Linux 系统命令（如 dmesg, journalctl, systemctl, smartctl, ss, lsof 等）或官方标准工具（如 ceph, kubectl）；若为私有组件且不确定具体 CLI 工具名，必须退化为通用排查手段并声明为示例伪代码；\n")
	sb.WriteString("   - 强制使用标准占位符：严禁编造假想的具体 IP、磁盘路径或节点名，未确认的参数必须统一使用 <disk_device 如 /dev/sdX>, <target_ip>, <osd_id> 等标准占位符，并先附带一条查看该参数真实值的只读探测命令（如 lsblk, ip addr）；\n")
	sb.WriteString("   - 操作风险三级分级：优先推荐只读观测命令，涉及重启、格式化、kill 等高危操作必须强制附带前置备份与回滚方案。\n\n")

	sb.WriteString("【输出规范与结构约束】\n")
	sb.WriteString("请严格按照以下章节输出纯净、高质量的结构化 Markdown 深度推演报告：\n")
	sb.WriteString("#### 1. 【单组件时序状态恶化推演】\n")
	sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹，提炼 3 个关键时序突变转折点，并标明行号引用 [出处: L...]。\n\n")
	sb.WriteString("#### 2. 【根本原因深入剖析 (RCA)】\n")
	sb.WriteString("明确指出最底层的物理或逻辑根因（如磁盘I/O夯死、多数派复制断开、Socket连接超时、死锁等），并结合领域术语与确凿已知故障剖析机理。\n\n")
	sb.WriteString("#### 3. 【对分布式集群系统的波及风险评估】\n")
	sb.WriteString("评估单点故障在集群内的扩散风险（如多数派受损、选主震荡、反压雪崩），并给出安全合规的处置建议。\n")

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
