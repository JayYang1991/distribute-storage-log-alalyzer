package manager

import (
	"encoding/json"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDirectSquadTaskAPIAndCompletion(t *testing.T) {
	s, _ := squadServer(t)

	// Invalid non-member direct agent must fail
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"squad_id":        "delivery",
		"title":           "Direct bad agent",
		"execution_mode":  "direct",
		"direct_agent_id": "nonexistent",
	})
	if w.Code != 400 {
		t.Fatalf("expected 400 for invalid direct_agent_id, got %d %s", w.Code, w.Body)
	}

	// Create direct squad task targeting worker (skipping leader)
	w = diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"squad_id":        "delivery",
		"title":           "Direct checklist task",
		"description":     "Produce checklist directly",
		"execution_mode":  "direct",
		"direct_agent_id": "worker",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create direct squad task failed: %d %s", w.Code, w.Body)
	}
	if job.ExecutionMode != "direct" || job.DirectAgentID != "worker" || job.Acceptance != nil {
		t.Fatalf("unexpected direct job fields: mode=%q agent=%q acceptance=%+v", job.ExecutionMode, job.DirectAgentID, job.Acceptance)
	}

	// List API includes execution_mode & direct_agent_id and nil acceptance_summary
	w = diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if w.Code != 200 {
		t.Fatalf("list squad-tasks failed: %d", w.Code)
	}
	var items []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatalf("decode list failed: %v %s", err, w.Body)
	}
	if items[0]["execution_mode"] != "direct" || items[0]["direct_agent_id"] != "worker" {
		t.Fatalf("expected execution_mode=direct and direct_agent_id=worker in list item, got %+v", items[0])
	}
	if _, hasAcc := items[0]["acceptance_summary"]; hasAcc {
		t.Fatalf("expected no acceptance_summary for direct task, got %+v", items[0]["acceptance_summary"])
	}

	// Claim and complete directly by worker (no leader planning or review turn)
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatalf("claim failed: %d %s", w.Code, w.Body)
	}
	if task.Agent.ID != "worker" || task.Squad.ExecutionMode != "direct" {
		t.Fatalf("expected worker direct task, got agent=%q mode=%q", task.Agent.ID, task.Squad.ExecutionMode)
	}

	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   job.ID,
		"run_id":   task.Run.ID,
		"revision": task.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Checklist delivered directly",
			Memory:         "checklist ready",
			Report:         "1. Backup\n2. Verify",
			WorkflowAction: "complete",
		},
	})
	if w.Code != 200 {
		t.Fatalf("direct complete failed: %d %s", w.Code, w.Body)
	}

	stored, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Issues[0].Status != "done" || stored.Issues[0].Phase != "delivered" {
		t.Fatalf("expected root delivered immediately, got %+v", stored.Issues[0])
	}

	// Escalate completed direct task to full orchestrated squad
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/escalate", "admin-token", map[string]any{
		"guidance": "Need leader verification",
	})
	var escalated model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &escalated) != nil {
		t.Fatalf("escalate direct squad task failed: %d %s", w.Code, w.Body)
	}
	if escalated.ExecutionMode != "orchestrated" || escalated.EscalatedFromJobID != job.ID {
		t.Fatalf("unexpected escalated job: mode=%q from=%q", escalated.ExecutionMode, escalated.EscalatedFromJobID)
	}
	if escalated.Acceptance == nil || len(escalated.Issues) < 2 || escalated.Issues[1].Kind != "squad_leader" {
		t.Fatalf("expected orchestrated leader workflow on escalated job, got %+v", escalated.Issues)
	}
}

func TestBlockedJobExpiredRunsStillReaped(t *testing.T) {
	s, _ := squadServer(t)

	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"squad_id":    "delivery",
		"title":       "Blocked job reap check",
		"description": "Verify expired runs on blocked jobs are reaped",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create squad task failed: %d %s", w.Code, w.Body)
	}

	// Claim initial leader run
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatalf("claim failed: %d %s", w.Code, w.Body)
	}

	// Force root=blocked while an orphaned running run has an expired lease
	err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		j.Issues[0].Phase = "human_input_required"
		for n := range j.Runs {
			if j.Runs[n].ID == task.Run.ID {
				j.Runs[n].LeaseUntil = j.Runs[n].StartedAt.Add(-time.Minute)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Trigger claim cycle; should reap the expired run on the blocked job
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	if w.Code != 200 {
		t.Fatalf("claim poll failed: %d %s", w.Code, w.Body)
	}

	stored, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Runs[0].Status != "timed_out" {
		t.Fatalf("expected expired run on blocked job to be reaped to timed_out, got %q", stored.Runs[0].Status)
	}
	if stored.Issues[1].Status == "in_progress" {
		t.Fatalf("expected reaped issue no longer in_progress, got %+v", stored.Issues[1])
	}
}
