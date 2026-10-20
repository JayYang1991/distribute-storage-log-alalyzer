// Package diagnosis implements the durable, single-active-manager issue scheduler.
package diagnosis

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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
	agents := map[string]bool{}
	for _, a := range cfg.Agents {
		if len(a.ID) > 80 || len(a.Instructions) > 32000 || len(a.Knowledge) > 64000 {
			return errors.New("expert configuration exceeds size limit")
		}
		if strings.TrimSpace(a.ID) == "" || agents[a.ID] || strings.TrimSpace(a.Instructions) == "" {
			return errors.New("expert ID must be unique and instructions required")
		}
		if a.Executor != "builtin" && a.Executor != "remote" {
			return errors.New("executor must be builtin or remote")
		}
		if a.Executor == "remote" && len(a.RuntimeIDs) == 0 {
			return errors.New("remote expert requires approved runtime IDs")
		}
		agents[a.ID] = true
	}
	if !agents[cfg.SREAgentID] {
		return errors.New("SRE expert is required")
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
	}
	return nil
}

func Component(stage model.AIWorkflowStage) string {
	if stage.ComponentName != "" {
		return stage.ComponentName
	}
	if stage.TargetModule != "" {
		return stage.TargetModule
	}
	return stage.Name
}

func NewJob(owner, archive string, wf model.AIWorkflowDefinition, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	if len(wf.Stages) == 0 || len(wf.Stages) > 32 {
		return nil, errors.New("workflow must contain 1..32 stages")
	}
	now := time.Now().UTC()
	j := &model.DiagnosisJob{ID: ID("dia-"), Owner: owner, ArchiveID: archive, Workflow: wf, Config: cfg, CreatedAt: now}
	root := model.DiagnosisIssue{ID: ID("issue-"), Kind: "root", Title: wf.Name, AgentID: cfg.SREAgentID, Status: "in_progress", Phase: "component_analysis"}
	j.Issues = append(j.Issues, root)
	deps := []string{}
	for _, stage := range wf.Stages {
		comp := Component(stage)
		agent := ""
		for _, b := range cfg.Bindings {
			if b.Component == comp {
				agent = b.AgentID
				break
			}
		}
		if agent == "" {
			return nil, fmt.Errorf("component %q has no administrator expert binding", comp)
		}
		st := stage
		issue := model.DiagnosisIssue{ID: ID("issue-"), ParentID: root.ID, Kind: "component", Title: stage.Name + " / " + comp, Component: comp, Stage: &st, AgentID: agent, Status: "todo", Phase: "queued"}
		j.Issues = append(j.Issues, issue)
		deps = append(deps, issue.ID)
	}
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: root.ID, Kind: "synthesis", Title: "SRE 跨组件因果分析与最终报告", AgentID: cfg.SREAgentID, Dependencies: deps, Status: "todo", Phase: "waiting_dependencies"})
	Event(j, root.ID, "job.created", "诊断任务及组件子 Issue 已创建")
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
		issue := Issue(j, r.IssueID)
		issue.Status, issue.Phase = "todo", "retry_queued"
		if issue.Attempts >= 3 {
			issue.Status, issue.Phase, issue.Error = "blocked", "attempts_exhausted", "执行重试次数已耗尽"
		}
		useFallback(j, issue)
		Event(j, issue.ID, "run.timed_out", issue.Phase)
	}
}

func Claim(j *model.DiagnosisJob, runtime string, now time.Time, capabilities ...[]string) (*model.DiagnosisRun, error) {
	Reap(j, now)
	for _, r := range j.Runs {
		if r.RuntimeID == runtime && r.Status == "running" {
			return nil, ErrConflict
		}
	}
	for i := range j.Issues {
		issue := &j.Issues[i]
		if !Ready(j, issue) {
			continue
		}
		a := Agent(j, issue.AgentID)
		allowed := (runtime == "builtin" || strings.HasPrefix(runtime, "builtin/")) && a.Executor == "builtin"
		if a.Executor == "remote" {
			for _, id := range a.RuntimeIDs {
				if id == runtime {
					allowed = true
				}
			}
		}
		if a.Executor == "remote" && a.ExecutorID != "" {
			found := false
			for _, list := range capabilities {
				for _, id := range list {
					if id == a.ExecutorID {
						found = true
					}
				}
			}
			if !found {
				allowed = false
			}
		}
		if !allowed {
			continue
		}
		issue.Status, issue.Phase, issue.Error = "in_progress", "analyzing", ""
		issue.Attempts++
		r := model.DiagnosisRun{ID: ID("run-"), IssueID: issue.ID, RuntimeID: runtime, Status: "running", StartedAt: now, LeaseUntil: now.Add(90 * time.Second), Deadline: now.Add(10 * time.Minute)}
		j.Runs = append(j.Runs, r)
		Event(j, issue.ID, "run.started", "已分配至 "+runtime)
		return &r, nil
	}
	return nil, nil
}

func ActiveRun(j *model.DiagnosisJob, runID, runtime string, now time.Time) (*model.DiagnosisRun, error) {
	for i := range j.Runs {
		r := &j.Runs[i]
		if r.ID == runID && r.RuntimeID == runtime && r.Status == "running" && now.Before(r.LeaseUntil) && now.Before(r.Deadline) && j.Issues[0].Status == "in_progress" {
			return r, nil
		}
	}
	return nil, ErrConflict
}

func Checkpoint(j *model.DiagnosisJob, runID, runtime, memory, phase string, revision int, now time.Time) error {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	issue := Issue(j, r.IssueID)
	if issue.MemoryRevision != revision {
		return ErrConflict
	}
	if len(memory) > 32000 || len(phase) > 160 {
		return errors.New("checkpoint too large")
	}
	if memory != "" {
		issue.Memory = memory
		issue.MemoryRevision++
	}
	r.LeaseUntil = now.Add(90 * time.Second)
	if phase != "" && phase != issue.Phase {
		issue.Phase = phase
		Event(j, issue.ID, "issue.progress", phase)
	}
	return nil
}

func ValidateFinding(j *model.DiagnosisJob, issue *model.DiagnosisIssue, f model.DiagnosisFinding) error {
	if len(f.Memory) > 32000 || len(f.Summary) > 8000 || len(f.Report) > 64000 || len(f.Observations)+len(f.Hypotheses) > 100 {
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
	ids := map[string]bool{}
	for _, e := range j.Evidence {
		ids[e.ID] = true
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
			return errors.New("causal link must reference different workflow components")
		}
		for _, id := range link.EvidenceIDs {
			if !ids[id] {
				return errors.New("causal link references unknown evidence")
			}
		}
	}
	claims := append(append([]model.DiagnosisClaim{}, f.Observations...), f.Hypotheses...)
	for _, c := range claims {
		if c.Statement == "" || len(c.EvidenceIDs) == 0 {
			return errors.New("claims must cite platform evidence")
		}
		for _, id := range append(append([]string{}, c.EvidenceIDs...), c.CounterEvidenceIDs...) {
			if !ids[id] {
				return fmt.Errorf("unknown evidence %q", id)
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
		found := false
		for _, i := range j.Issues {
			if i.Kind == "component" && i.Component == f.RootCauseComponent {
				found = true
			}
		}
		if !found || len(f.Hypotheses) == 0 || f.Verdict == "insufficient" {
			return errors.New("root cause must name a workflow component with supporting hypothesis")
		}
	}
	if len(f.Followups) > 4 || len(j.Issues)+len(f.Followups) > 64 {
		return errors.New("verification task budget exceeded")
	}
	for _, follow := range f.Followups {
		t := Issue(j, follow.TargetIssueID)
		if t == nil || t.Kind != "component" || strings.TrimSpace(follow.Question) == "" || len(follow.Question) > 4000 {
			return errors.New("verification requires a component target and bounded question")
		}
		for _, id := range follow.EvidenceIDs {
			if !ids[id] {
				return errors.New("verification references unknown evidence")
			}
		}
	}
	return nil
}

func Complete(j *model.DiagnosisJob, runID, runtime string, f model.DiagnosisFinding, revision int, now time.Time) error {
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
	if err := ValidateFinding(j, issue, f); err != nil {
		return err
	}
	if issue.Kind == "synthesis" && len(f.Followups) > 0 && issue.Attempts >= 3 {
		return errors.New("SRE verification round budget exhausted")
	}
	// Every request is linked to its source, and deduplicated across rounds.
	newDeps := []string{}
	for _, follow := range f.Followups {
		duplicate := false
		for _, old := range j.Issues {
			if old.Kind == "verification" && old.SourceIssueID == issue.ID && old.TargetIssueID == follow.TargetIssueID && old.Question == follow.Question {
				duplicate = true
			}
		}
		if duplicate {
			continue
		}
		target := Issue(j, follow.TargetIssueID)
		child := model.DiagnosisIssue{ID: ID("issue-"), ParentID: issue.ID, Kind: "verification", Title: "交叉验证：" + target.Component, Question: follow.Question, Component: target.Component, Stage: target.Stage, AgentID: target.AgentID, SourceIssueID: issue.ID, Status: "todo", Phase: "queued"}
		child.TargetIssueID = target.ID
		child.RequestedEvidenceIDs = append([]string{}, follow.EvidenceIDs...)
		j.Issues = append(j.Issues, child)
		newDeps = append(newDeps, child.ID)
		Event(j, child.ID, "verification.created", follow.Question)
	}
	// Appending issues may reallocate the slice; reacquire the source pointer.
	issue = Issue(j, r.IssueID)
	r.Status, r.CompletedAt = "succeeded", now
	r.ResultHash = fingerprint
	issue.Result = &f
	issue.Memory = f.Memory
	issue.MemoryRevision++
	issue.Status, issue.Phase = "in_review", "awaiting_sre_review"
	for i := range j.Issues {
		if j.Issues[i].Kind == "synthesis" {
			j.Issues[i].Dependencies = append(j.Issues[i].Dependencies, newDeps...)
		}
	}
	if issue.Kind == "synthesis" {
		if len(newDeps) > 0 {
			issue.Status, issue.Phase = "todo", "waiting_verification"
		} else {
			for i := range j.Issues {
				j.Issues[i].Status = "done"
				j.Issues[i].Phase = "reviewed"
			}
			Event(j, j.Issues[0].ID, "job.completed", f.Summary)
		}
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
	i.Status, i.Phase, i.Error = "blocked", "execution_failed", message
	useFallback(j, i)
	Event(j, i.ID, "run.failed", message)
	return nil
}

func useFallback(j *model.DiagnosisJob, i *model.DiagnosisIssue) {
	if i.Attempts >= 3 {
		return
	}
	for _, binding := range j.Config.Bindings {
		if binding.Component == i.Component && binding.AgentID == i.AgentID && binding.FallbackAgentID != "" {
			i.AgentID = binding.FallbackAgentID
			i.Status = "todo"
			i.Phase = "fallback_queued"
			Event(j, i.ID, "issue.fallback", "按管理员配置切换备用专家 "+i.AgentID)
			return
		}
	}
}

func Cancel(j *model.DiagnosisJob) error {
	if j.Issues[0].Status != "in_progress" {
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
	Event(j, j.Issues[0].ID, "job.cancelled", "用户取消诊断")
	return nil
}
