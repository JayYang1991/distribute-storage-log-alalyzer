package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func squadServer(t *testing.T) (*Server, model.DiagnosisConfig) {
	t.Helper()
	s, _ := diagnosisServer(t)
	h := sha256.Sum256([]byte("squad-runtime-token"))
	rt := model.DiagnosisRuntime{ID: "squad-runtime", Approved: true, TokenHash: hex.EncodeToString(h[:]), LastSeen: time.Now(), Agents: []model.DiagnosisCapability{{ID: "fixture", Kind: "command", Available: true}}}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{SREAgentID: "leader", Agents: []model.DiagnosisAgent{{ID: "leader", Name: "Lead", Executor: "remote", RuntimeIDs: []string{rt.ID}, ExecutorID: "fixture", Instructions: "coordinate"}, {ID: "worker", Name: "Worker", Executor: "remote", RuntimeIDs: []string{rt.ID}, ExecutorID: "fixture", Instructions: "deliver"}}, Squads: []model.AgentSquad{{ID: "delivery", Name: "Delivery", LeaderAgentID: "leader", MemberIDs: []string{"leader", "worker"}, Instructions: "coordinate general tasks"}}}
	w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg)
	if w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	return s, cfg
}

func TestSquadTaskAPIExecutionAndAuthorization(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "Write a release checklist", "description": "No archive, generic task"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ArchiveID != "" || job.Kind != "squad" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "GET", "jobs", "admin-token", nil)
	if w.Code != 200 || w.Body.String() != "[]\n" {
		t.Fatalf("squad leaked into diagnostic list: %s", w.Body)
	}
	w = diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(job.ID)) {
		t.Fatal("generic task missing from squad list")
	}
	var squadList []map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &squadList); err != nil || len(squadList) == 0 {
		t.Fatalf("failed to decode squad-tasks list: %v", err)
	}
	if _, ok := squadList[0]["duration_ms"]; !ok {
		t.Fatal("squad-tasks list item missing duration_ms")
	}
	if _, ok := squadList[0]["updated_at"]; !ok {
		t.Fatal("squad-tasks list item missing updated_at")
	}
	claim := func() diagnosis.Task {
		t.Helper()
		w := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
		var task diagnosis.Task
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.Kind != "squad" {
			t.Fatalf("claim: %d %s", w.Code, w.Body)
		}
		return task
	}
	lead := claim()
	plan := model.DiagnosisFinding{Summary: "criteria generated", Memory: "criteria", WorkflowAction: "plan", AcceptanceCriteria: []model.SquadAcceptanceCriterion{{ID: "C1", Description: "Deliver a release checklist", Verification: "Check the recorded final report"}}}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": lead.Run.ID, "revision": lead.Issue.MemoryRevision, "result": plan})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	lead = claim()
	if lead.Agent.ID != "leader" || lead.Squad.Instructions == "" {
		t.Fatal("default receiver not briefed")
	}
	if _, err := s.diagnosisTool(context.Background(), job.ID, lead.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_log_context", File: "storage.log"}); err == nil {
		t.Fatal("general squad gained archive tools")
	}
	if _, err := s.diagnosisTool(context.Background(), job.ID, lead.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "list_squad_members"}); err != nil {
		t.Fatal("roster unavailable", err)
	}
	f := model.DiagnosisFinding{Summary: "dispatch", Memory: "notes", WorkflowAction: "dispatch", Assignments: []model.SquadAssignment{{RequestID: "plan", AgentID: "worker", Title: "Write plan", Instructions: "Return a checklist"}}}
	complete := func(task diagnosis.Task, result model.DiagnosisFinding) *httptest.ResponseRecorder {
		return diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": task.Run.ID, "revision": task.Issue.MemoryRevision, "result": result})
	}
	if w = complete(lead, f); w.Code != 200 {
		t.Fatalf("dispatch: %d %s", w.Code, w.Body)
	}
	if w = complete(lead, f); w.Code != 200 {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	worker := claim()
	if worker.Agent.ID != "worker" || worker.Squad.Instructions != "" {
		t.Fatal("wrong member briefing")
	}
	if w = complete(worker, f); w.Code != 400 {
		t.Fatal("member delegated outside leader protocol")
	}
	result := model.DiagnosisFinding{Summary: "checklist delivered", Memory: "notes", Report: "Version, configuration, rollback", WorkflowAction: "complete"}
	if w = complete(worker, result); w.Code != 200 {
		t.Fatalf("member complete: %d %s", w.Code, w.Body)
	}
	review := claim()
	if review.Agent.ID != "leader" || review.Issue.ID == lead.Issue.ID {
		t.Fatal("leader not re-triggered")
	}
	result.AcceptanceChecks = []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "passed", Reason: "Final report provides the requested checklist", EvidenceIssueIDs: []string{review.Issue.ID}}}
	if w = complete(review, result); w.Code != 200 {
		t.Fatalf("delivery: %d %s", w.Code, w.Body)
	}
	saved, err := s.store.GetDiagnosis(job.ID)
	if err != nil || saved.Issues[0].Status != "done" || saved.Issues[0].Result.Report != result.Report {
		t.Fatal("general report was replaced by diagnosis report", err)
	}
	if err = s.store.SaveUser(&model.User{ID: "member-user", Username: "member-user", Role: "user", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s.sessions.Store("member-token", "member-user")
	for _, path := range []string{"squad-tasks", "jobs/" + job.ID} {
		w = diagnosisRequest(s, "GET", path, "member-token", nil)
		if w.Code != 200 {
			t.Fatalf("nonadmin cannot view global squad task %s: %d", path, w.Code)
		}
	}
}

func TestSquadTaskIdempotencyAndSnapshot(t *testing.T) {
	s, _ := squadServer(t)
	submit := func(title string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"squad_id": "delivery", "title": title})
		r := httptest.NewRequest("POST", "/api/diagnosis/squad-tasks", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer admin-token")
		r.Header.Set("Idempotency-Key", "same-submission")
		w := httptest.NewRecorder()
		s.handleDiagnosis(w, r)
		return w
	}
	w := submit("deliver")
	var original model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &original) != nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = submit("deliver")
	var duplicate model.DiagnosisJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &duplicate) != nil || duplicate.ID != original.ID {
		t.Fatal("submission replay duplicated task")
	}
	if w = submit("different"); w.Code != 409 {
		t.Fatal("idempotency key accepted changed task")
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Squads = nil
	if w = diagnosisRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatal("cannot remove squad for future tasks")
	}
	saved, _ := s.store.GetDiagnosis(original.ID)
	if saved.Squad.Name != "Delivery" || len(saved.Squad.MemberIDs) != 2 {
		t.Fatal("squad edit changed active task snapshot")
	}
	if task, err := s.claimDiagnosis("squad-runtime"); err != nil || task == nil {
		t.Fatal("historical squad lost routing after deletion", err)
	}
}

func TestSquadOwnerDemotionStopsExecution(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "deliver"})
	if w.Code != 201 {
		t.Fatal(w.Body)
	}
	task, err := s.claimDiagnosis("squad-runtime")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	u, _ := s.store.GetUserByUsername("admin")
	u.Role = "user"
	if err = s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/heartbeat", "squad-runtime-token", map[string]any{"job_id": task.JobID, "run_id": task.Run.ID})
	if w.Code != 403 {
		t.Fatalf("demoted owner retained execution: %d %s", w.Code, w.Body)
	}
}

func TestSquadDiscussionAPIAndTools(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "discuss"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatal(w.Body)
	}
	task, err := s.claimDiagnosis("squad-runtime")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "jobs/"+job.ID+"/human-guidance", "admin-token", map[string]string{"issue_id": task.Issue.ID, "content": "administrator discussion"})
	if w.Code != 200 {
		t.Fatalf("post discussion: %d %s", w.Code, w.Body)
	}
	if _, err = s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "post_squad_message", Summary: "leader update"}); err != nil {
		t.Fatal(err)
	}
	out, err := s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_squad_discussion"})
	if err != nil || !bytes.Contains(out, []byte("administrator discussion")) || !bytes.Contains(out, []byte("leader update")) {
		t.Fatalf("discussion unavailable: %s %v", out, err)
	}
	current, _ := s.store.GetDiagnosis(job.ID)
	if current.Messages[0].Author != "admin" || current.Messages[1].AgentID != "leader" {
		t.Fatal("discussion actor identities incorrect")
	}
}
