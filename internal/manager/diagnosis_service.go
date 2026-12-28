package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func logDiagnosisProblems(jobID string, problems []model.DiagnosisProblem) {
	for _, problem := range problems {
		log.Printf("[Diagnosis] job=%s issue=%s code=%s severity=%s message=%q", jobID, problem.IssueID, problem.Code, problem.Severity, problem.Message)
	}
}

func (s *Server) updateDiagnosisWithProblems(jobID string, mutate func(*model.DiagnosisJob) error) error {
	var problems []model.DiagnosisProblem
	err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		count := len(job.Problems)
		if err := mutate(job); err != nil {
			return err
		}
		problems = append(problems, job.Problems[count:]...)
		return nil
	})
	if err == nil {
		logDiagnosisProblems(jobID, problems)
	}
	return err
}

func (s *Server) updateDiagnosisBatchedWithProblems(jobID string, mutate func(*model.DiagnosisJob) error) error {
	var problems []model.DiagnosisProblem
	err := s.store.UpdateDiagnosisBatched(jobID, func(job *model.DiagnosisJob) error {
		count := len(job.Problems)
		if err := mutate(job); err != nil {
			return err
		}
		problems = append(problems, job.Problems[count:]...)
		return nil
	})
	if err == nil {
		logDiagnosisProblems(jobID, problems)
	}
	return err
}

// All scheduler admission and runtime updates share this lock. bbolt provides
// atomic per-job mutations; this lock also enforces runtime capacity across jobs.
func (s *Server) claimDiagnosis(runtime string) (*diagnosis.Task, error) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	return s.claimDiagnosisLocked(runtime)
}

// ErrStandbyNode is returned when a non-active HA manager refuses scheduling mutations.
var ErrStandbyNode = errors.New("HA standby node cannot schedule tasks")

func (s *Server) isSchedulerActive() (bool, uint64) {
	if s.cfg == nil || s.cfg.HAMode == "" || s.cfg.HAMode == "standalone" || s.ha == nil {
		return true, 0
	}
	return s.ha.IsActive(), s.ha.FencingEpoch()
}

func (s *Server) claimDiagnosisLocked(runtime string) (*diagnosis.Task, error) {
	active, fencingEpoch := s.isSchedulerActive()
	if !active {
		return nil, ErrStandbyNode
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		return nil, err
	}
	var capabilities []string
	if runtime != "builtin" && !strings.HasPrefix(runtime, "builtin/") {
		approved := false
		for _, rt := range runtimes {
			if rt.ID == runtime && rt.Approved {
				approved = true
				for _, a := range rt.Agents {
					if a.Available {
						capabilities = append(capabilities, a.ID)
					}
				}
			}
		}
		if !approved {
			return nil, errors.New("runtime approval revoked")
		}
	}
	jobs, err := s.store.ListActiveDiagnoses()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	globalAutopilotCap := 0
	maxRunning := (model.DiagnosisConfig{}).GetGlobalMaxRunningJobs()
	if cfg, cErr := s.store.GetDiagnosisConfig(); cErr == nil {
		globalAutopilotCap = cfg.GetMaxConcurrentAutopilotRuns()
		maxRunning = cfg.GetGlobalMaxRunningJobs()
	}
	if s.promoteQueuedDiagnosesLocked(jobs, maxRunning, now) {
		s.notifyTaskAvailable()
	}
	jobs = OrderJobsForClaim(jobs, s.fairServeCursor)
	globalAgentUsage := diagnosis.CountActiveAgentRuns(jobs, now)
	needsMaintenance := s.lastMaintainedAt.IsZero() || now.Sub(s.lastMaintainedAt) >= 2*time.Second
	if !needsMaintenance {
		for idx := range jobs {
			j := &jobs[idx]
			for _, r := range j.Runs {
				if r.Status == "running" && (!now.Before(r.LeaseUntil) || !now.Before(r.Deadline)) {
					needsMaintenance = true
					break
				}
			}
			if needsMaintenance {
				break
			}
			if len(j.Issues) > 0 && j.Issues[0].Status == "in_progress" {
				for _, iss := range j.Issues[1:] {
					if iss.Status == "blocked" || (iss.Status == "todo" && !iss.QueuedAt.IsZero() && now.Sub(iss.QueuedAt) >= 30*time.Second) {
						needsMaintenance = true
						break
					}
				}
			}
			if needsMaintenance {
				break
			}
		}
	}
	if needsMaintenance {
		if err = s.maintainActiveDiagnosesLocked(jobs, runtimes, now, globalAgentUsage); err != nil {
			return nil, err
		}
		s.lastMaintainedAt = now
		// Recompute ledger after reaping expired leases and maintaining queues.
		globalAgentUsage = diagnosis.CountActiveAgentRuns(jobs, now)
	}
	activeSquadJobs := diagnosis.CountActiveSquadJobs(jobs, now)
	activeAutopilotRuns := 0
	for _, j := range jobs {
		if j.AutopilotID == "" {
			continue
		}
		for _, r := range j.Runs {
			if r.Status == "running" && now.Before(r.LeaseUntil) && now.Before(r.Deadline) {
				activeAutopilotRuns++
			}
		}
	}
	var callingRT *model.DiagnosisRuntime
	for _, rt := range runtimes {
		if rt.ID == runtime {
			callingRT = &rt
			break
		}
	}

	maxConcurrency := 1
	if callingRT != nil && callingRT.HostCapability != nil && callingRT.HostCapability.MaxConcurrency > 0 {
		maxConcurrency = callingRT.HostCapability.MaxConcurrency
	}

	activeCount := s.activeModelClaims(runtime)
	for _, j := range jobs {
		if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
			continue
		}
		for _, r := range j.Runs {
			if r.RuntimeID == runtime && r.Status == "running" {
				activeCount++
			}
		}
	}
	if activeCount >= maxConcurrency {
		return nil, nil
	}
	for idx := range jobs {
		j := &jobs[idx]
		if len(j.Issues) > 0 && j.Issues[0].Status == "queued" {
			continue
		}
		if j.AutopilotID != "" {
			apCap := globalAutopilotCap
			if apCap <= 0 || j.Config.MaxConcurrentAutopilotRuns > 0 {
				apCap = j.Config.GetMaxConcurrentAutopilotRuns()
			}
			if activeAutopilotRuns >= apCap {
				continue
			}
		}
		if j.Config.InferenceBudget != nil && callingRT != nil {
			var supported []string
			for _, cap := range callingRT.Agents {
				if cap.ContextProtocolVersion >= diagnosis.InferenceBudgetVersion && cap.Available {
					supported = append(supported, cap.ID)
				}
			}
			if len(supported) == 0 {
				continue
			}
		}
		owner, err := s.diagnosisOwner(j)
		if err != nil {
			continue
		}
		jobCapabilities := capabilities
		if j.Config.InferenceBudget != nil && callingRT != nil {
			jobCapabilities = []string{}
			for _, cap := range callingRT.Agents {
				if cap.ContextProtocolVersion >= diagnosis.InferenceBudgetVersion && cap.Available {
					jobCapabilities = append(jobCapabilities, cap.ID)
				}
			}
		}
		var callingRTGroups []string
		if callingRT != nil {
			callingRTGroups = callingRT.AllGroups()
		}
		claimOpts := diagnosis.ClaimOptions{
			GlobalAgentUsage:      globalAgentUsage,
			GlobalSquadActiveJobs: activeSquadJobs,
			FencingEpoch:          fencingEpoch,
		}
		// Probe on the detached snapshot to avoid writing idle jobs every poll.
		r, e := diagnosis.ClaimWithOptions(j, runtime, callingRTGroups, now, maxConcurrency, claimOpts, jobCapabilities)
		if e != nil {
			if e == diagnosis.ErrConflict {
				continue
			}
			return nil, e
		}
		if r == nil {
			continue
		}
		if j.Config.InferenceBudget != nil && callingRT != nil && !diagnosis.RuntimeSupportsBudget(*callingRT, diagnosis.Agent(j, diagnosis.Issue(j, r.IssueID).AgentID).ExecutorID) {
			continue
		}
		var task *diagnosis.Task
		var claimedAgentID string
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			r, e := diagnosis.ClaimWithOptions(job, runtime, callingRTGroups, now, maxConcurrency, claimOpts, jobCapabilities)
			if e != nil {
				return e
			}
			if r == nil {
				return diagnosis.ErrConflict
			}
			if iss := diagnosis.Issue(job, r.IssueID); iss != nil {
				claimedAgentID = iss.AgentID
			}
			t := diagnosis.MakeTask(job, *r)
			if job.ArchiveID != "" {
				if arc, aErr := s.store.GetArchive(job.ArchiveID); aErr == nil && arc != nil {
					t.SoftwareVersion = arc.SoftwareVersion
					t.DetectedVersions = arc.DetectedVersions
					if t.RemoteSandbox {
						if defImg, _ := s.store.GetDefaultSandboxImage(); defImg != nil {
							t.RemoteSandboxImage = defImg.RepoTag
						}
						ready := false
						if isRemoteWorkerArchive(arc) {
							if n, nErr := s.store.GetNode(arc.StorageNodeID); nErr == nil && n != nil && n.SandboxStatus != nil && n.SandboxStatus.DockerAvailable {
								if n.SandboxStatus.DefaultImage != "" || t.RemoteSandboxImage != "" {
									ready = true
								}
							}
						} else {
							st := s.sandboxManager().Status(context.Background())
							if st.DockerAvailable && (st.DefaultImage != "" || t.RemoteSandboxImage != "") {
								ready = true
							}
						}
						if !ready && strings.ToLower(strings.TrimSpace(job.Config.DataAccessMode)) != "remote_only" {
							t.RemoteSandbox = false
						}
					}
				}
			}
			if job.Kind != "squad" && job.Kind != "solo" {
				t.Tools = diagnosisToolsForOwner(owner)
			}
			task = &t
			return nil
		})
		if err != nil {
			if err == diagnosis.ErrConflict {
				continue
			}
			return nil, err
		}
		if claimedAgentID != "" {
			globalAgentUsage[claimedAgentID]++
		}
		if j.AutopilotID != "" {
			activeAutopilotRuns++
		}
		if s.fairServeCursor == nil {
			s.fairServeCursor = make(map[string]uint64)
		}
		s.fairServeSeq++
		s.fairServeCursor[FairQueueKey(*j)] = s.fairServeSeq
		return task, nil
	}
	return nil, nil
}

func (s *Server) maintainActiveDiagnosesLocked(jobs []model.DiagnosisJob, runtimes []model.DiagnosisRuntime, now time.Time, globalAgentUsage map[string]int) error {
	for idx := range jobs {
		j := &jobs[idx]
		if len(j.Issues) == 0 {
			continue
		}
		expired := false
		for _, r := range j.Runs {
			if r.Status == "running" && (!now.Before(r.LeaseUntil) || !now.Before(r.Deadline)) {
				expired = true
				break
			}
		}
		if j.Issues[0].Status != "in_progress" {
			if j.Issues[0].Status == "blocked" && expired {
				if err := s.updateDiagnosisWithProblems(j.ID, func(job *model.DiagnosisJob) error {
					diagnosis.Reap(job, now)
					return nil
				}); err != nil {
					return err
				}
				fresh, e := s.store.GetDiagnosis(j.ID)
				if e != nil {
					return e
				}
				jobs[idx] = *fresh
			}
			continue
		}
		curJob := jobs[idx]
		prevRootStatus := curJob.Issues[0].Status
		unavailable := func(agent model.DiagnosisAgent) string {
			if _, ownerErr := s.diagnosisOwner(&curJob); ownerErr != nil {
				return "任务权限或关联归档校验未通过：" + ownerErr.Error()
			}
			return diagnosis.RuntimeUnavailableForConfig(curJob.Config, agent, runtimes, now)
		}
		if expired {
			diagnosis.Reap(j, now)
		}
		if diagnosis.MaintainQueuesWithGlobalUsage(j, now, unavailable, globalAgentUsage) || expired {
			if err := s.updateDiagnosisWithProblems(j.ID, func(job *model.DiagnosisJob) error {
				diagnosis.Reap(job, now)
				diagnosis.MaintainQueuesWithGlobalUsage(job, now, unavailable, globalAgentUsage)
				return nil
			}); err != nil {
				return err
			}
			fresh, e := s.store.GetDiagnosis(j.ID)
			if e != nil {
				return e
			}
			jobs[idx] = *fresh
			if len(fresh.Issues) > 0 && fresh.Issues[0].Status != prevRootStatus {
				s.onDiagnosisJobStateUpdated(prevRootStatus, fresh, nil)
			}
		}
	}
	return nil
}

func (s *Server) promoteQueuedDiagnosesLocked(jobs []model.DiagnosisJob, maxRunning int, now time.Time) bool {
	if maxRunning <= 0 {
		maxRunning = (model.DiagnosisConfig{}).GetGlobalMaxRunningJobs()
	}
	running := 0
	var queuedIdxs []int
	for i := range jobs {
		if len(jobs[i].Issues) == 0 {
			continue
		}
		switch jobs[i].Issues[0].Status {
		case "in_progress", "todo":
			running++
		case "queued":
			queuedIdxs = append(queuedIdxs, i)
		}
	}
	if len(queuedIdxs) == 0 || running >= maxRunning {
		return false
	}
	queuedJobs := make([]model.DiagnosisJob, 0, len(queuedIdxs))
	idxByID := make(map[string]int, len(queuedIdxs))
	for _, i := range queuedIdxs {
		queuedJobs = append(queuedJobs, jobs[i])
		idxByID[jobs[i].ID] = i
	}
	orderedQueued := OrderJobsFairly(queuedJobs, s.fairServeCursor)
	promoted := false
	for _, cand := range orderedQueued {
		if running >= maxRunning {
			break
		}
		var updatedJob *model.DiagnosisJob
		err := s.store.UpdateDiagnosis(cand.ID, func(job *model.DiagnosisJob) error {
			if len(job.Issues) == 0 || job.Issues[0].Status != "queued" {
				return diagnosis.ErrConflict
			}
			job.Issues[0].Status = "in_progress"
			if job.Issues[0].Phase == "queued" {
				job.Issues[0].Phase = ""
			}
			if job.StartedAt.IsZero() {
				job.StartedAt = now
			}
			diagnosis.Event(job, job.Issues[0].ID, "job.promoted", "全局并发槽位已释放，任务从等待队列晋升为执行中")
			cp := *job
			updatedJob = &cp
			return nil
		})
		if err != nil {
			continue
		}
		if updatedJob != nil {
			if idx, ok := idxByID[cand.ID]; ok {
				jobs[idx] = *updatedJob
			}
		}
		running++
		promoted = true
	}
	return promoted
}

func (s *Server) startDiagnosisScheduler(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		notifyCh := s.waitTaskNotify()
		if active, _ := s.isSchedulerActive(); active {
			maxBuiltin := (model.DiagnosisConfig{}).GetBuiltinMaxConcurrency()
			if cfg, cErr := s.store.GetDiagnosisConfig(); cErr == nil {
				maxBuiltin = cfg.GetBuiltinMaxConcurrency()
			}
			for slot := 0; slot < maxBuiltin; slot++ {
				runtime := fmt.Sprintf("builtin/%d", slot)
				task, err := s.claimDiagnosis(runtime)
				if err != nil {
					if errors.Is(err, ErrStandbyNode) {
						break
					}
					log.Printf("[Diagnosis] scheduling: %v", err)
					continue
				}
				if task != nil {
					t := *task
					go s.executeDiagnosis(ctx, t)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-notifyCh:
		case <-ticker.C:
		}
	}
}

func (s *Server) executeDiagnosis(parent context.Context, task diagnosis.Task) {
	ctx, cancel := context.WithDeadline(parent, task.Run.Deadline)
	ctx = s.inferenceContext(ctx, task.JobID, task.Run.ID, task.Run.RuntimeID)
	defer cancel()
	runtime := task.Run.RuntimeID
	revision := task.Issue.MemoryRevision
	// Renew independently of slow model calls. Memory changes are serialized by
	// the execution goroutine, heartbeat only extends the active lease.
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				err := s.store.UpdateDiagnosisBatched(task.JobID, func(j *model.DiagnosisJob) error {
					r, e := diagnosis.ActiveRun(j, task.Run.ID, runtime, now)
					if e != nil {
						return e
					}
					r.LeaseUntil = now.Add(3 * time.Minute)
					return nil
				})
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	j, err := s.store.GetDiagnosis(task.JobID)
	if err != nil {
		return
	}
	var usage model.DiagnosisUsage
	var inferenceMs, firstChunkMs, inferenceCalls, toolMs, toolCalls int64
	buildRunTiming := func() *model.RunTimingBreakdown {
		infMs := atomic.LoadInt64(&inferenceMs)
		ttft := atomic.LoadInt64(&firstChunkMs)
		infCalls := int(atomic.LoadInt64(&inferenceCalls))
		tMs := atomic.LoadInt64(&toolMs)
		tCalls := int(atomic.LoadInt64(&toolCalls))
		if task.Run.QueueWaitMs == 0 && infMs == 0 && ttft == 0 && infCalls == 0 && tMs == 0 && tCalls == 0 {
			return nil
		}
		return &model.RunTimingBreakdown{
			QueueWaitMs:    task.Run.QueueWaitMs,
			InferenceMs:    infMs,
			FirstChunkMs:   ttft,
			InferenceCalls: infCalls,
			ToolMs:         tMs,
			ToolCalls:      tCalls,
		}
	}
	sessionID := task.Run.ID
	if task.Issue.ID != "" {
		sessionID = diagnosis.ID("sess-")
	}

	tool := func(ctx context.Context, req diagnosis.ToolRequest) (json.RawMessage, error) {
		toolStart := time.Now()
		atomic.AddInt64(&toolCalls, 1)
		defer func() {
			atomic.AddInt64(&toolMs, time.Since(toolStart).Milliseconds())
		}()
		return s.diagnosisTool(ctx, task.JobID, task.Run.ID, runtime, req)
	}
	checkpoint := func(memory, phase string, logChunk ...string) error {
		chunk := ""
		if len(logChunk) > 0 {
			chunk = logChunk[0]
		}
		err := s.store.UpdateDiagnosisBatched(task.JobID, func(j *model.DiagnosisJob) error {
			return diagnosis.Checkpoint(j, task.Run.ID, runtime, memory, phase, chunk, revision, time.Now())
		})
		if err == nil && memory != "" {
			revision++
		}
		return err
	}

	echo := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		_ = checkpoint("", "precheck", msg)
	}

	echo("==================== 诊断任务启动与执行环境初始化 (Manager 内置引擎) ====================\n")
	echo("[STEP 1/5 任务认领] 关联任务: Job=%s, Issue=%s (%s), Run=%s (第 %d 次尝试)\n", task.JobID, task.Issue.ID, task.Issue.Title, task.Run.ID, task.Issue.Attempts)
	if task.Kind == "squad" {
		echo("[STEP 1/5 任务认领] 任务模式: 小队协作阶段 (阶段类型: %s, 接收智能体: %s)\n", task.Issue.Kind, task.Issue.AgentID)
	}
	echo("[STEP 1/5 任务认领] 诊断专家: %s (ID: %s, 执行器: Manager 内置模型)\n", task.Agent.Name, task.Agent.ID)
	echo("[STEP 1/5 任务认领] 租约截止期: %s\n", task.Run.Deadline.Format("2006-01-02 15:04:05"))
	echo("[STEP 2/5 引擎就绪] 使用平台统一配置的 AI 大模型驱动推理。\n")
	echo("==================== 前置流程全部就绪，命令正式下达至 Agent ====================\n\n")

	apiCallCount := 0
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		infStart := time.Now()
		atomic.AddInt64(&inferenceCalls, 1)
		defer func() {
			atomic.AddInt64(&inferenceMs, time.Since(infStart).Milliseconds())
		}()
		apiCallCount++
		// 1. Output complete Dispatched Prompt Banner
		var startBanner strings.Builder
		startBanner.WriteString("\n" + strings.Repeat("=", 80) + "\n")
		startBanner.WriteString(fmt.Sprintf("[MANAGER-BUILTIN CALL] 内置模型调用 (第 %d 轮推演): Job=%s, Run=%s\n", apiCallCount, task.JobID, task.Run.ID))
		startBanner.WriteString(fmt.Sprintf("[SESSION ID] %s\n", sessionID))
		startBanner.WriteString(strings.Repeat("-", 80) + "\n")
		startBanner.WriteString(fmt.Sprintf("[DISPATCHED PROMPT / 下发提示词与完整上下文] (生成时间: %s)\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC")))
		if strings.TrimSpace(system) != "" {
			startBanner.WriteString("--- [SYSTEM PROMPT / 角色设定] ---\n")
			startBanner.WriteString(strings.TrimSpace(system))
			startBanner.WriteString("\n\n")
		}
		startBanner.WriteString("--- [TASK PROMPT / 任务提示词] ---\n")
		startBanner.WriteString(strings.TrimSpace(prompt))
		startBanner.WriteString("\n" + strings.Repeat("-", 80) + "\n")
		startBanner.WriteString("[MODEL OUTPUT START]\n")
		startBanner.WriteString(strings.Repeat("=", 80) + "\n\n")
		_ = checkpoint("", "reasoning", startBanner.String())

		// 2. Stream tokens with coalesced persistence (1500ms or 4 KiB)
		lastFlush := time.Now()
		var pendingChunk strings.Builder
		selector := ai.ModelSelector{
			ModelGroup: task.Agent.ModelGroup,
			ModelIDs:   task.Agent.ModelIDs,
			SessionKey: sessionID,
		}
		answer, aiCfg, u, err := s.aiSvc.CompleteDiagnosisStreamWithSelector(ctx, j.Owner, selector, system, prompt, func(chunk string) error {
			if ttft := time.Since(infStart).Milliseconds(); ttft > 0 {
				atomic.CompareAndSwapInt64(&firstChunkMs, 0, ttft)
			}
			pendingChunk.WriteString(chunk)
			if time.Since(lastFlush) >= 1500*time.Millisecond || pendingChunk.Len() >= 4096 {
				_ = checkpoint("", "reasoning", pendingChunk.String())
				pendingChunk.Reset()
				lastFlush = time.Now()
			}
			return nil
		})
		if pendingChunk.Len() > 0 {
			_ = checkpoint("", "reasoning", pendingChunk.String())
			pendingChunk.Reset()
		}

		if aiCfg.ActiveModelID != "" {
			task.Run.ResolvedModelID = aiCfg.ActiveModelID
			task.Run.ResolvedModelName = aiCfg.Model
		}

		usage.PromptTokens += u.PromptTokens
		usage.CompletionTokens += u.CompletionTokens
		usage.TotalTokens += u.TotalTokens

		if err != nil {
			var errBanner strings.Builder
			errBanner.WriteString("\n" + strings.Repeat("-", 80) + "\n")
			errBanner.WriteString(fmt.Sprintf("[MANAGER-BUILTIN ERROR] 内置模型第 %d 轮调用失败: %v\n", apiCallCount, err))
			errBanner.WriteString(strings.Repeat("=", 80) + "\n\n")
			_ = checkpoint("", "failed", errBanner.String())
			return "", err
		}

		// 3. Output Response Completion Banner
		var endBanner strings.Builder
		endBanner.WriteString("\n" + strings.Repeat("-", 80) + "\n")
		endBanner.WriteString(fmt.Sprintf("[MANAGER-BUILTIN RESPONSE] 内置模型第 %d 轮响应完成 (Provider=%s, Model=%s [ID: %s], 总字符: %d)\n", apiCallCount, aiCfg.Provider, aiCfg.Model, aiCfg.ActiveModelID, len(answer)))
		endBanner.WriteString(strings.Repeat("=", 80) + "\n\n")
		_ = checkpoint("", "reasoning", endBanner.String())

		return answer, nil
	}
	var lastValidationDetail string
	baseInstructions := task.Agent.Instructions
	if task.ValidateResult == nil {
		task.ValidateResult = func(res model.DiagnosisFinding) error {
			if j != nil && j.IsSolo() {
				return diagnosis.ValidateSoloFinding(&res)
			}
			if j != nil && j.Kind == "squad" {
				return diagnosis.ValidateSquadFinding(j, &task.Issue, res)
			}
			return diagnosis.ValidateFinding(j, &task.Issue, res)
		}
	}
	for correction := 0; correction < 3; correction++ {
		var result model.DiagnosisFinding
		result, err = diagnosis.Execute(s.aiSvc.DiagnosisBudgetContext(ctx, j.Owner), task, complete, tool, checkpoint)
		if err != nil {
			break
		}
		conclusionBanner := formatTaskConclusionBanner(result)
		_ = checkpoint(result.Memory, "reporting", conclusionBanner)
		if len(result.OutputFiles) > 0 {
			if latestJob, lErr := s.store.GetDiagnosis(task.JobID); lErr == nil && latestJob != nil {
				s.materializeFindingOutputFiles(latestJob, task.Run.ID, task.Issue.ID, runtime, &result)
			}
		}
		if j.Kind != "squad" && j.Kind != "solo" {
			result.Report = diagnosisReport(&result)
		}
		var compErr error
		var prevRootStatus string
		err = s.updateDiagnosisWithProblems(task.JobID, func(j *model.DiagnosisJob) error {
			if len(j.Issues) > 0 {
				prevRootStatus = j.Issues[0].Status
			}
			if e := diagnosis.Complete(j, task.Run.ID, runtime, result, revision, time.Now()); e != nil {
				compErr = e
				return e
			}
			if issue := diagnosis.Issue(j, task.Issue.ID); issue != nil && issue.Result != nil {
				if j.Kind != "squad" && j.Kind != "solo" {
					issue.Result.Report = diagnosisReport(issue.Result)
				}
			}
			for n := range j.Runs {
				if j.Runs[n].ID == task.Run.ID {
					j.Runs[n].Usage = usage
					if task.Run.ResolvedModelID != "" {
						j.Runs[n].ResolvedModelID = task.Run.ResolvedModelID
						j.Runs[n].ResolvedModelName = task.Run.ResolvedModelName
					}
					if timing := buildRunTiming(); timing != nil {
						j.Runs[n].Timing = timing
					}
				}
			}
			return nil
		})
		if err == nil {
			if updatedJob, e := s.store.GetDiagnosis(task.JobID); e == nil {
				s.onDiagnosisJobStateUpdated(prevRootStatus, updatedJob, diagnosis.Issue(updatedJob, task.Issue.ID))
			}
			s.notifyTaskAvailable()
			break
		}
		if compErr == nil || correction == 2 {
			break
		}
		detail := compErr.Error()
		lastValidationDetail = detail
		if task.Kind == "squad" {
			isPlanningPhase := task.Issue.Kind == "squad_leader" && ((task.Squad != nil && task.Squad.Acceptance != nil && len(task.Squad.Acceptance.Criteria) == 0) ||
				strings.Contains(detail, "首次执行必须使用 plan") ||
				strings.Contains(detail, "制定验收标准") ||
				strings.Contains(detail, "验收标准需要唯一 ID"))
			if isPlanningPhase {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【首轮强制规划约束】：当前任务处于首次验收规划阶段，严禁使用 workflow_action='dispatch' 或 'complete'！必须返回 workflow_action='plan'，并在 acceptance_criteria 中生成 1..12 条具体可观测的验收标准（包含 id、description、verification），同时必须提供完整的 summary 与 memory（建议置于 criteria 之前以防截断）。不得在此轮包含 assignments。\n参考格式：{\"result\":{\"summary\":\"...\",\"memory\":\"...\",\"workflow_action\":\"plan\",\"acceptance_criteria\":[{\"id\":\"C1\",\"description\":\"...\",\"verification\":\"...\"}]}}"
				_ = checkpoint("", "首轮规划校验驳回", fmt.Sprintf("\n[首轮规划校验驳回]\n[SQUAD VALIDATION REJECTED] %s\n[首轮整改引导] 当前阶段处于首轮验收标准制定阶段。必须返回 workflow_action='plan' 并提供 1..12 条验收标准 acceptance_criteria 以及完整的 summary 与 memory，严禁在此轮分派 dispatch 或交付 complete。\n", detail))
			} else if strings.Contains(detail, "严禁因报告截断返回 blocked") || strings.Contains(detail, "阶段交付报告已在平台完整记录") || strings.Contains(detail, "完整提供") {
				targetCriteriaDesc := "全部已固化验收标准"
				if task.Squad != nil && task.Squad.Acceptance != nil && len(task.Squad.Acceptance.Criteria) > 0 {
					var cIDs []string
					for _, c := range task.Squad.Acceptance.Criteria {
						if c.ID != "" {
							cIDs = append(cIDs, c.ID)
						}
					}
					if len(cIDs) > 0 {
						targetCriteriaDesc = fmt.Sprintf("验收标准（%s）", strings.Join(cIDs, ", "))
					}
				}
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					fmt.Sprintf("\n【纠偏提示】：阶段交付报告已在当前任务上下文（task.squad.tasks）中完整提供，并未发生截断。请查阅上下文中的报告内容，直接核对%s并修改输出，严禁再次返回 blocked！", targetCriteriaDesc)
				_ = checkpoint("", "截断误报校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 交付报告已完整存在于上下文中，请直接核对验收标准并修改输出。\n", detail))
			} else if strings.Contains(detail, "反幻觉门禁拦截") {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【诊断证据门禁整改引导】：当前专业日志诊断任务要求通过的验收项必须提供真实登记的物理日志证据 ID（evidence_ids）。请核查已完成阶段或当前阶段已登记的证据 ID 并填入 acceptance_checks；若尚未完成取证，请使用 workflow_action='dispatch' 分派成员补充取证，严禁无证据直接宣告 passed。"
				_ = checkpoint("", "证据门禁校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 通过的验收项必须提供真实登记的物理日志证据 ID（evidence_ids）。\n", detail))
			} else if strings.Contains(detail, "memory evidence unavailable or unauthorized") {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【事实凭证引用整改引导】：你在结构化 memory 记录中引用的 evidence_ids 存在未在平台有效注册的证据 ID，或引用了未授权文件。请确认引用的证据已通过 register_local_evidence 成功固化；若是无证据的推理或假设，请勿作为确定性事实（fact）提交。"
				_ = checkpoint("", "事实凭证校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 引用的事实凭证未在平台有效注册。请核对 register_local_evidence 返回的凭证 ID。\n", detail))
			} else if strings.Contains(detail, "因果时序审查未通过") || strings.Contains(detail, "根因结论必须提供可验证因果链") {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【因果时序门禁整改引导】：当前判定了根因组件，必须提供合法的因果链 causal_links，且原因时间必须早于或等于结果时间。请核实证据时间戳并调整因果链起止组件；若证据不足以确认因果，请撤销 root_cause_component 或分派整改任务。"
				_ = checkpoint("", "因果门禁校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 根因因果链必须严格满足时序先后因果关系。\n", detail))
			} else if task.Issue.Kind != "squad_leader" || strings.Contains(detail, "只有队长") {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【队员整改引导】：你是小队队员，无权制定验收标准、提交验收或分派任务。请在 report 中提供当前阶段的分析与排查成果，并返回 workflow_action='complete'（或遇到外部不可抗力时返回 blocked）。严禁在输出中包含 acceptance_criteria、acceptance_checks 或 assignments。"
				_ = checkpoint("", "队员输出校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[队员整改引导] 队员无权制定验收标准、提交验收或分派任务。请在 report 中提供阶段交付成果，并返回 workflow_action='complete'，严禁包含 acceptance_criteria、acceptance_checks 或 assignments。\n", detail))
			} else if strings.Contains(detail, "小队结果需要 summary 和 memory") {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n【输出完整性要求】：小队结果必须同时提供有效的 summary 与 memory 字段，并符合内容长度限制。若输出被截断，请精简冗余内容并确保关键字段完整输出。"
				_ = checkpoint("", "小队输出校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 小队结果必须包含完整的 summary 与 memory。请补充完整后重新提交。\n", detail))
			} else if strings.Contains(detail, "验收结论") || strings.Contains(detail, "固化验收标准") || strings.Contains(detail, "固化标准") || strings.Contains(detail, "验收依据") || strings.Contains(detail, "验收项") || strings.Contains(detail, "验收状态") {
				targetCriteriaDesc := "全部已固化验收标准"
				if task.Squad != nil && task.Squad.Acceptance != nil && len(task.Squad.Acceptance.Criteria) > 0 {
					var cIDs []string
					for _, c := range task.Squad.Acceptance.Criteria {
						if c.ID != "" {
							cIDs = append(cIDs, c.ID)
						}
					}
					if len(cIDs) > 0 {
						targetCriteriaDesc = fmt.Sprintf("已固化的验收标准（%s）", strings.Join(cIDs, ", "))
					}
				}
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					fmt.Sprintf("\n【验收核对格式与依据整改引导】：最终交付时必须在 acceptance_checks 中完整、逐项提交%s的核对结论。每个核对项必须引用真实的 criterion_id（不得编造未定义的标准 ID）、说明判断理由 reason，并通过 evidence_issue_ids 引用本任务已完成且有交付报告的阶段 ID。若确实已完成请修正验收项结论后重新提交 complete；若确实需要整改或补充测试，请使用 workflow_action='dispatch' 分派任务。", targetCriteriaDesc)
				_ = checkpoint("", "小队验收核对驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 请核对%s并修正 acceptance_checks 字段。\n", detail, targetCriteriaDesc))
			} else {
				task.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + detail +
					"\n如果验收标准尚未全部通过或需要整改，请使用 workflow_action='dispatch' 分派整改/复核阶段任务（assignments），或使用 workflow_action='blocked' 等待人工介入。不得在验收项未全通过时提交 complete。"
				_ = checkpoint("", "小队验收校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 验收标准尚未全部通过。请使用 workflow_action='dispatch' 分派整改阶段任务，或使用 workflow_action='blocked' 等待人工介入。\n", detail))
			}
		} else {
			task.Agent.Instructions = baseInstructions + "\nPrevious finding rejected by Manager validation: " + detail +
				"\nCorrect the finding using only registered evidence authorized for this component."
			_ = checkpoint("", "修正结果校验", "\n[VALIDATION CORRECTION] "+detail+"\n")
		}
	}
	if err != nil {
		message := err.Error()
		if lastValidationDetail != "" && !strings.Contains(message, lastValidationDetail) {
			message = fmt.Sprintf("%s（前序阶段曾被校验驳回：%s）", message, lastValidationDetail)
		}
		if len(message) > 1000 {
			message = message[:1000]
		}
		var prevRootStatus string
		if updateErr := s.updateDiagnosisWithProblems(task.JobID, func(j *model.DiagnosisJob) error {
			if len(j.Issues) > 0 {
				prevRootStatus = j.Issues[0].Status
			}
			if timing := buildRunTiming(); timing != nil {
				for n := range j.Runs {
					if j.Runs[n].ID == task.Run.ID {
						j.Runs[n].Timing = timing
					}
				}
			}
			return diagnosis.Fail(j, task.Run.ID, runtime, message, time.Now())
		}); updateErr != nil {
			s.recordJobLog("ERROR", "diagnosis", runtime, task.JobID, task.Run.ID, fmt.Sprintf("回写任务失败状态异常: %v", updateErr), message)
		}
		s.recordJobLog("ERROR", "executor", runtime, task.JobID, task.Run.ID, fmt.Sprintf("内置执行器任务失败: %s", message), lastValidationDetail)
		if updatedJob, e := s.store.GetDiagnosis(task.JobID); e == nil {
			s.onDiagnosisJobStateUpdated(prevRootStatus, updatedJob, diagnosis.Issue(updatedJob, task.Issue.ID))
		}
		s.notifyTaskAvailable()
	}
}

func (s *Server) diagnosisOwner(j *model.DiagnosisJob) (*model.User, error) {
	u, err := s.store.GetUserByUsername(j.Owner)
	if j.Kind == "squad" || j.Kind == "solo" {
		if err != nil || u == nil || u.Status != "active" || u.Role == "guest" {
			return nil, errors.New("AI 任务所有者需要有效登录账号权限")
		}
		if j.ArchiveID != "" && !s.canUserAccessArchive(u, j.ArchiveID) {
			return nil, errors.New("squad owner no longer has archive access")
		}
		return u, nil
	}
	if err != nil || u == nil || u.Status != "active" || u.Role == "guest" || !s.canUserAccessArchive(u, j.ArchiveID) {
		return nil, errors.New("diagnosis owner no longer has archive access")
	}
	return u, nil
}

func diagnosisReport(f *model.DiagnosisFinding) string {
	if f == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(f.Summary + "\n\n判断：" + f.Verdict + "\n")
	if f.RootCauseComponent != "" {
		b.WriteString("\n根因组件：" + f.RootCauseComponent + "\n")
	}
	for _, group := range []struct {
		name   string
		claims []model.DiagnosisClaim
	}{{"观察事实", f.Observations}, {"候选原因与因果分析", f.Hypotheses}} {
		b.WriteString("\n" + group.name + "\n")
		for _, claim := range group.claims {
			b.WriteString("- " + claim.Statement + " [" + strings.Join(claim.EvidenceIDs, ", ") + "]\n")
			if len(claim.CounterEvidenceIDs) > 0 {
				b.WriteString("  反证：[" + strings.Join(claim.CounterEvidenceIDs, ", ") + "]\n")
			}
		}
	}
	if len(f.Unknowns) > 0 {
		b.WriteString("\n缺失信息与后续检查\n")
		for _, u := range f.Unknowns {
			b.WriteString("- " + u + "\n")
		}
	}
	if len(f.SchedulingProblems) > 0 {
		b.WriteString("\n调度与验证异常\n")
		for _, problem := range f.SchedulingProblems {
			b.WriteString("- [" + problem.Severity + "/" + problem.Code + "] Issue " + problem.IssueID + "：" + problem.Message + "\n")
		}
	}
	if len(f.SuggestedActions) > 0 {
		b.WriteString("\n处置建议（仅供审阅，不自动执行）\n")
		for _, a := range f.SuggestedActions {
			b.WriteString("- " + a.Title + " [" + a.RiskLevel + "] " + a.Description + "\n  " + a.Command + "\n")
		}
	}
	if len(f.CausalLinks) > 0 {
		b.WriteString("\n因果关系\n")
		nodes := map[string]int{}
		for _, link := range f.CausalLinks {
			for _, name := range []string{link.From, link.To} {
				if _, ok := nodes[name]; !ok {
					nodes[name] = len(nodes)
				}
			}
			b.WriteString("- " + link.From + " → " + link.To + "：" + link.Explanation + " [" + strings.Join(link.EvidenceIDs, ", ") + "]\n")
		}
		b.WriteString("\n```mermaid\nflowchart LR\n")
		for _, link := range f.CausalLinks {
			b.WriteString(fmt.Sprintf("  C%d[%s] --> C%d[%s]\n", nodes[link.From], strconv.Quote(link.From), nodes[link.To], strconv.Quote(link.To)))
		}
		b.WriteString("```\n")
	}
	return b.String()
}

func formatTaskConclusionBanner(result model.DiagnosisFinding) string {
	var finBanner strings.Builder
	finBanner.WriteString("\n" + strings.Repeat("=", 80) + "\n")
	finBanner.WriteString(fmt.Sprintf("[TASK CONCLUSION / 阶段任务结论]\n- 摘要: %s\n- 裁定: %s\n", result.Summary, result.Verdict))
	if result.WorkflowAction != "" {
		finBanner.WriteString(fmt.Sprintf("- 小队工作流动作: %s\n", result.WorkflowAction))
	}
	if len(result.AcceptanceCriteria) > 0 {
		var validCriteria []model.SquadAcceptanceCriterion
		droppedCount := 0
		for _, crit := range result.AcceptanceCriteria {
			if strings.TrimSpace(crit.ID) != "" || strings.TrimSpace(crit.Description) != "" {
				validCriteria = append(validCriteria, crit)
			} else {
				droppedCount++
			}
		}
		if len(validCriteria) > 0 {
			finBanner.WriteString(fmt.Sprintf("- 固化验收准则项数: %d 项\n", len(validCriteria)))
			for _, crit := range validCriteria {
				finBanner.WriteString(fmt.Sprintf("  • [%s] %s (验证: %s)\n", crit.ID, crit.Description, crit.Verification))
			}
		}
		if droppedCount > 0 {
			finBanner.WriteString(fmt.Sprintf("\n⚠️ [TRUNCATION DETECTED / 截断告警] 检测到 %d 个残缺/空验收准则项（疑似模型输出达到 MaxTokens 上限被截断），请检查 AI 设置或提高模型输出 Token 上限！\n", droppedCount))
		}
	}
	finBanner.WriteString(strings.Repeat("=", 80) + "\n\n")
	return finBanner.String()
}
