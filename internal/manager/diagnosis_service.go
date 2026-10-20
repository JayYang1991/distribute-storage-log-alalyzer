package manager

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// All scheduler admission and runtime updates share this lock. bbolt provides
// atomic per-job mutations; this lock also enforces runtime capacity across jobs.
func (s *Server) claimDiagnosis(runtime string) (*diagnosis.Task, error) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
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
		if expired {
			if err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error { diagnosis.Reap(job, now); return nil }); err != nil {
				return nil, err
			}
			fresh, e := s.store.GetDiagnosis(j.ID)
			if e != nil {
				return nil, e
			}
			jobs[idx] = *fresh
		}
	}
	for _, j := range jobs {
		for _, r := range j.Runs {
			if r.RuntimeID == runtime && r.Status == "running" {
				return nil, nil
			}
		}
	}
	for idx := range jobs {
		j := &jobs[idx]
		owner, err := s.store.GetUserByUsername(j.Owner)
		if err != nil || owner.Role == "guest" || !s.canUserAccessArchive(owner, j.ArchiveID) {
			continue
		}
		// Probe on the detached snapshot to avoid writing idle jobs every poll.
		r, e := diagnosis.Claim(j, runtime, now)
		if e != nil {
			return nil, e
		}
		if r == nil {
			continue
		}
		var task *diagnosis.Task
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			r, e := diagnosis.Claim(job, runtime, now)
			if e != nil {
				return e
			}
			if r == nil {
				return diagnosis.ErrConflict
			}
			t := diagnosis.MakeTask(job, *r)
			task = &t
			return nil
		})
		return task, err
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
					r.LeaseUntil = now.Add(90 * time.Second)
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
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		return s.aiSvc.CompleteDiagnosis(ctx, j.Owner, system, prompt)
	}
	tool := func(ctx context.Context, req diagnosis.ToolRequest) (json.RawMessage, error) {
		return s.diagnosisTool(ctx, task.JobID, task.Run.ID, runtime, req)
	}
	checkpoint := func(memory, phase string) error {
		err := s.store.UpdateDiagnosis(task.JobID, func(j *model.DiagnosisJob) error {
			return diagnosis.Checkpoint(j, task.Run.ID, runtime, memory, phase, revision, time.Now())
		})
		if err == nil && memory != "" {
			revision++
		}
		return err
	}
	result, err := diagnosis.Execute(ctx, task, complete, tool, checkpoint)
	if err == nil {
		result.Report = diagnosisReport(&result)
		err = s.store.UpdateDiagnosis(task.JobID, func(j *model.DiagnosisJob) error {
			return diagnosis.Complete(j, task.Run.ID, runtime, result, revision, time.Now())
		})
	}
	if err != nil {
		message := err.Error()
		if len(message) > 1000 {
			message = message[:1000]
		}
		_ = s.store.UpdateDiagnosis(task.JobID, func(j *model.DiagnosisJob) error { return diagnosis.Fail(j, task.Run.ID, runtime, message, time.Now()) })
	}
}

func (s *Server) diagnosisOwner(j *model.DiagnosisJob) (*model.User, error) {
	u, err := s.store.GetUserByUsername(j.Owner)
	if err != nil || u == nil || u.Role == "guest" || !s.canUserAccessArchive(u, j.ArchiveID) {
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
	return b.String()
}
