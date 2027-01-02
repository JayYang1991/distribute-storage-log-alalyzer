// Package diagnosis implements the durable, single-active-manager issue scheduler.
package diagnosis

import (
	"crypto/rand"
	"crypto/sha256"
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/logdata"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

var ErrConflict = store.ErrDiagnosisConflict

func ID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b[:])
}

func ValidateConfig(cfg model.DiagnosisConfig) error {
	if cfg.InferenceBudget != nil {
		if err := cfg.InferenceBudget.Validate(); err != nil {
			return err
		}
	}
	if err := ValidateReportOutputPolicy(cfg.ReportPolicy); err != nil {
		return err
	}
	if err := model.ValidateDiagnosisSkills(cfg.Skills); err != nil {
		return err
	}
	if err := ValidateSkillReferences(cfg); err != nil {
		return err
	}
	agents := map[string]bool{}
	for _, a := range cfg.Agents {
		if len(a.ID) > 80 || len(a.Instructions) > 32000 || len(a.ReportTemplate) > maxReportPolicyTemplateBytes || len(a.Knowledge) > 64000 {
			return errors.New("expert configuration exceeds size limit")
		}
		if strings.TrimSpace(a.ID) == "" || agents[a.ID] || strings.TrimSpace(a.Instructions) == "" {
			return errors.New("expert ID must be unique and instructions required")
		}
		if a.Executor != "builtin" && a.Executor != "remote" {
			return errors.New("executor must be builtin or remote")
		}
		if a.Executor == "remote" && len(a.RuntimeIDs) == 0 && strings.TrimSpace(a.RuntimeGroup) == "" {
			return errors.New("remote expert requires approved runtime IDs or runtime group")
		}
		if _, err := NormalizeVisibility(a.Visibility); err != nil {
			return fmt.Errorf("expert %s: %w", a.ID, err)
		}
		if len(a.AllowedUsers) > 128 {
			return fmt.Errorf("expert %s allowed_users exceeds 128 entries", a.ID)
		}
		if _, err := NormalizeA2APolicy(a.A2APolicy); err != nil {
			return fmt.Errorf("expert %s: %w", a.ID, err)
		}
		if len(a.AllowedCallerAgents) > 128 {
			return fmt.Errorf("expert %s allowed_caller_agents exceeds 128 entries", a.ID)
		}
		if err := ValidateAgentMCPServers(a.MCPServers); err != nil {
			return fmt.Errorf("expert %s: %w", a.ID, err)
		}
		agents[a.ID] = true
	}
	if err := ValidateSquads(cfg); err != nil {
		return err
	}
	if cfg.ReportPolicy != nil {
		if err := ValidateReportDeliveryAgent(cfg.ReportPolicy.SoloDelivery, agents, "report_policy.solo_delivery"); err != nil {
			return err
		}
		if err := ValidateReportDeliveryAgent(cfg.ReportPolicy.SquadDelivery, agents, "report_policy.squad_delivery"); err != nil {
			return err
		}
	}
	if cfg.SREAgentID != "" && !agents[cfg.SREAgentID] {
		return errors.New("SRE expert must reference an administrator-defined expert")
	}
	if cfg.GeneralAgentID != "" && !agents[cfg.GeneralAgentID] {
		return errors.New("general fallback must reference an administrator-defined expert")
	}
	if cfg.QueueTimeoutSec != 0 && (cfg.QueueTimeoutSec < 30 || cfg.QueueTimeoutSec > 3600) {
		return errors.New("queue_timeout_sec must be 0 (600 seconds) or 30..3600")
	}
	if cfg.DebateRoundsLimit < 0 || cfg.DebateRoundsLimit > 5 {
		return errors.New("debate_rounds_limit must be 0 (default 2) or 1..5")
	}
	if cfg.AgentTimeoutSec != 0 && (cfg.AgentTimeoutSec < 7200 || cfg.AgentTimeoutSec > 86400) {
		return errors.New("agent_timeout_sec must be 0 (default 7200s/2h) or 7200..86400")
	}
	if cfg.JobTimeoutHours != 0 && (cfg.JobTimeoutHours < 1 || cfg.JobTimeoutHours > 72) {
		return errors.New("job_timeout_hours must be 0 (default 12h) or 1..72")
	}
	if cfg.ClientMaxRetries < 0 || cfg.ClientMaxRetries > 10 {
		return errors.New("client_max_retries must be 0..10")
	}
	if cfg.ToolBudgetScanningMax != 0 && (cfg.ToolBudgetScanningMax < 5 || cfg.ToolBudgetScanningMax > 500) {
		return errors.New("tool_budget_scanning_max must be 0 (default 30) or 5..500")
	}
	if cfg.ToolBudgetMetadataMax != 0 && (cfg.ToolBudgetMetadataMax < 5 || cfg.ToolBudgetMetadataMax > 500) {
		return errors.New("tool_budget_metadata_max must be 0 (default 50) or 5..500")
	}
	if cfg.ToolBudgetCollaborationMax != 0 && (cfg.ToolBudgetCollaborationMax < 1 || cfg.ToolBudgetCollaborationMax > 100) {
		return errors.New("tool_budget_collaboration_max must be 0 (default 15) or 1..100")
	}
	if cfg.MaxEvidencePerJob != 0 && (cfg.MaxEvidencePerJob < 50 || cfg.MaxEvidencePerJob > 10000) {
		return errors.New("max_evidence_per_job must be 0 (default 1000) or 50..10000")
	}
	if cfg.MaxPrefetchSingleFileMB < 0 || (cfg.MaxPrefetchSingleFileMB != 0 && (cfg.MaxPrefetchSingleFileMB < 10 || cfg.MaxPrefetchSingleFileMB > 2048)) {
		return errors.New("max_prefetch_single_file_mb must be 0 (default 100) or 10..2048")
	}
	if cfg.MaxPrefetchTotalMB < 0 || (cfg.MaxPrefetchTotalMB != 0 && (cfg.MaxPrefetchTotalMB < 50 || cfg.MaxPrefetchTotalMB > 10240)) {
		return errors.New("max_prefetch_total_mb must be 0 (default 500) or 50..10240")
	}
	if cfg.GetMaxPrefetchSingleFileMB() > cfg.GetMaxPrefetchTotalMB() {
		return errors.New("max_prefetch_single_file_mb cannot exceed max_prefetch_total_mb")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.DataAccessMode)) {
	case "", "auto", "remote_only", "prefetch":
	default:
		return errors.New("data_access_mode must be auto, remote_only, or prefetch")
	}
	if cfg.MaxConcurrentAutopilotRuns < 0 || cfg.MaxConcurrentAutopilotRuns > 32 {
		return errors.New("max_concurrent_autopilot_runs must be 0 (default 4) or 1..32")
	}
	components := map[string]bool{}
	for _, b := range cfg.Bindings {
		if b.FallbackAgentID != "" && (!agents[b.FallbackAgentID] || b.FallbackAgentID == b.AgentID) {
			return errors.New("fallback must reference a different expert")
		}
		if strings.TrimSpace(b.Component) == "" || components[b.Component] || !agents[b.AgentID] {
			return errors.New("component binding must be unique and reference an expert")
		}
		components[b.Component] = true
		if b.FileAccess != nil {
			if err := ValidateComponentFileAccess(b.FileAccess); err != nil {
				return fmt.Errorf("component %q file access invalid: %w", b.Component, err)
			}
		}
	}
	return nil
}

func NewJob(owner, archive, symptom string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	return NewJobWithTriage(owner, archive, symptom, cfg, nil)
}

func NewJobWithTriage(owner, archive, symptom string, cfg model.DiagnosisConfig, triage *SRETriageResult) (*model.DiagnosisJob, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Agents) == 0 {
		return nil, errors.New("SRE expert is required to start diagnosis")
	}
	symptom = strings.TrimSpace(symptom)
	if symptom == "" {
		return nil, errors.New("symptom description is required")
	}
	if triage == nil || len(triage.DispatchedTasks) == 0 {
		triage = fallbackSRETriage(symptom, cfg)
	}

	now := time.Now().UTC()
	j := &model.DiagnosisJob{
		ID:            ID("dia-"),
		Owner:         owner,
		ArchiveID:     archive,
		Symptom:       symptom,
		Config:        cfg,
		CreatedAt:     now,
		Blackboard:    model.IncidentBlackboard{Events: []model.BlackboardEvent{}, Hypotheses: []model.BlackboardHypothesis{}},
		HumanGuidance: []model.DiagnosisHumanGuidance{},
	}
	sysPrompt := triage.SystemPrompt
	userPrompt := triage.UserPrompt
	if sysPrompt == "" || userPrompt == "" {
		sysPrompt, userPrompt = BuildSRETriagePrompt(symptom, cfg)
	}

	modeDesc := "SRE 智能体调用大模型动态推理与智能编排"
	if triage.Mode == "fallback_rules" || triage.RawOutput == "" {
		modeDesc = "SRE 领域规则与系统组件绑定分发"
	}

	var rootOutput strings.Builder
	rootOutput.WriteString("\n" + strings.Repeat("=", 80) + "\n")
	rootOutput.WriteString(fmt.Sprintf("[SRE TRIAGE / 第一步任务分发编排] SRE 智能总指挥 (Agent: %s)\n", cfg.SREAgentID))
	rootOutput.WriteString("[PHASE] 分布式存储系统故障分诊、领域专家唤醒与因果依赖拓扑（DAG）动态编排\n")
	rootOutput.WriteString(fmt.Sprintf("[EXECUTION MODE] %s\n", modeDesc))
	rootOutput.WriteString(strings.Repeat("-", 80) + "\n")
	rootOutput.WriteString(fmt.Sprintf("[DISPATCHED PROMPT / 下发提示词与上下文] (生成时间: %s)\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC")))
	if strings.TrimSpace(sysPrompt) != "" {
		rootOutput.WriteString("--- [SYSTEM PROMPT / 角色设定] ---\n")
		rootOutput.WriteString(strings.TrimSpace(sysPrompt))
		rootOutput.WriteString("\n\n")
	}
	rootOutput.WriteString("--- [TASK PROMPT / 任务提示词] ---\n")
	rootOutput.WriteString(strings.TrimSpace(userPrompt))
	rootOutput.WriteString("\n" + strings.Repeat("-", 80) + "\n")
	rootOutput.WriteString("[EXECUTOR OUTPUT START]\n")
	if triage.RawOutput != "" {
		rootOutput.WriteString(fmt.Sprintf("【SRE 模型原始推理决策】：\n%s\n\n", strings.TrimSpace(triage.RawOutput)))
	}
	rootOutput.WriteString(fmt.Sprintf("【SRE 智能体初步因果推测与整体排查思路】：\n%s\n\n", triage.Analysis))
	rootOutput.WriteString(fmt.Sprintf("【已动态编排并下发专职任务清单 (共 %d 个)】：\n", len(triage.DispatchedTasks)))
	for idx, t := range triage.DispatchedTasks {
		depsStr := "无 (可并行排查)"
		if len(t.DependsOn) > 0 {
			depsStr = strings.Join(t.DependsOn, ", ")
		}
		rootOutput.WriteString(fmt.Sprintf("  %d. 专职组件: %s\n     唤醒原因: %s\n     排查重点: %s\n     因果前置依赖: %s\n", idx+1, t.Component, t.Reason, t.Focus, depsStr))
	}
	rootOutput.WriteString("[EXECUTOR OUTPUT END]\n")
	rootOutput.WriteString(strings.Repeat("=", 80) + "\n")

	root := model.DiagnosisIssue{
		ID:           ID("issue-"),
		Kind:         "root",
		Title:        symptom,
		AgentID:      cfg.SREAgentID,
		Status:       "in_progress",
		Phase:        "triage",
		StartedAt:    now,
		Memory:       triage.Analysis,
		Question:     triage.Analysis,
		TriageOutput: rootOutput.String(),
		TriagePrompt: userPrompt,
		TriageSystem: sysPrompt,
	}
	j.Issues = append(j.Issues, root)

	compToIssue := make(map[string]string)
	var allCompIssueIDs []string

	// First pass: create all component issues
	for _, task := range triage.DispatchedTasks {
		comp := task.Component
		agent := ""
		for _, b := range cfg.Bindings {
			if b.Component == comp {
				agent = b.AgentID
				break
			}
		}
		title := "排查 " + comp + " 异常：" + boundedText(task.Focus, 60)
		if task.Focus == "" {
			title = "排查 " + comp + " 异常：" + boundedText(symptom, 60)
		}
		issue := model.DiagnosisIssue{
			ID:        ID("issue-"),
			ParentID:  root.ID,
			Kind:      "component",
			Title:     title,
			Question:  task.Focus,
			Component: comp,
			AgentID:   agent,
			Status:    "todo",
			Phase:     "queued",
			QueuedAt:  now,
		}
		j.Issues = append(j.Issues, issue)
		currIssueID := issue.ID
		compToIssue[comp] = currIssueID
		allCompIssueIDs = append(allCompIssueIDs, currIssueID)

		if agent == "" {
			missing := &j.Issues[len(j.Issues)-1]
			ReportProblem(j, missing, "missing_binding", "warning", "组件没有专用专家绑定，尝试管理员配置的通用专家", now)
			if !advanceRoute(j, missing, now) {
				markUnverified(j, missing, "no_matching_agent", "组件未绑定专家，且没有已授权的通用专家", now)
			}
		}
	}

	// Second pass: wire up DAG dependencies from SRE plan
	for _, task := range triage.DispatchedTasks {
		issID, ok := compToIssue[task.Component]
		if !ok {
			continue
		}
		iss := Issue(j, issID)
		if iss == nil {
			continue
		}
		for _, depComp := range task.DependsOn {
			if depIssID, depOk := compToIssue[depComp]; depOk && depIssID != issID {
				iss.Dependencies = append(iss.Dependencies, depIssID)
			}
		}
		if len(iss.Dependencies) > 0 {
			iss.Phase = "waiting_dependencies"
		}
	}

	// SRE Synthesis Issue awaits all dispatched component issues
	j.Issues = append(j.Issues, model.DiagnosisIssue{
		ID:           ID("issue-"),
		ParentID:     root.ID,
		Kind:         "synthesis",
		Title:        "SRE 跨组件因果分析与最终报告",
		AgentID:      cfg.SREAgentID,
		Dependencies: allCompIssueIDs,
		Status:       "todo",
		Phase:        "waiting_dependencies",
	})
	PrepareJobSkillSnapshot(j)
	Event(j, root.ID, "job.created", fmt.Sprintf("SRE 智能体已创建诊断任务并完成动态分发（已编排 %d 个专职任务）: %s", len(triage.DispatchedTasks), boundedText(triage.Analysis, 120)))
	return j, nil
}

func Event(j *model.DiagnosisJob, issue, kind, message string) {
	j.Events = append(j.Events, model.WorkflowDiagnosisEvent{Sequence: len(j.Events) + 1, IssueID: issue, Type: kind, Message: message, At: time.Now().UTC()})
}

func Agent(j *model.DiagnosisJob, id string) model.DiagnosisAgent {
	for _, a := range j.Config.Agents {
		if a.ID == id {
			return a
		}
	}
	return model.DiagnosisAgent{}
}

func Issue(j *model.DiagnosisJob, id string) *model.DiagnosisIssue {
	for i := range j.Issues {
		if j.Issues[i].ID == id {
			return &j.Issues[i]
		}
	}
	return nil
}

func Ready(j *model.DiagnosisJob, issue *model.DiagnosisIssue) bool {
	if j.Issues[0].Status != "in_progress" || issue.Kind == "root" || issue.Status != "todo" {
		return false
	}
	if j.IsSolo() {
		return issue.Kind == "solo_expert" || issue.Kind == "squad_member"
	}
	if j.Kind == "squad" {
		return squadReady(j, issue)
	}
	for _, dep := range issue.Dependencies {
		d := Issue(j, dep)
		if d == nil || (d.Status != "in_review" && d.Status != "done") {
			return false
		}
	}
	return true
}

// Reap releases abandoned attempts. A run has a fixed overall deadline even if
// its client continues heartbeating. Memory and prior results survive retries.
func Reap(j *model.DiagnosisJob, now time.Time) {
	for i := range j.Runs {
		r := &j.Runs[i]
		if r.Status != "running" || (now.Before(r.LeaseUntil) && now.Before(r.Deadline)) {
			continue
		}
		r.Status = "timed_out"
		r.CompletedAt = now
		if r.Output != "" {
			if !strings.HasSuffix(r.Output, "\n") {
				r.Output += "\n"
			}
			r.Output += console.TimestampText("[TIMEOUT] 任务执行租约到期 (3分钟无心跳)，已被服务端回收并自动重新排队。\n", now, true)
		}
		issue := Issue(j, r.IssueID)
		issue.LastSessionID = ""
		issue.LastRuntimeID = ""
		pauseRecovery(issue, "execution lease expired", now)
		issue.Status, issue.Phase = "todo", "retry_queued"
		issue.QueuedAt = now
		if issue.Attempts >= 3 {
			issue.Status, issue.Phase, issue.Error = "blocked", "attempts_exhausted", "执行重试次数已耗尽"
		}
		if j.IsSolo() {
			if issue.Status == "blocked" {
				syncSoloTurnFail(j, issue.ID, issue.Error, true, now)
			} else {
				syncSoloTurnFail(j, issue.ID, "任务执行租约到期，已重新排队等待重试", false, now)
			}
		}
		ReportProblem(j, issue, "run_timed_out", "warning", "执行租约或总时限已到期", now)
		useFallback(j, issue, now)
		Event(j, issue.ID, "run.timed_out", issue.Phase)
	}
}

// ClaimWithConcurrencyAndGroup admits a ready issue for the specified runtime and runtime group,
// honoring runtime capacity, pool memberships, and retry affinity / anti-affinity policies.
func ClaimWithConcurrencyAndGroup(j *model.DiagnosisJob, runtime, runtimeGroup string, now time.Time, maxConcurrency int, capabilities ...[]string) (*model.DiagnosisRun, error) {
	var groups []string
	if strings.TrimSpace(runtimeGroup) != "" {
		groups = []string{strings.TrimSpace(runtimeGroup)}
	}
	return ClaimWithConcurrencyAndGroups(j, runtime, groups, now, maxConcurrency, capabilities...)
}

// ClaimOptions supplies cross-job admission context to ClaimWithOptions.
type ClaimOptions struct {
	GlobalAgentUsage      map[string]int
	GlobalSquadActiveJobs map[string]int
	FencingEpoch          uint64
}

// ClaimWithConcurrencyAndGroups admits a ready issue for the specified runtime and multiple runtime groups,
// honoring runtime capacity, multiple pool memberships, and retry affinity / anti-affinity policies.
func ClaimWithConcurrencyAndGroups(j *model.DiagnosisJob, runtime string, runtimeGroups []string, now time.Time, maxConcurrency int, capabilities ...[]string) (*model.DiagnosisRun, error) {
	return ClaimWithOptions(j, runtime, runtimeGroups, now, maxConcurrency, ClaimOptions{}, capabilities...)
}

// ClaimWithOptions admits a ready issue while enforcing runtime capacity, pool memberships,
// cross-job agent concurrency caps, and retry affinity / anti-affinity policies.
func ClaimWithOptions(j *model.DiagnosisJob, runtime string, runtimeGroups []string, now time.Time, maxConcurrency int, opts ClaimOptions, capabilities ...[]string) (*model.DiagnosisRun, error) {
	if opts.FencingEpoch > 0 && j.LastFencingEpoch > 0 && opts.FencingEpoch < j.LastFencingEpoch {
		return nil, ErrConflict
	}
	Reap(j, now)
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	activeInJob := 0
	for _, r := range j.Runs {
		if r.RuntimeID == runtime && r.Status == "running" {
			activeInJob++
		}
	}
	if activeInJob >= maxConcurrency {
		return nil, ErrConflict
	}
	for i := range j.Issues {
		issue := &j.Issues[i]
		if issue.Kind == model.IssueKindReporter {
			continue
		}
		if !Ready(j, issue) {
			continue
		}
		a := Agent(j, issue.AgentID)
		if IsAgentGloballyBusy(a, opts.GlobalAgentUsage) || IsSquadThrottled(j, issue, now, opts.GlobalSquadActiveJobs) {
			continue
		}
		allowed := (runtime == "builtin" || strings.HasPrefix(runtime, "builtin/")) && a.Executor == "builtin"
		if a.Executor == "remote" {
			for _, id := range a.RuntimeIDs {
				if id == runtime {
					allowed = true
					break
				}
			}
			if a.RuntimeGroup != "" && len(runtimeGroups) > 0 {
				for _, rg := range runtimeGroups {
					if strings.EqualFold(strings.TrimSpace(a.RuntimeGroup), strings.TrimSpace(rg)) {
						allowed = true
						break
					}
				}
			}
		}
		if a.Executor == "remote" && a.ExecutorID != "" {
			found := false
			for _, list := range capabilities {
				for _, id := range list {
					if id == a.ExecutorID {
						found = true
						break
					}
				}
				if found {
					break
				}
			}
			if !found {
				allowed = false
			}
		}
		if !allowed {
			continue
		}

		// 检查历史 Run 记录以实施重试亲和性与反亲和性调度策略：
		var lastRun *model.DiagnosisRun
		for idx := len(j.Runs) - 1; idx >= 0; idx-- {
			if j.Runs[idx].IssueID == issue.ID {
				lastRun = &j.Runs[idx]
				break
			}
		}
		if lastRun != nil {
			hasMultipleCandidates := a.RuntimeGroup != "" || len(a.RuntimeIDs) > 1
			if hasMultipleCandidates {
				// 场景 1：如果上一次 Run 失败了 (failed 或 timed_out)，执行【故障节点反亲和】
				// 优先让给同组内其他健康客户端，排队前 15 秒跳过刚刚出故障的客户端，避免在同一节点重复踩坑
				if (lastRun.Status == "failed" || lastRun.Status == "timed_out") && lastRun.RuntimeID == runtime {
					if !issue.QueuedAt.IsZero() && now.Sub(issue.QueuedAt) < 15*time.Second {
						continue
					}
				}
				// 场景 2：如果上一次 Run 正常结束挂起或已记录 CLI 会话，执行【原节点软亲和】
				// 前 10 秒优先保留给上次执行/持有会话的客户端，复用本地日志缓存与原生会话；超时后才放开给同组其他节点
				preferredRT := lastRun.RuntimeID
				if issue.LastSessionID != "" && issue.LastRuntimeID != "" {
					preferredRT = issue.LastRuntimeID
				}
				if (lastRun.Status == "succeeded" || issue.LastSessionID != "") && preferredRT != "" && preferredRT != runtime {
					if !issue.QueuedAt.IsZero() && now.Sub(issue.QueuedAt) < 10*time.Second {
						continue
					}
				}
			}
		}

		var queueWaitMs int64
		if !issue.QueuedAt.IsZero() && now.After(issue.QueuedAt) {
			queueWaitMs = now.Sub(issue.QueuedAt).Milliseconds()
		}
		issue.Status, issue.Phase = "in_progress", "analyzing"
		if !issue.Unverified {
			issue.Error = ""
		}
		issue.QueuedAt = time.Time{}
		if issue.StartedAt.IsZero() {
			issue.StartedAt = now
		}
		issue.Attempts++
		agentTimeout := j.Config.GetAgentTimeout()
		r := model.DiagnosisRun{ID: ID("run-"), IssueID: issue.ID, RuntimeID: runtime, Status: "running", StartedAt: now, LeaseUntil: now.Add(3 * time.Minute), Deadline: now.Add(agentTimeout), QueueWaitMs: queueWaitMs, FencingEpoch: opts.FencingEpoch}
		if opts.FencingEpoch > j.LastFencingEpoch {
			j.LastFencingEpoch = opts.FencingEpoch
		}
		r.SourceReportHashes = sourceReportSnapshot(j, issue)
		r.MessageSequence = len(j.Messages)
		j.Runs = append(j.Runs, r)
		syncSoloTurnRunStart(j, issue.ID, r.ID)
		Event(j, issue.ID, "run.started", "已分配至 "+runtime)
		return &j.Runs[len(j.Runs)-1], nil
	}
	return nil, nil
}

// ClaimWithConcurrency admits a ready issue for the specified runtime while honoring
// the runtime's configured maximum concurrency limit within the job.
func ClaimWithConcurrency(j *model.DiagnosisJob, runtime string, now time.Time, maxConcurrency int, capabilities ...[]string) (*model.DiagnosisRun, error) {
	return ClaimWithConcurrencyAndGroup(j, runtime, "", now, maxConcurrency, capabilities...)
}

// Claim maintains backward compatibility for single-slot environments and legacy tests.
func Claim(j *model.DiagnosisJob, runtime string, now time.Time, capabilities ...[]string) (*model.DiagnosisRun, error) {
	return ClaimWithConcurrency(j, runtime, now, 1, capabilities...)
}

// RecordRunSession persists the native CLI executor session ID on both the run and its
// parent issue so future retries or follow-ups on the same runtime can resume seamlessly.
func RecordRunSession(j *model.DiagnosisJob, runID, runtime, sessionID, executorKind string) {
	if j == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	executorKind = strings.TrimSpace(executorKind)
	if sessionID == "" || len(sessionID) > 128 {
		return
	}
	if len(executorKind) > 64 {
		executorKind = executorKind[:64]
	}
	for i := range j.Runs {
		r := &j.Runs[i]
		if r.ID == runID && r.RuntimeID == runtime {
			r.ExecutorSessionID = sessionID
			if executorKind != "" {
				r.ExecutorKind = executorKind
			}
			if iss := Issue(j, r.IssueID); iss != nil {
				iss.LastSessionID = sessionID
				iss.LastRuntimeID = runtime
			}
			return
		}
	}
}

func ActiveRun(j *model.DiagnosisJob, runID, runtime string, now time.Time) (*model.DiagnosisRun, error) {
	if j == nil || len(j.Issues) == 0 {
		return nil, ErrConflict
	}
	for i := range j.Runs {
		r := &j.Runs[i]
		if r.ID == runID && r.RuntimeID == runtime && r.Status == "running" && now.Before(r.LeaseUntil) && now.Before(r.Deadline) {
			iss := Issue(j, r.IssueID)
			rootOK := j.Issues[0].Status == "in_progress" || (IsReporterIssue(iss) && j.Issues[0].Status == "done" && iss.Status == "in_progress")
			if !rootOK {
				continue
			}
			if r.FencingEpoch > 0 && j.LastFencingEpoch > 0 && r.FencingEpoch < j.LastFencingEpoch {
				return nil, ErrConflict
			}
			return r, nil
		}
	}
	return nil, ErrConflict
}

// ActiveRunForEpoch validates that the run is active AND was issued under an epoch
// not older than currentEpoch (used by HA active managers to fence stale runs).
func ActiveRunForEpoch(j *model.DiagnosisJob, runID, runtime string, currentEpoch uint64, now time.Time) (*model.DiagnosisRun, error) {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return nil, err
	}
	if currentEpoch > 0 && r.FencingEpoch > 0 && r.FencingEpoch < currentEpoch {
		return nil, ErrConflict
	}
	return r, nil
}

func Checkpoint(j *model.DiagnosisJob, runID, runtime, memory, phase, logChunk string, revision int, now time.Time) error {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	issue := Issue(j, r.IssueID)
	if (memory != "" || recoveryPhase(phase)) && issue.MemoryRevision != revision {
		return ErrConflict
	}
	if len(memory) > 64000 || len(phase) > 160 || len(logChunk) > 1280000 {
		return errors.New("checkpoint too large")
	}
	repeatedPreparation := issue.Recovery != nil && issue.Recovery.RunID == runID && issue.Recovery.Action == phase && issue.Recovery.State == "prepared"
	if phase == "context_compaction" && !repeatedPreparation {
		if issue.ContextCompactions >= 4 {
			return errors.New("context compaction budget exhausted")
		}
		issue.ContextCompactions++
	}
	if phase == "context_recovery" || phase == "native_context_recovery" {
		duplicate := repeatedPreparation || (issue.LastRecoveryRun == runID && issue.LastRecoveryRevision == revision && issue.LastRecoveryPhase == phase)
		if !duplicate {
			if issue.ContextRecoveries >= 2 {
				return errors.New("context recovery budget exhausted")
			}
			issue.ContextRecoveries++
			issue.LastRecoveryRun, issue.LastRecoveryRevision, issue.LastRecoveryPhase = runID, revision, phase
		}
	}
	if err := recoveryTransition(issue, runID, phase, now); err != nil {
		return err
	}
	if memory != "" {
		issue.Memory = memory
		issue.MemoryRevision++
	}
	if logChunk != "" {
		r.Output += console.TimestampText(logChunk, now, r.Output == "" || strings.HasSuffix(r.Output, "\n"))
		const maxOutput = 2 * 1024 * 1024
		if len(r.Output) > maxOutput {
			prefix := "[" + now.Format(console.TimeLayout) + "] [earlier output truncated] "
			r.Output = prefix + r.Output[len(r.Output)-(maxOutput-len(prefix)):]
		}
		j.Revision++
	}
	r.LeaseUntil = now.Add(3 * time.Minute)
	if minDeadline := r.StartedAt.Add(j.Config.GetAgentTimeout()); r.Deadline.Before(minDeadline) {
		r.Deadline = minDeadline
	}
	if phase != "" && phase != issue.Phase {
		issue.Phase = phase
		Event(j, issue.ID, "issue.progress", phase)
	}
	return nil
}

// SanitizeInsufficientFinding cleans up finding claims when verdict is insufficient.
// If the agent left observations or hypotheses without supporting evidence IDs, their
// statements are migrated into unknowns to prevent failing strict evidence checks and
// causing retry loops when logs do not exist or cannot be found.
func SanitizeInsufficientFinding(f *model.DiagnosisFinding) {
	if f == nil || f.Verdict != "insufficient" {
		return
	}
	var validObs []model.DiagnosisClaim
	for _, obs := range f.Observations {
		if len(obs.EvidenceIDs) > 0 {
			validObs = append(validObs, obs)
		} else if strings.TrimSpace(obs.Statement) != "" {
			f.Unknowns = append(f.Unknowns, obs.Statement)
		}
	}
	f.Observations = validObs

	var validHyp []model.DiagnosisClaim
	for _, hyp := range f.Hypotheses {
		if len(hyp.EvidenceIDs) > 0 || len(hyp.CounterEvidenceIDs) > 0 {
			validHyp = append(validHyp, hyp)
		} else if strings.TrimSpace(hyp.Statement) != "" {
			f.Unknowns = append(f.Unknowns, hyp.Statement)
		}
	}
	f.Hypotheses = validHyp
}

func ValidateFinding(j *model.DiagnosisJob, issue *model.DiagnosisIssue, f model.DiagnosisFinding) error {
	if j != nil && j.IsSolo() {
		return ValidateSoloFinding(&f)
	}
	if j != nil && j.Kind == "squad" {
		return ValidateSquadFinding(j, issue, f)
	}
	if f.Verdict == "insufficient" {
		SanitizeInsufficientFinding(&f)
	}
	if len(f.Memory) > 64000 || len(f.Summary) > 32000 || len(f.Report) > 1280000 || len(f.Observations)+len(f.Hypotheses) > 100 {
		return errors.New("finding exceeds size budget")
	}
	for _, a := range f.SuggestedActions {
		switch a.RiskLevel {
		case "low", "medium", "high", "dangerous":
		default:
			return errors.New("action must declare risk level")
		}
	}
	if strings.TrimSpace(f.Summary) == "" || strings.TrimSpace(f.Memory) == "" {
		return errors.New("summary and memory are required")
	}
	switch f.Verdict {
	case "supported", "refuted", "partial", "insufficient":
	default:
		return errors.New("invalid verdict")
	}
	if f.Verdict == "insufficient" && len(f.Unknowns) == 0 {
		return errors.New("insufficient verdict must describe missing evidence")
	}
	evMap := map[string]model.DiagnosisEvidence{}
	for _, e := range j.Evidence {
		evMap[e.ID] = e
	}
	// Check that synthesis does not claim supported when verifications are pending
	if issue.Kind == "synthesis" && f.Verdict == "supported" {
		for _, child := range j.Issues {
			if child.Kind == "verification" && (child.Status == "todo" || child.Status == "in_progress" || child.Status == "blocked") {
				return errors.New("synthesis cannot declare supported verdict while verification tasks are still pending or in progress")
			}
		}
	}
	for _, link := range f.CausalLinks {
		if issue.Kind != "synthesis" || len(link.EvidenceIDs) == 0 || link.Explanation == "" {
			return errors.New("causal links require SRE, explanation and evidence")
		}
		from, to := false, false
		for _, i := range j.Issues {
			if i.Kind == "component" {
				if i.Component == link.From {
					from = true
				}
				if i.Component == link.To {
					to = true
				}
			}
		}
		if !from || !to || link.From == link.To {
			return errors.New("causal link must reference different components")
		}
		for _, id := range link.EvidenceIDs {
			ev, ok := evMap[id]
			if !ok {
				return errors.New("causal link references unknown evidence")
			}
			if ev.File != "" && !IsFileAllowedForIssue(j, issue, ev.File) {
				return fmt.Errorf("causal link cites evidence %q outside assigned scope", id)
			}
		}
		// Deterministic temporal constraint check on causal link evidence timestamps
		if len(link.EvidenceIDs) >= 2 {
			var tFrom, tTo time.Time
			for _, id := range link.EvidenceIDs {
				ev := evMap[id]
				parsed := parseFirstTimestamp(ev.Content)
				if !parsed.IsZero() {
					if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.From)) && tFrom.IsZero() {
						tFrom = parsed
					}
					if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.To)) && tTo.IsZero() {
						tTo = parsed
					}
				}
			}
			if !tFrom.IsZero() && !tTo.IsZero() && tFrom.After(tTo) {
				return fmt.Errorf("causal link temporal constraint violated: cause %s (%s) occurred after effect %s (%s)", link.From, tFrom.Format(time.RFC3339), link.To, tTo.Format(time.RFC3339))
			}
		}
	}
	claims := append(append([]model.DiagnosisClaim{}, f.Observations...), f.Hypotheses...)
	for n, c := range claims {
		// Observations assert facts and need supporting evidence. A hypothesis
		// may instead be refuted entirely by registered counterevidence.
		counterOnlyHypothesis := n >= len(f.Observations) && len(c.CounterEvidenceIDs) > 0
		if c.Statement == "" || (len(c.EvidenceIDs) == 0 && !counterOnlyHypothesis) {
			return errors.New("claims must cite platform evidence")
		}
		for _, id := range append(append([]string{}, c.EvidenceIDs...), c.CounterEvidenceIDs...) {
			ev, ok := evMap[id]
			if !ok {
				return fmt.Errorf("unknown evidence %q", id)
			}
			if ev.File != "" && !IsFileAllowedForIssue(j, issue, ev.File) {
				return fmt.Errorf("claim cites evidence %q from unauthorized file %q", id, ev.File)
			}
		}
	}
	if f.Verdict != "insufficient" && len(claims) == 0 {
		return errors.New("non-insufficient findings must contain evidence-backed claims")
	}
	if issue.Kind != "synthesis" && f.RootCauseComponent != "" {
		return errors.New("only SRE synthesis can assign final root cause")
	}
	if f.RootCauseComponent != "" {
		checked := map[string]bool{}
		for _, claim := range f.Hypotheses {
			for _, id := range claim.EvidenceIDs {
				for _, ev := range j.Evidence {
					if ev.ID != id || ev.File == "" {
						continue
					}
					if checked[ev.File] {
						continue
					}
					complete := false
					for _, a := range j.LogAnalyses {
						r := a.Result
						fullScope, scopeErr := logdata.BoundOptions(logdata.ScanOptions{}, j.WindowStart, j.WindowEnd)
						if a.File == ev.File && ev.FileVersion != "" && a.SourceVersion == strings.ReplaceAll(ev.FileVersion, "_", "-") && a.Execution == "platform" && scopeErr == nil && r.Options.StartTime == fullScope.StartTime && r.Options.EndTime == fullScope.EndTime && r.ScanComplete && r.MatchCountExact && r.ResultSetComplete && r.UnparsedRecords == 0 && r.ExcludedNoTimestamp == 0 && r.Options.Query == "" && len(r.Options.Terms) == 0 && (r.Options.Level == "" || r.Options.Level == "ALL") {
							complete = true
						}
					}
					if !complete {
						return errors.New("final root cause requires a complete platform run_log_analysis of each supporting evidence file; local reports, bounded previews, excluded or unparsed records cannot establish completeness; keep a partial hypothesis and unknowns")
					}
					checked[ev.File] = true
				}
			}
		}
		if len(checked) == 0 {
			return errors.New("final root cause requires source-file evidence and complete analysis checks")
		}
	}
	if f.RootCauseComponent != "" {
		found := false
		for _, i := range j.Issues {
			if i.Kind == "component" && i.Component == f.RootCauseComponent {
				found = true
			}
		}
		if !found || len(f.Hypotheses) == 0 || f.Verdict == "insufficient" {
			return errors.New("root cause must name a component with supporting hypothesis")
		}
	}
	if len(f.Followups) > 4 {
		return errors.New("verification task budget exceeded")
	}
	for _, follow := range f.Followups {
		if target := Issue(j, follow.TargetIssueID); target != nil && target.Kind != "component" {
			return errors.New("verification target must be a component issue with can_verify=true; SRE synthesis/root issues cannot provide independent component verification; record unavailable data in unknowns")
		}
		if (follow.TargetIssueID == "" && strings.TrimSpace(follow.TargetComponent) == "") || len(follow.TargetIssueID) > 100 || len(follow.TargetComponent) > 200 || strings.TrimSpace(follow.Question) == "" || len(follow.Question) > 4000 {
			return errors.New("verification requires a target and bounded question")
		}
		for _, id := range follow.EvidenceIDs {
			ev, ok := evMap[id]
			if !ok {
				return errors.New("verification references unknown evidence")
			}
			if ev.File != "" && !IsFileAllowedForIssue(j, issue, ev.File) {
				return fmt.Errorf("verification cites evidence %q outside assigned scope", id)
			}
		}
	}
	return nil
}

func parseFirstTimestamp(content string) time.Time {
	formats := []string{
		"2006-01-02 15:04:05.000000",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.000000",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05",
		"2006/01/02 15:04:05",
	}
	lines := strings.SplitN(content, "\n", 5)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if len(line) < 19 {
			continue
		}
		for _, f := range formats {
			prefixLen := len(f)
			if len(line) >= prefixLen {
				if t, err := time.Parse(f, line[:prefixLen]); err == nil {
					return t
				}
			}
		}
	}
	return time.Time{}
}

func Complete(j *model.DiagnosisJob, runID, runtime string, f model.DiagnosisFinding, revision int, now time.Time) error {
	if j.IsSolo() {
		return CompleteSolo(j, runID, runtime, f, revision, now)
	}
	if j.Kind == "squad" {
		return CompleteSquad(j, runID, runtime, f, revision, now)
	}
	if f.Verdict == "insufficient" {
		SanitizeInsufficientFinding(&f)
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
	issue := Issue(j, r.IssueID)
	if revision != issue.MemoryRevision {
		return ErrConflict
	}
	if err := validateOperationCompletion(j, issue, f); err != nil {
		return err
	}
	f.SchedulingProblems = nil
	if issue.Kind == "synthesis" {
		applySchedulingGaps(j, &f)
	}
	if err := ValidateFinding(j, issue, f); err != nil {
		return err
	}
	// Dispatch follows the same lease-fenced path as the live verification tool.
	for _, follow := range f.Followups {
		if _, err := RequestVerification(j, runID, runtime, follow, now); err != nil {
			return err
		}
	}
	// Appending issues may reallocate the slice; reacquire the source pointer.
	issue = Issue(j, r.IssueID)
	if issue.Attempts >= 3 {
		closeOutstandingVerifications(j, issue.ID, now)
		if needsVerificationContinuation(j, issue, r) {
			issue.Unverified, issue.Error = true, "互证回复尚需复核，但发起者续跑预算已耗尽，需要人工核查"
			ReportProblem(j, issue, "verification_continuation_exhausted", "error", issue.Error, now)
		}
	}
	if issue.Kind == "synthesis" {
		applySchedulingGaps(j, &f)
	}
	r.Status, r.CompletedAt = "succeeded", now
	r.ResultHash = fingerprint
	issue.Result = &f
	issue.Memory = f.Memory
	issue.MemoryRevision++
	issue.Status, issue.Phase = "in_review", "awaiting_sre_review"
	// End this run and release its runtime slot while children execute. All
	// requesters (including component experts) resume on their original issue.
	if needsVerificationContinuation(j, issue, r) && issue.Attempts < 3 {
		issue.Status, issue.Phase, issue.QueuedAt = "todo", "waiting_verification", time.Time{}
		Event(j, issue.ID, "issue.waiting_verification", "等待互证结果后续跑当前 Issue")
	}
	publishVerificationReply(j, issue, now)
	if issue.Kind == "synthesis" {
		if issue.Status != "todo" {
			for i := range j.Issues {
				j.Issues[i].Status = "done"
				if !j.Issues[i].Unverified {
					j.Issues[i].Phase = "reviewed"
				}
			}
			Event(j, j.Issues[0].ID, "job.completed", f.Summary)
		}
	}
	if issue.Recovery != nil {
		issue.Recovery.State = "completed"
		issue.Recovery.RunID = runID
		issue.Recovery.LastError = ""
		issue.Recovery.UpdatedAt = now.UTC()
	}
	Event(j, issue.ID, "run.completed", f.Summary)
	return nil
}

func Fail(j *model.DiagnosisJob, runID, runtime, message string, now time.Time) error {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	r.Status, r.CompletedAt = "failed", now
	i := Issue(j, r.IssueID)
	if resumeWorkSlice(j, i, message, now) {
		return nil
	}
	i.LastSessionID = ""
	i.LastRuntimeID = ""
	i.Status, i.Phase, i.Error = "blocked", "execution_failed", message
	if model.IsInferenceBudgetError(errors.New(message)) {
		i.Phase = "inference_budget_exhausted"
	}
	pauseRecovery(i, message, now)
	ReportProblem(j, i, i.Phase, "warning", message, now)
	useFallback(j, i, now)
	syncSoloTurnFail(j, i.ID, message, i.Status == "blocked", now)
	Event(j, i.ID, "run.failed", message)
	return nil
}

func isUnrecoverableMissingData(errStr string) bool {
	lower := strings.ToLower(errStr)
	return strings.Contains(lower, "unrecoverable_missing_inputs") ||
		strings.Contains(lower, "authorized log files do not exist") ||
		strings.Contains(lower, "missing_log_files") ||
		strings.Contains(lower, "归档中不存在授权日志")
}

func useFallback(j *model.DiagnosisJob, i *model.DiagnosisIssue, now time.Time) {
	if i.Attempts >= 3 || isUnrecoverableMissingData(i.Error) || aicontext.IsPersistence(errors.New(i.Error)) || model.IsInferenceBudgetError(errors.New(i.Error)) {
		return
	}
	advanceRoute(j, i, now)
}

func Cancel(j *model.DiagnosisJob) error {
	if j.Issues[0].Status != "in_progress" && !((j.Kind == "squad" || j.Kind == "solo") && j.Issues[0].Status == "blocked") {
		return ErrConflict
	}
	for i := range j.Issues {
		if j.Issues[i].Status != "done" {
			j.Issues[i].Status = "cancelled"
			j.Issues[i].Phase = "cancelled"
		}
	}
	for i := range j.Runs {
		if j.Runs[i].Status == "running" {
			j.Runs[i].Status = "cancelled"
			j.Runs[i].CompletedAt = time.Now().UTC()
		}
	}
	syncSoloTurnCancel(j, time.Now().UTC())
	Event(j, j.Issues[0].ID, "job.cancelled", "用户取消任务")
	return nil
}
