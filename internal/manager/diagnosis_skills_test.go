package manager

import (
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
)

func TestDiagnosisSharedSkillsPersistence(t *testing.T) {
	s, _ := diagnosisServer(t)
	cfg := model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "review", Name: "Review", Content: "snapshot"}}, Agents: []model.DiagnosisAgent{{ID: "sre", Executor: "builtin", Instructions: "inspect", SkillIDs: []string{"review"}}, {ID: "storage", Executor: "builtin", Instructions: "inspect", SkillIDs: []string{"review"}}}, SREAgentID: "sre"}
	w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	var saved model.DiagnosisConfig
	w = diagnosisRequest(s, "GET", "config", "admin-token", nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &saved) != nil || len(saved.Skills) != 1 || saved.Agents[1].SkillIDs[0] != "review" {
		t.Fatalf("load: %s", w.Body)
	}
	job, err := diagnosis.NewJob("admin", "archive", "storage timeout", saved)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	saved.Skills[0].Content = "updated"
	w = diagnosisRequest(s, "PUT", "config", "admin-token", saved)
	if w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	stored, err := s.store.GetDiagnosis(job.ID)
	if err != nil || stored.Config.Skills[0].Content != "snapshot" {
		t.Fatal("existing job skill snapshot changed", err)
	}
	if json.Unmarshal(w.Body.Bytes(), &saved) != nil {
		t.Fatal("invalid saved config")
	}
	saved.Skills = nil
	w = diagnosisRequest(s, "PUT", "config", "admin-token", saved)
	if w.Code != 400 {
		t.Fatalf("dangling binding accepted: %d", w.Code)
	}
	w = diagnosisRequest(s, "PUT", "config", "invalid-token", cfg)
	if w.Code != 401 {
		t.Fatal("unauthenticated modification allowed")
	}
}
