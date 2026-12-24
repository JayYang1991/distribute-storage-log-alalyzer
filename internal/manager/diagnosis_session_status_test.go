package manager

import (
	"encoding/json"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSquadLeaderSessionStatusTerminalPolicy(t *testing.T) {
	s, _ := squadServer(t)

	// Create a squad job.
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"title":       "Leader session lifecycle test",
		"description": "Investigate storage latency",
		"squad_id":    "delivery",
	})
	var created model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatalf("create squad task failed: %d %s", w.Code, w.Body)
	}

	// Claim Round 1 leader planning stage.
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var planTask diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &planTask) != nil {
		t.Fatalf("claim leader round 1 failed: %d %s", w.Code, w.Body)
	}
	if planTask.Issue.Kind != "squad_leader" {
		t.Fatalf("expected squad_leader issue, got %s", planTask.Issue.Kind)
	}

	// Complete Round 1 with plan action (root remains in_progress).
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"run_id":   planTask.Run.ID,
		"revision": planTask.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Planned acceptance criteria",
			Memory:         "Round 1 acceptance planned",
			WorkflowAction: "plan",
			AcceptanceCriteria: []model.SquadAcceptanceCriterion{
				{ID: "C1", Description: "Identify root cause", Verification: "Verify logs"},
			},
		},
	})
	if w.Code != 200 {
		t.Fatalf("complete leader round 1 failed: %d %s", w.Code, w.Body)
	}

	checkSessionTerminal := func(issueID string) bool {
		t.Helper()
		resp := diagnosisRequest(s, "POST", "client/session-status", "squad-runtime-token", map[string]any{
			"job_id":   created.ID,
			"issue_id": issueID,
		})
		var body struct {
			Terminal bool `json:"terminal"`
		}
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &body) != nil {
			t.Fatalf("session-status failed for %s: %d %s", issueID, resp.Code, resp.Body)
		}
		return body.Terminal
	}

	// Round 1 leader stage is done, but root job is still in_progress -> MUST remain non-terminal.
	if checkSessionTerminal(planTask.Issue.ID) {
		t.Fatalf("expected completed squad_leader session to stay terminal=false while squad job is in_progress")
	}

	// While root job is blocked waiting for human input, leader session should also stay non-terminal.
	if err := s.updateDiagnosisWithProblems(created.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		return nil
	}); err != nil {
		t.Fatalf("updateDiagnosis blocked failed: %v", err)
	}
	if checkSessionTerminal(planTask.Issue.ID) {
		t.Fatalf("expected completed squad_leader session to stay terminal=false while squad job is blocked")
	}

	// Restore in_progress, claim Round 2 leader, dispatch a squad_member stage, and complete it.
	if err := s.updateDiagnosisWithProblems(created.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "in_progress"
		return nil
	}); err != nil {
		t.Fatalf("updateDiagnosis in_progress failed: %v", err)
	}
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var dispatchTask diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &dispatchTask) != nil {
		t.Fatalf("claim leader round 2 failed: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"run_id":   dispatchTask.Run.ID,
		"revision": dispatchTask.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Dispatched member",
			Memory:         "Dispatched step1",
			WorkflowAction: "dispatch",
			Assignments: []model.SquadAssignment{
				{RequestID: "step1", AgentID: "worker", Title: "Check logs", Instructions: "Inspect logs"},
			},
		},
	})
	if w.Code != 200 {
		t.Fatalf("complete leader dispatch failed: %d %s", w.Code, w.Body)
	}

	// Claim and complete squad_member stage.
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var memberTask diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &memberTask) != nil {
		t.Fatalf("claim member failed: %d %s", w.Code, w.Body)
	}
	if memberTask.Issue.Kind != "squad_member" {
		t.Fatalf("expected squad_member issue, got %s", memberTask.Issue.Kind)
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"run_id":   memberTask.Run.ID,
		"revision": memberTask.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Member done",
			Memory:         "Member completed check",
			Report:         "Logs checked.",
			WorkflowAction: "complete",
		},
	})
	if w.Code != 200 {
		t.Fatalf("complete member failed: %d %s", w.Code, w.Body)
	}

	// Completed squad_member stage MUST be terminal=true even while root job is in_progress.
	if !checkSessionTerminal(memberTask.Issue.ID) {
		t.Fatalf("expected completed squad_member session to be terminal=true while squad job is in_progress")
	}
	// Leader session still remains non-terminal while root job is in_progress.
	if checkSessionTerminal(planTask.Issue.ID) {
		t.Fatalf("expected squad_leader session to stay terminal=false while squad job is in_progress")
	}

	// Once root job reaches done/cancelled/failed, leader session MUST become terminal=true.
	for _, status := range []string{"done", "cancelled", "failed"} {
		if err := s.updateDiagnosisWithProblems(created.ID, func(j *model.DiagnosisJob) error {
			j.Issues[0].Status = status
			return nil
		}); err != nil {
			t.Fatalf("updateDiagnosis %s failed: %v", status, err)
		}
		if !checkSessionTerminal(planTask.Issue.ID) {
			t.Fatalf("expected squad_leader session to be terminal=true when root status=%s", status)
		}
	}
}
