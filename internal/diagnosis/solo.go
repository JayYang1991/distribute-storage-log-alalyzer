package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const soloExecutorInstructions = `当前任务为【独立专家任务】，由用户直接下发给你独立完成并交付最终结果。

【执行与交付要求】：
1. 专注完成 task.issue.title 与 task.issue.question 中描述的目标，给出准确、完整、可直接使用的结论或方案。
2. 事实与假设区分：未实际执行的命令或环境检查须明确标注为“建议步骤”，不得编造执行结果。
3. 交付格式自由：你可以直接输出清晰的 Markdown / 纯文本作为最终报告；若需返回结构化结果，也可使用 JSON 信封 {"result":{"summary":"简述","report":"完整报告"}}。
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
		ID:        ID("issue-"),
		ParentID:  root.ID,
		Kind:      "solo_expert",
		AgentID:   agentID,
		Component: comp,
		Title:     title,
		Question:  description,
		Status:    "todo",
		Phase:     "queued",
		QueuedAt:  now,
	}
	j.Issues = []model.DiagnosisIssue{root, expert}
	Event(j, root.ID, "solo.created", fmt.Sprintf("独立专家任务已下发给 %s，执行完成后将直接交付", targetAgent.Name))
	return j, nil
}

// MakeSoloTask prepares a lightweight execution Task for a standalone expert job.
func MakeSoloTask(j *model.DiagnosisJob, _ model.DiagnosisRun, t Task) Task {
	t.Kind = "solo"
	t.Squad = nil
	t.Blackboard = model.IncidentBlackboard{}
	t.Collaborators = nil
	t.WindowStart = j.WindowStart
	t.WindowEnd = j.WindowEnd
	if j.ArchiveID == "" {
		// Standalone tasks without an archive must not carry log/evidence tools.
		t.Tools = nil
	} else {
		var tools []ToolDefinition
		for _, def := range ToolCatalog() {
			if def.Name == "request_verification" || def.Name == "append_memory" || def.Name == "read_memory" {
				continue
			}
			if t.Agent.Executor == "remote" && def.Name != "register_local_evidence" && def.Name != "request_log_materialization" && def.Name != "get_archive_version" {
				continue
			}
			tools = append(tools, def)
		}
		t.Tools = tools
	}
	return t
}

func soloSummaryFromReport(report string) string {
	trimmed := strings.TrimSpace(report)
	if trimmed == "" {
		return ""
	}
	firstLine := trimmed
	if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
		firstLine = strings.TrimSpace(trimmed[:idx])
	}
	firstLine = strings.TrimLeft(firstLine, "#*>- \t")
	if firstLine == "" {
		firstLine = trimmed
	}
	return boundedText(firstLine, 240)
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

	if f.WorkflowAction == "blocked" {
		i.Status = "failed"
		i.Phase = "expert_blocked"
		i.Error = f.Summary
		j.Issues[0].Status = "blocked"
		j.Issues[0].Phase = "human_input_required"
		j.Issues[0].Error = f.Summary
		Event(j, i.ID, "solo.blocked", "独立专家判定任务受阻，等待人工补充: "+f.Summary)
		return nil
	}

	i.Status = "done"
	i.Phase = "completed"
	j.Issues[0].Status = "done"
	j.Issues[0].Phase = "delivered"
	j.Issues[0].Result = &f
	j.Issues[0].Error = ""
	Event(j, j.Issues[0].ID, "solo.delivered", f.Summary)
	return nil
}

// ResumeSolo resumes or retries a standalone expert job with optional follow-up guidance.
func ResumeSolo(j *model.DiagnosisJob, guidance string, now time.Time, actor string) error {
	if j == nil || !j.IsSolo() || len(j.Issues) == 0 {
		return errors.New("仅独立专家任务支持该操作")
	}
	guidance = strings.TrimSpace(guidance)
	if len(guidance) > 16000 {
		return errors.New("补充说明过长")
	}
	root := &j.Issues[0]
	if root.Status == "in_progress" {
		return ErrConflict
	}
	if root.Status == "done" && guidance == "" {
		return errors.New("已完成的任务需要提供补充说明才能继续执行")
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
		return errors.New("未找到关联的执行专家")
	}

	if guidance != "" {
		if actor == "" {
			actor = "admin"
		}
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
			ID:        ID("guide-"),
			IssueID:   root.ID,
			Author:    actor,
			Content:   guidance,
			CreatedAt: now,
		})
	}
	root.Status = "in_progress"
	root.Phase = "solo_execution"
	root.Error = ""
	j.UpdatedAt = now

	question := j.TaskDescription
	if guidance != "" {
		question = strings.TrimSpace(question + "\n\n【补充指令】\n" + guidance)
	}
	expert := model.DiagnosisIssue{
		ID:        ID("issue-"),
		ParentID:  root.ID,
		Kind:      "solo_expert",
		AgentID:   agentID,
		Component: j.DirectComponent,
		Title:     j.Symptom,
		Question:  question,
		Status:    "todo",
		Phase:     "queued",
		QueuedAt:  now,
	}
	j.Issues = append(j.Issues, expert)
	Event(j, root.ID, "solo.resumed", "独立专家任务已重新派发执行")
	return nil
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
	escalated.ArchiveTag = source.ArchiveTag
	escalated.ArchiveTags = append([]string(nil), source.ArchiveTags...)
	escalated.EnableLogKBPreTriage = source.EnableLogKBPreTriage
	escalated.CreatedAt = now
	Event(escalated, escalated.Issues[0].ID, "squad.escalated_from_solo", fmt.Sprintf("由独立专家任务 %s 升级为标准小队协同任务", source.ID))
	return escalated, nil
}
