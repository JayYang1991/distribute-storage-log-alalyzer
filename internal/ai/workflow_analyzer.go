package ai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"dist-log-analyzer/internal/model"
)

// FindMatchingLogFile 在解包目录中解析出与阶段配置最匹配的日志文件
func FindMatchingLogFile(baseDir string, specifiedPath string, pattern string) (string, string, error) {
	cleanBase := filepath.Clean(baseDir)

	// 1. 若指定了明确文件路径，优先验证
	if specifiedPath != "" {
		cleanRel := filepath.Clean(specifiedPath)
		full := filepath.Join(cleanBase, cleanRel)
		if strings.HasPrefix(full, cleanBase) {
			if fi, err := os.Stat(full); err == nil && !fi.IsDir() {
				return cleanRel, full, nil
			}
		}
	}

	// 2. 若未指定明确文件或文件不存在，根据 pattern 递归查找首个匹配文件
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "", "", fmt.Errorf("未指定日志文件路径或通配符")
	}

	patterns := strings.FieldsFunc(pattern, func(r rune) bool {
		return r == '|' || r == ','
	})

	var matchedRel string
	var matchedFull string

	_ = filepath.Walk(cleanBase, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(cleanBase, p)
		if err != nil {
			return nil
		}

		baseName := filepath.Base(p)
		lowerBase := strings.ToLower(baseName)
		lowerRel := strings.ToLower(rel)

		for _, pat := range patterns {
			patTrimmed := strings.TrimSpace(pat)
			if patTrimmed == "" {
				continue
			}
			lowerPat := strings.ToLower(patTrimmed)

			if ok, _ := filepath.Match(lowerPat, lowerBase); ok {
				matchedRel = rel
				matchedFull = p
				return filepath.SkipAll
			}
			if strings.Contains(lowerRel, lowerPat) || strings.Contains(lowerBase, lowerPat) {
				matchedRel = rel
				matchedFull = p
				return filepath.SkipAll
			}
		}
		return nil
	})

	if matchedRel != "" {
		return matchedRel, matchedFull, nil
	}

	return "", "", fmt.Errorf("未在归档中找到匹配特征 [%s] 的日志文件", pattern)
}

// WorkflowPipelineCallbacks 业务流流式回调函数集合
type WorkflowPipelineCallbacks struct {
	OnStageStart func(step int, stage model.AIWorkflowStage, resolvedFile string) error
	OnStageStats func(step int, stats model.SingleFileAIScanStats) error
	OnStageDone  func(step int, sub model.ComponentSubDiagnosis) error
	OnChunk      StreamCallback
}

// ExecuteWorkflowPipeline 核心业务流多组件联合推演流水线
// 完全复用现有 AINoiseRule 白名单消噪规则库，逐组件日志微推演后汇聚全局结论
func ExecuteWorkflowPipeline(
	ctx context.Context,
	archiveExtractPath string,
	workflow model.AIWorkflowDefinition,
	allNoiseRules []model.AINoiseRule,
	llmClient *Client,
	modelName string,
	provider string,
	cbs WorkflowPipelineCallbacks,
) (*model.WorkflowAIAnalysisResult, error) {
	result := &model.WorkflowAIAnalysisResult{
		WorkflowID:         workflow.ID,
		WorkflowName:       workflow.Name,
		Model:              modelName,
		Provider:           provider,
		Components:         make([]model.ComponentSubDiagnosis, 0, len(workflow.Stages)),
		SuggestedActions:   make([]model.SuggestedAction, 0),
	}

	// 1. 完全复用现有的全局日志误报过滤白名单库构建 NoiseIndex
	noiseIndex := NewNoiseIndex(allNoiseRules)

	// 2. 阶段 1: 逐组件日志进行分治独立扫描与局部微推演 (Map Phase)
	for _, stage := range workflow.Stages {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		compName := stage.ComponentName
		if compName == "" {
			compName = stage.Name
		}

		relPath, fullPath, err := FindMatchingLogFile(archiveExtractPath, stage.FilePath, stage.FilePattern)
		if err != nil {
			// 该阶段未找到对应日志文件
			sub := model.ComponentSubDiagnosis{
				Step:          stage.Step,
				StageName:     stage.Name,
				ComponentName: compName,
				FilePath:      stage.FilePath,
				Status:        "skipped",
				Summary:       fmt.Sprintf("在当前日志包中未找到匹配阶段特征 [%s] 的日志文件，已自动跳过。", stage.FilePattern),
			}
			result.Components = append(result.Components, sub)
			if cbs.OnStageDone != nil {
				_ = cbs.OnStageDone(stage.Step, sub)
			}
			continue
		}

		// 触发阶段开始回调
		if cbs.OnStageStart != nil {
			_ = cbs.OnStageStart(stage.Step, stage, relPath)
		}

		// 执行单日志文件流式扫描与已有白名单消噪
		targetLevels := stage.TargetLevels
		if len(targetLevels) == 0 {
			targetLevels = []string{"WARN", "ERROR", "CRITICAL", "FATAL"}
		}

		stats, events, scanErr := ScanAndFilterSingleFile(ctx, fullPath, relPath, targetLevels, noiseIndex, 50)
		if scanErr != nil {
			sub := model.ComponentSubDiagnosis{
				Step:          stage.Step,
				StageName:     stage.Name,
				ComponentName: compName,
				FilePath:      relPath,
				Status:        "error",
				Summary:       fmt.Sprintf("扫描组件日志文件失败: %v", scanErr),
			}
			result.Components = append(result.Components, sub)
			if cbs.OnStageDone != nil {
				_ = cbs.OnStageDone(stage.Step, sub)
			}
			continue
		}

		if cbs.OnStageStats != nil {
			_ = cbs.OnStageStats(stage.Step, *stats)
		}

		// 局部状态评估与推演
		sub := evaluateComponentSubDiagnosis(ctx, stage, relPath, stats, events, compName, llmClient)
		result.Components = append(result.Components, sub)

		if cbs.OnStageDone != nil {
			_ = cbs.OnStageDone(stage.Step, sub)
		}
	}

	// 3. 阶段 2: 跨组件时序因果全局汇聚推演 (Reduce Phase)
	if llmClient == nil || strings.TrimSpace(llmClient.cfg.BaseURL) == "" {
		return nil, fmt.Errorf("未配置外部大模型服务 (BaseURL)，无法执行业务流全局汇总推演")
	}

	// 调用外部大模型生成全局汇聚报告
	globalPrompt := renderGlobalWorkflowPrompt(workflow, result.Components)

	var answerBuf strings.Builder
	streamWrapper := func(chunk string) error {
		answerBuf.WriteString(chunk)
		if cbs.OnChunk != nil {
			return cbs.OnChunk(chunk)
		}
		return nil
	}

	globalSystemPrompt := renderGlobalWorkflowSystemPrompt()
	err := llmClient.StreamChat(ctx, globalPrompt, AssemblyResult{
		Prompt:       globalPrompt,
		SystemPrompt: globalSystemPrompt,
	}, streamWrapper)
	if err != nil {
		return nil, fmt.Errorf("业务流大模型推演失败: %w", err)
	}

	fullReport := answerBuf.String()
	result.GlobalReport = fullReport
	result.GlobalSummary = extractSummaryLine(fullReport)
	result.MermaidTrace = extractMermaidBlock(fullReport)
	result.RootCauseComponent, result.BrokenStage = inferRootCauseFromComponents(result.Components)
	actions, _ := ParseStructuredActions(fullReport)
	result.SuggestedActions = actions

	return result, nil
}

// evaluateComponentSubDiagnosis 对单组件日志的扫描结果进行局部微推演
func evaluateComponentSubDiagnosis(
	ctx context.Context,
	stage model.AIWorkflowStage,
	relPath string,
	stats *model.SingleFileAIScanStats,
	events []SingleFileEvent,
	compName string,
	llmClient *Client,
) model.ComponentSubDiagnosis {
	sub := model.ComponentSubDiagnosis{
		Step:          stage.Step,
		StageName:     stage.Name,
		ComponentName: compName,
		FilePath:      relPath,
		DurationMs:    stats.DurationMs,
		ScanStats:     *stats,
		KeyEvents:     make([]string, 0),
	}

	// 1. 若经过白名单消噪后已无核心告警事件
	if len(events) == 0 {
		if stats.SuppressedNoises > 0 {
			sub.Status = "normal"
			sub.Summary = fmt.Sprintf("检出 %d 条告警，已全部命中现有误报白名单规则消除 (消噪率: %.1f%%)，组件在此阶段处于健康状态。",
				stats.MatchedLevelLines, stats.NoiseSuppressionRate)
		} else {
			sub.Status = "normal"
			sub.Summary = "未检出任何 WARN/ERROR 级别告警日志，该组件在此阶段运行健康。"
		}
		return sub
	}

	// 收集关键事件摘要
	for i, ev := range events {
		if i >= 5 {
			break
		}
		sub.KeyEvents = append(sub.KeyEvents, fmt.Sprintf("[%s] %s (x%d)", ev.Level, ev.Template, ev.Count))
	}

	// 2. 启发式初筛状态
	status := "warning"
	hasFatal := false
	hasIOBlock := false
	hasTimeoutWait := false

	combined := strings.ToLower(strings.Join(sub.KeyEvents, " "))
	if strings.Contains(combined, "fatal") || strings.Contains(combined, "panic") || strings.Contains(combined, "corrupt") {
		hasFatal = true
	}
	if strings.Contains(combined, "i/o error") || strings.Contains(combined, "disk") || strings.Contains(combined, "hung") || strings.Contains(combined, "blocked") {
		hasIOBlock = true
	}
	if strings.Contains(combined, "timeout") || strings.Contains(combined, "timed out") || strings.Contains(combined, "wait") || strings.Contains(combined, "slow") {
		hasTimeoutWait = true
	}

	if hasFatal || hasIOBlock {
		status = "root_cause"
	} else if hasTimeoutWait {
		status = "blocked"
	} else {
		status = "warning"
	}
	sub.Status = status

	// 生成局部简要结论
	if status == "root_cause" {
		sub.Summary = fmt.Sprintf("发现致命阻塞/底层故障: 检出 %d 项核心异常特征（如 %s），疑似导致整体业务流阻断的原始发源地。",
			len(events), events[0].Template)
	} else if status == "blocked" {
		sub.Summary = fmt.Sprintf("发现明显超时与等待反压（共 %d 条事件，如 %s），可能属于下游响应迟滞导致的级联受害表现。",
			len(events), events[0].Template)
	} else {
		sub.Summary = fmt.Sprintf("存在局部预警或非致命异常（共 %d 条未消除告警），建议关注组件稳定性。",
			len(events))
	}

	return sub
}

// renderGlobalWorkflowPrompt 组装跨组件全局汇聚推演 Prompt
func renderGlobalWorkflowPrompt(workflow model.AIWorkflowDefinition, components []model.ComponentSubDiagnosis) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("## 业务流程【%s】多组件联合日志诊断任务\n", workflow.Name))
	if workflow.Description != "" {
		sb.WriteString(fmt.Sprintf("- 业务流程说明: %s\n", workflow.Description))
	}
	if workflow.StorageType != "" {
		sb.WriteString(fmt.Sprintf("- 适用服务类型: %s\n", workflow.StorageType))
	}
	sb.WriteString(fmt.Sprintf("- 涉及业务阶段总数: %d\n\n", len(components)))

	sb.WriteString("### 一、各阶段组件日志逐一排查结论 (已应用已有白名单消噪):\n")
	for _, c := range components {
		sb.WriteString(fmt.Sprintf("#### 阶段 %d: 【%s】 (组件: `%s`)\n", c.Step, c.StageName, c.ComponentName))
		sb.WriteString(fmt.Sprintf("- 对应日志文件: `%s`\n", c.FilePath))
		sb.WriteString(fmt.Sprintf("- 组件健康状态: `%s` (耗时: %d ms)\n", c.Status, c.DurationMs))
		sb.WriteString(fmt.Sprintf("- 消噪统计: 全量扫描 %d 行，白名单过滤 %d 条 (消噪率: %.1f%%)，保留核心异常 %d 条\n",
			c.ScanStats.TotalLinesScanned, c.ScanStats.SuppressedNoises, c.ScanStats.NoiseSuppressionRate, c.ScanStats.FilteredCoreLines))
		sb.WriteString(fmt.Sprintf("- 局部推演结论: %s\n", c.Summary))
		if len(c.KeyEvents) > 0 {
			sb.WriteString("- 核心告警事件样本:\n")
			for _, k := range c.KeyEvents {
				sb.WriteString(fmt.Sprintf("  * %s\n", k))
			}
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### 二、输出任务要求:\n")
	sb.WriteString("请你作为顶尖分布式架构师，根据上述业务流从前到后的各组件局部结论，进行端到端时序因果综合推演：\n")
	sb.WriteString("1. 明确指出导致整体业务流程失败的【真正的原始根因组件】与【断裂阶段】；\n")
	sb.WriteString("2. 清晰阐明故障在组件间的传导因果链（区分主谋 vs 受害反压）；\n")
	sb.WriteString("3. 绘制 Mermaid 跨组件时序因果调用图 (`sequenceDiagram` 或 `flowchart TD`)；\n")
	sb.WriteString("4. 提供跨组件联合自愈与应急处理命令建议。\n")

	return sb.String()
}

// renderGlobalWorkflowSystemPrompt 渲染跨组件业务流联合推演专用系统提示词 (架构师全局视角、Mermaid合规与安全红线)
func renderGlobalWorkflowSystemPrompt() string {
	var sb strings.Builder
	sb.WriteString("你是一位专精于大规模企业级分布式存储与计算集群架构的顶级 SRE 架构师。\n\n")

	sb.WriteString("【全局业务流因果诊断核心铁律】\n")
	sb.WriteString("1. 严禁断章取义：必须结合端到端各阶段组件的状态，区分真正引发业务中断的【原始根因组件】与受波及反压的【次生受害组件】。\n")
	sb.WriteString("2. 因果链严格保真：每项因果结论必须结合对应阶段的日志样本与消噪事实，给出明确依据。\n")
	sb.WriteString("3. Mermaid 图表语法合规：必须输出合法可解析的 Mermaid 代码块（```mermaid ... ```），推荐使用 `flowchart LR` 或 `sequenceDiagram`，节点名称避免包含未转义的特殊字符或 HTML 标签。\n\n")

	sb.WriteString("【CLI 与自愈处置要求】\n")
	sb.WriteString("- 针对根因组件与受阻阶段提供明确的分级处置措施，优先推荐低风险只读检查命令 (dry_run: true)。\n")
	sb.WriteString("- 在报告最后输出标准的结构化行动清单 JSON 代码块 (```json ... ```)。\n")

	return sb.String()
}





// inferRootCauseFromComponents 从所有组件局部结论中推断根因组件与断裂阶段
func inferRootCauseFromComponents(components []model.ComponentSubDiagnosis) (string, string) {
	// 优先寻找标记为 root_cause 的组件
	for _, c := range components {
		if c.Status == "root_cause" {
			return c.ComponentName, c.StageName
		}
	}
	// 其次寻找 blocked 或 warning
	for _, c := range components {
		if c.Status == "error" || c.Status == "blocked" {
			return c.ComponentName, c.StageName
		}
	}
	for _, c := range components {
		if c.Status == "warning" {
			return c.ComponentName, c.StageName
		}
	}
	return "无明显故障", "正常流转"
}

// generateWorkflowMermaid 生成跨组件业务流时序图或流程图
func generateWorkflowMermaid(workflow model.AIWorkflowDefinition, components []model.ComponentSubDiagnosis, rootComp string) string {
	var sb strings.Builder
	sb.WriteString("flowchart LR\n")

	for i, c := range components {
		nodeID := fmt.Sprintf("S%d", c.Step)
		statusIcon := "🟢"
		if c.ComponentName == rootComp {
			statusIcon = "🔴 故障根因"
		} else if c.Status == "blocked" {
			statusIcon = "🟡 反压超时"
		} else if c.Status == "warning" {
			statusIcon = "🟠 局部告警"
		}

		label := fmt.Sprintf("%d. %s<br/>[%s]<br/>%s", c.Step, c.StageName, c.ComponentName, statusIcon)
		sb.WriteString(fmt.Sprintf("    %s[\"%s\"]\n", nodeID, label))

		if i > 0 {
			prevNode := fmt.Sprintf("S%d", components[i-1].Step)
			if c.ComponentName == rootComp {
				sb.WriteString(fmt.Sprintf("    %s == 阻断/异常 ==> %s\n", prevNode, nodeID))
			} else {
				sb.WriteString(fmt.Sprintf("    %s --> %s\n", prevNode, nodeID))
			}
		}
	}

	return sb.String()
}

func extractSummaryLine(report string) string {
	lines := strings.Split(report, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "> 💡") || strings.HasPrefix(trimmed, "> **") {
			return trimmed
		}
	}
	if len(lines) > 0 {
		return lines[0]
	}
	return "业务流多组件联合推演已就绪"
}

func extractMermaidBlock(report string) string {
	startTag := "```mermaid"
	idx := strings.Index(report, startTag)
	if idx == -1 {
		return ""
	}
	sub := report[idx+len(startTag):]
	endIdx := strings.Index(sub, "```")
	if endIdx == -1 {
		return ""
	}
	return strings.TrimSpace(sub[:endIdx])
}
