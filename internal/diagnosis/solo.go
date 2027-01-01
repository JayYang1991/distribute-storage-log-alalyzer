package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/model"
)

const soloExecutorInstructions = `当前任务为【独立专家任务】，由用户直接下发给你独立完成并交付最终结果。

【执行与交付要求】：
1. 专注完成 task.issue.title 与 task.issue.question 中描述的目标，给出准确、完整、可直接使用的结论或方案。
2. 事实与假设区分：未实际执行的命令或环境检查须明确标注为“建议步骤”，不得编造执行结果。
3. 交付格式自由：你可以直接输出清晰的 Markdown / 纯文本作为最终报告；若需返回结构化结果，也可使用 JSON 信封 {"result":{"summary":"结论摘要","report":"完整报告"}}。无论采用哪种格式，请在报告开头提供 ` + "`## 结论摘要`" + `（或在 JSON summary 中填写）约 150~400 字的简洁总结，包含：结论判定、最可能根因、2~3 条核心证据与优先建议动作，禁止只重复标题或“已完成分析”。
4. 仅当遇到必须人工介入的不可恢复阻塞时，说明阻塞原因并等待人工补充。`

// NewSoloJob creates a standalone single-expert AI task without requiring a squad or log archive.
func NewSoloJob(owner, title, description, agentID, archiveID string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)
	if title == "" || len(title) > 200 || len(description) > 32000 {
		return nil, errors.New("任务标题必填（最多 200 字节），说明最多 32000 字节")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return nil, errors.New("请选择执行该任务的专家智能体")
	}
	var targetAgent *model.DiagnosisAgent
	for idx := range cfg.Agents {
		if cfg.Agents[idx].ID == agentID {
			copyAg := cfg.Agents[idx]
			targetAgent = &copyAg
			break
		}
	}
	if targetAgent == nil {
		return nil, fmt.Errorf("未找到指定的专家智能体: %s", agentID)
	}

	archiveID = strings.TrimSpace(archiveID)
	if description == "" {
		description = title
	}

	snapshot := cfg
	snapshot.Squads = nil
	snapshot.Bindings = nil
	for _, b := range cfg.Bindings {
		if b.AgentID == agentID {
			b.FallbackAgentID = ""
			snapshot.Bindings = append(snapshot.Bindings, b)
		}
	}
	snapshot.GeneralAgentID = ""
	snapshot.SREAgentID = ""
	snapshot.ResolvedReportDelivery = ResolveReportDelivery(&cfg, nil, true)

	var comp string
	for _, b := range snapshot.Bindings {
		if b.Component != "" {
			if comp == "" {
				comp = b.Component
			} else if !strings.Contains(comp, b.Component) {
				comp += ", " + b.Component
			}
		}
	}

	now := time.Now().UTC()
	j := &model.DiagnosisJob{
		ID:              ID("task-"),
		Kind:            "solo",
		ExecutionMode:   "direct",
		DirectAgentID:   agentID,
		DirectComponent: comp,
		ArchiveID:       archiveID,
		Acceptance:      nil,
		Owner:           owner,
		Symptom:         title,
		TaskDescription: description,
		Squad:           nil,
		Config:          snapshot,
		CreatedAt:       now,
	}
	root := model.DiagnosisIssue{
		ID:        ID("issue-"),
		Kind:      "root",
		Title:     title,
		Question:  description,
		AgentID:   agentID,
		Status:    "in_progress",
		Phase:     "solo_execution",
		StartedAt: now,
	}
	expert := model.DiagnosisIssue{
		ID:             ID("issue-"),
		ParentID:       root.ID,
		Kind:           "solo_expert",
		AgentID:        agentID,
		Component:      comp,
		Title:          title,
		Question:       description,
		Status:         "todo",
		Phase:          "queued",
		QueuedAt:       now,
		SoloTurn:       1,
		SoloSessionGen: 0,
	}
	j.Issues = []model.DiagnosisIssue{root, expert}
	j.SoloTurns = []model.SoloTurn{
		{
			Turn:       1,
			SessionGen: 0,
			IssueID:    expert.ID,
			Author:     owner,
			Prompt:     description,
			Status:     "queued",
			CreatedAt:  now,
		},
	}
	PrepareJobSkillSnapshot(j)
	Event(j, root.ID, "solo.created", fmt.Sprintf("独立专家任务已下发给 %s，执行完成后将直接交付", targetAgent.Name))
	return j, nil
}

func soloTurnStatusFromIssue(status string) string {
	switch status {
	case "todo":
		return "queued"
	case "in_progress":
		return "running"
	case "done":
		return "done"
	case "cancelled":
		return "cancelled"
	case "failed", "blocked":
		return "failed"
	default:
		return status
	}
}

func ensureSoloTurns(j *model.DiagnosisJob) {
	if j == nil || !j.IsSolo() || len(j.SoloTurns) > 0 {
		return
	}
	turnNum := 0
	for idx := range j.Issues {
		iss := &j.Issues[idx]
		if iss.Kind == "root" {
			continue
		}
		turnNum++
		if iss.SoloTurn == 0 {
			iss.SoloTurn = turnNum
		}
		var lastRun *model.DiagnosisRun
		for rIdx := len(j.Runs) - 1; rIdx >= 0; rIdx-- {
			if j.Runs[rIdx].IssueID == iss.ID {
				lastRun = &j.Runs[rIdx]
				break
			}
		}
		t := model.SoloTurn{
			Turn:       iss.SoloTurn,
			SessionGen: iss.SoloSessionGen,
			IssueID:    iss.ID,
			Author:     j.Owner,
			Prompt:     iss.Question,
			Status:     soloTurnStatusFromIssue(iss.Status),
			Error:      iss.Error,
			CreatedAt:  iss.QueuedAt,
		}
		if t.CreatedAt.IsZero() {
			t.CreatedAt = iss.StartedAt
		}
		if t.CreatedAt.IsZero() {
			t.CreatedAt = j.CreatedAt
		}
		if lastRun != nil {
			t.RunID = lastRun.ID
			t.CompletedAt = lastRun.CompletedAt
		}
		if iss.Result != nil {
			t.Summary = iss.Result.Summary
			t.Report = iss.Result.Report
		}
		j.SoloTurns = append(j.SoloTurns, t)
	}
}

func findSoloTurnByIssue(j *model.DiagnosisJob, issueID string) *model.SoloTurn {
	if j == nil || issueID == "" {
		return nil
	}
	for idx := range j.SoloTurns {
		if j.SoloTurns[idx].IssueID == issueID {
			return &j.SoloTurns[idx]
		}
	}
	return nil
}

func syncSoloTurnRunStart(j *model.DiagnosisJob, issueID, runID string) {
	if j == nil || !j.IsSolo() {
		return
	}
	ensureSoloTurns(j)
	if turn := findSoloTurnByIssue(j, issueID); turn != nil {
		turn.Status = "running"
		if runID != "" {
			turn.RunID = runID
		}
		turn.Error = ""
	}
}

func syncSoloTurnFail(j *model.DiagnosisJob, issueID, errMsg string, isBlocked bool, now time.Time) {
	if j == nil || !j.IsSolo() {
		return
	}
	ensureSoloTurns(j)
	if turn := findSoloTurnByIssue(j, issueID); turn != nil {
		if isBlocked {
			turn.Status = "failed"
			turn.Error = errMsg
			turn.CompletedAt = now
		} else {
			turn.Status = "queued"
			turn.Error = errMsg
		}
	}
	if isBlocked && len(j.Issues) > 0 {
		j.Issues[0].Status = "blocked"
		j.Issues[0].Phase = "execution_failed"
		j.Issues[0].Error = errMsg
		j.UpdatedAt = now
	}
}

func syncSoloTurnCancel(j *model.DiagnosisJob, now time.Time) {
	if j == nil || !j.IsSolo() {
		return
	}
	ensureSoloTurns(j)
	for idx := range j.SoloTurns {
		st := j.SoloTurns[idx].Status
		if st == "queued" || st == "running" {
			j.SoloTurns[idx].Status = "cancelled"
			j.SoloTurns[idx].CompletedAt = now
		}
	}
}

// ReconcileSoloState repairs solo turn statuses and errors against issue/root states
// so interrupted, timed-out, or legacy corrupted jobs never stay stuck in queued/running.
func ReconcileSoloState(j *model.DiagnosisJob) bool {
	if j == nil || !j.IsSolo() {
		return false
	}
	beforeTurns := len(j.SoloTurns)
	ensureSoloTurns(j)
	changed := len(j.SoloTurns) != beforeTurns

	var root *model.DiagnosisIssue
	if len(j.Issues) > 0 {
		root = &j.Issues[0]
	}

	findLastRun := func(issueID string) *model.DiagnosisRun {
		for rIdx := len(j.Runs) - 1; rIdx >= 0; rIdx-- {
			if j.Runs[rIdx].IssueID == issueID {
				return &j.Runs[rIdx]
			}
		}
		return nil
	}

	for idx := range j.SoloTurns {
		turn := &j.SoloTurns[idx]
		iss := Issue(j, turn.IssueID)
		lastRun := findLastRun(turn.IssueID)

		if iss != nil && iss.Result != nil {
			if strings.TrimSpace(turn.Summary) == "" && strings.TrimSpace(iss.Result.Summary) != "" {
				turn.Summary = iss.Result.Summary
				changed = true
			}
			if strings.TrimSpace(turn.Report) == "" && strings.TrimSpace(iss.Result.Report) != "" {
				turn.Report = iss.Result.Report
				changed = true
			}
		}
		if lastRun != nil {
			if turn.RunID == "" && lastRun.ID != "" {
				turn.RunID = lastRun.ID
				changed = true
			}
			if turn.CompletedAt.IsZero() && !lastRun.CompletedAt.IsZero() {
				turn.CompletedAt = lastRun.CompletedAt
				changed = true
			}
		}

		if turn.Status == "queued" || turn.Status == "running" {
			if iss != nil && (iss.Status == "done" || iss.Status == "failed" || iss.Status == "blocked" || iss.Status == "cancelled") {
				nextStatus := soloTurnStatusFromIssue(iss.Status)
				if turn.Status != nextStatus {
					turn.Status = nextStatus
					changed = true
				}
				if (nextStatus == "failed" || nextStatus == "cancelled") && strings.TrimSpace(turn.Error) == "" {
					errMsg := strings.TrimSpace(iss.Error)
					if errMsg == "" && root != nil {
						errMsg = strings.TrimSpace(root.Error)
					}
					if errMsg == "" {
						if iss.Phase == "job_timeout" || iss.Phase == "turn_timeout" {
							errMsg = "本轮任务执行超时已终止"
						} else {
							errMsg = "本轮任务已被系统终止"
						}
					}
					turn.Error = errMsg
					changed = true
				}
				if turn.CompletedAt.IsZero() && !j.UpdatedAt.IsZero() {
					turn.CompletedAt = j.UpdatedAt
					changed = true
				}
			} else if root != nil && (root.Status == "failed" || root.Status == "blocked" || root.Status == "cancelled" || root.Status == "done") {
				nextStatus := "failed"
				switch root.Status {
				case "cancelled":
					nextStatus = "cancelled"
				case "done":
					nextStatus = "done"
				}
				if turn.Status != nextStatus {
					turn.Status = nextStatus
					changed = true
				}
				errMsg := ""
				if iss != nil {
					errMsg = strings.TrimSpace(iss.Error)
				}
				if errMsg == "" {
					errMsg = strings.TrimSpace(root.Error)
				}
				if errMsg == "" && (nextStatus == "failed" || nextStatus == "cancelled") {
					errMsg = "任务已终止，请查看调度诊断明细"
				}
				if (nextStatus == "failed" || nextStatus == "cancelled") && strings.TrimSpace(turn.Error) == "" && errMsg != "" {
					turn.Error = errMsg
					changed = true
				}
				if turn.CompletedAt.IsZero() && !j.UpdatedAt.IsZero() {
					turn.CompletedAt = j.UpdatedAt
					changed = true
				}
				if iss != nil && (iss.Status == "todo" || iss.Status == "in_progress") && nextStatus != "done" {
					iss.Status = nextStatus
					if iss.Error == "" {
						iss.Error = errMsg
					}
					changed = true
				}
			}
			continue
		}

		if iss != nil && iss.Status == "done" && turn.Status != "done" {
			turn.Status = "done"
			changed = true
		}
	}
	return changed
}

// MaintainSoloQueues manages queueing, per-turn timeout, and failure propagation for solo expert tasks.
// Unlike single-shot diagnosis jobs, solo sessions span arbitrary lifetimes and timeout per active turn.
func MaintainSoloQueues(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string) bool {
	if j == nil || !j.IsSolo() {
		return false
	}
	changed := ReconcileSoloState(j)
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return changed
	}

	turnTimeout := j.Config.GetJobTimeout()
	for n := range j.Issues {
		i := &j.Issues[n]
		if i.Kind == "root" {
			continue
		}
		if i.Status == "todo" || i.Status == "in_progress" {
			turn := findSoloTurnByIssue(j, i.ID)
			turnStart := i.StartedAt
			if turnStart.IsZero() {
				turnStart = i.QueuedAt
			}
			if turnStart.IsZero() && turn != nil {
				turnStart = turn.CreatedAt
			}
			if turnStart.IsZero() {
				turnStart = j.UpdatedAt
			}
			if turnStart.IsZero() {
				turnStart = now
			}
			if now.Sub(turnStart) >= turnTimeout {
				turnNo := i.SoloTurn
				if turnNo <= 0 {
					turnNo = 1
				}
				timeoutMsg := fmt.Sprintf("独立专家第 %d 轮执行超过单轮最大时限 (%v，已耗时 %v)", turnNo, turnTimeout, now.Sub(turnStart).Round(time.Second))
				i.Status = "failed"
				i.Phase = "turn_timeout"
				i.Error = timeoutMsg
				for rIdx := range j.Runs {
					if j.Runs[rIdx].IssueID == i.ID && j.Runs[rIdx].Status == "running" {
						j.Runs[rIdx].Status = "cancelled"
						j.Runs[rIdx].CompletedAt = now
						if j.Runs[rIdx].Output != "" && !strings.HasSuffix(j.Runs[rIdx].Output, "\n") {
							j.Runs[rIdx].Output += "\n"
						}
						j.Runs[rIdx].Output += console.TimestampText("[TIMEOUT] "+timeoutMsg+"\n", now, true)
					}
				}
				syncSoloTurnFail(j, i.ID, timeoutMsg, true, now)
				j.Issues[0].Phase = "turn_timeout"
				ReportProblem(j, i, "solo_turn_timeout", "error", timeoutMsg, now)
				Event(j, i.ID, "solo.turn_timeout", timeoutMsg)
				return true
			}

			if i.Status == "todo" && Ready(j, i) {
				if i.QueuedAt.IsZero() {
					i.QueuedAt = now
					changed = true
				}
				if isAgentBusyInJob(j, i, now) {
					if now.Sub(i.QueuedAt) > 30*time.Second {
						i.QueuedAt = now
						changed = true
					}
					continue
				}
				reason := ""
				if unavailable != nil {
					reason = unavailable(Agent(j, i.AgentID))
				}
				if reason != "" {
					prevProbCount := len(j.Problems)
					ReportProblem(j, i, "solo_runtime_unavailable", "warning", "等待执行环境就绪："+reason, now)
					if len(j.Problems) > prevProbCount {
						changed = true
					}
				}
				timeout := effectiveUnavailableQueueTimeout(QueueTimeout(j.Config), reason)
				if now.Sub(i.QueuedAt) < timeout {
					continue
				}
				detail := reason
				if detail == "" {
					detail = "执行环境繁忙或未领取任务（请检查宿主机 agent-cli 是否在线、并发配额或审批状态）"
				}
				fullReason := fmt.Sprintf("排队超过 %v：%s", timeout, detail)
				i.Status = "failed"
				i.Phase = "queue_timeout"
				i.Error = fullReason
				syncSoloTurnFail(j, i.ID, fullReason, true, now)
				j.Issues[0].Phase = "queue_timeout"
				ReportProblem(j, i, "queue_timeout", "error", fullReason, now)
				Event(j, i.ID, "solo.queue_timeout", fullReason)
				changed = true
			}
		} else if i.Status == "blocked" {
			errMsg := strings.TrimSpace(i.Error)
			if errMsg == "" {
				errMsg = "独立专家执行失败，请查看控制台与事件明细"
			}
			i.Status = "failed"
			if i.Phase == "" {
				i.Phase = "execution_failed"
			}
			i.Error = errMsg
			syncSoloTurnFail(j, i.ID, errMsg, true, now)
			ReportProblem(j, i, "solo_execution_failed", "error", errMsg, now)
			changed = true
		}
	}

	if j.Issues[0].Status == "in_progress" {
		hasNonRoot := false
		hasActive := false
		for n := range j.Issues {
			iss := &j.Issues[n]
			if iss.Kind == "root" {
				continue
			}
			hasNonRoot = true
			if iss.Status == "todo" || iss.Status == "in_progress" {
				hasActive = true
				break
			}
		}
		if hasNonRoot && !hasActive {
			ReconcileSoloState(j)
			if len(j.SoloTurns) > 0 && j.SoloTurns[len(j.SoloTurns)-1].Status == "done" {
				j.Issues[0].Status = "done"
				j.Issues[0].Phase = "delivered"
				j.Issues[0].Error = ""
			} else {
				j.Issues[0].Status = "blocked"
				j.Issues[0].Phase = "solo_stalled"
				j.Issues[0].Error = "独立专家当前轮次已结束但任务状态未收口，已自动停止等待，可直接重新发送追问"
				Event(j, j.Issues[0].ID, "solo.stalled", j.Issues[0].Error)
			}
			changed = true
		}
	}
	return changed
}

// MakeSoloTask prepares a lightweight execution Task for a standalone expert job.
func MakeSoloTask(j *model.DiagnosisJob, _ model.DiagnosisRun, t Task) Task {
	t.Kind = "solo"
	t.Squad = nil
	t.Blackboard = model.IncidentBlackboard{}
	t.Collaborators = nil
	t.WindowStart = j.WindowStart
	t.WindowEnd = j.WindowEnd
	t.SoloTurn = t.Issue.SoloTurn
	t.SoloSessionGen = t.Issue.SoloSessionGen

	ensureSoloTurns(j)
	if len(j.SoloTurns) > 0 {
		var history []SoloHistoryEntry
		for _, turn := range j.SoloTurns {
			if turn.IssueID == t.Issue.ID {
				continue
			}
			if turn.SessionGen != t.Issue.SoloSessionGen {
				continue
			}
			if t.Issue.SoloTurn > 0 && turn.Turn >= t.Issue.SoloTurn {
				continue
			}
			if turn.Status != "done" {
				continue
			}
			history = append(history, SoloHistoryEntry{
				Turn:    turn.Turn,
				Prompt:  strings.TrimSpace(turn.Prompt),
				Summary: strings.TrimSpace(turn.Summary),
				Report:  strings.TrimSpace(turn.Report),
			})
		}
		t.SoloHistory = boundSoloHistoryEntries(history, 36000)
	}

	if j.ArchiveID == "" {
		// Standalone tasks without an archive only expose skill reader tools when skills are assigned.
		if len(t.Skills) > 0 {
			var skillTools []ToolDefinition
			for _, def := range ToolCatalog() {
				if def.Name == "read_skill" || def.Name == "read_skill_file" {
					skillTools = append(skillTools, def)
				}
			}
			t.Tools = skillTools
		} else {
			t.Tools = nil
		}
	} else {
		var tools []ToolDefinition
		for _, def := range ToolCatalog() {
			if def.Name == "request_verification" || def.Name == "append_memory" || def.Name == "read_memory" {
				continue
			}
			if t.Agent.Executor == "remote" && def.Name != "register_local_evidence" && def.Name != "register_remote_evidence" && def.Name != "sandbox_push" && def.Name != "sandbox_exec" && def.Name != "sandbox_pull" && def.Name != "request_log_materialization" && def.Name != "submit_analysis_artifact" && def.Name != "get_archive_version" && def.Name != "list_directory" && def.Name != "find_files" && def.Name != "list_tools" && def.Name != "read_skill" && def.Name != "read_skill_file" {
				continue
			}
			tools = append(tools, def)
		}
		t.Tools = tools
	}
	return t
}

func boundSoloHistoryEntries(entries []SoloHistoryEntry, totalBudget int) []SoloHistoryEntry {
	if len(entries) == 0 {
		return nil
	}
	if totalBudget <= 0 {
		totalBudget = 36000
	}
	out := make([]SoloHistoryEntry, 0, len(entries))
	total := 0
	recentCutoff := len(entries) - 4
	for idx, item := range entries {
		copyItem := item
		copyItem.Prompt = boundedText(copyItem.Prompt, 3000)
		copyItem.Summary = boundedText(copyItem.Summary, 800)
		if idx < recentCutoff {
			// Compress older turns to summary only so recent turns retain full fidelity.
			copyItem.Report = ""
		} else {
			copyItem.Report = boundedText(copyItem.Report, 8000)
		}
		entryLen := len(copyItem.Prompt) + len(copyItem.Summary) + len(copyItem.Report)
		if total+entryLen > totalBudget {
			remaining := totalBudget - total
			if remaining < 400 {
				break
			}
			copyItem.Report = ""
			copyItem.Prompt = boundedText(copyItem.Prompt, remaining/2)
			copyItem.Summary = boundedText(copyItem.Summary, remaining/2)
			entryLen = len(copyItem.Prompt) + len(copyItem.Summary)
		}
		total += entryLen
		out = append(out, copyItem)
	}
	return out
}

var summarySectionKeywords = []string{
	"结论摘要", "核心结论", "诊断结论", "执行摘要", "总体结论", "最终结论",
	"摘要", "总结", "tl;dr", "tldr", "executive summary", "summary",
}

func isSummaryHeading(line string) bool {
	if !strings.HasPrefix(line, "#") {
		return false
	}
	heading := strings.TrimSpace(strings.TrimLeft(line, "# \t"))
	heading = strings.Trim(heading, "*`：: ")
	lower := strings.ToLower(heading)
	for _, kw := range summarySectionKeywords {
		if lower == kw || strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isMarkdownNoiseLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return true
	}
	if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "***") || strings.HasPrefix(t, "===") {
		return true
	}
	if strings.HasPrefix(t, "|") {
		// Skip markdown table separator rows and bare tables when extracting concise prose summary.
		cleaned := strings.Trim(t, "|:- \t")
		if cleaned == "" {
			return true
		}
		return true
	}
	return false
}

func isMetadataLine(line string) bool {
	t := strings.TrimSpace(strings.TrimLeft(line, "-*• \t"))
	if len([]rune(t)) > 120 {
		return false
	}
	for _, prefix := range []string{
		"归档：", "归档:", "任务：", "任务:", "时间：", "时间:", "专家：", "专家:",
		"分析对象：", "分析对象:", "生成时间：", "生成时间:", "报告时间：", "报告时间:",
		"archive:", "task:", "date:", "author:",
	} {
		if strings.HasPrefix(strings.ToLower(t), prefix) {
			return true
		}
	}
	return false
}

func cleanSummaryLine(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimLeft(t, "#> \t")
	t = strings.ReplaceAll(t, "**", "")
	t = strings.ReplaceAll(t, "`", "")
	return strings.TrimSpace(t)
}

func boundRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}

// ExtractReportSummary extracts a concise executive summary from a Markdown report.
// It prefers dedicated conclusion/summary sections, otherwise skips leading titles
// and metadata lines to return the first substantive content paragraph.
func ExtractReportSummary(report string) string {
	const maxSummaryRunes = 450
	trimmed := strings.TrimSpace(report)
	if trimmed == "" {
		return ""
	}
	rawLines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")

	// 1. Prefer dedicated summary/conclusion section body.
	inCode := false
	for i, raw := range rawLines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if inCode || !isSummaryHeading(line) {
			continue
		}
		var body []string
		bodyRunes := 0
		for j := i + 1; j < len(rawLines); j++ {
			next := strings.TrimSpace(rawLines[j])
			if strings.HasPrefix(next, "```") {
				break
			}
			if strings.HasPrefix(next, "#") {
				if len(body) > 0 {
					break
				}
				continue
			}
			if isMarkdownNoiseLine(next) {
				if len(body) > 0 && next == "" && bodyRunes >= 80 {
					break
				}
				continue
			}
			cleaned := cleanSummaryLine(next)
			if cleaned == "" {
				continue
			}
			body = append(body, cleaned)
			bodyRunes += len([]rune(cleaned))
			if bodyRunes >= maxSummaryRunes {
				break
			}
		}
		if len(body) > 0 {
			return boundRunes(strings.Join(body, "\n"), maxSummaryRunes)
		}
	}

	// 2. Otherwise skip leading headings, rules, code fences, and metadata lines.
	inCode = false
	var para []string
	paraRunes := 0
	for _, raw := range rawLines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			if len(para) > 0 {
				break
			}
			inCode = !inCode
			continue
		}
		if inCode || isMarkdownNoiseLine(line) {
			if len(para) > 0 && line == "" && paraRunes >= 80 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "#") || isMetadataLine(line) {
			if len(para) > 0 && strings.HasPrefix(line, "#") {
				break
			}
			continue
		}
		cleaned := cleanSummaryLine(line)
		if cleaned == "" {
			continue
		}
		para = append(para, cleaned)
		paraRunes += len([]rune(cleaned))
		if paraRunes >= maxSummaryRunes {
			break
		}
	}
	if len(para) > 0 {
		return boundRunes(strings.Join(para, "\n"), maxSummaryRunes)
	}

	// 3. Degenerate fallback: first non-empty line stripped of markdown prefix.
	firstLine := trimmed
	if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
		firstLine = strings.TrimSpace(trimmed[:idx])
	}
	firstLine = strings.TrimLeft(firstLine, "#*>- \t")
	if firstLine == "" {
		firstLine = trimmed
	}
	return boundRunes(firstLine, maxSummaryRunes)
}

func soloSummaryFromReport(report string) string {
	return ExtractReportSummary(report)
}

// ValidateSoloFinding validates a standalone expert task finding with minimal structural requirements.
func ValidateSoloFinding(f *model.DiagnosisFinding) error {
	if f == nil {
		return errors.New("交付结果不能为空")
	}
	if strings.TrimSpace(f.Report) == "" && strings.TrimSpace(f.Summary) != "" {
		f.Report = f.Summary
	}
	if strings.TrimSpace(f.Summary) == "" && strings.TrimSpace(f.Report) != "" {
		f.Summary = soloSummaryFromReport(f.Report)
	}
	if strings.TrimSpace(f.Summary) == "" && strings.TrimSpace(f.Report) == "" {
		return errors.New("独立专家任务交付内容不能为空")
	}
	if len(f.Memory) > 64000 || len(f.Summary) > 32000 || len(f.Report) > 1280000 {
		return errors.New("交付报告超出长度限制")
	}
	if f.WorkflowAction == "" {
		f.WorkflowAction = "complete"
	}
	if f.Verdict == "" {
		f.Verdict = "supported"
	}
	return nil
}

// CompleteSolo completes a standalone expert job run and delivers the result directly.
func CompleteSolo(j *model.DiagnosisJob, runID, runtime string, f model.DiagnosisFinding, revision int, now time.Time) error {
	if err := ValidateSoloFinding(&f); err != nil {
		return err
	}
	data, _ := json.Marshal(f)
	hash := sha256.Sum256(data)
	fingerprint := hex.EncodeToString(hash[:])
	for _, old := range j.Runs {
		if old.ID == runID && old.RuntimeID == runtime && old.Status == "succeeded" {
			if old.ResultHash == fingerprint {
				return nil
			}
			return ErrConflict
		}
	}
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	i := Issue(j, r.IssueID)
	if i == nil || revision != i.MemoryRevision {
		return ErrConflict
	}

	r.Status = "succeeded"
	r.CompletedAt = now
	r.ResultHash = fingerprint
	i.Result = &f
	if f.Memory != "" {
		i.Memory = f.Memory
	}
	i.MemoryRevision++
	j.UpdatedAt = now

	ensureSoloTurns(j)
	turn := findSoloTurnByIssue(j, i.ID)

	if f.WorkflowAction == "blocked" {
		f.BlockingQuestions = SanitizeBlockingQuestions(f.BlockingQuestions)
		i.Result = &f
		i.Status = "failed"
		i.Phase = "expert_blocked"
		i.Error = f.Summary
		if turn != nil {
			turn.Status = "failed"
			turn.RunID = runID
			turn.Summary = f.Summary
			turn.Report = f.Report
			turn.Error = f.Summary
			turn.CompletedAt = now
		}
		j.Issues[0].Status = "blocked"
		j.Issues[0].Phase = "human_input_required"
		j.Issues[0].Error = f.Summary
		j.Issues[0].Result = &f
		Event(j, i.ID, "solo.blocked", "独立专家判定任务受阻，等待人工补充: "+f.Summary)
		return nil
	}

	i.Status = "done"
	i.Phase = "completed"
	if turn != nil {
		turn.Status = "done"
		turn.RunID = runID
		turn.Summary = f.Summary
		turn.Report = f.Report
		turn.Error = ""
		turn.CompletedAt = now
	}
	j.Issues[0].Status = "done"
	j.Issues[0].Phase = "delivered"
	j.Issues[0].Result = &f
	j.Issues[0].Error = ""
	Event(j, j.Issues[0].ID, "solo.delivered", f.Summary)
	return nil
}

// SendSoloTurn appends a new conversational turn to a standalone expert task and queues it for execution.
// When resetSession is true, SoloSessionGen increments so stateful executors start a fresh native session.
func SendSoloTurn(j *model.DiagnosisJob, message string, now time.Time, actor string, resetSession bool) (*model.SoloTurn, error) {
	if j == nil || !j.IsSolo() || len(j.Issues) == 0 {
		return nil, errors.New("仅独立专家任务支持该操作")
	}
	ensureSoloTurns(j)
	ReconcileSoloState(j)
	root := &j.Issues[0]
	if root.Status == "in_progress" {
		return nil, ErrConflict
	}
	for idx := 1; idx < len(j.Issues); idx++ {
		if j.Issues[idx].Status == "todo" || j.Issues[idx].Status == "in_progress" {
			return nil, ErrConflict
		}
	}
	prompt := strings.TrimSpace(message)
	if len(prompt) > 16000 {
		return nil, errors.New("追问或补充说明过长（最多 16000 字节）")
	}
	if prompt == "" {
		if root.Status == "done" {
			return nil, errors.New("请输入追问或补充指令后再发送")
		}
		if n := len(j.SoloTurns); n > 0 && strings.TrimSpace(j.SoloTurns[n-1].Prompt) != "" {
			prompt = strings.TrimSpace(j.SoloTurns[n-1].Prompt)
		} else if strings.TrimSpace(j.TaskDescription) != "" {
			prompt = strings.TrimSpace(j.TaskDescription)
		} else {
			prompt = strings.TrimSpace(j.Symptom)
		}
	}
	agentID := j.DirectAgentID
	if agentID == "" {
		for idx := 1; idx < len(j.Issues); idx++ {
			if j.Issues[idx].AgentID != "" {
				agentID = j.Issues[idx].AgentID
				break
			}
		}
	}
	if agentID == "" {
		return nil, errors.New("未找到关联的执行专家")
	}

	if actor == "" {
		actor = "admin"
	}
	if resetSession {
		j.SoloSessionGen++
		Event(j, root.ID, "solo.session_reset", "用户请求重置专家会话上下文，下一轮将开启全新会话")
	}
	nextTurn := len(j.SoloTurns) + 1
	root.Status = "in_progress"
	root.Phase = "solo_execution"
	root.Error = ""
	j.UpdatedAt = now

	expert := model.DiagnosisIssue{
		ID:             ID("issue-"),
		ParentID:       root.ID,
		Kind:           "solo_expert",
		AgentID:        agentID,
		Component:      j.DirectComponent,
		Title:          j.Symptom,
		Question:       prompt,
		Status:         "todo",
		Phase:          "queued",
		QueuedAt:       now,
		SoloTurn:       nextTurn,
		SoloSessionGen: j.SoloSessionGen,
	}
	j.Issues = append(j.Issues, expert)
	turn := model.SoloTurn{
		Turn:         nextTurn,
		SessionGen:   j.SoloSessionGen,
		IssueID:      expert.ID,
		Author:       actor,
		Prompt:       prompt,
		Status:       "queued",
		SessionReset: resetSession,
		CreatedAt:    now,
	}
	j.SoloTurns = append(j.SoloTurns, turn)
	Event(j, expert.ID, "solo.turn_submitted", fmt.Sprintf("独立专家第 %d 轮对话已提交", nextTurn))
	return &j.SoloTurns[len(j.SoloTurns)-1], nil
}

// CancelSoloTurn stops the currently queued or running turn without discarding earlier completed turns.
func CancelSoloTurn(j *model.DiagnosisJob, now time.Time, actor string) error {
	if j == nil || !j.IsSolo() || len(j.Issues) == 0 {
		return errors.New("仅独立专家任务支持该操作")
	}
	ensureSoloTurns(j)
	var activeIdx = -1
	for idx := 1; idx < len(j.Issues); idx++ {
		st := j.Issues[idx].Status
		if st == "todo" || st == "in_progress" {
			activeIdx = idx
			break
		}
	}
	if activeIdx < 0 {
		return ErrConflict
	}
	active := &j.Issues[activeIdx]
	active.Status = "cancelled"
	active.Phase = "cancelled"
	active.Error = "用户停止了当前轮次执行"
	for rIdx := range j.Runs {
		if j.Runs[rIdx].IssueID == active.ID && j.Runs[rIdx].Status == "running" {
			j.Runs[rIdx].Status = "cancelled"
			j.Runs[rIdx].CompletedAt = now
		}
	}
	if turn := findSoloTurnByIssue(j, active.ID); turn != nil {
		turn.Status = "cancelled"
		turn.Error = "用户已停止当前轮次"
		turn.CompletedAt = now
	}
	hasDoneTurn := false
	for _, t := range j.SoloTurns {
		if t.Status == "done" {
			hasDoneTurn = true
			break
		}
	}
	if hasDoneTurn {
		j.Issues[0].Status = "done"
		j.Issues[0].Phase = "delivered"
		j.Issues[0].Error = ""
	} else {
		j.Issues[0].Status = "cancelled"
		j.Issues[0].Phase = "cancelled"
		j.Issues[0].Error = ""
	}
	j.UpdatedAt = now
	msg := "用户已停止当前轮次执行"
	if strings.TrimSpace(actor) != "" {
		msg = fmt.Sprintf("操作人 %s 已停止当前轮次执行", actor)
	}
	Event(j, active.ID, "solo.turn_cancelled", msg)
	return nil
}

// ResumeSolo resumes or retries a standalone expert job with optional follow-up guidance.
func ResumeSolo(j *model.DiagnosisJob, guidance string, now time.Time, actor string) error {
	_, err := SendSoloTurn(j, guidance, now, actor, false)
	return err
}

// EscalateSoloToSquadJob creates a standard orchestrated squad job from a standalone expert job,
// carrying over the task goal, optional archive/time-window context, and expert findings.
func EscalateSoloToSquadJob(source *model.DiagnosisJob, owner, squadID, extraGuidance string, cfg model.DiagnosisConfig, now time.Time) (*model.DiagnosisJob, error) {
	if source == nil || !source.IsSolo() {
		return nil, errors.New("仅独立专家任务支持升级为小队协同")
	}
	if owner == "" {
		owner = source.Owner
	}
	targetSquadID := strings.TrimSpace(squadID)
	if targetSquadID == "" && source.Squad != nil {
		targetSquadID = source.Squad.ID
	}
	if targetSquadID == "" {
		for _, sq := range cfg.Squads {
			if sq.WorkflowType != "diagnostic" || source.ArchiveID != "" {
				for _, m := range sq.MemberIDs {
					if m == source.DirectAgentID {
						targetSquadID = sq.ID
						break
					}
				}
				if targetSquadID != "" {
					break
				}
			}
		}
	}
	if targetSquadID == "" {
		for _, sq := range cfg.Squads {
			if sq.WorkflowType != "diagnostic" || source.ArchiveID != "" {
				targetSquadID = sq.ID
				break
			}
		}
	}
	if targetSquadID == "" {
		return nil, errors.New("当前没有可用的 AI 小队，请先配置小队")
	}

	var sections []string
	if base := strings.TrimSpace(source.TaskDescription); base != "" {
		sections = append(sections, base)
	}
	ensureSoloTurns(source)
	var turnSummaries []string
	for _, turn := range source.SoloTurns {
		if turn.Status != "done" {
			continue
		}
		reply := strings.TrimSpace(turn.Report)
		if reply == "" {
			reply = strings.TrimSpace(turn.Summary)
		}
		if reply == "" && turn.Prompt == "" {
			continue
		}
		block := fmt.Sprintf("#### 第 %d 轮对话\n**用户提问**: %s\n\n**专家回复**:\n%s", turn.Turn, boundedText(strings.TrimSpace(turn.Prompt), 1500), boundedText(reply, 6000))
		turnSummaries = append(turnSummaries, block)
	}
	if len(turnSummaries) > 0 {
		digest := strings.Join(turnSummaries, "\n\n---\n\n")
		sections = append(sections, fmt.Sprintf("---\n【前序独立专家多轮探查摘要 (%s, 共 %d 轮已完成对话)】\n%s", source.DirectAgentID, len(turnSummaries), boundedText(digest, 16000)))
	} else {
		for n := len(source.Issues) - 1; n >= 0; n-- {
			iss := &source.Issues[n]
			if iss.Kind == "root" || iss.Result == nil {
				continue
			}
			var body string
			if strings.TrimSpace(iss.Result.Report) != "" {
				body = strings.TrimSpace(iss.Result.Report)
			} else if strings.TrimSpace(iss.Result.Summary) != "" {
				body = strings.TrimSpace(iss.Result.Summary)
			}
			if body != "" {
				sections = append(sections, fmt.Sprintf("---\n【前序独立专家探查摘要 (%s)】\n%s", source.DirectAgentID, boundedText(body, 12000)))
				break
			}
		}
	}
	if extra := strings.TrimSpace(extraGuidance); extra != "" {
		sections = append(sections, "【人工升级补充说明】\n"+extra)
	}
	enrichedDesc := boundedText(strings.Join(sections, "\n\n"), 32000)

	escalated, err := NewSquadJobWithOptions(owner, source.Symptom, enrichedDesc, targetSquadID, source.ArchiveID, cfg, SquadJobOptions{
		EscalatedFromJobID: source.ID,
	})
	if err != nil {
		return nil, err
	}
	escalated.WindowStart = source.WindowStart
	escalated.WindowEnd = source.WindowEnd
	escalated.Priority = source.Priority
	escalated.ArchiveName = source.ArchiveName
	escalated.ArchiveRemark = source.ArchiveRemark
	escalated.ArchiveTag = source.ArchiveTag
	escalated.ArchiveTags = append([]string(nil), source.ArchiveTags...)
	escalated.EnableLogKBPreTriage = source.EnableLogKBPreTriage
	escalated.CreatedAt = now
	Event(escalated, escalated.Issues[0].ID, "squad.escalated_from_solo", fmt.Sprintf("由独立专家任务 %s 升级为标准小队协同任务", source.ID))
	return escalated, nil
}

// FormatSoloConversationPrompt formats multi-turn standalone expert conversation history
// plus the current follow-up input for stateless executors or session recovery.
func FormatSoloConversationPrompt(history []SoloHistoryEntry, currentTurn int, question string) string {
	var b strings.Builder
	if len(history) > 0 {
		b.WriteString("## [历史对话上下文 / CONVERSATION HISTORY]\n")
		b.WriteString("以下是你在本任务中已完成的历史对话轮次，请结合前序结论回答本轮用户追问：\n\n")
		for _, item := range history {
			b.WriteString(fmt.Sprintf("### 第 %d 轮 · 用户\n%s\n\n", item.Turn, strings.TrimSpace(item.Prompt)))
			reply := strings.TrimSpace(item.Report)
			if reply == "" {
				reply = strings.TrimSpace(item.Summary)
			}
			if reply != "" {
				b.WriteString(fmt.Sprintf("### 第 %d 轮 · 专家回复\n%s\n\n", item.Turn, reply))
			}
		}
		b.WriteString("---\n")
	}
	turnNum := currentTurn
	if turnNum <= 0 {
		turnNum = len(history) + 1
	}
	b.WriteString(fmt.Sprintf("## [当前第 %d 轮用户追问 / CURRENT TURN]\n", turnNum))
	b.WriteString(strings.TrimSpace(question))
	return b.String()
}

// FormatSoloIncrementalPrompt formats only the new user follow-up turn for executors that
// already hold prior conversation turns inside an active native or command session.
func FormatSoloIncrementalPrompt(currentTurn int, question string) string {
	turnNum := currentTurn
	if turnNum <= 0 {
		turnNum = 2
	}
	return fmt.Sprintf("## [第 %d 轮用户追问 / FOLLOW-UP TURN]\n%s", turnNum, strings.TrimSpace(question))
}
