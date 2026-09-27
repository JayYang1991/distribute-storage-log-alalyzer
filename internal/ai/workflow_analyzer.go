package ai

import (
	"context"
	"encoding/json"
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
	if llmClient == nil || provider == "mock" || provider == "" {
		heuristicRes, err := StreamMockHeuristicWorkflow(ctx, workflow, result.Components, cbs.OnChunk)
		if err != nil {
			return nil, err
		}
		result.GlobalReport = heuristicRes.GlobalReport
		result.GlobalSummary = heuristicRes.GlobalSummary
		result.RootCauseComponent = heuristicRes.RootCauseComponent
		result.BrokenStage = heuristicRes.BrokenStage
		result.MermaidTrace = heuristicRes.MermaidTrace
		result.SuggestedActions = heuristicRes.SuggestedActions
		result.Heuristic = true
		return result, nil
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

	err := llmClient.StreamChat(ctx, globalPrompt, AssemblyResult{Prompt: globalPrompt}, streamWrapper)
	if err != nil {
		// 外部大模型调用失败或超时，自动无感降级至内置纯 Go 启发式引擎
		result.Heuristic = true
		if cbs.OnChunk != nil {
			_ = cbs.OnChunk("\n\n> ⚠️ [系统提示] 外部模型推理超时或异常，已自动无感降级至内置业务流因果推演引擎：\n\n")
		}
		heuristicRes, hErr := StreamMockHeuristicWorkflow(ctx, workflow, result.Components, cbs.OnChunk)
		if hErr != nil {
			return nil, err
		}
		result.GlobalReport = heuristicRes.GlobalReport
		result.GlobalSummary = heuristicRes.GlobalSummary
		result.RootCauseComponent = heuristicRes.RootCauseComponent
		result.BrokenStage = heuristicRes.BrokenStage
		result.MermaidTrace = heuristicRes.MermaidTrace
		result.SuggestedActions = heuristicRes.SuggestedActions
		return result, nil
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
		sb.WriteString(fmt.Sprintf("- 适用组件类型: %s\n", workflow.StorageType))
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

// StreamMockHeuristicWorkflow 纯 Go 本地内置业务流启发式推演引擎 (零外部网络依赖)
func StreamMockHeuristicWorkflow(
	ctx context.Context,
	workflow model.AIWorkflowDefinition,
	components []model.ComponentSubDiagnosis,
	onChunk StreamCallback,
) (*model.WorkflowAIAnalysisResult, error) {
	var resp strings.Builder

	rootComp, brokenStage := inferRootCauseFromComponents(components)

	resp.WriteString(fmt.Sprintf("## 🌊 业务流多组件联合 AI 诊断报告: 【%s】\n\n", workflow.Name))
	resp.WriteString(fmt.Sprintf("> 💡 **联合推演摘要**：本次针对业务流沿途 **`%d`** 个组件日志进行了逐一独立消噪与分治推演，成功定位根因组件为 **`%s`**（断裂阶段: **`%s`**）。\n\n",
		len(components), rootComp, brokenStage))

	// 1. 各组件排查矩阵卡片
	resp.WriteString("### 1. 【各组件时序流转与消噪诊断矩阵】\n\n")
	resp.WriteString("| 阶段 | 业务节点 | 对应日志 | 消噪前告警 | 白名单免疫 | 最终状态 | 局部诊断 |\n")
	resp.WriteString("| :---: | :---: | :---: | :---: | :---: | :---: | :--- |\n")
	for _, c := range components {
		statusBadge := "🟢 正常"
		if c.Status == "root_cause" {
			statusBadge = "🔴 原始根因"
		} else if c.Status == "blocked" {
			statusBadge = "🟡 反压受害"
		} else if c.Status == "warning" {
			statusBadge = "🟠 预警"
		} else if c.Status == "skipped" {
			statusBadge = "⚪ 未配置"
		}
		resp.WriteString(fmt.Sprintf("| #%d | **%s** | `%s` | %d | %d (%.0f%%) | %s | %s |\n",
			c.Step, c.ComponentName, filepath.Base(c.FilePath), c.ScanStats.MatchedLevelLines, c.ScanStats.SuppressedNoises, c.ScanStats.NoiseSuppressionRate, statusBadge, c.Summary))
	}
	resp.WriteString("\n")

	// 2. 跨组件因果传导 Mermaid 图
	resp.WriteString("### 2. 【跨组件时序因果传导链】\n\n")
	mermaid := generateWorkflowMermaid(workflow, components, rootComp)
	resp.WriteString("```mermaid\n")
	resp.WriteString(mermaid)
	resp.WriteString("\n```\n\n")

	// 3. 根因剖析与自愈处置
	resp.WriteString("### 3. 【全链路根因综合定责与自愈策略】\n\n")
	if rootComp == "无明显故障" {
		resp.WriteString("- 全链路各个组件日志均运行健康或告警已被白名单正常免疫，未发现影响业务流连续性的阻塞故障。\n\n")
	} else {
		resp.WriteString(fmt.Sprintf("- **故障根因发源地**: 本次业务流中断的核心发源于 **`%s`** 组件（阶段: `%s`）。\n", rootComp, brokenStage))
		resp.WriteString("- **因果传导链条**: 上游组件出现的超时或阻塞属于次生级联反压（伴生受害），无需对上游盲目扩容，应重点优先恢复下游根因组件。\n\n")
	}

	resp.WriteString("### 4. 【推荐运维处置清单 (JSON)】\n\n")
	resp.WriteString("```json\n")
	actions := []model.SuggestedAction{
		{
			Title:       fmt.Sprintf("深度排查根因组件 [%s] 状态与资源", rootComp),
			Command:     fmt.Sprintf("systemctl status %s || ps aux | grep -i %s", strings.ToLower(rootComp), strings.ToLower(rootComp)),
			RiskLevel:   "low",
			Description: "确认根因服务进程存活与资源占用状态",
			DryRun:      true,
		},
		{
			Title:       "检查节点磁盘 I/O 阻塞与挂死",
			Command:     "dmesg -T | grep -E 'hung_task|blocked|I/O error' | tail -n 20",
			RiskLevel:   "low",
			Description: "排查内核级 I/O 阻塞特征",
			DryRun:      true,
		},
	}
	actionsJSON, _ := json.MarshalIndent(map[string]interface{}{
		"confidence":        0.95,
		"suggested_actions": actions,
	}, "", "  ")
	resp.WriteString(string(actionsJSON))
	resp.WriteString("\n```\n")

	fullContent := resp.String()
	if onChunk != nil {
		_ = onChunk(fullContent)
	}

	return &model.WorkflowAIAnalysisResult{
		WorkflowID:         workflow.ID,
		WorkflowName:       workflow.Name,
		RootCauseComponent: rootComp,
		BrokenStage:        brokenStage,
		GlobalSummary:      fmt.Sprintf("业务流联合诊断完成，根因定责于 [%s] 组件 (阶段: %s)", rootComp, brokenStage),
		GlobalReport:       fullContent,
		MermaidTrace:       mermaid,
		SuggestedActions:   actions,
		Heuristic:          true,
		Model:              "builtin-workflow-heuristic:v1",
		Provider:           "mock",
	}, nil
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
