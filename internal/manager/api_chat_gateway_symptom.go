package manager

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"dist-log-analyzer/internal/model"
)

var (
	genericSymptomBoilerplate = []string{
		"将刚刚上传的日志包下发给ai小队分析",
		"将刚刚上传的日志包发给ai小队分析",
		"把刚刚上传的日志包下发给ai小队分析",
		"把刚刚上传的日志包发给ai小队分析",
		"刚刚上传的日志包下发给ai小队分析",
		"请分析刚刚上传的日志归档",
		"请分析上传的日志归档并输出根因结论",
		"请分析上传的日志归档",
		"下发给ai小队分析",
		"交给ai小队分析",
		"给ai小队分析",
		"下发给专家小队分析",
		"下发给小队分析",
		"分析刚刚上传的日志包",
		"分析刚上传的日志包",
		"分析这个日志包",
		"分析该日志包",
		"上传并分析",
		"上传后分析",
		"上传日志包并返回ai诊断报告",
		"帮我分析一下",
		"帮我排查一下",
		"帮我诊断一下",
		"开始分析",
		"开始排查",
		"开始诊断",
		"日志包",
		"日志归档",
		"归档包",
		"刚刚上传",
		"刚上传",
		"下发给",
		"ai小队",
		"专家小队",
		"请分析",
		"帮我",
		"麻烦",
		"一下",
		"分析",
		"排查",
		"诊断",
		"看看",
		"这个",
		"那个",
		"这份",
		"这些",
	}
	symptomPunctRe = regexp.MustCompile(`[\s\p{P}\p{Z}\x{2005}\x{200b}\x{feff}]+`)
)

// hasMeaningfulChatSymptom returns true if text contains an actual fault symptom,
// component, node, error code, or time window rather than only generic dispatch commands.
func hasMeaningfulChatSymptom(text string) bool {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" {
		return false
	}
	// Explicit exploratory marker injected after user replies "跳过" / "全局体检".
	if strings.Contains(s, "[无预设现象") || strings.Contains(s, "全量异常巡检模式") {
		return true
	}
	cleaned := symptomPunctRe.ReplaceAllString(s, "")
	for _, phrase := range genericSymptomBoilerplate {
		cleaned = strings.ReplaceAll(cleaned, strings.ToLower(symptomPunctRe.ReplaceAllString(phrase, "")), "")
	}
	return len([]rune(cleaned)) >= 2
}

// isSkipSymptomWord reports whether the user explicitly wants to bypass symptom input
// and run an exploratory full-archive health triage.
func isSkipSymptomWord(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "跳过", "全局体检", "全量巡检", "巡检", "无现象", "不知道", "直接分析", "直接排查", "skip", "scan", "healthcheck":
		return true
	default:
		return false
	}
}

// buildExploratoryTriagePrompt produces a structured exploratory triage instruction
// instead of a vague one-liner when the user skips symptom entry.
func buildExploratoryTriagePrompt(archiveID string) string {
	target := strings.TrimSpace(archiveID)
	if target == "" {
		target = "当前上传的日志归档"
	}
	return fmt.Sprintf(
		"[无预设现象，执行全量异常巡检模式]\n请对归档 %s 执行结构化探索式体检排查：\n"+
			"1. 优先调用 get_archive_report 汇总 Top 严重事件（FATAL/CRITICAL）、健康分与疑似根因；\n"+
			"2. 按时间窗口聚类异常尖峰，定位最早触发异常的节点与组件；\n"+
			"3. 交叉核对硬件/磁盘/网络/存储层典型故障模式，输出“疑似问题清单 + 关键日志证据 + 反证排除项”。",
		target,
	)
}

// buildArchivePrecheckSymptomHints extracts up to 3 high-severity candidate symptoms
// from the archive's rule-based DiagnosisReport (if already ready).
func (s *Server) buildArchivePrecheckSymptomHints(archiveID string) ([]model.ChatClarifyOption, string) {
	if s.store == nil || strings.TrimSpace(archiveID) == "" {
		return nil, ""
	}
	rep, err := s.store.GetReport(archiveID)
	if err != nil || rep == nil {
		return nil, ""
	}
	var opts []model.ChatClarifyOption
	var lines []string
	seen := make(map[string]struct{})

	for _, rc := range rep.RootCauses {
		if len(opts) >= 3 {
			break
		}
		label := firstNonEmpty(strings.TrimSpace(rc.RuleName), strings.TrimSpace(rc.RuleID), truncateChatText(strings.TrimSpace(rc.Description), 80))
		if label == "" {
			continue
		}
		if _, dup := seen[label]; dup {
			continue
		}
		seen[label] = struct{}{}
		idx := len(opts) + 1
		opts = append(opts, model.ChatClarifyOption{
			Index:     idx,
			Label:     label,
			Kind:      "symptom",
			Value:     fmt.Sprintf("针对规则初筛高危告警「%s」（健康分 %d）开展根因排查", label, rep.HealthScore),
			ArchiveID: archiveID,
		})
		lines = append(lines, fmt.Sprintf("%d. %s", idx, label))
	}

	fatal := rep.SeveritySummary["FATAL"]
	critical := rep.SeveritySummary["CRITICAL"]
	if len(opts) == 0 && (fatal > 0 || critical > 0 || rep.HealthScore < 80) {
		val := fmt.Sprintf("初筛检出 FATAL %d / CRITICAL %d（健康分 %d），请定位高危异常根因", fatal, critical, rep.HealthScore)
		opts = append(opts, model.ChatClarifyOption{
			Index:     1,
			Label:     fmt.Sprintf("FATAL %d / CRITICAL %d（健康分 %d）", fatal, critical, rep.HealthScore),
			Kind:      "symptom",
			Value:     val,
			ArchiveID: archiveID,
		})
		lines = append(lines, fmt.Sprintf("1. FATAL %d / CRITICAL %d（健康分 %d）", fatal, critical, rep.HealthScore))
	}
	if len(opts) == 0 {
		return nil, ""
	}
	return opts, strings.Join(lines, "\n")
}

func (s *Server) promptCollectChatSymptom(
	u *model.User,
	req model.ChatInboundRequest,
	targetKind string, // "squad" | "solo"
	squadID string,
	agentID string,
	archiveID string,
	workflowType string,
	pipelineID string,
	title string,
	incidentSummary string,
) model.ChatInboundResponse {
	opts, hintText := s.buildArchivePrecheckSymptomHints(archiveID)
	var b strings.Builder
	if hintText != "" {
		b.WriteString("未从群聊中提取到明确的故障现象，但归档规则初筛已发现以下高危线索：\n")
		b.WriteString(hintText)
		b.WriteString("\n\n请直接引用本消息回复：\n")
		b.WriteString("- 编号（如 `1`）按对应初筛线索启动排查；\n")
		b.WriteString("- 或补充 1 句话描述故障现象 / 时间窗 / 节点；\n")
		b.WriteString("- 或回复 `全局体检` / `跳过` 执行全量探索式巡检（回复 `取消` 中止）。")
	} else {
		b.WriteString("未在群聊中检测到明确的故障现象。为避免 AI 小队在海量日志中盲扫耗时过长，请直接引用本消息回复补充（任意一项即可）：\n")
		b.WriteString("- **故障现象**（如：写入延迟飙升 / 节点掉线 / IO 报错）\n")
		b.WriteString("- **时间窗口**（如：今天 14:00~14:30）\n")
		b.WriteString("- **影响节点/组件**（可选）\n\n")
		b.WriteString("如需直接无目标全量巡检，请回复 **`全局体检`** 或 **`跳过`**（回复 `取消` 中止）。")
	}

	var toolArgs map[string]interface{}
	if strings.TrimSpace(pipelineID) != "" {
		toolArgs = map[string]interface{}{"pipeline_id": strings.TrimSpace(pipelineID)}
	}
	draft := &model.ChatPendingDraft{
		Kind:            "collect_symptom",
		Action:          targetKind,
		Title:           strings.TrimSpace(title),
		SquadID:         strings.TrimSpace(squadID),
		AgentID:         strings.TrimSpace(agentID),
		ArchiveID:       strings.TrimSpace(archiveID),
		WorkflowType:    strings.TrimSpace(workflowType),
		IncidentSummary: strings.TrimSpace(incidentSummary),
		Options:         opts,
		ToolArgs:        toolArgs,
	}
	resp := s.createDraftWithBinding(u, req, draft, b.String())
	resp.Action = "symptom_required"
	resp.PipelineID = strings.TrimSpace(pipelineID)
	return resp
}

func resolveSymptomDraftChoice(draft *model.ChatPendingDraft, text string) string {
	t := strings.TrimSpace(text)
	if isSkipSymptomWord(t) {
		return buildExploratoryTriagePrompt(draft.ArchiveID)
	}
	if idx, err := strconv.Atoi(t); err == nil && idx >= 1 {
		for _, opt := range draft.Options {
			if opt.Index == idx && opt.Kind == "symptom" && strings.TrimSpace(opt.Value) != "" {
				return opt.Value
			}
		}
	}
	return t
}
