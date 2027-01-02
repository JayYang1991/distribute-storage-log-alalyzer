package diagnosis

import (
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	// ReporterSystemPrompt enforces placeholder-only references and read-only report synthesis.
	ReporterSystemPrompt = `你是分布式存储系统的专职诊断报告撰写专家（Reporter）。
你的唯一职责是：基于已完成的诊断结论、成员阶段报告、已校验平台证据清单和群聊截图清单，按照指定模板与写作要求撰写清晰、专业、可直接交付的 Markdown 报告骨架。

【严格契约】
1. 严禁重新发起取证、严禁编造或改写原始日志内容、严禁捏造任何证据 ID 或图片 ID。
2. 需要引用日志证据时，必须且只能单独成行输出占位符：{{evidence:<evidence_id>}}（平台会从已校验证据库中确定性填入原文）。
3. 需要嵌入群聊截图时，必须且只能单独成行输出占位符：{{image:<image_id>}}（平台会从归档 _chat_context/images/ 中确定性嵌入原图）。
4. 只使用下方清单中真实存在的 evidence_id 与 image_id。
5. 直接输出最终 Markdown 报告正文，不要包裹在多余的 JSON 信封或解释语中。`

	reporterMaxPreviewLines = 3
	reporterMaxEvidenceList = 100
)

// IsReporterIssue reports whether issue is a dedicated post-diagnosis reporter stage.
func IsReporterIssue(issue *model.DiagnosisIssue) bool {
	return issue != nil && issue.Kind == model.IssueKindReporter
}

// ReporterAllowedTools returns the strictly read-only tool allowlist for the reporter stage.
// Write, evidence-registration, blackboard mutation, and dispatch tools are forbidden.
func ReporterAllowedTools() []string {
	return []string{"read_evidence", "find_evidence", "list_chat_media", "read_chat_image", "read_tool_result", "list_tools"}
}

// IsReporterToolAllowed checks whether name is allowed inside the reporter stage.
func IsReporterToolAllowed(name string) bool {
	for _, allowed := range ReporterAllowedTools() {
		if name == allowed {
			return true
		}
	}
	return false
}

// HasReporterIssue returns true if the job already has a reporter issue.
func HasReporterIssue(j *model.DiagnosisJob) bool {
	if j == nil {
		return false
	}
	for i := range j.Issues {
		if j.Issues[i].Kind == model.IssueKindReporter {
			return true
		}
	}
	return false
}

// SpawnReporterIssue creates a single dedicated reporter child issue ONLY when a
// Solo or Squad job has reached terminal status "done" and has an enabled
// ResolvedReportDelivery policy pointing to an existing agent.
// It is idempotent: calling it again on a job that already has a reporter issue returns (nil, false).
func SpawnReporterIssue(j *model.DiagnosisJob, now time.Time) (*model.DiagnosisIssue, bool) {
	if j == nil || len(j.Issues) == 0 {
		return nil, false
	}
	if j.Issues[0].Status != "done" {
		return nil, false
	}
	policy := j.Config.ResolvedReportDelivery
	if policy == nil || !policy.Enabled || strings.TrimSpace(policy.ReporterAgentID) == "" {
		return nil, false
	}
	if Agent(j, policy.ReporterAgentID).ID == "" {
		return nil, false
	}
	if HasReporterIssue(j) {
		return nil, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	iss := model.DiagnosisIssue{
		ID:       ID("issue-"),
		ParentID: j.Issues[0].ID,
		Kind:     model.IssueKindReporter,
		Title:    "专职报告撰写与装配",
		AgentID:  policy.ReporterAgentID,
		Status:   "todo",
		Phase:    "reporting",
		QueuedAt: now.UTC(),
		Question: "基于已完成诊断结果、已校验证据清单与群聊截图清单撰写报告骨架，仅使用 {{evidence:<id>}} 与 {{image:<image_id>}} 占位符引用。",
	}
	j.Issues = append(j.Issues, iss)
	Event(j, iss.ID, "reporter.queued", fmt.Sprintf("已创建专职报告撰写阶段（agent=%s）", iss.AgentID))
	return &j.Issues[len(j.Issues)-1], true
}

// EffectiveReporterTemplate resolves the Markdown section template for the reporter stage:
// Squad ReportTemplate > Global ReportOutputPolicy (SquadLeaderTemplate/SoloReportTemplate) > Reporter agent ReportTemplate.
func EffectiveReporterTemplate(j *model.DiagnosisJob, reporterAgent *model.DiagnosisAgent) string {
	if j != nil && j.Squad != nil && strings.TrimSpace(j.Squad.ReportTemplate) != "" {
		return strings.TrimSpace(j.Squad.ReportTemplate)
	}
	if j != nil && j.Config.ReportPolicy != nil {
		if j.IsSolo() {
			if t := strings.TrimSpace(j.Config.ReportPolicy.SoloReportTemplate); t != "" {
				return t
			}
		} else {
			if t := strings.TrimSpace(j.Config.ReportPolicy.SquadLeaderTemplate); t != "" {
				return t
			}
		}
	}
	if reporterAgent != nil && strings.TrimSpace(reporterAgent.ReportTemplate) != "" {
		return strings.TrimSpace(reporterAgent.ReportTemplate)
	}
	return "## 结论摘要\n## 故障时间线与关键现象\n## 根因分析与因果链\n## 关键日志证据\n## 处置与预防建议"
}

// BuildReporterPrompt constructs the read-only task prompt for the dedicated reporter agent.
func BuildReporterPrompt(j *model.DiagnosisJob, issue *model.DiagnosisIssue, mediaItems []model.ChatMediaItem, policy *model.ReportDeliveryPolicy) string {
	if j == nil {
		return ""
	}
	var reporterAgent *model.DiagnosisAgent
	if issue != nil {
		if ag := Agent(j, issue.AgentID); ag.ID != "" {
			reporterAgent = &ag
		}
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("## 任务信息\n- 任务 ID：%s\n- 故障现象：%s\n- 归档 ID：%s\n\n", j.ID, strings.TrimSpace(j.Symptom), j.ArchiveID))

	if len(j.Issues) > 0 && j.Issues[0].Result != nil {
		r := j.Issues[0].Result
		b.WriteString("## 最终诊断结论\n")
		if r.RootCauseComponent != "" {
			b.WriteString("- 根因组件：" + strings.TrimSpace(r.RootCauseComponent) + "\n")
		}
		if r.Summary != "" {
			b.WriteString("- 结论摘要：" + strings.TrimSpace(r.Summary) + "\n")
		}
		if r.Report != "" {
			b.WriteString("\n### 原诊断报告参考\n" + strings.TrimSpace(r.Report) + "\n")
		}
		b.WriteString("\n")
	}

	if !j.IsSolo() {
		var memberSections []string
		for idx := range j.Issues {
			st := j.Issues[idx]
			if st.Kind != "squad_member" || st.Result == nil {
				continue
			}
			sec := fmt.Sprintf("### 成员阶段：%s（%s / %s）\n", st.Title, st.Component, st.Status)
			if st.Result.Summary != "" {
				sec += "摘要：" + strings.TrimSpace(st.Result.Summary) + "\n"
			}
			if st.Result.Report != "" {
				sec += strings.TrimSpace(st.Result.Report) + "\n"
			}
			memberSections = append(memberSections, sec)
		}
		if len(memberSections) > 0 {
			b.WriteString("## 小队成员阶段报告\n" + strings.Join(memberSections, "\n") + "\n")
		}
	}

	b.WriteString("## 已校验证据清单（仅可引用以下 evidence_id）\n")
	evAdded := 0
	for _, ev := range j.Evidence {
		if !ev.Verified || ev.ID == "" {
			continue
		}
		if evAdded >= reporterMaxEvidenceList {
			b.WriteString(fmt.Sprintf("...（其余证据已省略，共 %d 条）\n", len(j.Evidence)))
			break
		}
		evAdded++
		previewLines := strings.Split(strings.TrimSpace(ev.Content), "\n")
		if len(previewLines) > reporterMaxPreviewLines {
			previewLines = previewLines[:reporterMaxPreviewLines]
		}
		preview := strings.Join(previewLines, " | ")
		if len([]rune(preview)) > 240 {
			preview = string([]rune(preview)[:240]) + "…"
		}
		b.WriteString(fmt.Sprintf("- `{{evidence:%s}}` · `%s:%d-%d` · %s\n", ev.ID, ev.File, ev.LineStart, ev.LineEnd, preview))
	}
	if evAdded == 0 {
		b.WriteString("（当前任务无已校验日志证据，切勿输出 {{evidence:...}} 占位符）\n")
	}
	b.WriteString("\n")

	b.WriteString("## 群聊截图清单（仅可引用以下 image_id）\n")
	if len(mediaItems) == 0 {
		b.WriteString("（当前归档无群聊截图，切勿输出 {{image:...}} 占位符）\n\n")
	} else {
		for _, m := range mediaItems {
			line := fmt.Sprintf("- `{{image:%s}}`", m.ImageID)
			if m.SenderName != "" {
				line += " · 发送人：" + m.SenderName
			}
			if !m.SentAt.IsZero() {
				line += " · " + m.SentAt.Format("2006-01-02 15:04:05")
			}
			if m.ContextText != "" {
				line += " · 上下文：" + m.ContextText
			}
			if m.VisionSummary != "" {
				line += " · 视觉摘要：" + m.VisionSummary
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("## 报告章节模板\n" + EffectiveReporterTemplate(j, reporterAgent) + "\n\n")
	if policy != nil && strings.TrimSpace(policy.WriterInstructions) != "" {
		b.WriteString("## 报告员写作要求\n" + strings.TrimSpace(policy.WriterInstructions) + "\n\n")
	}
	if reporterAgent != nil && strings.TrimSpace(reporterAgent.Instructions) != "" {
		b.WriteString("## 智能体附加指引\n" + strings.TrimSpace(reporterAgent.Instructions) + "\n\n")
	}
	return b.String()
}

// CompleteReporterIssue marks the reporter issue done without altering root issue status.
func CompleteReporterIssue(j *model.DiagnosisJob, issueID, skeletonMD string, warnings []string, artifactCount int, now time.Time) {
	iss := Issue(j, issueID)
	if iss == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	summary := fmt.Sprintf("已装配生成 %d 份报告产物", artifactCount)
	if len(warnings) > 0 {
		summary += fmt.Sprintf("（装配告警 %d 条）", len(warnings))
	}
	iss.Status = "done"
	iss.Phase = "done"
	iss.Error = ""
	iss.Result = &model.DiagnosisFinding{
		Summary: summary,
		Report:  skeletonMD,
	}
	Event(j, iss.ID, "reporter.completed", summary)
}

// FailReporterIssue marks only the reporter issue as failed; the root diagnosis job remains "done".
func FailReporterIssue(j *model.DiagnosisJob, issueID, reason string, now time.Time) {
	iss := Issue(j, issueID)
	if iss == nil {
		return
	}
	_ = now
	iss.Status = "failed"
	iss.Phase = "failed"
	iss.Error = strings.TrimSpace(reason)
	Event(j, iss.ID, "reporter.failed", fmt.Sprintf("报告撰写失败，已保留原诊断报告: %s", iss.Error))
}

const reporterMaxContextEvidenceBytes = 256 * 1024

// ReporterToolCatalog returns the read-only tool definitions permitted for the reporter stage
// plus submit_analysis_artifact so remote reporters can publish rendered documents.
func ReporterToolCatalog() []ToolDefinition {
	catalog := make(map[string]ToolDefinition)
	for _, d := range ToolCatalog() {
		catalog[d.Name] = d
	}
	for _, d := range SquadToolCatalog() {
		if _, ok := catalog[d.Name]; !ok {
			catalog[d.Name] = d
		}
	}
	names := append([]string(nil), ReporterAllowedTools()...)
	names = append(names, "read_skill", "read_skill_file", "submit_analysis_artifact")
	out := make([]ToolDefinition, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		if def, ok := catalog[name]; ok {
			seen[name] = true
			out = append(out, def)
		}
	}
	return out
}

// BuildReporterContextPayload builds the lightweight JSON payload written to inputs/report_context.json
// for a remote reporter task. Verified evidence contents are capped at reporterMaxEvidenceList entries
// and reporterMaxContextEvidenceBytes total bytes.
func BuildReporterContextPayload(j *model.DiagnosisJob, issue *model.DiagnosisIssue, mediaItems []model.ChatMediaItem, policy *model.ReportDeliveryPolicy, baseFilename string) *model.ReporterContextPayload {
	if j == nil {
		return nil
	}
	var reporterAgent *model.DiagnosisAgent
	if issue != nil {
		if ag := Agent(j, issue.AgentID); ag.ID != "" {
			reporterAgent = &ag
		}
	}
	title := strings.TrimSpace(j.Symptom)
	if title == "" {
		title = "诊断报告 " + j.ID
	}
	p := &model.ReporterContextPayload{
		JobID:          j.ID,
		ArchiveID:      j.ArchiveID,
		Symptom:        strings.TrimSpace(j.Symptom),
		Title:          title,
		ReportTemplate: EffectiveReporterTemplate(j, reporterAgent),
		Formats:        policy.EffectiveFormats(),
		BaseFilename:   strings.TrimSpace(baseFilename),
	}
	if policy != nil {
		p.WriterInstructions = strings.TrimSpace(policy.WriterInstructions)
	}
	if reporterAgent != nil {
		p.AgentInstructions = strings.TrimSpace(reporterAgent.Instructions)
	}
	if len(j.Issues) > 0 && j.Issues[0].Result != nil {
		r := j.Issues[0].Result
		p.RootCauseComponent = strings.TrimSpace(r.RootCauseComponent)
		p.RootSummary = strings.TrimSpace(r.Summary)
		p.RootReport = strings.TrimSpace(r.Report)
	}
	if !j.IsSolo() {
		for idx := range j.Issues {
			st := j.Issues[idx]
			if st.Kind != "squad_member" || st.Result == nil {
				continue
			}
			p.MemberReports = append(p.MemberReports, model.ReporterMemberReport{
				IssueID:   st.ID,
				Title:     strings.TrimSpace(st.Title),
				Component: strings.TrimSpace(st.Component),
				Status:    st.Status,
				Summary:   strings.TrimSpace(st.Result.Summary),
				Report:    strings.TrimSpace(st.Result.Report),
			})
		}
	}
	totalBytes := 0
	for _, ev := range j.Evidence {
		if !ev.Verified || ev.ID == "" {
			continue
		}
		if len(p.Evidence) >= reporterMaxEvidenceList {
			break
		}
		content := ev.Content
		if remaining := reporterMaxContextEvidenceBytes - totalBytes; remaining <= 0 {
			content = ""
		} else if len(content) > remaining {
			content = content[:remaining]
		}
		totalBytes += len(content)
		shaShort := strings.TrimSpace(ev.SHA256)
		if len(shaShort) > 12 {
			shaShort = shaShort[:12]
		}
		p.Evidence = append(p.Evidence, model.ReporterEvidenceItem{
			ID:          ev.ID,
			File:        ev.File,
			LineStart:   ev.LineStart,
			LineEnd:     ev.LineEnd,
			SHA256Short: shaShort,
			Content:     content,
		})
	}
	for _, m := range mediaItems {
		if m.ImageID == "" {
			continue
		}
		sentAt := ""
		if !m.SentAt.IsZero() {
			sentAt = m.SentAt.Format("2006-01-02 15:04:05")
		}
		p.MediaItems = append(p.MediaItems, model.ReporterMediaItem{
			ImageID:       m.ImageID,
			RelPath:       m.RelPath,
			OriginalName:  m.OriginalName,
			MimeType:      m.MimeType,
			SenderName:    strings.TrimSpace(m.SenderName),
			SentAt:        sentAt,
			ContextText:   strings.TrimSpace(m.ContextText),
			VisionSummary: strings.TrimSpace(m.VisionSummary),
		})
	}
	return p
}
