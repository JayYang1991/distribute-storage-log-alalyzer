package manager

import (
	"encoding/json"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSquadTaskRetryEndpoints(t *testing.T) {
	s, _ := squadServer(t)

	// Create squad task
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id":    "delivery",
		"title":       "Task to test retry",
		"description": "Generic squad task",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create failed: %d %s", w.Code, w.Body)
	}

	// Claim leader turn
	claimResp := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var leadTask diagnosis.Task
	if claimResp.Code != 200 || json.Unmarshal(claimResp.Body.Bytes(), &leadTask) != nil {
		t.Fatalf("claim failed: %d %s", claimResp.Code, claimResp.Body)
	}

	// Leader returns plan
	plan := model.DiagnosisFinding{
		Summary:        "Criteria established",
		Memory:         "Memory notes",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "Build deliverable", Verification: "Report verification"},
		},
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   job.ID,
		"run_id":   leadTask.Run.ID,
		"revision": leadTask.Issue.MemoryRevision,
		"result":   plan,
	})
	if w.Code != 200 {
		t.Fatalf("complete plan failed: %d %s", w.Code, w.Body)
	}

	// Claim second leader turn
	claimResp = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	if claimResp.Code != 200 || json.Unmarshal(claimResp.Body.Bytes(), &leadTask) != nil {
		t.Fatalf("second claim failed: %d %s", claimResp.Code, claimResp.Body)
	}

	// Dispatch worker stage
	dispatch := model.DiagnosisFinding{
		Summary:        "Dispatching work",
		Memory:         "Dispatch memory",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "step1", AgentID: "worker", Title: "Worker stage 1", Instructions: "Run step 1"},
		},
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   job.ID,
		"run_id":   leadTask.Run.ID,
		"revision": leadTask.Issue.MemoryRevision,
		"result":   dispatch,
	})
	if w.Code != 200 {
		t.Fatalf("complete dispatch failed: %d %s", w.Code, w.Body)
	}

	// Claim worker stage
	claimResp = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var workerTask diagnosis.Task
	if claimResp.Code != 200 || json.Unmarshal(claimResp.Body.Bytes(), &workerTask) != nil {
		t.Fatalf("worker claim failed: %d %s", claimResp.Code, claimResp.Body)
	}

	// Worker fails execution
	w = diagnosisRequest(s, "POST", "client/fail", "squad-runtime-token", map[string]any{
		"job_id": job.ID,
		"run_id": workerTask.Run.ID,
		"error":  "temporary network error",
	})
	if w.Code != 200 {
		t.Fatalf("client fail failed: %d %s", w.Code, w.Body)
	}

	// Maintain queue to update stage to failed
	_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		diagnosis.MaintainQueues(j, time.Now().UTC(), func(model.DiagnosisAgent) string { return "" })
		return nil
	})

	// Check stage status
	updatedJob, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	workerIssue := diagnosis.Issue(updatedJob, workerTask.Issue.ID)
	if workerIssue.Status != "failed" {
		t.Fatalf("expected worker stage failed, got %s", workerIssue.Status)
	}

	// 1. Test POST /api/diagnosis/squad-tasks/{id}/stages/{stage_id}/retry
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/stages/"+workerIssue.ID+"/retry", "admin-token", struct{}{})
	if w.Code != 200 {
		t.Fatalf("retry stage failed: %d %s", w.Code, w.Body)
	}

	updatedJob, _ = s.store.GetDiagnosis(job.ID)
	workerIssue = diagnosis.Issue(updatedJob, workerTask.Issue.ID)
	if workerIssue.Status != "todo" || workerIssue.Phase != "retry_queued" {
		t.Fatalf("expected worker stage todo/retry_queued, got %+v", workerIssue)
	}

	// 2. Test unified POST /api/diagnosis/jobs/{id}/retry/{issue_id}
	// Fail worker again
	claimResp = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	if claimResp.Code != 200 || json.Unmarshal(claimResp.Body.Bytes(), &workerTask) != nil {
		t.Fatalf("re-claim failed: %d %s", claimResp.Code, claimResp.Body)
	}
	w = diagnosisRequest(s, "POST", "client/fail", "squad-runtime-token", map[string]any{
		"job_id": job.ID,
		"run_id": workerTask.Run.ID,
		"error":  "temporary error 2",
	})
	if w.Code != 200 {
		t.Fatalf("client fail 2 failed: %d %s", w.Code, w.Body)
	}
	_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		diagnosis.MaintainQueues(j, time.Now().UTC(), func(model.DiagnosisAgent) string { return "" })
		return nil
	})

	// Call unified retry
	w = diagnosisRequest(s, "POST", "jobs/"+job.ID+"/retry/"+workerTask.Issue.ID, "admin-token", struct{}{})
	if w.Code != 200 {
		t.Fatalf("unified retry stage failed: %d %s", w.Code, w.Body)
	}
	updatedJob, _ = s.store.GetDiagnosis(job.ID)
	workerIssue = diagnosis.Issue(updatedJob, workerTask.Issue.ID)
	if workerIssue.Status != "todo" || workerIssue.Phase != "retry_queued" {
		t.Fatalf("expected worker stage todo/retry_queued after unified retry, got %+v", workerIssue)
	}

	// 3. Test POST /api/diagnosis/squad-tasks/{id}/retry on a failed job
	_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "failed"
		j.Issues[0].Error = "simulated job timeout"
		return nil
	})
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/retry", "admin-token", map[string]string{
		"guidance": "Operator retried job",
	})
	if w.Code != 200 {
		t.Fatalf("job retry failed: %d %s", w.Code, w.Body)
	}
	updatedJob, _ = s.store.GetDiagnosis(job.ID)
	if updatedJob.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job root in_progress after retry, got %s", updatedJob.Issues[0].Status)
	}

	// 4. Test unified POST /api/diagnosis/jobs/{id}/retry on squad job
	_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "failed"
		return nil
	})
	w = diagnosisRequest(s, "POST", "jobs/"+job.ID+"/retry", "admin-token", map[string]string{
		"guidance": "Unified retry",
	})
	if w.Code != 200 {
		t.Fatalf("unified job retry failed: %d %s", w.Code, w.Body)
	}
	updatedJob, _ = s.store.GetDiagnosis(job.ID)
	if updatedJob.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job root in_progress after unified retry, got %s", updatedJob.Issues[0].Status)
	}
}
