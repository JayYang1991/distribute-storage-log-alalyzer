package manager

import (
	"context"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestFairQueueInterleavesOwnersAndPreventsStarvation(t *testing.T) {
	base := time.Now().UTC()
	jobs := []model.DiagnosisJob{
		{ID: "a1", Owner: "alice", Kind: "squad", Priority: 1, CreatedAt: base},
		{ID: "a2", Owner: "alice", Kind: "squad", Priority: 1, CreatedAt: base.Add(time.Second)},
		{ID: "a3", Owner: "alice", Kind: "squad", Priority: 1, CreatedAt: base.Add(2 * time.Second)},
		{ID: "b1", Owner: "bob", Kind: "squad", Priority: 1, CreatedAt: base.Add(3 * time.Second)},
		{ID: "hi", Owner: "carol", Kind: "squad", Priority: 3, CreatedAt: base.Add(10 * time.Second)},
	}

	ordered := OrderJobsFairly(jobs, nil)
	got := []string{ordered[0].ID, ordered[1].ID, ordered[2].ID, ordered[3].ID, ordered[4].ID}
	want := []string{"hi", "a1", "b1", "a2", "a3"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("position %d: want %s, got %s (full=%v)", i, want[i], got[i], got)
		}
	}

	// If alice was served more recently than bob, bob goes first at equal priority.
	cursor := map[string]uint64{"alice|squad": 10, "bob|squad": 2}
	ordered2 := OrderJobsFairly(jobs, cursor)
	if ordered2[1].Owner != "bob" {
		t.Fatalf("expected bob before alice after cursor weighting, got %s", ordered2[1].Owner)
	}
}

func TestAutopilotConcurrencyQuotaProtectsManualJobs(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID:                 "leader",
		MaxConcurrentAutopilotRuns: 1,
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 4},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	ap1, _ := diagnosis.NewSquadJobWithArchive("admin", "ap-1", "cron", "sq1", "", cfg)
	ap1.AutopilotID = "ap-rule-1"
	ap2, _ := diagnosis.NewSquadJobWithArchive("admin", "ap-2", "cron", "sq1", "", cfg)
	ap2.AutopilotID = "ap-rule-1"
	manual, _ := diagnosis.NewSquadJobWithArchive("admin", "manual-1", "urgent", "sq1", "", cfg)

	for _, j := range []*model.DiagnosisJob{ap1, ap2, manual} {
		j.Priority = 1
		if err := s.store.CreateDiagnosis(j); err != nil {
			t.Fatal(err)
		}
	}

	t1, err := s.claimDiagnosis("builtin/0")
	if err != nil || t1 == nil {
		t.Fatalf("expected first claim success, got task=%v err=%v", t1, err)
	}
	t2, err := s.claimDiagnosis("builtin/1")
	if err != nil || t2 == nil {
		t.Fatalf("expected second claim success, got task=%v err=%v", t2, err)
	}
	// With apCap=1, at most one of ap1/ap2 can run concurrently; manual MUST run alongside.
	claimed := map[string]bool{t1.JobID: true, t2.JobID: true}
	if !claimed[manual.ID] {
		t.Fatalf("expected manual job to be claimed despite autopilot backlog, got %+v", claimed)
	}
	if claimed[ap1.ID] && claimed[ap2.ID] {
		t.Fatalf("expected autopilot cap=1 to prevent both ap1 and ap2 running concurrently")
	}

	// Third slot must not claim the remaining autopilot job while cap=1 is saturated.
	t3, err := s.claimDiagnosis("builtin/2")
	if err != nil {
		t.Fatalf("unexpected error on builtin/2: %v", err)
	}
	if t3 != nil {
		t.Fatalf("expected second autopilot job deferred by quota=1, got %s", t3.JobID)
	}
}

func TestSchedulerWakesImmediatelyOnNotify(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.startDiagnosisScheduler(ctx)
	// Allow initial pass to enter select waiting on notifyCh / 2s ticker.
	time.Sleep(80 * time.Millisecond)

	j, _ := diagnosis.NewSquadJobWithArchive("admin", "fast-wake", "desc", "sq1", "", cfg)
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	s.notifyTaskAvailable()

	deadline := start.Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		fresh, err := s.store.GetDiagnosis(j.ID)
		if err == nil && len(fresh.Runs) > 0 {
			return // Woke and claimed well before the 2s fallback ticker!
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected event-driven wakeup to claim job within 600ms")
}
