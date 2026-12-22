package manager

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestControlStreamCancelPushAndDecoupledMaintenance(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	ch, unsub := s.subscribeRuntimeControl("rt-1")
	defer unsub()

	before := &model.DiagnosisJob{
		ID:   "job-1",
		Runs: []model.DiagnosisRun{{ID: "run-1", RuntimeID: "rt-1", Status: "running"}},
	}
	after := &model.DiagnosisJob{
		ID:   "job-1",
		Runs: []model.DiagnosisRun{{ID: "run-1", RuntimeID: "rt-1", Status: "cancelled"}},
	}
	s.pushCancelledRunsDiff(before, after, "early_stopped")

	select {
	case ev := <-ch:
		if ev.Type != "run.cancel" || ev.RunID != "run-1" || ev.Reason != "early_stopped" {
			t.Fatalf("unexpected control event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected run.cancel event pushed to subscribed runtime")
	}

	// Decoupled maintenance updates lastMaintainedAt and skips redundant maintenance on rapid back-to-back claims.
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	j, _ := diagnosis.NewSquadJob("admin", "m-job", "desc", "sq1", cfg)
	_ = s.store.CreateDiagnosis(j)
	if _, err := s.claimDiagnosis("builtin/0"); err != nil {
		t.Fatal(err)
	}
	t1 := s.lastMaintainedAt
	if t1.IsZero() {
		t.Fatalf("expected lastMaintainedAt set on first claim")
	}
	if _, err := s.claimDiagnosis("builtin/1"); err != nil {
		t.Fatal(err)
	}
	if !s.lastMaintainedAt.Equal(t1) {
		t.Fatalf("expected rapid second claim to skip redundant maintenance pass")
	}
}
