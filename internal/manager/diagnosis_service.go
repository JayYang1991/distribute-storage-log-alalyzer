package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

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

// All scheduler admission and runtime updates share this lock. bbolt provides
// atomic per-job mutations; this lock also enforces runtime capacity across jobs.
func (s *Server) claimDiagnosis(runtime string) (*diagnosis.Task, error) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	return s.claimDiagnosisLocked(runtime)
}

func (s *Server) claimDiagnosisLocked(runtime string) (*diagnosis.Task, error) {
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
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].Priority > jobs[j].Priority })
	now := time.Now().UTC()
	for idx := range jobs {
		j := &jobs[idx]
		if j.Issues[0].Status != "in_progress" {
			continue
		}
		expired := false
		for _, r := range j.Runs {
			if r.Status == "running" && (!now.Before(r.LeaseUntil) || !now.Before(r.Deadline)) {
				expired = true
			}
		}
		unavailable := func(agent model.DiagnosisAgent) string { return diagnosis.RuntimeUnavailable(agent, runtimes, now) }
		if expired {
			diagnosis.Reap(j, now)
		}
		if diagnosis.MaintainQueues(j, now, unavailable) || expired {
			if err = s.updateDiagnosisWithProblems(j.ID, func(job *model.DiagnosisJob) error {
				diagnosis.Reap(job, now)
				diagnosis.MaintainQueues(job, now, unavailable)
				return nil
			}); err != nil {
				return nil, err
			}
			fresh, e := s.store.GetDiagnosis(j.ID)
			if e != nil {
				return nil, e
			}
			jobs[idx] = *fresh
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
		owner, err := s.diagnosisOwner(j)
		if err != nil {
			continue
		}
		// Probe on the detached snapshot to avoid writing idle jobs every poll.
		r, e := diagnosis.ClaimWithConcurrency(j, runtime, now, maxConcurrency, capabilities)
		if e != nil {
			if e == diagnosis.ErrConflict {
				continue
			}
			return nil, e
		}
		if r == nil {
			continue
		}
		var task *diagnosis.Task
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			r, e := diagnosis.ClaimWithConcurrency(job, runtime, now, maxConcurrency, capabilities)
			if e != nil {
				return e
			}
			if r == nil {
				return diagnosis.ErrConflict
			}
			t := diagnosis.MakeTask(job, *r)
			if job.Kind != "squad" {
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
		return task, nil
	}
	return nil, nil
}

func (s *Server) startDiagnosisScheduler(ctx context.Context) {
	// Explicitly single-manager until lease fencing across HA replicas exists.
	if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
		log.Print("[Diagnosis] multi-agent scheduler disabled in HA mode")
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		for _, runtime := range []string{"builtin/0", "builtin/1"} {
			task, err := s.claimDiagnosis(runtime)
			if err != nil {
				log.Printf("[Diagnosis] scheduling: %v", err)
				continue
			}
			if task != nil {
				t := *task
				go s.executeDiagnosis(ctx, t)
			}
		}
	}
}

func (s *Server) executeDiagnosis(parent context.Context, task diagnosis.Task) {
	ctx, cancel := context.WithDeadline(parent, task.Run.Deadline)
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
				err := s.store.UpdateDiagnosis(task.JobID, func(j *model.DiagnosisJob) error {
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
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		answer, u, err := s.aiSvc.CompleteDiagnosis(ctx, j.Owner, system, prompt)
		usage.PromptTokens += u.PromptTokens
		usage.CompletionTokens += u.CompletionTokens
		usage.TotalTokens += u.TotalTokens
		return answer, err
	}
	tool := func(ctx context.Context, req diagnosis.ToolRequest) (json.RawMessage, error) {
		return s.diagnosisTool(ctx, task.JobID, task.Run.ID, runtime, req)
	}
	checkpoint := func(memory, phase string, logChunk ...string) error {
		chunk := ""
		if len(logChunk) > 0 {
			chunk = logChunk[0]
		}
		err := s.store.UpdateDiagnosis(task.JobID, func(j *model.DiagnosisJob) error {
			return diagnosis.Checkpoint(j, task.Run.ID, runtime, memory, phase, chunk, revision, time.Now())
		})
		if err == nil && memory != "" {
			revision++
		}
		return err
	}
	result, err := diagnosis.Execute(ctx, task, complete, tool, checkpoint)
	if err == nil {
		if j.Kind != "squad" {
			result.Report = diagnosisReport(&result)
		}
		err = s.updateDiagnosisWithProblems(task.JobID, func(j *model.DiagnosisJob) error {
			if e := diagnosis.Complete(j, task.Run.ID, runtime, result, revision, time.Now()); e != nil {
				return e
			}
			if issue := diagnosis.Issue(j, task.Issue.ID); issue != nil && issue.Result != nil {
				if j.Kind != "squad" {
					issue.Result.Report = diagnosisReport(issue.Result)
				}
			}
			for n := range j.Runs {
				if j.Runs[n].ID == task.Run.ID {
					j.Runs[n].Usage = usage
				}
			}
			return nil
		})
	}
	if err != nil {
		message := err.Error()
		if len(message) > 1000 {
			message = message[:1000]
		}
		_ = s.updateDiagnosisWithProblems(task.JobID, func(j *model.DiagnosisJob) error { return diagnosis.Fail(j, task.Run.ID, runtime, message, time.Now()) })
	}
}

func (s *Server) diagnosisOwner(j *model.DiagnosisJob) (*model.User, error) {
	u, err := s.store.GetUserByUsername(j.Owner)
	if j.Kind == "squad" {
		if err != nil || u == nil || u.Role != "admin" || u.Status != "active" {
			return nil, errors.New("小队任务所有者需要有效管理员权限")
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
