package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
)

func TestSquadArchiveToolsAndMaterialization(t *testing.T) {
	s, _ := squadServer(t)
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Bindings = []model.DiagnosisBinding{{Component: "storage", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"storage.log"}}}, {Component: "leader", AgentID: "leader", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"private.log"}}}}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "inspect logs", "archive_id": "archive"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ArchiveID != "archive" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	// Bypass the acceptance-planning turn to exercise one real dispatched member.
	if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error { j.Acceptance = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	lead, err := s.claimDiagnosis("squad-runtime")
	if err != nil || lead == nil {
		t.Fatal("no leader task", err)
	}
	if diagnosis.FindTool(lead.Tools, "plan_log_analysis") == nil {
		t.Fatal("leader missing archive tools")
	}
	if err = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		return diagnosis.Complete(j, lead.Run.ID, "squad-runtime", model.DiagnosisFinding{Summary: "dispatch", Memory: "inspect", WorkflowAction: "dispatch", Assignments: []model.SquadAssignment{{RequestID: "inspect", AgentID: "worker", Title: "inspect", Instructions: "read storage"}}}, 0, lead.Run.StartedAt)
	}); err != nil {
		t.Fatal(err)
	}
	member, err := s.claimDiagnosis("squad-runtime")
	if err != nil || member == nil || member.Agent.ID != "worker" {
		t.Fatal("no member task", err)
	}
	plan, err := s.diagnosisTool(context.Background(), job.ID, member.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "plan_log_analysis", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Entries []struct {
			File string `json:"file"`
		} `json:"entries"`
	}
	if err = json.Unmarshal(plan, &result); err != nil || len(result.Entries) != 1 || result.Entries[0].File != "storage.log" {
		t.Fatalf("member catalog leaked scope: %s %v", plan, err)
	}
	for _, test := range []struct {
		file string
		want int
	}{{"private.log", 403}, {"storage.log", 200}} {
		w = diagnosisRequest(s, "POST", "client/materializations", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": member.Run.ID, "file_id": test.file, "selection": map[string]string{"kind": "full"}})
		if w.Code != test.want {
			t.Fatalf("materialize %s: %d %s", test.file, w.Code, w.Body)
		}
	}
	if _, err = s.diagnosisTool(context.Background(), job.ID, member.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "spawn_specialist_inquiry"}); err == nil {
		t.Fatal("squad gained diagnosis dispatch permissions")
	}
	w = diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "invalid", "archive_id": "missing"})
	if w.Code == 201 {
		t.Fatal("missing archive accepted")
	}
}
