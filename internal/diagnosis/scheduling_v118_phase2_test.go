package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSquadLevelConcurrencyCaps(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin"},
			{ID: "mon", Name: "MON", Instructions: "mon", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{
				ID:                   "sq-cap",
				Name:                 "Capped Squad",
				LeaderAgentID:        "leader",
				MemberIDs:            []string{"leader", "osd", "mon"},
				MaxConcurrentMembers: 1,
				MaxConcurrentJobs:    1,
			},
		},
	}

	j1, err := NewSquadJob("alice", "job-1", "desc", "sq-cap", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j1.Issues[1] = model.DiagnosisIssue{ID: "m1", ParentID: j1.Issues[0].ID, Kind: "squad_member", AgentID: "osd", Status: "todo", QueuedAt: now}
	j1.Issues = append(j1.Issues, model.DiagnosisIssue{ID: "m2", ParentID: j1.Issues[0].ID, Kind: "squad_member", AgentID: "mon", Status: "todo", QueuedAt: now.Add(-45 * time.Second)})

	j2, err := NewSquadJob("bob", "job-2", "desc", "sq-cap", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Claim m1 on j1.
	r1, err := ClaimWithOptions(j1, "builtin/0", nil, now, 1, ClaimOptions{})
	if err != nil || r1 == nil {
		t.Fatalf("expected m1 claim success, got run=%v err=%v", r1, err)
	}
	// m2 on j1 must be deferred by MaxConcurrentMembers=1 even though it uses a DIFFERENT agent (mon).
	r2, err := ClaimWithOptions(j1, "builtin/1", nil, now, 1, ClaimOptions{})
	if err != nil || r2 != nil {
		t.Fatalf("expected m2 deferred by MaxConcurrentMembers=1, got run=%+v err=%v", r2, err)
	}

	// Queue maintenance must refresh m2's QueuedAt instead of timing it out while squad-throttled.
	oldQ := j1.Issues[2].QueuedAt
	MaintainSquadQueues(j1, now, func(model.DiagnosisAgent) string { return "offline" })
	if j1.Issues[2].Status != "todo" || !j1.Issues[2].QueuedAt.After(oldQ) {
		t.Fatalf("expected throttled m2 to remain todo with refreshed QueuedAt, got status=%s q=%v", j1.Issues[2].Status, j1.Issues[2].QueuedAt)
	}

	// j2 must be deferred by MaxConcurrentJobs=1 across jobs of the same squad.
	activeSquadJobs := CountActiveSquadJobs([]model.DiagnosisJob{*j1, *j2}, now)
	if activeSquadJobs["sq-cap"] != 1 {
		t.Fatalf("expected active squad jobs=1, got %d", activeSquadJobs["sq-cap"])
	}
	rj2, err := ClaimWithOptions(j2, "builtin/2", nil, now, 1, ClaimOptions{GlobalSquadActiveJobs: activeSquadJobs})
	if err != nil || rj2 != nil {
		t.Fatalf("expected j2 deferred by MaxConcurrentJobs=1, got run=%+v err=%v", rj2, err)
	}
}
