package manager

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestHASchedulerEpochFencingAndStandbyGating(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.HAMode = "backup"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	ha := NewHAManager(cfg, st)
	s := NewServer(cfg, st, nil)
	s.ha = ha
	defer s.serverCancel()

	// Standby node must refuse claims and return 503 on diagnosis HTTP routes.
	if _, err := s.claimDiagnosis("builtin/0"); !errors.Is(err, ErrStandbyNode) {
		t.Fatalf("expected ErrStandbyNode on standby claim, got %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks", bytes.NewReader(nil))
	w := httptest.NewRecorder()
	s.handleDiagnosis(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on standby /api/diagnosis, got %d", w.Code)
	}

	// Promote to active -> monotonic epoch advances and scheduling resumes.
	if err := ha.PromoteToActive("test failover"); err != nil {
		t.Fatal(err)
	}
	e1 := ha.FencingEpoch()
	if e1 == 0 {
		t.Fatalf("expected non-zero fencing epoch after promotion")
	}
	if ha.GetStatus().SchedulerEpoch != e1 {
		t.Fatalf("expected HAStatus.SchedulerEpoch=%d, got %d", e1, ha.GetStatus().SchedulerEpoch)
	}

	dCfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	j, _ := diagnosis.NewSquadJob("admin", "ha-job", "desc", "sq1", dCfg)
	if err := st.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatalf("expected active HA manager to claim job, got task=%v err=%v", task, err)
	}
	if task.Run.FencingEpoch != e1 {
		t.Fatalf("expected claimed run FencingEpoch=%d, got %d", e1, task.Run.FencingEpoch)
	}

	// Epoch persists monotonically across manager restarts.
	nextEpoch, err := st.AdvanceSchedulerEpoch(e1)
	if err != nil || nextEpoch <= e1 {
		t.Fatalf("expected persisted epoch > %d, got %d err=%v", e1, nextEpoch, err)
	}
}
