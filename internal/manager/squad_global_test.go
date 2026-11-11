package manager

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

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
		{"POST", "squad-tasks/global-000/stages/root/retry"}, {"POST", "squad-tasks"},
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
