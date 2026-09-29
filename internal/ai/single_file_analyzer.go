package ai

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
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

// seekTailOffset 针对日志文件倒序寻找倒数第 tailLines 行的起始偏移
func seekTailOffset(f *os.File, tailLines int) int64 {
	stat, err := f.Stat()
	if err != nil || tailLines <= 0 {
		return 0
	}
	size := stat.Size()
	if size == 0 {
		return 0
	}

	const bufSize = 32 * 1024
	buf := make([]byte, bufSize)
	linesFound := 0
	offset := size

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

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, nil, fmt.Errorf("无法打开日志文件 %s: %w", fullPath, err)
	}
	defer f.Close()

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

	// 尾部快速采样 Seek 定位
	if opts.TailLines > 0 {
		_ = seekTailOffset(f, opts.TailLines)
	}

	stats := &model.SingleFileAIScanStats{
		FilePath: relPath,
	}

	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024) // 单行最高支持 1MB

	miner := indexer.NewDrainMiner(0.55, 4)
	var currentLine int64 = 0

	var currentBlock *logBlock

	flushBlock := func() {
		if currentBlock == nil {
			return
		}
		stats.MatchedLevelLines++
		fullContent := strings.Join(currentBlock.lines, "\n")

		// 阶段 1：按照"误报与假告警过滤日志"规则过滤掉误报日志 (Noise Shield 白名单过滤)
		if noiseIndex != nil {
			if hit, _ := noiseIndex.Match(relPath, fullContent); hit {
				stats.SuppressedNoises++
				currentBlock = nil
				return
			}
		}

		// 阶段 2：未被误报过滤的真实异常日志，送入 Drain 模式聚类器执行聚类分析
		miner.AddLogWithLineSpan(fullContent, relPath, currentBlock.firstLine, currentBlock.lastLine)
		currentBlock = nil
	}

	for scanner.Scan() {
		currentLine++
		if currentLine%10000 == 0 {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			default:
			}
		}

		lineBytes := scanner.Bytes()
		stats.TotalLinesScanned++

		// 检查多行堆栈延续行
		if currentBlock != nil && isMultilineContinuation(lineBytes) {
			lineStr := string(lineBytes)
			if len(currentBlock.lines) < 25 {
				currentBlock.lines = append(currentBlock.lines, lineStr)
			} else if len(currentBlock.lines) == 25 {
				currentBlock.lines = append(currentBlock.lines, "\t... [堆栈过长已自动折叠省略] ...")
			}
			currentBlock.lastLine = currentLine
			continue
		}

		// 遇到新的日志首行，提交前一个累积的 block
		flushBlock()

		// 判定日志级别
		lineLevel := detectLogLevelBytes(lineBytes)
		if !levelSet[lineLevel] {
			continue
		}

		lineStr := string(lineBytes)

		// 时间窗口过滤
		if hasStartT || hasEndT {
			if m := timestampRegex.FindStringSubmatch(lineStr); len(m) > 1 {
				if t, ok := parseLogTimeToTime(m[1]); ok {
					if hasStartT && t.Before(startT) {
						continue
					}
					if hasEndT && t.After(endT) {
						continue
					}
				}
			}
		}

		// 开启新的日志 Block
		currentBlock = &logBlock{
			firstLine: currentLine,
			lastLine:  currentLine,
			level:     lineLevel,
			lines:     []string{lineStr},
		}
	}

	// 扫描结束，刷新最后一个 block
	flushBlock()

	if err := scanner.Err(); err != nil {
		return nil, nil, fmt.Errorf("读取日志文件失败: %w", err)
	}

	rawClusters := miner.GetClusters()

	// 聚类簇严格按照首次出现物理行号 (SampleLine) 升序排列，保全系统时序恶化因果链
	sort.Slice(rawClusters, func(i, j int) bool {
		return rawClusters[i].SampleLine < rawClusters[j].SampleLine
	})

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

		ev := SingleFileEvent{
			LineNumber:    c.SampleLine,
			LastLine:      c.LastLine,
			Level:         lvl,
			Timestamp:     ts,
			EndTimestamp:  c.LastSeen,
			Content:       strings.TrimSpace(c.Sample),
			Template:      templatePattern,
			Count:         int(c.Count),
			BurstVelocity: velocity,
			AnomalyType:   anomalyType,
		}
		resultEvents = append(resultEvents, ev)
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
	sb.WriteString("请针对指定的单个关键日志文件，在通过误报白名单过滤已知良性噪声后，对其提炼出的全部真实 WARN/ERROR 级别异常进行深入的根因推演与排查修复指导。\n\n")

	sb.WriteString("### 一、扫描与白名单消噪战报事实背景\n")
	sb.WriteString(fmt.Sprintf("- 目标日志文件: `%s`\n", relPath))
	sb.WriteString(fmt.Sprintf("- 累计扫描物理行数: %d 行 (耗时 %d ms)\n", stats.TotalLinesScanned, stats.DurationMs))
	sb.WriteString(fmt.Sprintf("- 检出告警级别原始行: %d 行\n", stats.MatchedLevelLines))
	sb.WriteString(fmt.Sprintf("- 误报白名单过滤良性噪声: %d 行 (**有效消噪率: %.1f%%**)\n", stats.SuppressedNoises, stats.NoiseSuppressionRate))
	sb.WriteString(fmt.Sprintf("- 最终提炼核心异常聚类: %d 类真实故障特征\n\n", len(events)))

	// 匹配专业术语
	allText := relPath + " "
	for _, ev := range events {
		allText += ev.Content + " "
	}
	allTextUpper := strings.ToUpper(allText)

	var matchedTerms []model.AIGlossaryTerm
	for _, t := range terms {
		if strings.Contains(allTextUpper, strings.ToUpper(t.Term)) {
			matchedTerms = append(matchedTerms, t)
		}
	}
	if len(matchedTerms) > 0 {
		sb.WriteString("### 二、相关企业专有领域知识 (领域术语基线)\n")
		for _, t := range matchedTerms {
			sb.WriteString(fmt.Sprintf("- **%s** (%s) [%s]: %s (异常影响: %s)\n",
				t.Term, t.FullName, t.Module, t.Definition, t.FailureImpact))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 三、提炼后的核心真实异常时序轨迹 (已消噪与模板聚类去重)\n")
	if len(events) == 0 {
		sb.WriteString("*(经误报白名单过滤后，该单文件中未检出任何高危真实异常日志。该组件运行健康稳定)*\n\n")
	} else {
		for i, ev := range events {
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

			sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]**%s `%s`: `%s`%s%s\n",
				i+1, timeStr, ev.Level, anomalyBadge, lineSpan, ev.Content, repeatStr, templateStr))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 四、专家任务要求与输出格式规范\n")
	sb.WriteString("请严格按照以下章节输出结构化 Markdown 报告：\n\n")
	sb.WriteString("#### 1. 【单组件时序状态恶化推演】\n")
	sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹，指出最关键的时序突变转折点。\n\n")
	sb.WriteString("#### 2. 【根本原因深入剖析 (RCA)】\n")
	sb.WriteString("明确指出最底层的物理或逻辑根因（如磁盘I/O夯死、多数派复制断开、Socket连接超时、死锁等）。\n\n")
	sb.WriteString("#### 3. 【对分布式集群系统的波及风险评估】\n")
	sb.WriteString("说明该单点组件的异常是否可能引发集群服务可用性下降、节点脑裂/失联、级联雪崩或性能反压扩散风险。\n\n")
	sb.WriteString("#### 4. 【可执行的现场排查与修复指令】\n")
	sb.WriteString("针对该单文件所在服务给出具体的命令行排查命令（包含只读检查命令与应急修复操作）。\n\n")
	sb.WriteString("#### 5. 【结构化行动清单 JSON】\n")
	sb.WriteString("在报告最后必须输出合法的 JSON 代码块：\n")
	sb.WriteString("```json\n")
	sb.WriteString("{\n")
	sb.WriteString("  \"confidence\": 0.92,\n")
	sb.WriteString("  \"suggested_actions\": [\n")
	sb.WriteString("    {\n")
	sb.WriteString("      \"title\": \"排查单节点系统资源与响应瓶颈\",\n")
	sb.WriteString("      \"command\": \"iostat -xz 1 5\",\n")
	sb.WriteString("      \"risk_level\": \"low\",\n")
	sb.WriteString("      \"description\": \"检查节点系统繁忙度与等待队列\",\n")
	sb.WriteString("      \"dry_run\": true\n")
	sb.WriteString("    }\n")
	sb.WriteString("  ]\n")
	sb.WriteString("}\n")
	sb.WriteString("```\n")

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
