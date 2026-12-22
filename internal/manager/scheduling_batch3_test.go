package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSquadFastPathAndTemplateReuseAPI(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD Expert", Instructions: "osd", Executor: "builtin"},
			{ID: "mon", Name: "MON Expert", Instructions: "mon", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "osd"},
			{Component: "mon", AgentID: "mon"},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq-fast",
				Name:          "Fast Squad",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader", "osd", "mon"},
				SchedulingPolicy: &model.SquadSchedulingPolicy{
					EnableFastPathSolo:  true,
					EnableTemplateReuse: true,
				},
			},
		},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	adminUser := &model.User{Username: "admin", Role: "admin", Status: "active"}

	// 1. Single-component request downgrades transparently to solo.
	body1, _ := json.Marshal(map[string]any{
		"squad_id":    "sq-fast",
		"archive_id":  "archive",
		"title":       "osd slow ops",
		"description": "investigate osd latency",
	})
	req1 := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squad-tasks", bytes.NewReader(body1))
	w1 := httptest.NewRecorder()
	s.handleSquadTasks(w1, req1, []string{"squad-tasks"}, adminUser)
	if w1.Code != http.StatusCreated {
		t.Fatalf("expected 201 for fast-path task, got %d: %s", w1.Code, w1.Body.String())
	}
	var created1 model.DiagnosisJob
	_ = json.Unmarshal(w1.Body.Bytes(), &created1)
	if created1.Kind != "solo" || created1.DirectAgentID != "osd" {
		t.Fatalf("expected fast-path solo downgrade to osd, got kind=%s direct=%s", created1.Kind, created1.DirectAgentID)
	}

	// 2. Multi-component task stays orchestrated and reuses template when cached.
	tplKey := diagnosis.SquadTemplateKey("sq-fast", "generic", "")
	if err := s.store.SaveSquadTemplate(model.SquadPlanTemplate{
		Key:          tplKey,
		SquadID:      "sq-fast",
		WorkflowType: "generic",
		Criteria:     []model.SquadAcceptanceCriterion{{ID: "c1", Description: "d", Verification: "v"}},
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	body2, _ := json.Marshal(map[string]any{
		"squad_id":    "sq-fast",
		"archive_id":  "archive",
		"title":       "cluster outage",
		"description": "both osd and mon impacted",
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squad-tasks", bytes.NewReader(body2))
	w2 := httptest.NewRecorder()
	s.handleSquadTasks(w2, req2, []string{"squad-tasks"}, adminUser)
	if w2.Code != http.StatusCreated {
		t.Fatalf("expected 201 for multi-component task, got %d: %s", w2.Code, w2.Body.String())
	}
	var created2 model.DiagnosisJob
	_ = json.Unmarshal(w2.Body.Bytes(), &created2)
	if created2.Kind != "squad" {
		t.Fatalf("expected multi-component task to stay squad, got %s", created2.Kind)
	}
	if created2.Acceptance == nil || created2.Acceptance.Status != "frozen" || len(created2.Acceptance.Criteria) != 1 {
		t.Fatalf("expected cached template applied on creation, got %+v", created2.Acceptance)
	}
	tplAfter, _ := s.store.GetSquadTemplate(tplKey)
	if tplAfter == nil || tplAfter.UseCount != 1 {
		t.Fatalf("expected template UseCount=1, got %+v", tplAfter)
	}

	// 3. Completing a passed squad job saves/refreshes the template via onDiagnosisJobStateUpdated.
	created2.Issues[0].Status = "done"
	created2.Acceptance.Status = "passed"
	created2.Acceptance.Criteria = append(created2.Acceptance.Criteria, model.SquadAcceptanceCriterion{ID: "c2", Description: "d2", Verification: "v2"})
	s.onDiagnosisJobStateUpdated("in_progress", &created2, nil)
	tplSaved, _ := s.store.GetSquadTemplate(tplKey)
	if tplSaved == nil || len(tplSaved.Criteria) != 2 {
		t.Fatalf("expected template refreshed on passed completion, got %+v", tplSaved)
	}
}
