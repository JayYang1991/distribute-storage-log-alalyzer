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

	// Create standalone solo expert task targeting worker (no squad_id or archive required)
	w = diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"kind":            "solo",
		"title":           "Direct checklist task",
		"description":     "Produce checklist directly",
		"direct_agent_id": "worker",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create solo task failed: %d %s", w.Code, w.Body)
	}
	if job.Kind != "solo" || job.DirectAgentID != "worker" || job.Acceptance != nil || job.Squad != nil {
		t.Fatalf("unexpected solo job fields: kind=%q agent=%q acceptance=%+v squad=%+v", job.Kind, job.DirectAgentID, job.Acceptance, job.Squad)
	}

	// List API includes kind=solo & direct_agent_id and nil acceptance_summary
	w = diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if w.Code != 200 {
		t.Fatalf("list squad-tasks failed: %d", w.Code)
	}
	var items []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatalf("decode list failed: %v %s", err, w.Body)
	}
	if items[0]["kind"] != "solo" || items[0]["direct_agent_id"] != "worker" {
		t.Fatalf("expected kind=solo and direct_agent_id=worker in list item, got %+v", items[0])
	}
	if _, hasAcc := items[0]["acceptance_summary"]; hasAcc {
		t.Fatalf("expected no acceptance_summary for solo task, got %+v", items[0]["acceptance_summary"])
	}

	// Claim and complete directly by worker (no leader planning, no squad, no tools)
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatalf("claim failed: %d %s", w.Code, w.Body)
	}
	if task.Agent.ID != "worker" || task.Kind != "solo" || task.Squad != nil || len(task.Tools) != 0 {
		t.Fatalf("expected worker solo task without squad/tools, got agent=%q kind=%q squad=%+v tools=%d", task.Agent.ID, task.Kind, task.Squad, len(task.Tools))
	}

	longReport := "1. Backup\n2. Verify\n## 详细执行步骤\n这是很长的报告正文第一段。\n\n这是报告末尾的关键结论：FINAL_REPORT_MARKER_END"
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   job.ID,
		"run_id":   task.Run.ID,
		"revision": task.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Checklist delivered directly",
			Memory:         "checklist ready",
			Report:         longReport,
			Verdict:        "supported",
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
	if stored.Issues[0].Result == nil || stored.Issues[0].Result.Report != longReport {
		t.Fatalf("expected full solo report preserved without diagnosisReport overwrite, got %q", stored.Issues[0].Result.Report)
	}
	if stored.Issues[1].Result == nil || stored.Issues[1].Result.Report != longReport {
		t.Fatalf("expected full solo stage report preserved, got %q", stored.Issues[1].Result.Report)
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
