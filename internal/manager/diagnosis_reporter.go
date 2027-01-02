package manager

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

const (
	reporterStageTimeout        = 10 * time.Minute
	reporterRuntimeOnlineWindow = 90 * time.Second
	reporterRunLeaseDuration    = 90 * time.Second
)

var (
	errReporterAlreadyRunning  = errors.New("报告专家正在生成中，请稍候")
	remoteReporterClaimTimeout = 30 * time.Second
)

type remoteReporterOutcome struct {
	Result    model.DiagnosisFinding
	Usage     model.DiagnosisUsage
	RuntimeID string
	Error     string
}

type remoteReporterRequest struct {
	jobID     string
	issueID   string
	runID     string
	agent     model.DiagnosisAgent
	task      diagnosis.Task
	claimed   bool
	runtimeID string
	claimedCh chan struct{}
	done      chan remoteReporterOutcome
}

// ValidateDOCXBytes verifies that data is a well-formed ZIP/OOXML container containing a non-empty word/document.xml entry.
func ValidateDOCXBytes(data []byte) error {
	if len(data) < 22 {
		return errors.New("docx payload too small or empty")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("invalid docx zip container: %w", err)
	}
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			if f.UncompressedSize64 == 0 {
				return errors.New("docx word/document.xml is empty")
			}
			return nil
		}
	}
	return errors.New("docx missing word/document.xml")
}

func runtimeMatchesReporterAgent(rt model.DiagnosisRuntime, agent model.DiagnosisAgent) bool {
	if !rt.Approved {
		return false
	}
	matched := false
	for _, id := range agent.RuntimeIDs {
		if strings.TrimSpace(id) == rt.ID {
			matched = true
			break
		}
	}
	if !matched && strings.TrimSpace(agent.RuntimeGroup) != "" {
		wantGroup := strings.TrimSpace(agent.RuntimeGroup)
		for _, g := range rt.AllGroups() {
			if strings.EqualFold(strings.TrimSpace(g), wantGroup) {
				matched = true
				break
			}
		}
	}
	if !matched {
		return false
	}
	if execID := strings.TrimSpace(agent.ExecutorID); execID != "" {
		found := false
		for _, cap := range rt.Agents {
			if cap.ID == execID && cap.Available {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *Server) hasEligibleOnlineReporterRuntime(agent model.DiagnosisAgent) bool {
	if s.store == nil {
		return false
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		return false
	}
	now := time.Now().UTC()
	for _, rt := range runtimes {
		if rt.LastSeen.IsZero() || now.Sub(rt.LastSeen) > reporterRuntimeOnlineWindow {
			continue
		}
		if runtimeMatchesReporterAgent(rt, agent) {
			return true
		}
	}
	return false
}

func (s *Server) hasRemoteReporterRun(runID string) bool {
	if runID == "" {
		return false
	}
	s.remoteReporterMu.Lock()
	_, ok := s.remoteReporterByRun[runID]
	s.remoteReporterMu.Unlock()
	return ok
}

func (s *Server) finishRemoteReporterRun(runID string, outcome remoteReporterOutcome) bool {
	if runID == "" {
		return false
	}
	s.remoteReporterMu.Lock()
	req, ok := s.remoteReporterByRun[runID]
	if ok {
		delete(s.remoteReporterByRun, runID)
	}
	s.remoteReporterMu.Unlock()
	if !ok || req == nil {
		return false
	}
	select {
	case req.done <- outcome:
	default:
	}
	return true
}

// claimRemoteReporterLocked pops the first pending remote reporter task eligible for rt.
// Caller must hold s.diagnosisMu (lock order: diagnosisMu -> remoteReporterMu).
func (s *Server) claimRemoteReporterLocked(rt model.DiagnosisRuntime) (*diagnosis.Task, error) {
	s.remoteReporterMu.Lock()
	defer s.remoteReporterMu.Unlock()
	if len(s.remoteReporterQueue) == 0 {
		return nil, nil
	}
	var chosenIdx = -1
	for idx, req := range s.remoteReporterQueue {
		if req != nil && !req.claimed && runtimeMatchesReporterAgent(rt, req.agent) {
			chosenIdx = idx
			break
		}
	}
	if chosenIdx < 0 {
		return nil, nil
	}
	req := s.remoteReporterQueue[chosenIdx]
	req.claimed = true
	req.runtimeID = rt.ID
	s.remoteReporterQueue = append(s.remoteReporterQueue[:chosenIdx], s.remoteReporterQueue[chosenIdx+1:]...)

	now := time.Now().UTC()
	var fencingEpoch uint64
	if active, epoch := s.isSchedulerActive(); active {
		fencingEpoch = epoch
	}
	if s.store != nil {
		if err := s.store.UpdateDiagnosis(req.jobID, func(j *model.DiagnosisJob) error {
			for idx := range j.Runs {
				if j.Runs[idx].ID == req.runID {
					j.Runs[idx].RuntimeID = rt.ID
					j.Runs[idx].LeaseUntil = now.Add(reporterRunLeaseDuration)
					if fencingEpoch > 0 {
						j.Runs[idx].FencingEpoch = fencingEpoch
					}
					return nil
				}
			}
			return diagnosis.ErrConflict
		}); err != nil {
			delete(s.remoteReporterByRun, req.runID)
			select {
			case req.done <- remoteReporterOutcome{RuntimeID: rt.ID, Error: err.Error()}:
			default:
			}
			return nil, nil
		}
	}
	taskCopy := req.task
	taskCopy.Run.RuntimeID = rt.ID
	taskCopy.Run.LeaseUntil = now.Add(reporterRunLeaseDuration)
	if fencingEpoch > 0 {
		taskCopy.Run.FencingEpoch = fencingEpoch
	}
	close(req.claimedCh)
	return &taskCopy, nil
}

func (s *Server) enqueueRemoteReporter(req *remoteReporterRequest) {
	s.remoteReporterMu.Lock()
	if s.remoteReporterByRun == nil {
		s.remoteReporterByRun = make(map[string]*remoteReporterRequest)
	}
	s.remoteReporterByRun[req.runID] = req
	s.remoteReporterQueue = append(s.remoteReporterQueue, req)
	s.remoteReporterMu.Unlock()
}

func (s *Server) dequeueRemoteReporter(req *remoteReporterRequest) {
	s.remoteReporterMu.Lock()
	delete(s.remoteReporterByRun, req.runID)
	for idx, cur := range s.remoteReporterQueue {
		if cur == req {
			s.remoteReporterQueue = append(s.remoteReporterQueue[:idx], s.remoteReporterQueue[idx+1:]...)
			break
		}
	}
	s.remoteReporterMu.Unlock()
}

func (s *Server) runReporterViaRemoteExecutor(
	ctx context.Context,
	job *model.DiagnosisJob,
	issue *model.DiagnosisIssue,
	agent *model.DiagnosisAgent,
	runID string,
	mediaItems []model.ChatMediaItem,
	policy *model.ReportDeliveryPolicy,
	baseFilename string,
) (artifacts []model.AnalysisArtifact, fallbackSkeleton string, warnings []string, usage model.DiagnosisUsage, runtimeID string, err error) {
	now := time.Now().UTC()
	deadline := now.Add(reporterStageTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	skills := diagnosis.ResolveTaskSkills(job, issue, *agent)
	hasBuiltinWordSkill := false
	for _, sk := range skills {
		if sk.ID == diagnosis.BuiltinWordReportSkillID {
			hasBuiltinWordSkill = true
			break
		}
	}
	if !hasBuiltinWordSkill {
		skills = append(skills, diagnosis.BuiltinWordReportSkill())
	}
	repCtx := diagnosis.BuildReporterContextPayload(job, issue, mediaItems, policy, baseFilename)
	task := diagnosis.Task{
		Kind:            "reporter",
		JobID:           job.ID,
		Issue:           *issue,
		Agent:           *agent,
		Symptom:         job.Symptom,
		ReportPolicy:    job.Config.ReportPolicy,
		Skills:          skills,
		Tools:           diagnosis.ReporterToolCatalog(),
		RemoteSandbox:   job.Config.UsesRemoteSandboxDefault(),
		ReporterContext: repCtx,
		Run: model.DiagnosisRun{
			ID:        runID,
			IssueID:   issue.ID,
			Status:    "running",
			StartedAt: now,
			Deadline:  deadline,
		},
	}
	if job.Squad != nil {
		task.SquadReportTemplate = job.Squad.ReportTemplate
	}
	if job.ArchiveID != "" && s.store != nil {
		if arc, aErr := s.store.GetArchive(job.ArchiveID); aErr == nil && arc != nil {
			task.SoftwareVersion = arc.SoftwareVersion
			task.DetectedVersions = arc.DetectedVersions
			if task.RemoteSandbox {
				if defImg, _ := s.store.GetDefaultSandboxImage(); defImg != nil {
					task.RemoteSandboxImage = defImg.RepoTag
				}
			}
		}
	}

	req := &remoteReporterRequest{
		jobID:     job.ID,
		issueID:   issue.ID,
		runID:     runID,
		agent:     *agent,
		task:      task,
		claimedCh: make(chan struct{}),
		done:      make(chan remoteReporterOutcome, 1),
	}
	s.enqueueRemoteReporter(req)
	defer s.dequeueRemoteReporter(req)
	s.notifyTaskAvailable()

	claimTimer := time.NewTimer(remoteReporterClaimTimeout)
	select {
	case <-req.claimedCh:
		claimTimer.Stop()
	case <-claimTimer.C:
		return nil, "", nil, usage, "", fmt.Errorf("remote reporter runtime claim timeout (%s)", remoteReporterClaimTimeout)
	case <-ctx.Done():
		claimTimer.Stop()
		return nil, "", nil, usage, "", ctx.Err()
	}

	var outcome remoteReporterOutcome
	select {
	case outcome = <-req.done:
	case <-ctx.Done():
		return nil, "", nil, usage, "", ctx.Err()
	}
	usage = outcome.Usage
	runtimeID = outcome.RuntimeID
	if strings.TrimSpace(outcome.Error) != "" {
		return nil, "", nil, usage, runtimeID, errors.New(strings.TrimSpace(outcome.Error))
	}

	// Materialize any inline OutputFiles that weren't materialized during HTTP complete callback (e.g., direct test calls).
	if len(outcome.Result.OutputFiles) > 0 && s.store != nil {
		if latest, gErr := s.store.GetDiagnosis(job.ID); gErr == nil && latest != nil {
			s.materializeFindingOutputFiles(latest, runID, issue.ID, runtimeID, &outcome.Result)
		}
	}

	freshJob, gErr := s.store.GetDiagnosis(job.ID)
	if gErr != nil || freshJob == nil {
		return nil, strings.TrimSpace(outcome.Result.Report), warnings, usage, runtimeID, errors.New("failed reloading job after remote reporter completion")
	}

	var badArtifactIDs []string
	var validArtifacts []model.AnalysisArtifact
	hasValidDOCX := false
	for _, art := range freshJob.Artifacts {
		if art.RunID != runID || (art.Status != "finalized" && art.Status != "verified") {
			continue
		}
		if strings.EqualFold(filepath.Ext(art.Filename), ".docx") {
			data, rErr := os.ReadFile(s.artifactDataPath(art.ID))
			if rErr != nil {
				warnings = append(warnings, fmt.Sprintf("读取远程报告 %s 失败: %v", art.Filename, rErr))
				badArtifactIDs = append(badArtifactIDs, art.ID)
				continue
			}
			if vErr := ValidateDOCXBytes(data); vErr != nil {
				warnings = append(warnings, fmt.Sprintf("远程报告 %s 格式校验未通过（已剔除）: %v", art.Filename, vErr))
				badArtifactIDs = append(badArtifactIDs, art.ID)
				continue
			}
			hasValidDOCX = true
		}
		validArtifacts = append(validArtifacts, art)
	}
	if len(badArtifactIDs) > 0 && s.store != nil {
		badSet := make(map[string]bool, len(badArtifactIDs))
		for _, id := range badArtifactIDs {
			badSet[id] = true
			_ = os.Remove(s.artifactDataPath(id))
			s.artifactJobIndex.Delete(id)
		}
		_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
			kept := make([]model.AnalysisArtifact, 0, len(j.Artifacts))
			for _, a := range j.Artifacts {
				if badSet[a.ID] {
					continue
				}
				kept = append(kept, a)
			}
			j.Artifacts = kept
			return nil
		})
	}

	wantDOCX := false
	for _, f := range policy.EffectiveFormats() {
		if f == "docx" {
			wantDOCX = true
			break
		}
	}
	skeleton := strings.TrimSpace(outcome.Result.Report)
	if len(validArtifacts) > 0 && (!wantDOCX || hasValidDOCX) {
		return validArtifacts, skeleton, warnings, usage, runtimeID, nil
	}
	if skeleton != "" {
		if wantDOCX && !hasValidDOCX {
			warnings = append(warnings, "远程报告专家未产出有效 .docx 文件，已使用其 Markdown 骨架通过内置渲染器生成")
		}
		return nil, skeleton, warnings, usage, runtimeID, nil
	}
	return nil, "", warnings, usage, runtimeID, errors.New("remote reporter returned neither valid report artifacts nor markdown content")
}

func normalizeReportFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(raw))
	switch f {
	case "", "docx", "md", "html":
		return f, nil
	default:
		return "", errors.New("不支持的报告格式，仅支持 docx / md / html")
	}
}

func findDiagnosisAgentForReporter(latestCfg *model.DiagnosisConfig, j *model.DiagnosisJob, agentID string) (model.DiagnosisAgent, bool) {
	id := strings.TrimSpace(agentID)
	if id == "" {
		return model.DiagnosisAgent{}, false
	}
	if latestCfg != nil {
		for _, ag := range latestCfg.Agents {
			if ag.ID == id {
				return ag, true
			}
		}
	}
	if j != nil {
		for _, ag := range j.Config.Agents {
			if ag.ID == id {
				return ag, true
			}
		}
	}
	return model.DiagnosisAgent{}, false
}

func resolveLatestSquadPolicy(latestCfg *model.DiagnosisConfig, j *model.DiagnosisJob) *model.ReportDeliveryPolicy {
	if latestCfg == nil || j == nil {
		return nil
	}
	var latestSquad *model.AgentSquad
	if !j.IsSolo() && j.Squad != nil {
		for i := range latestCfg.Squads {
			if latestCfg.Squads[i].ID == j.Squad.ID {
				latestSquad = &latestCfg.Squads[i]
				break
			}
		}
		if latestSquad == nil {
			latestSquad = j.Squad
		}
	}
	return diagnosis.ResolveReportDelivery(latestCfg, latestSquad, j.IsSolo())
}

// resolveReporterForRerun resolves the effective ReportDeliveryPolicy and reporter agent
// for rerunning the reporter stage on a historical done job without altering diagnosis state.
// Priority: explicit overrideAgentID -> job snapshot (agent refreshed from latestCfg) -> latest squad/global config.
func resolveReporterForRerun(latestCfg *model.DiagnosisConfig, j *model.DiagnosisJob, overrideAgentID, format string) (*model.ReportDeliveryPolicy, *model.DiagnosisAgent, error) {
	if j == nil {
		return nil, nil, errors.New("任务不存在")
	}
	var policy *model.ReportDeliveryPolicy
	overrideID := strings.TrimSpace(overrideAgentID)

	if overrideID != "" {
		if j.Config.ResolvedReportDelivery != nil {
			policy = j.Config.ResolvedReportDelivery.Clone()
		} else if latestPol := resolveLatestSquadPolicy(latestCfg, j); latestPol != nil {
			policy = latestPol.Clone()
		} else {
			policy = &model.ReportDeliveryPolicy{Formats: []string{"docx", "md"}}
		}
		policy.Enabled = true
		policy.ReporterAgentID = overrideID
	} else if j.Config.ResolvedReportDelivery != nil && j.Config.ResolvedReportDelivery.Enabled && strings.TrimSpace(j.Config.ResolvedReportDelivery.ReporterAgentID) != "" {
		policy = j.Config.ResolvedReportDelivery.Clone()
	} else {
		latestPol := resolveLatestSquadPolicy(latestCfg, j)
		if latestPol == nil || !latestPol.Enabled || strings.TrimSpace(latestPol.ReporterAgentID) == "" {
			return nil, nil, errors.New("当前任务及其所属小队/全局默认策略未绑定专职报告员，请先在【报告策略】或小队设置中启用并绑定报告专家")
		}
		policy = latestPol.Clone()
	}

	ag, ok := findDiagnosisAgentForReporter(latestCfg, j, policy.ReporterAgentID)
	if !ok {
		return nil, nil, fmt.Errorf("未找到已绑定的专职报告员（%s），请检查智能体配置", policy.ReporterAgentID)
	}

	if f := strings.ToLower(strings.TrimSpace(format)); f != "" {
		policy.Formats = []string{f}
	} else {
		policy.Formats = policy.EffectiveFormats()
	}
	return policy, &ag, nil
}

// prepareReporterRerun resolves the reporter policy/agent and prepares (or reuses) the
// single reporter issue on a done job. It strictly never modifies root diagnosis state,
// findings, evidence, or leader/member issues.
func (s *Server) prepareReporterRerun(jobID, overrideAgentID, format string) (repIssueID string, policy *model.ReportDeliveryPolicy, agent *model.DiagnosisAgent, err error) {
	if s.store == nil {
		return "", nil, nil, errors.New("存储服务不可用")
	}
	normFmt, fErr := normalizeReportFormat(format)
	if fErr != nil {
		return "", nil, nil, fErr
	}
	// Load global config BEFORE UpdateDiagnosis to avoid nested bbolt transactions.
	latestCfg, cfgErr := s.store.GetDiagnosisConfig()
	var latestCfgPtr *model.DiagnosisConfig
	if cfgErr == nil {
		latestCfgPtr = &latestCfg
	}

	var basePolicy *model.ReportDeliveryPolicy
	uErr := s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		if j == nil || len(j.Issues) == 0 {
			return errors.New("任务不存在")
		}
		if j.Issues[0].Status != "done" {
			return errors.New("仅诊断完成的任务支持调用专职报告员重新生成报告")
		}
		now := time.Now().UTC()
		var existingIdx = -1
		for idx := range j.Issues {
			if j.Issues[idx].Kind == model.IssueKindReporter {
				existingIdx = idx
				if j.Issues[idx].Status == "in_progress" && !j.Issues[idx].StartedAt.IsZero() && now.Sub(j.Issues[idx].StartedAt) < reporterStageTimeout {
					return errReporterAlreadyRunning
				}
				break
			}
		}

		resPol, resAgent, rErr := resolveReporterForRerun(latestCfgPtr, j, overrideAgentID, normFmt)
		if rErr != nil {
			return rErr
		}
		policy = resPol
		agent = resAgent

		// Preserve job default formats when caller only overrode a single format for this run.
		basePolicy = resPol.Clone()
		if normFmt != "" && j.Config.ResolvedReportDelivery != nil && len(j.Config.ResolvedReportDelivery.Formats) > 0 {
			basePolicy.Formats = append([]string(nil), j.Config.ResolvedReportDelivery.Formats...)
		} else if normFmt != "" {
			if lp := resolveLatestSquadPolicy(latestCfgPtr, j); lp != nil && len(lp.Formats) > 0 {
				basePolicy.Formats = append([]string(nil), lp.Formats...)
			}
		}
		basePolicy.Enabled = true
		basePolicy.ReporterAgentID = resAgent.ID
		j.Config.ResolvedReportDelivery = basePolicy

		// Upsert resolved reporter agent without touching any other historical agents.
		foundAgent := false
		for i := range j.Config.Agents {
			if j.Config.Agents[i].ID == resAgent.ID {
				j.Config.Agents[i] = *resAgent
				foundAgent = true
				break
			}
		}
		if !foundAgent {
			j.Config.Agents = append(j.Config.Agents, *resAgent)
		}

		if existingIdx >= 0 {
			iss := &j.Issues[existingIdx]
			iss.AgentID = resAgent.ID
			iss.Status = "todo"
			iss.Phase = "reporting"
			iss.Error = ""
			iss.QueuedAt = now
			repIssueID = iss.ID
			diagnosis.Event(j, iss.ID, "reporter.queued", fmt.Sprintf("已重新触发专职报告撰写阶段（agent=%s）", iss.AgentID))
		} else if iss, ok := diagnosis.SpawnReporterIssue(j, now); ok && iss != nil {
			repIssueID = iss.ID
		} else {
			return errors.New("无法创建报告撰写阶段")
		}
		return nil
	})
	if uErr != nil {
		return "", nil, nil, uErr
	}
	return repIssueID, policy, agent, nil
}

func (s *Server) startReporterRerunAsync(jobID, overrideAgentID, format string, notifyOrigin *model.ChatInboundRequest) (*model.DiagnosisAgent, error) {
	repIssueID, policy, agent, err := s.prepareReporterRerun(jobID, overrideAgentID, format)
	if err != nil {
		return nil, err
	}
	var originCopy *model.ChatInboundRequest
	if notifyOrigin != nil {
		cp := *notifyOrigin
		originCopy = &cp
		s.refreshJobChatOrigin(jobID, cp)
	}
	model.SafeGo("reporter_rerun_"+jobID, func() {
		ctx, cancel := context.WithTimeout(context.Background(), reporterStageTimeout)
		defer cancel()
		_, _, runErr := s.runReporterIssue(ctx, jobID, repIssueID, policy, originCopy)
		if runErr != nil && originCopy != nil && strings.TrimSpace(originCopy.Channel) != "" && strings.TrimSpace(originCopy.GroupID) != "" {
			ev := &model.ChatOutboundEvent{
				EventID:          diagnosis.ID("cev-"),
				Channel:          strings.TrimSpace(originCopy.Channel),
				GroupID:          strings.TrimSpace(originCopy.GroupID),
				ThreadID:         strings.TrimSpace(originCopy.ThreadID),
				ReplyToMessageID: strings.TrimSpace(originCopy.MessageID),
				MentionUserIDs:   []string{strings.TrimSpace(originCopy.SenderID)},
				JobID:            jobID,
				Status:           "report_failed",
				Title:            "报告重新生成失败",
				Text:             fmt.Sprintf("⚠️ [%s] 报告专家重新生成报告失败：%v（原诊断结论未受影响）", jobID, runErr),
				WebURL:           s.chatWebURL("job", jobID),
				CreatedAt:        time.Now().UTC(),
			}
			if _, aErr := s.store.AppendChatOutboundEvent(ev); aErr == nil {
				s.notifyChatOutbound()
			} else {
				log.Printf("[Reporter] append report_failed outbound event failed job=%s: %v", jobID, aErr)
			}
		}
	})
	return agent, nil
}

func (s *Server) maybeStartReporterAsync(job *model.DiagnosisJob) {
	if job == nil || s.store == nil || len(job.Issues) == 0 || job.Issues[0].Status != "done" {
		return
	}
	policy := job.Config.ResolvedReportDelivery
	if policy == nil || !policy.Enabled || strings.TrimSpace(policy.ReporterAgentID) == "" {
		return
	}
	var spawnedIssueID string
	err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		if iss, ok := diagnosis.SpawnReporterIssue(j, time.Now().UTC()); ok && iss != nil {
			spawnedIssueID = iss.ID
		}
		return nil
	})
	if err != nil || spawnedIssueID == "" {
		return
	}
	jobID := job.ID
	issueID := spawnedIssueID
	model.SafeGo("reporter_stage_"+jobID, func() {
		ctx, cancel := context.WithTimeout(context.Background(), reporterStageTimeout)
		defer cancel()
		s.executeReporterIssue(ctx, jobID, issueID)
	})
}

func (s *Server) executeReporterIssue(ctx context.Context, jobID, issueID string) {
	_, _, _ = s.runReporterIssue(ctx, jobID, issueID, nil, nil)
}

func (s *Server) runReporterIssue(ctx context.Context, jobID, issueID string, policyOverride *model.ReportDeliveryPolicy, notifyOrigin *model.ChatInboundRequest) ([]model.AnalysisArtifact, []string, error) {
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		if err == nil {
			err = errors.New("任务不存在")
		}
		return nil, nil, err
	}
	issue := diagnosis.Issue(job, issueID)
	if issue == nil || !diagnosis.IsReporterIssue(issue) {
		return nil, nil, errors.New("报告阶段不存在")
	}
	policy := policyOverride
	if policy == nil {
		policy = job.Config.ResolvedReportDelivery
	}
	if policy == nil || !policy.Enabled {
		return nil, nil, errors.New("报告投递策略未启用")
	}
	agent := diagnosis.Agent(job, issue.AgentID)
	if agent.ID == "" {
		reason := fmt.Sprintf("reporter agent %q not found", issue.AgentID)
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			diagnosis.FailReporterIssue(j, issueID, reason, time.Now().UTC())
			return nil
		})
		return nil, nil, errors.New(reason)
	}

	startTime := time.Now().UTC()
	runID := diagnosis.ID("run-")
	_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		iss := diagnosis.Issue(j, issueID)
		if iss == nil {
			return nil
		}
		iss.Status = "in_progress"
		iss.StartedAt = startTime
		j.Runs = append(j.Runs, model.DiagnosisRun{
			ID:        runID,
			IssueID:   issueID,
			RuntimeID: "reporter-manager",
			Status:    "running",
			StartedAt: startTime,
			Deadline:  startTime.Add(reporterStageTimeout),
		})
		return nil
	})

	var mediaItems []model.ChatMediaItem
	if job.ArchiveID != "" {
		if arc, aErr := s.store.GetArchive(job.ArchiveID); aErr == nil && arc != nil {
			if m, mErr := s.loadArchiveChatMediaManifest(ctx, arc); mErr == nil && m != nil {
				mediaItems = m.Items
			}
		}
	}

	var extraWarnings []string
	var skeletonMD string
	var usage model.DiagnosisUsage
	var llmErr error

	if agent.Executor == "remote" {
		if !s.hasEligibleOnlineReporterRuntime(agent) {
			extraWarnings = append(extraWarnings, "绑定的远程报告执行器当前无在线节点，已自动降级为内置报告渲染")
			log.Printf("[Reporter] job=%s issue=%s remote agent=%s has no online runtime; falling back to built-in", jobID, issueID, agent.ID)
		} else {
			baseFilename := "diagnosis_report_" + sanitizeReportFilenameToken(job.ID)
			remArts, remSkeleton, remWarnings, remUsage, remRT, remErr := s.runReporterViaRemoteExecutor(ctx, job, issue, &agent, runID, mediaItems, policy, baseFilename)
			usage.PromptTokens += remUsage.PromptTokens
			usage.CompletionTokens += remUsage.CompletionTokens
			usage.TotalTokens += remUsage.TotalTokens
			extraWarnings = append(extraWarnings, remWarnings...)
			if remErr == nil && len(remArts) > 0 {
				_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
					now := time.Now().UTC()
					for idx := range j.Runs {
						if j.Runs[idx].ID == runID {
							j.Runs[idx].Status = "done"
							if remRT != "" {
								j.Runs[idx].RuntimeID = remRT
							}
							j.Runs[idx].CompletedAt = now
							j.Runs[idx].Usage = usage
							break
						}
					}
					diagnosis.CompleteReporterIssue(j, issueID, remSkeleton, extraWarnings, len(remArts), now)
					return nil
				})
				if updatedJob, e := s.store.GetDiagnosis(jobID); e == nil && updatedJob != nil {
					s.notifyChatReportReadyTo(updatedJob, remArts, extraWarnings, nil, notifyOrigin)
				}
				return remArts, extraWarnings, nil
			}
			if remErr == nil && strings.TrimSpace(remSkeleton) != "" {
				skeletonMD = remSkeleton
			} else {
				reason := "remote reporter returned empty output"
				if remErr != nil {
					reason = remErr.Error()
				}
				extraWarnings = append(extraWarnings, fmt.Sprintf("远程报告执行器未完成（%s），已自动降级为内置报告渲染", reason))
				log.Printf("[Reporter] job=%s issue=%s remote agent=%s failed (%s); falling back to built-in", jobID, issueID, agent.ID, reason)
			}
		}
	}

	if strings.TrimSpace(skeletonMD) == "" {
		prompt := diagnosis.BuildReporterPrompt(job, issue, mediaItems, policy)
		systemPrompt := diagnosis.ReporterSystemPrompt
		if s.reporterCompleter != nil {
			var u model.DiagnosisUsage
			skeletonMD, u, llmErr = s.reporterCompleter(ctx, job.Owner, &agent, systemPrompt, prompt)
			usage.PromptTokens += u.PromptTokens
			usage.CompletionTokens += u.CompletionTokens
			usage.TotalTokens += u.TotalTokens
		} else if s.aiSvc != nil {
			selector := ai.ModelSelector{
				ModelGroup: agent.ModelGroup,
				ModelIDs:   append([]string(nil), agent.ModelIDs...),
			}
			var u ai.TokenUsage
			skeletonMD, _, u, llmErr = s.aiSvc.CompleteDiagnosisStreamWithSelector(ctx, job.Owner, selector, systemPrompt, prompt, nil)
			usage.PromptTokens += u.PromptTokens
			usage.CompletionTokens += u.CompletionTokens
			usage.TotalTokens += u.TotalTokens
		} else {
			llmErr = errors.New("no AI service configured for reporter stage")
		}
	}

	if llmErr != nil || strings.TrimSpace(skeletonMD) == "" {
		reason := "reporter returned empty output"
		if llmErr != nil {
			reason = llmErr.Error()
		}
		log.Printf("[Reporter] job=%s issue=%s degraded to original report: %s", jobID, issueID, reason)
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			now := time.Now().UTC()
			for idx := range j.Runs {
				if j.Runs[idx].ID == runID {
					j.Runs[idx].Status = "failed"
					j.Runs[idx].Output = reason
					j.Runs[idx].CompletedAt = now
					j.Runs[idx].Usage = usage
					break
				}
			}
			diagnosis.FailReporterIssue(j, issueID, reason, now)
			return nil
		})
		return nil, nil, errors.New(reason)
	}

	freshJob, gErr := s.store.GetDiagnosis(jobID)
	if gErr != nil || freshJob == nil {
		if gErr == nil {
			gErr = errors.New("任务不存在")
		}
		return nil, nil, gErr
	}
	created, warnings, refImageIDs, hErr := s.hydrateAndPersistJobReports(ctx, freshJob, issueID, skeletonMD, policy)
	if len(extraWarnings) > 0 {
		warnings = append(extraWarnings, warnings...)
	}
	if hErr != nil {
		log.Printf("[Reporter] job=%s issue=%s hydration failed: %v", jobID, issueID, hErr)
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			now := time.Now().UTC()
			for idx := range j.Runs {
				if j.Runs[idx].ID == runID {
					j.Runs[idx].Status = "failed"
					j.Runs[idx].Output = hErr.Error()
					j.Runs[idx].CompletedAt = now
					j.Runs[idx].Usage = usage
					break
				}
			}
			diagnosis.FailReporterIssue(j, issueID, hErr.Error(), now)
			return nil
		})
		return nil, nil, hErr
	}

	_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		now := time.Now().UTC()
		for idx := range j.Runs {
			if j.Runs[idx].ID == runID {
				j.Runs[idx].Status = "done"
				j.Runs[idx].CompletedAt = now
				j.Runs[idx].Usage = usage
				break
			}
		}
		diagnosis.CompleteReporterIssue(j, issueID, skeletonMD, warnings, len(created), now)
		return nil
	})

	if updatedJob, e := s.store.GetDiagnosis(jobID); e == nil && updatedJob != nil {
		s.notifyChatReportReadyTo(updatedJob, created, warnings, refImageIDs, notifyOrigin)
	}
	return created, warnings, nil
}

// notifyChatReportReady emits a follow-up IM notification when hydrated report artifacts
// are ready, flagging the primary report (and up to 3 referenced images in
// summary_images_file mode) for native IM delivery when policy permits.
func (s *Server) notifyChatReportReady(job *model.DiagnosisJob, artifacts []model.AnalysisArtifact, warnings []string, refImageIDs []string) {
	s.notifyChatReportReadyTo(job, artifacts, warnings, refImageIDs, nil)
}

func (s *Server) notifyChatReportReadyTo(job *model.DiagnosisJob, artifacts []model.AnalysisArtifact, warnings []string, refImageIDs []string, overrideOrigin *model.ChatInboundRequest) {
	if job == nil || len(artifacts) == 0 || s.store == nil {
		return
	}
	ch := strings.TrimSpace(job.ExternalChannel)
	gid := strings.TrimSpace(job.ExternalGroupID)
	tid := strings.TrimSpace(job.ExternalThreadID)
	replyToMsgID := strings.TrimSpace(job.ExternalMessageID)
	mentionUsers := []string{job.Owner}
	if overrideOrigin != nil && strings.TrimSpace(overrideOrigin.Channel) != "" && strings.TrimSpace(overrideOrigin.GroupID) != "" {
		ch = strings.TrimSpace(overrideOrigin.Channel)
		gid = strings.TrimSpace(overrideOrigin.GroupID)
		tid = strings.TrimSpace(overrideOrigin.ThreadID)
		replyToMsgID = strings.TrimSpace(overrideOrigin.MessageID)
		if strings.TrimSpace(overrideOrigin.SenderID) != "" {
			mentionUsers = []string{strings.TrimSpace(overrideOrigin.SenderID)}
		}
	}
	if ch == "" || gid == "" {
		return
	}

	policy := job.Config.ResolvedReportDelivery
	imMode := "link_only"
	maxBytes := int64(20) * 1024 * 1024
	if policy != nil {
		imMode = policy.EffectiveIMDeliveryMode()
		maxBytes = int64(policy.EffectiveMaxIMFileSizeMB()) * 1024 * 1024
	}
	// Explicit IM report generation/rerun requests deliver the primary file attachment even when default policy is link_only.
	if overrideOrigin != nil && imMode == "link_only" {
		imMode = "file_attachment"
	}

	newIDs := make(map[string]struct{}, len(artifacts))
	for _, a := range artifacts {
		newIDs[a.ID] = struct{}{}
	}
	allLinks := s.buildChatArtifactLinks(job)
	reportLinks := make([]model.ChatArtifactLink, 0, len(artifacts))
	bestIdx := -1
	bestRank := 100
	for _, l := range allLinks {
		if _, ok := newIDs[l.ArtifactID]; !ok {
			continue
		}
		l.DeliverToIM = false
		l.MediaKind = ""
		if imMode == "file_attachment" || imMode == "summary_images_file" {
			if maxBytes <= 0 || l.SizeBytes <= maxBytes {
				if rank := reportFormatPreferenceRank(l.Filename); rank < bestRank {
					bestRank = rank
					bestIdx = len(reportLinks)
				}
			}
		}
		reportLinks = append(reportLinks, l)
	}
	if bestIdx >= 0 {
		reportLinks[bestIdx].DeliverToIM = true
		reportLinks[bestIdx].MediaKind = "file"
	}

	// Optionally attach up to 3 referenced chat images in summary_images_file mode.
	var imgLinks []model.ChatArtifactLink
	if imMode == "summary_images_file" && len(refImageIDs) > 0 && strings.TrimSpace(job.ArchiveID) != "" {
		if arc, err := s.store.GetArchive(job.ArchiveID); err == nil && arc != nil {
			if manifest, mErr := s.loadArchiveChatMediaManifest(context.Background(), arc); mErr == nil && manifest != nil {
				byID := make(map[string]model.ChatMediaItem, len(manifest.Items))
				for _, it := range manifest.Items {
					byID[it.ImageID] = it
				}
				seen := make(map[string]struct{})
				for _, imgID := range refImageIDs {
					if len(imgLinks) >= 3 {
						break
					}
					if _, dup := seen[imgID]; dup {
						continue
					}
					seen[imgID] = struct{}{}
					it, ok := byID[imgID]
					if !ok || (maxBytes > 0 && it.SizeBytes > maxBytes) {
						continue
					}
					fname := strings.TrimSpace(it.OriginalName)
					if fname == "" {
						parts := strings.Split(it.RelPath, "/")
						fname = parts[len(parts)-1]
					}
					imgLinks = append(imgLinks, model.ChatArtifactLink{
						ArtifactID:  it.ImageID,
						Filename:    fname,
						FileType:    "image",
						SizeBytes:   it.SizeBytes,
						DownloadURL: s.chatWebURL("job", job.ID),
						DeliverToIM: true,
						MediaKind:   "image",
						GatewayPath: fmt.Sprintf("/api/chat/v1/jobs/%s/media/%s", url.PathEscape(job.ID), url.PathEscape(it.ImageID)),
						SHA256:      it.SHA256,
					})
				}
			}
		}
	}

	outArtifacts := append(append([]model.ChatArtifactLink(nil), reportLinks...), imgLinks...)
	title := strings.TrimSpace(job.Symptom)
	if title == "" {
		title = job.ID
	}
	webURL := s.chatWebURL("job", job.ID)
	lines := []string{fmt.Sprintf("📝 [%s] 完整诊断报告已生成：%s", job.ID, title)}
	if len(warnings) > 0 {
		lines = append(lines, fmt.Sprintf("注：报告水合含 %d 条提示（可在详情中查看）", len(warnings)))
	}
	if sec := formatChatArtifactSection(reportLinks); sec != "" {
		lines = append(lines, sec)
	}
	if webURL != "" {
		lines = append(lines, "详情："+webURL)
	}

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   ch,
		GroupID:   gid,
		ThreadID:  tid,
		JobID:     job.ID,
		Owner:     job.Owner,
		CreatedAt: time.Now().UTC(),
	})

	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          ch,
		GroupID:          gid,
		ThreadID:         tid,
		ReplyToMessageID: replyToMsgID,
		MentionUserIDs:   mentionUsers,
		JobID:            job.ID,
		BindingID:        bindingID,
		Status:           "report_ready",
		Title:            title,
		Text:             truncateChatText(strings.Join(lines, "\n"), 3200),
		WebURL:           webURL,
		Artifacts:        outArtifacts,
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
	} else {
		log.Printf("[Reporter] append report_ready outbound event failed job=%s: %v", job.ID, err)
	}
}

func (s *Server) handleDiagnosisReportRender(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, u *model.User) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if j == nil || len(j.Issues) == 0 {
		http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	var body struct {
		Format          string `json:"format,omitempty"`
		RerunReporter   bool   `json:"rerun_reporter,omitempty"`
		ReporterAgentID string `json:"reporter_agent_id,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if qf := strings.TrimSpace(r.URL.Query().Get("format")); qf != "" && body.Format == "" {
		body.Format = qf
	}
	if qa := strings.TrimSpace(r.URL.Query().Get("reporter_agent_id")); qa != "" && body.ReporterAgentID == "" {
		body.ReporterAgentID = qa
	}
	if strings.EqualFold(r.URL.Query().Get("rerun_reporter"), "true") {
		body.RerunReporter = true
	}

	if body.RerunReporter {
		if !canManageSquadTask(u, j) {
			http.Error(w, "仅管理员和任务创建者可以重新运行报告员", http.StatusForbidden)
			return
		}
		if j.Issues[0].Status != "done" {
			http.Error(w, "仅诊断完成的任务支持生成专职报告", http.StatusBadRequest)
			return
		}
		repIssueID, policy, agent, err := s.prepareReporterRerun(j.ID, body.ReporterAgentID, body.Format)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errReporterAlreadyRunning) {
				status = http.StatusConflict
			}
			http.Error(w, err.Error(), status)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reporterStageTimeout)
		defer cancel()
		created, warnings, runErr := s.runReporterIssue(ctx, j.ID, repIssueID, policy, nil)
		if runErr != nil {
			http.Error(w, "报告专家重新生成失败: "+runErr.Error(), http.StatusBadGateway)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"ok":                  true,
			"job_id":              j.ID,
			"rerun_reporter":      true,
			"reporter_agent_id":   agent.ID,
			"reporter_agent_name": agent.Name,
			"artifacts":           created,
			"warnings":            warnings,
		})
		return
	}

	// Deterministic re-render from existing reporter skeleton (if any), falling back to root report.
	skeleton := ""
	repIssueID := j.Issues[0].ID
	for idx := range j.Issues {
		if j.Issues[idx].Kind == model.IssueKindReporter && j.Issues[idx].Result != nil && strings.TrimSpace(j.Issues[idx].Result.Report) != "" {
			skeleton = j.Issues[idx].Result.Report
			repIssueID = j.Issues[idx].ID
			break
		}
	}
	if skeleton == "" && j.Issues[0].Result != nil {
		skeleton = strings.TrimSpace(j.Issues[0].Result.Report)
		if skeleton == "" {
			skeleton = strings.TrimSpace(j.Issues[0].Result.Summary)
		}
	}
	if skeleton == "" {
		http.Error(w, "任务尚无可用于渲染的报告内容", http.StatusBadRequest)
		return
	}

	policy := j.Config.ResolvedReportDelivery.Clone()
	if policy == nil {
		policy = &model.ReportDeliveryPolicy{}
	}
	normFmt, fErr := normalizeReportFormat(body.Format)
	if fErr != nil {
		http.Error(w, fErr.Error(), http.StatusBadRequest)
		return
	}
	if normFmt != "" {
		policy.Formats = []string{normFmt}
	}
	created, warnings, _, err := s.hydrateAndPersistJobReports(r.Context(), j, repIssueID, skeleton, policy)
	if err != nil {
		http.Error(w, "报告渲染失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"ok":        true,
		"job_id":    j.ID,
		"artifacts": created,
		"warnings":  warnings,
	})
}
