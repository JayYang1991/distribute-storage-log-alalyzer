package manager

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestArchiveDiagnosisTaskPermissions(t *testing.T) {
	s, _ := squadServer(t)
	for _, name := range []string{"creator", "viewer"} {
		if err := s.store.SaveUser(&model.User{ID: name, Username: name, Role: "user", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		s.sessions.Store(name+"-token", name)
	}
	for _, kind := range []string{"diagnosis", "squad"} {
		for _, status := range []string{"in_progress", "done"} {
			for _, token := range []string{"creator-token", "admin-token"} {
				id := fmt.Sprintf("%s-%s-%s", kind, status, token)
				job := &model.DiagnosisJob{ID: id, Kind: kind, Owner: "creator", ArchiveID: "archive", CreatedAt: time.Now(), Issues: []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: status}}}
				if err := s.store.CreateDiagnosis(job); err != nil {
					t.Fatal(err)
				}
				listPath := "jobs?archive_id=archive"
				if kind == "squad" {
					listPath = "squad-tasks?archive_id=archive"
				}
				w := diagnosisRequest(s, "GET", listPath, token, nil)
				var list []struct {
					ID, Owner string
					CanManage bool `json:"can_manage"`
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list) != 1 || list[0].ID != id || list[0].Owner != "creator" || !list[0].CanManage {
					t.Fatalf("history ownership: %d %s", w.Code, w.Body)
				}
				for _, request := range []struct{ method, path string }{{"POST", "jobs/" + id + "/cancel"}, {"DELETE", "jobs/" + id}} {
					w = diagnosisRequest(s, request.method, request.path, "viewer-token", nil)
					if w.Code != 403 {
						t.Fatalf("viewer changed %s: %d %s", id, w.Code, w.Body)
					}
				}
				got, err := s.store.GetDiagnosis(id)
				if err != nil || got.Issues[0].Status != status {
					t.Fatalf("denial changed task: %v", err)
				}
				if status == "in_progress" {
					w = diagnosisRequest(s, "POST", "jobs/"+id+"/cancel", token, nil)
					if w.Code != 200 {
						t.Fatalf("authorized stop: %d %s", w.Code, w.Body)
					}
				}
				w = diagnosisRequest(s, "DELETE", "jobs/"+id, token, nil)
				if w.Code != 200 {
					t.Fatalf("authorized history delete: %d %s", w.Code, w.Body)
				}
				if _, err := s.store.GetDiagnosis(id); err == nil {
					t.Fatal("deleted task remains")
				}
			}
		}
	}
}
