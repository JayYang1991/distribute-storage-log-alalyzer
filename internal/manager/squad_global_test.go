package manager

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestGlobalSquadVisibilityAndControl(t *testing.T) {
	s, cfg := squadServer(t)
	for _, name := range []string{"creator", "viewer"} {
		if err := s.store.SaveUser(&model.User{ID: name, Username: name, Role: "user", Status: "active", Permissions: []string{model.PermArchiveUpload}}); err != nil {
			t.Fatal(err)
		}
		s.sessions.Store(name+"-token", name)
	}
	for n := 0; n < 105; n++ {
		status := "done"
		if n%2 == 0 {
			status = "in_progress"
		}
		job := &model.DiagnosisJob{ID: fmt.Sprintf("global-%03d", n), Kind: "squad", Owner: "creator", ArchiveID: "archive", Config: cfg, CreatedAt: time.Now().Add(time.Duration(n) * time.Second), Issues: []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: status}}}
		if err := s.store.CreateDiagnosis(job); err != nil {
			t.Fatal(err)
		}
	}
	for _, token := range []string{"admin-token", "creator-token", "viewer-token"} {
		w := diagnosisRequest(s, "GET", "squad-tasks", token, nil)
		var jobs []struct {
			ID, Owner, Status string
			CanManage         bool `json:"can_manage"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &jobs) != nil || len(jobs) != 105 {
			t.Fatalf("global list %s: %d %s", token, w.Code, w.Body)
		}
		if jobs[0].ID != "global-104" || jobs[0].Owner != "creator" || jobs[0].CanManage != (token != "viewer-token") {
			t.Fatalf("list metadata: %+v", jobs[0])
		}
		if w = diagnosisRequest(s, "GET", "jobs/global-000", token, nil); w.Code != 200 {
			t.Fatalf("view: %d %s", w.Code, w.Body)
		}
	}
	for _, request := range []struct{ method, path string }{
		{"POST", "jobs/global-000/cancel"}, {"DELETE", "jobs/global-000"},
		{"POST", "jobs/global-000/retry"}, {"POST", "jobs/global-000/human-guidance"},
		{"POST", "squad-tasks/global-000/retry"}, {"POST", "squad-tasks/global-000/resume"},
		{"POST", "squad-tasks/global-000/leader-directive"}, {"POST", "squad-tasks/global-000/inject-stage"},
		{"POST", "squad-tasks/global-000/stages/root/steer"},
		{"POST", "squad-tasks/global-000/stages/root/retry"},
		{"GET", "jobs/global-000/log-analyses/missing/content"},
	} {
		w := diagnosisRequest(s, request.method, request.path, "viewer-token", map[string]string{})
		if w.Code != 403 {
			t.Fatalf("viewer %s %s: %d %s", request.method, request.path, w.Code, w.Body)
		}
	}
	job, err := s.store.GetDiagnosis("global-000")
	if err != nil || job.Issues[0].Status != "in_progress" {
		t.Fatalf("denied request changed job: %v", err)
	}
	for n, token := range []string{"creator-token", "admin-token"} {
		id := fmt.Sprintf("global-%03d", n*2)
		w := diagnosisRequest(s, "POST", "jobs/"+id+"/cancel", token, nil)
		if w.Code != 200 {
			t.Fatalf("authorized stop: %d %s", w.Code, w.Body)
		}
		job, err := s.store.GetDiagnosis(id)
		if err != nil || job.Issues[0].Status != "cancelled" {
			t.Fatalf("stop not persisted: %v", err)
		}
		w = diagnosisRequest(s, "DELETE", "jobs/"+id, token, nil)
		if w.Code != 200 {
			t.Fatalf("authorized delete: %d %s", w.Code, w.Body)
		}
		if _, err := s.store.GetDiagnosis(id); err == nil {
			t.Fatal("deleted job remains")
		}
	}
	if w := diagnosisRequest(s, "GET", "squad-tasks", "invalid", nil); w.Code != 401 {
		t.Fatalf("unauthenticated list: %d", w.Code)
	}
}

func TestRegularUserCanCreateAndExecuteSoloAndSquadTasks(t *testing.T) {
	s, _ := squadServer(t)
	for _, u := range []*model.User{
		{ID: "alice", Username: "alice", Role: "user", Status: "active"},
		{ID: "bob", Username: "bob", Role: "user", Status: "active"},
		{ID: "guest-u", Username: "guest-u", Role: "guest", Status: "active"},
	} {
		if err := s.store.SaveUser(u); err != nil {
			t.Fatal(err)
		}
		s.sessions.Store(u.Username+"-token", u.Username)
	}

	// 1. Regular user alice creates a standalone Solo task -> 201 and Owner == alice
	w := diagnosisRequest(s, "POST", "squad-tasks", "alice-token", map[string]any{
		"kind":            "solo",
		"title":           "User solo task",
		"description":     "Investigate slow write latency",
		"direct_agent_id": "worker",
	})
	var soloJob model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &soloJob) != nil {
		t.Fatalf("regular user create solo task failed: %d %s", w.Code, w.Body)
	}
	if soloJob.Owner != "alice" || soloJob.Kind != "solo" {
		t.Fatalf("expected owner=alice kind=solo, got owner=%q kind=%q", soloJob.Owner, soloJob.Kind)
	}

	// 2. Claim and complete alice's Solo task (verifies diagnosisOwner accepts Role=user)
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var soloTask diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &soloTask) != nil {
		t.Fatalf("claim user solo task failed: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   soloJob.ID,
		"run_id":   soloTask.Run.ID,
		"revision": soloTask.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "User solo Turn 1 complete",
			Report:         "Details",
			Verdict:        "supported",
			WorkflowAction: "complete",
		},
	})
	if w.Code != 200 {
		t.Fatalf("complete user solo task failed: %d %s", w.Code, w.Body)
	}

	// 3. Ownership isolation: alice can append solo-turn on her job; bob gets 403 on mutations
	w = diagnosisRequest(s, "POST", "squad-tasks/"+soloJob.ID+"/solo-turn", "alice-token", map[string]any{
		"message": "Follow-up from alice",
	})
	if w.Code != 200 {
		t.Fatalf("owner solo-turn failed: %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct{ method, path string }{
		{"POST", "squad-tasks/" + soloJob.ID + "/solo-turn"},
		{"POST", "squad-tasks/" + soloJob.ID + "/solo-cancel-turn"},
		{"POST", "squad-tasks/" + soloJob.ID + "/escalate"},
		{"POST", "jobs/" + soloJob.ID + "/cancel"},
		{"DELETE", "jobs/" + soloJob.ID},
	} {
		w = diagnosisRequest(s, tc.method, tc.path, "bob-token", map[string]any{"message": "hijack"})
		if w.Code != 403 {
			t.Fatalf("expected 403 for non-owner bob on %s %s, got %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}

	// Cancel alice's active solo turn so squad claim queue is unambiguous
	if w = diagnosisRequest(s, "POST", "squad-tasks/"+soloJob.ID+"/solo-cancel-turn", "alice-token", struct{}{}); w.Code != 200 {
		t.Fatalf("cancel solo turn failed: %d %s", w.Code, w.Body)
	}

	// 4. Regular user alice creates and runs a Squad task -> 201, Owner == alice, and claim succeeds
	w = diagnosisRequest(s, "POST", "squad-tasks", "alice-token", map[string]any{
		"squad_id":    "delivery",
		"title":       "User squad task",
		"description": "Generic squad checklist",
	})
	var squadJob model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &squadJob) != nil {
		t.Fatalf("regular user create squad task failed: %d %s", w.Code, w.Body)
	}
	if squadJob.Owner != "alice" || squadJob.Kind != "squad" {
		t.Fatalf("expected owner=alice kind=squad, got owner=%q kind=%q", squadJob.Owner, squadJob.Kind)
	}
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var squadTask diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &squadTask) != nil || squadTask.JobID != squadJob.ID {
		t.Fatalf("claim user squad task failed: %d %s", w.Code, w.Body)
	}

	// 5. Guest user remains blocked (403) from creating solo or squad tasks
	w = diagnosisRequest(s, "POST", "squad-tasks", "guest-u-token", map[string]any{
		"kind":            "solo",
		"title":           "Guest attempt",
		"direct_agent_id": "worker",
	})
	if w.Code != 403 {
		t.Fatalf("expected 403 for guest create squad-tasks, got %d %s", w.Code, w.Body)
	}
}
