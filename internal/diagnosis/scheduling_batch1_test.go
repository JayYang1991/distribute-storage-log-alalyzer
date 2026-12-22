package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestGlobalAgentConcurrencyLedger(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD Expert", Instructions: "osd", Executor: "builtin", MaxConcurrentRuns: 1},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd"}},
		},
	}

	j1, err := NewSquadJobWithArchive("alice", "job-1", "desc", "sq1", "", cfg)
	if err != nil {
		t.Fatalf("NewSquadJobWithArchive j1: %v", err)
	}
	j2, err := NewSquadJobWithArchive("bob", "job-2", "desc", "sq1", "", cfg)
	if err != nil {
		t.Fatalf("NewSquadJobWithArchive j2: %v", err)
	}

	// Put a ready squad_member assigned to "osd" in both jobs.
	j1.Issues[1].Kind = "squad_member"
	j1.Issues[1].AgentID = "osd"
	j1.Issues[1].Status = "todo"
	j1.Issues[1].QueuedAt = now.Add(-45 * time.Second)
	j2.Issues[1].Kind = "squad_member"
	j2.Issues[1].AgentID = "osd"
	j2.Issues[1].Status = "todo"
	j2.Issues[1].QueuedAt = now.Add(-45 * time.Second)

	// Claim job-1 on builtin/0.
	r1, err := ClaimWithOptions(j1, "builtin/0", nil, now, 1, ClaimOptions{})
	if err != nil || r1 == nil {
		t.Fatalf("expected j1 claim to succeed, got run=%v err=%v", r1, err)
	}

	usage := CountActiveAgentRuns([]model.DiagnosisJob{*j1, *j2}, now)
	if usage["osd"] != 1 {
		t.Fatalf("expected global active count for osd=1, got %d", usage["osd"])
	}

	// Claiming job-2 on builtin/1 must be blocked by the cross-job ledger.
	r2, err := ClaimWithOptions(j2, "builtin/1", nil, now, 1, ClaimOptions{GlobalAgentUsage: usage})
	if err != nil {
		t.Fatalf("unexpected error on j2 claim: %v", err)
	}
	if r2 != nil {
		t.Fatalf("expected j2 claim to be deferred by global agent cap, got run %s", r2.ID)
	}

	// Waiting for a globally busy agent slot must refresh QueuedAt instead of timing out.
	oldQueuedAt := j2.Issues[1].QueuedAt
	changed := MaintainQueuesWithGlobalUsage(j2, now, func(model.DiagnosisAgent) string { return "offline" }, usage)
	if !changed {
		t.Fatalf("expected queue maintenance to refresh queued_at while globally busy")
	}
	if j2.Issues[1].Status != "todo" {
		t.Fatalf("expected globally busy issue to remain todo, got %s (%s)", j2.Issues[1].Status, j2.Issues[1].Error)
	}
	if !j2.Issues[1].QueuedAt.After(oldQueuedAt) {
		t.Fatalf("expected QueuedAt to be refreshed forward from %v, got %v", oldQueuedAt, j2.Issues[1].QueuedAt)
	}
}

func TestSquadFastFailAndSameRoleFallback(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID:      "leader",
		QueueTimeoutSec: 600,
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd-primary", Name: "OSD Primary", Instructions: "osd", Executor: "remote", RuntimeIDs: []string{"rt-1"}},
			{ID: "osd-backup", Name: "OSD Backup", Instructions: "osd backup", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "osd-primary", FallbackAgentID: "osd-backup"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd-primary", "osd-backup"}},
		},
	}

	j, err := NewSquadJobWithArchive("alice", "osd-job", "check osd", "sq1", "archive-1", cfg)
	if err != nil {
		t.Fatalf("NewSquadJob: %v", err)
	}
	// Replace leader stage with a ready member stage targeting osd-primary.
	j.Issues[1] = model.DiagnosisIssue{
		ID:        "member-1",
		ParentID:  j.Issues[0].ID,
		Kind:      "squad_member",
		Component: "osd",
		Title:     "Analyze OSD",
		AgentID:   "osd-primary",
		Status:    "todo",
		Phase:     "queued",
		QueuedAt:  now.Add(-31 * time.Second),
	}

	// Only osd-primary is offline; fast-fail after 30s should route directly to osd-backup (no leader turn!).
	unavail := func(a model.DiagnosisAgent) string {
		if a.ID == "osd-primary" {
			return "runtime rt-1 offline"
		}
		return ""
	}
	if !MaintainSquadQueues(j, now, unavail) {
		t.Fatalf("expected MaintainSquadQueues to apply fast-fail fallback")
	}
	if j.Issues[1].AgentID != "osd-backup" || j.Issues[1].Status != "todo" || j.Issues[1].Phase != "fallback_queued" {
		t.Fatalf("expected automatic fallback to osd-backup, got agent=%s status=%s phase=%s err=%s",
			j.Issues[1].AgentID, j.Issues[1].Status, j.Issues[1].Phase, j.Issues[1].Error)
	}

	// If the backup also fails via runtime unavailable after 30s, member fails cleanly for leader handling.
	j.Issues[1].QueuedAt = now.Add(-31 * time.Second)
	allOffline := func(a model.DiagnosisAgent) string { return "all runtimes offline" }
	if !MaintainSquadQueues(j, now, allOffline) {
		t.Fatalf("expected MaintainSquadQueues to fail member once fallback exhausted")
	}
	if j.Issues[1].Status != "failed" || j.Issues[1].Phase != "execution_failed" {
		t.Fatalf("expected member failed after exhausting fallback, got status=%s phase=%s", j.Issues[1].Status, j.Issues[1].Phase)
	}
}

func TestSquadMemberRunFailUsesSameRoleFallback(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd-primary", Name: "OSD Primary", Instructions: "osd", Executor: "builtin"},
			{ID: "osd-backup", Name: "OSD Backup", Instructions: "osd backup", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "osd-primary", FallbackAgentID: "osd-backup"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd-primary", "osd-backup"}},
		},
	}

	j, err := NewSquadJobWithArchive("alice", "osd-run-fail", "check osd", "sq1", "archive-1", cfg)
	if err != nil {
		t.Fatalf("NewSquadJob: %v", err)
	}
	j.Issues[1] = model.DiagnosisIssue{
		ID:        "member-1",
		ParentID:  j.Issues[0].ID,
		Kind:      "squad_member",
		Component: "osd",
		Title:     "Analyze OSD",
		AgentID:   "osd-primary",
		Status:    "todo",
		Phase:     "queued",
		QueuedAt:  now,
	}

	r, err := Claim(j, "builtin/0", now)
	if err != nil || r == nil {
		t.Fatalf("expected claim success, got run=%v err=%v", r, err)
	}
	if err := Fail(j, r.ID, "builtin/0", "transient crash", now.Add(time.Second)); err != nil {
		t.Fatalf("Fail error: %v", err)
	}
	if j.Issues[1].AgentID != "osd-backup" || j.Issues[1].Status != "todo" || j.Issues[1].Phase != "fallback_queued" {
		t.Fatalf("expected Fail to route squad member to osd-backup, got agent=%s status=%s phase=%s",
			j.Issues[1].AgentID, j.Issues[1].Status, j.Issues[1].Phase)
	}
}
