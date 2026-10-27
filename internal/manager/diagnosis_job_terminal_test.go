package manager

import (
	"crypto/sha256"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"
)

func TestDiagnosisJobTerminalStatusAndClientQuery(t *testing.T) {
	s, _ := squadServer(t)

	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id": "delivery",
		"title":    "test job terminal lifecycle",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create task failed: %d %s", w.Code, w.Body)
	}

	// Bypass acceptance plan to directly test dispatch and completion
	if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Acceptance = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	lead, err := s.claimDiagnosis("squad-runtime")
	if err != nil || lead == nil {
		t.Fatalf("claim failed: %v", err)
	}

	// 1. Leader submits dispatch -> Job is NOT terminal (terminal: false)
	dispatchReq := map[string]interface{}{
		"job_id":   job.ID,
		"run_id":   lead.Run.ID,
		"revision": 0,
		"result": model.DiagnosisFinding{
			Summary:        "dispatch worker",
			Memory:         "working",
			WorkflowAction: "dispatch",
			Assignments: []model.SquadAssignment{
				{RequestID: "step-1", AgentID: "worker", Title: "analyze", Instructions: "run check"},
			},
		},
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", dispatchReq)
	if w.Code != 200 {
		t.Fatalf("dispatch complete returned %d: %s", w.Code, w.Body)
	}
	var completeResp struct {
		Ok       bool `json:"ok"`
		Terminal bool `json:"terminal"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &completeResp); err != nil {
		t.Fatalf("unmarshal complete resp failed: %v", err)
	}
	if !completeResp.Ok || completeResp.Terminal {
		t.Fatalf("expected completeResp {ok: true, terminal: false}, got %+v", completeResp)
	}

	// 2. Query job-status from authorized runtime -> terminal must be false
	w = diagnosisRequest(s, "POST", "client/job-status", "squad-runtime-token", map[string]string{
		"job_id": job.ID,
	})
	if w.Code != 200 {
		t.Fatalf("job-status returned %d: %s", w.Code, w.Body)
	}
	var jobStatusResp struct {
		Status   string `json:"status"`
		Terminal bool   `json:"terminal"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &jobStatusResp); err != nil {
		t.Fatalf("unmarshal job-status resp failed: %v", err)
	}
	if jobStatusResp.Terminal {
		t.Fatalf("expected job-status terminal: false, got %+v", jobStatusResp)
	}

	// 3. Unauthorized runtime (valid runtime token, but no execution history for this job) must get 403
	hOther := sha256.Sum256([]byte("other-runtime-token"))
	rtOther := model.DiagnosisRuntime{
		ID:        "other-runtime",
		Approved:  true,
		TokenHash: hex.EncodeToString(hOther[:]),
		LastSeen:  time.Now(),
	}
	if err := s.store.SaveDiagnosisRuntime(rtOther); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/job-status", "other-runtime-token", map[string]string{
		"job_id": job.ID,
	})
	if w.Code != 403 {
		t.Fatalf("expected 403 for other runtime without job history, got %d", w.Code)
	}

	// 4. Member completes task
	member, err := s.claimDiagnosis("squad-runtime")
	if err != nil || member == nil {
		t.Fatalf("claim member failed: %v", err)
	}
	memberReq := map[string]interface{}{
		"job_id":   job.ID,
		"run_id":   member.Run.ID,
		"revision": 0,
		"result": model.DiagnosisFinding{
			Summary:        "member finished analysis",
			Memory:         "member done",
			WorkflowAction: "complete",
		},
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", memberReq)
	if w.Code != 200 {
		t.Fatalf("member complete failed: %d %s", w.Code, w.Body)
	}

	// 5. Leader delivers final complete -> Job is now terminal (terminal: true)
	leadFinal, err := s.claimDiagnosis("squad-runtime")
	if err != nil || leadFinal == nil {
		t.Fatalf("claim lead final failed: %v", err)
	}
	deliverReq := map[string]interface{}{
		"job_id":   job.ID,
		"run_id":   leadFinal.Run.ID,
		"revision": leadFinal.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "all deliverables met",
			Memory:         "squad delivery complete",
			WorkflowAction: "complete",
		},
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", deliverReq)
	if w.Code != 200 {
		t.Fatalf("deliver complete returned %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &completeResp); err != nil {
		t.Fatalf("unmarshal final complete resp failed: %v", err)
	}
	if !completeResp.Ok || !completeResp.Terminal {
		t.Fatalf("expected completeResp {ok: true, terminal: true}, got %+v", completeResp)
	}

	// 6. Query job-status after delivery -> terminal must be true
	w = diagnosisRequest(s, "POST", "client/job-status", "squad-runtime-token", map[string]string{
		"job_id": job.ID,
	})
	if w.Code != 200 {
		t.Fatalf("job-status post-delivery returned %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &jobStatusResp); err != nil {
		t.Fatalf("unmarshal post-delivery job-status failed: %v", err)
	}
	if !jobStatusResp.Terminal || jobStatusResp.Status != "done" {
		t.Fatalf("expected job-status {status: done, terminal: true}, got %+v", jobStatusResp)
	}
}
