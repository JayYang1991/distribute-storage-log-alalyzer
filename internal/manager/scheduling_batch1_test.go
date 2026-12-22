package manager

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestManagerClaimEnforcesGlobalAgentConcurrency(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 1},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}

	j1, err := diagnosis.NewSquadJobWithArchive("admin", "job-1", "first", "sq1", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := diagnosis.NewSquadJobWithArchive("admin", "job-2", "second", "sq1", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j1.Priority = 2
	j2.Priority = 1
	j1.Issues[1].QueuedAt = time.Now().UTC().Add(-time.Second)
	j2.Issues[1].QueuedAt = time.Now().UTC().Add(-time.Second)
	if err := s.store.CreateDiagnosis(j1); err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(j2); err != nil {
		t.Fatal(err)
	}

	task1, err := s.claimDiagnosis("builtin/0")
	if err != nil {
		t.Fatalf("claim builtin/0 failed: %v", err)
	}
	if task1 == nil || task1.JobID != j1.ID {
		t.Fatalf("expected job-1 claimed on builtin/0, got %+v", task1)
	}

	// builtin/1 is free, but leader has global MaxConcurrentRuns=1, so job-2 must wait.
	task2, err := s.claimDiagnosis("builtin/1")
	if err != nil {
		t.Fatalf("claim builtin/1 failed: %v", err)
	}
	if task2 != nil {
		t.Fatalf("expected job-2 deferred due to global agent cap, got %+v", task2)
	}

	// Once job-1 finishes its run, builtin/1 can immediately claim job-2.
	if err := s.store.UpdateDiagnosis(j1.ID, func(job *model.DiagnosisJob) error {
		job.Runs[0].Status = "succeeded"
		job.Runs[0].CompletedAt = time.Now().UTC()
		job.Issues[0].Status = "done"
		job.Issues[1].Status = "done"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	task2After, err := s.claimDiagnosis("builtin/1")
	if err != nil {
		t.Fatalf("claim builtin/1 after release failed: %v", err)
	}
	if task2After == nil || task2After.JobID != j2.ID {
		t.Fatalf("expected job-2 claimed after slot release, got %+v", task2After)
	}
}
