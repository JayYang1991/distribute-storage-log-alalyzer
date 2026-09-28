package ai

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// SingleFileEvent 表示经清洗、消噪、聚类后的单文件核心异常事件
type SingleFileEvent struct {
	LineNumber int64  `json:"line_number"`
	LastLine   int64  `json:"last_line"`
	Level      string `json:"level"`
	Timestamp  string `json:"timestamp"`
	Content    string `json:"content"`
	Template   string `json:"template"`
	Count      int    `json:"count"`
}

var (
	timestampRegex = regexp.MustCompile(`^\[?(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?)\]?`)
	ipRegex        = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(?::\d+)?\b`)
	uuidRegex      = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	numberRegex    = regexp.MustCompile(`\b\d+\b`)
)

// ScanAndFilterSingleFile 流式扫描单个日志文件，执行日志级别初筛与误报白名单过滤
func ScanAndFilterSingleFile(
	ctx context.Context,
	fullPath string,
	relPath string,
	targetLevels []string,
	noiseIndex *NoiseIndex,
	maxEvents int,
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

	stats := &model.SingleFileAIScanStats{
		FilePath: relPath,
	}

	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024) // 单行最高支持 1MB

	var currentLine int64 = 0
	eventMap := make(map[string]*SingleFileEvent)
	eventOrder := make([]string, 0)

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

		lineLevel := detectLogLevelBytes(lineBytes)
		if !levelSet[lineLevel] {
			continue
		}
		stats.MatchedLevelLines++

		lineStr := string(lineBytes)

		// 联动误报白名单过滤 (Noise Filtering)
		if noiseIndex != nil {
			if hit, _ := noiseIndex.Match(relPath, lineStr); hit {
				stats.SuppressedNoises++
				continue
			}
		}

		// 提取时间戳
		ts := ""
		if m := timestampRegex.FindStringSubmatch(lineStr); len(m) > 1 {
			ts = m[1]
		}

		// 模板指纹聚类 (归一化 IP、UUID 与数字，避免同类报错刷屏导致 Token 溢出)
		tmpl := lineStr
		if len(tmpl) > 250 {
			tmpl = tmpl[:250]
		}
		tmpl = ipRegex.ReplaceAllString(tmpl, "<IP>")
		tmpl = uuidRegex.ReplaceAllString(tmpl, "<UUID>")
		tmpl = numberRegex.ReplaceAllString(tmpl, "<NUM>")
		clusterKey := lineLevel + ":" + strings.TrimSpace(tmpl)

		if existing, ok := eventMap[clusterKey]; ok {
			existing.Count++
			existing.LastLine = currentLine
		} else {
			if len(eventOrder) < maxEvents {
				ev := &SingleFileEvent{
					LineNumber: currentLine,
					LastLine:   currentLine,
					Level:      lineLevel,
					Timestamp:  ts,
					Content:    strings.TrimSpace(lineStr),
					Template:   clusterKey,
					Count:      1,
				}
				eventMap[clusterKey] = ev
				eventOrder = append(eventOrder, clusterKey)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, nil, fmt.Errorf("读取日志文件失败: %w", err)
	}

	resultEvents := make([]SingleFileEvent, 0, len(eventOrder))
	for _, key := range eventOrder {
		resultEvents = append(resultEvents, *eventMap[key])
	}

	stats.FilteredCoreLines = len(resultEvents)
	if stats.MatchedLevelLines > 0 {
		rate := float64(stats.SuppressedNoises) / float64(stats.MatchedLevelLines) * 100.0
		stats.NoiseSuppressionRate = math.Round(rate*10) / 10
	}
	stats.DurationMs = time.Since(startTime).Milliseconds()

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

	sb.WriteString("你是一位分布式存储与系统内核专家级 SRE 架构师。\n")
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
			sb.WriteString(fmt.Sprintf("%d. [%s] **[%s]** `%s`: `%s`%s\n",
				i+1, timeStr, ev.Level, lineSpan, ev.Content, repeatStr))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 四、专家任务要求与输出格式规范\n")
	sb.WriteString("请严格按照以下章节输出结构化 Markdown 报告：\n\n")
	sb.WriteString("#### 1. 【单组件时序状态恶化推演】\n")
	sb.WriteString("清晰推演该组件从初期预警 (WARN) 到恶化报错 (ERROR/CRITICAL) 的内部状态转移轨迹，指出最关键的时序突变转折点。\n\n")
	sb.WriteString("#### 2. 【根本原因深入剖析 (RCA)】\n")
	sb.WriteString("明确指出最底层的物理或逻辑根因（如磁盘I/O夯死、多数派复制断开、Socket连接超时、死锁等）。\n\n")
	sb.WriteString("#### 3. 【对存储集群的波及风险评估】\n")
	sb.WriteString("说明该单点组件的异常是否可能引发集群多数派法定票数丢失、慢I/O扩散或数据降级风险。\n\n")
	sb.WriteString("#### 4. 【可执行的现场排查与修复指令】\n")
	sb.WriteString("针对该单文件所在服务给出具体的命令行排查命令（包含只读检查命令与应急修复操作）。\n\n")
	sb.WriteString("#### 5. 【结构化行动清单 JSON】\n")
	sb.WriteString("在报告最后必须输出合法的 JSON 代码块：\n")
	sb.WriteString("```json\n")
	sb.WriteString("{\n")
	sb.WriteString("  \"confidence\": 0.92,\n")
	sb.WriteString("  \"suggested_actions\": [\n")
	sb.WriteString("    {\n")
	sb.WriteString("      \"title\": \"排查单节点I/O瓶颈\",\n")
	sb.WriteString("      \"command\": \"iostat -xz 1 5\",\n")
	sb.WriteString("      \"risk_level\": \"low\",\n")
	sb.WriteString("      \"description\": \"检查节点磁盘繁忙度与等待队列\",\n")
	sb.WriteString("      \"dry_run\": true\n")
	sb.WriteString("    }\n")
	sb.WriteString("  ]\n")
	sb.WriteString("}\n")
	sb.WriteString("```\n")

	return sb.String()
}

// StreamMockHeuristicSingleFile 内置本地单文件启发式分析推演引擎 (零外部模型依赖)
func StreamMockHeuristicSingleFile(
	ctx context.Context,
	relPath string,
	stats *model.SingleFileAIScanStats,
	events []SingleFileEvent,
	onChunk StreamCallback,
) (*model.AIAnalysisResult, error) {
	var resp strings.Builder

	resp.WriteString(fmt.Sprintf("## 🤖 单日志文件深度根因分析报告: `%s`\n\n", relPath))
	resp.WriteString(fmt.Sprintf("> 💡 **消噪统计战报**：累计扫描 `%d` 行日志，检出告警级别 `%d` 行，经误报白名单过滤 **`%d`** 行已知良性噪声（**消噪率: `%.1f%%`**），最终提炼 **`%d`** 项核心异常特征。\n\n",
		stats.TotalLinesScanned, stats.MatchedLevelLines, stats.SuppressedNoises, stats.NoiseSuppressionRate, len(events)))

	if len(events) == 0 {
		resp.WriteString("### 1. 【组件健康评估】\n")
		resp.WriteString("经误报白名单与模板特征初筛后，该单日志文件中未发现真实的阻断性告警或错误日志。\n")
		resp.WriteString("- 历史 WARN 日志均已被命中确认为已知常规探针或重试，该组件当前运行处于受控健康状态。\n\n")

		fullContent := resp.String()
		_ = onChunk(fullContent)

		return &model.AIAnalysisResult{
			Status:           "completed",
			ModelName:        "builtin-single-file-heuristic:v1",
			Confidence:       0.99,
			RootCause:        "单文件经消噪后未检出异常，组件运行健康",
			RawMarkdown:      fullContent,
			AnalyzedAt:       time.Now(),
			PromptTokens:     len(fullContent) / 4,
			CompletionTokens: len(fullContent) / 4,
		}, nil
	}

	// 提炼高频异常特征
	primaryErr := events[0].Content
	hasTimeout := false
	hasIO := false
	for _, ev := range events {
		contentLower := strings.ToLower(ev.Content)
		if strings.Contains(contentLower, "timeout") || strings.Contains(contentLower, "timed out") {
			hasTimeout = true
		}
		if strings.Contains(contentLower, "io error") || strings.Contains(contentLower, "disk") || strings.Contains(contentLower, "wal") {
			hasIO = true
		}
	}

	resp.WriteString("### 1. 【单组件时序状态恶化推演】\n")
	resp.WriteString(fmt.Sprintf("- **时序初显**: 早期首先在 `L%d` 出现微弱预警信号，系统开始感知到局部响应延迟；\n", events[0].LineNumber))
	if len(events) > 1 {
		resp.WriteString(fmt.Sprintf("- **故障升级**: 随后在 `L%d` 连续抛出密集报错（如 `%s`）；\n", events[1].LineNumber, events[1].Content))
	}
	resp.WriteString("- **连锁停滞**: 单点重试次数超过阈值限制，导致内部复制或持久化事务通道挂起阻塞。\n\n")

	resp.WriteString("### 2. 【根本原因深入剖析 (RCA)】\n")
	rootCause := ""
	if hasIO {
		rootCause = "底层存储块设备响应延迟激增或写缓存阻塞引发 WAL 提交超时"
		resp.WriteString(fmt.Sprintf("经过单文件全量告警扫描，故障源头定性为 **%s**：\n", rootCause))
		resp.WriteString("1. 日志中高频出现持久化或数据块写入等待日志，反映底层物理介质可能存在坏道、I/O排队严重；\n")
		resp.WriteString("2. 写入耗时已远超分布式多数派的默认容忍心跳窗口，触发状态机保护性阻断。\n\n")
	} else if hasTimeout {
		rootCause = "节点间网络复制链路抖动或对端 Peer 进程假死引起的 RPC 多数派超时"
		resp.WriteString(fmt.Sprintf("经过单文件全量告警扫描，故障源头定性为 **%s**：\n", rootCause))
		resp.WriteString("1. 本进程在向 Peer 发送复制请求后未能在预期窗口收到应答，触发了阶梯式重试；\n")
		resp.WriteString("2. 重试风暴进一步加剧了单点 Socket 队列积压，最终升级为不可恢复的业务级报错。\n\n")
	} else {
		rootCause = fmt.Sprintf("单点异常引发的局部业务事务阻断: %s", primaryErr)
		resp.WriteString(fmt.Sprintf("根本原因锁定为: **%s**。\n\n", rootCause))
	}

	resp.WriteString("### 3. 【对存储集群的波及风险评估】\n")
	resp.WriteString("- **可用性风险**: 若该服务节点承载活跃 Primary/Leader 角色，可能引发集群频繁进行选举切主，产生写入抖动。\n")
	resp.WriteString("- **数据完整性**: 当前日志特征主要表现为通信或持久化挂起，未发现脏数据落盘风险，副本数据保持 Quorum 一致。\n\n")

	resp.WriteString("### 4. 【可执行的现场排查与修复指令】\n")
	resp.WriteString("```bash\n")
	resp.WriteString("# 步骤 1: 检查该节点底层磁盘 I/O 状态 (只读)\n")
	resp.WriteString("iostat -xz 1 5\n\n")
	resp.WriteString("# 步骤 2: 检查进程句柄与网络连接状态 (只读)\n")
	resp.WriteString("netstat -anp | grep -E 'ESTABLISHED|CLOSE_WAIT' | wc -l\n\n")
	resp.WriteString("# 步骤 3: 检查进程系统日志与 OOM 记录 (只读)\n")
	resp.WriteString("dmesg -T | grep -E -i 'oom|blocked|timeout' | tail -n 20\n")
	resp.WriteString("```\n\n")

	resp.WriteString("### 5. 【结构化行动清单 JSON】\n")
	resp.WriteString("```json\n")
	resp.WriteString("{\n")
	resp.WriteString("  \"confidence\": 0.91,\n")
	resp.WriteString("  \"suggested_actions\": [\n")
	resp.WriteString("    {\n")
	resp.WriteString(fmt.Sprintf("      \"title\": \"排查 %s 底层物理磁盘\",\n", relPath))
	resp.WriteString("      \"command\": \"iostat -xz 1 5\",\n")
	resp.WriteString("      \"risk_level\": \"low\",\n")
	resp.WriteString("      \"description\": \"查看对应盘号 await 与 %util 负载情况\",\n")
	resp.WriteString("      \"dry_run\": true\n")
	resp.WriteString("    },\n")
	resp.WriteString("    {\n")
	resp.WriteString("      \"title\": \"检查系统网络与内核丢包\",\n")
	resp.WriteString("      \"command\": \"netstat -s | grep -i 'retransmited'\",\n")
	resp.WriteString("      \"risk_level\": \"low\",\n")
	resp.WriteString("      \"description\": \"确认是否由于网络丢包导致多数派复制重传超时\",\n")
	resp.WriteString("      \"dry_run\": true\n")
	resp.WriteString("    }\n")
	resp.WriteString("  ]\n")
	resp.WriteString("}\n")
	resp.WriteString("```\n")

	fullMarkdown := resp.String()

	// 流式切片推送
	lineRunes := []rune(fullMarkdown)
	step := 16
	for i := 0; i < len(lineRunes); i += step {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		end := i + step
		if end > len(lineRunes) {
			end = len(lineRunes)
		}
		if err := onChunk(string(lineRunes[i:end])); err != nil {
			return nil, err
		}
		time.Sleep(8 * time.Millisecond)
	}

	actions, confidence := ParseStructuredActions(fullMarkdown)

	result := &model.AIAnalysisResult{
		Status:           "completed",
		ModelName:        "builtin-single-file-heuristic:v1",
		Confidence:       confidence,
		RootCause:        rootCause,
		SuggestedActions: actions,
		RawMarkdown:      fullMarkdown,
		AnalyzedAt:       time.Now(),
		PromptTokens:     len(fullMarkdown) / 4,
		CompletionTokens: len(fullMarkdown) / 4,
	}

	return result, nil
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
