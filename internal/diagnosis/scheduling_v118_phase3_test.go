package diagnosis

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestInviteSquadSpecialistLifecycleAndGuards(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "osd"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Storage Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd"}},
		},
	}
	job, err := NewSquadJobWithArchive("alice", "ceph hang", "investigate", "sq1", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}

	netAgent := model.DiagnosisAgent{ID: "net", Name: "Network Expert", Instructions: "net", Executor: "builtin", A2APolicy: "squad_leaders"}
	netBindings := []model.DiagnosisBinding{
		{Component: "net", AgentID: "net", FallbackAgentID: "missing-agent"},
	}

	// Non-leader agent invocation MUST be rejected.
	if err := InviteSquadSpecialist(job, netAgent, netBindings, "osd", false, cfg.Agents[1], now); err == nil {
		t.Fatalf("expected non-leader invite to fail")
	}

	// A2A disabled agent MUST be rejected even for leader.
	disabledAgent := model.DiagnosisAgent{ID: "sec", Name: "Sec", Instructions: "sec", Executor: "builtin", A2APolicy: "disabled"}
	if err := InviteSquadSpecialist(job, disabledAgent, nil, "leader", true, cfg.Agents[0], now); err == nil {
		t.Fatalf("expected disabled A2A target invite to fail")
	}

	// Leader invites netAgent -> enrolled with matching binding (external fallback cleared).
	if err := InviteSquadSpecialist(job, netAgent, netBindings, "leader", true, cfg.Agents[0], now); err != nil {
		t.Fatalf("expected leader invite success, got: %v", err)
	}
	if !containsString(job.Squad.MemberIDs, "net") {
		t.Fatalf("expected net in MemberIDs, got %v", job.Squad.MemberIDs)
	}
	foundAgent := false
	for _, a := range job.Config.Agents {
		if a.ID == "net" {
			foundAgent = true
			break
		}
	}
	if !foundAgent {
		t.Fatalf("expected net appended to job.Config.Agents")
	}
	foundBinding := false
	for _, b := range job.Config.Bindings {
		if b.AgentID == "net" && b.Component == "net" {
			foundBinding = true
			if b.FallbackAgentID != "" {
				t.Fatalf("expected external fallback cleared, got %q", b.FallbackAgentID)
			}
		}
	}
	if !foundBinding {
		t.Fatalf("expected net binding copied when archive_id is set")
	}
	foundEvent := false
	for _, ev := range job.Events {
		if ev.Type == "squad.specialist_invited" {
			foundEvent = true
			break
		}
	}
	if !foundEvent {
		t.Fatalf("expected squad.specialist_invited event")
	}

	// Duplicate invite MUST be rejected.
	if err := InviteSquadSpecialist(job, netAgent, netBindings, "leader", true, cfg.Agents[0], now); err == nil {
		t.Fatalf("expected duplicate invite to fail")
	}

	// Max 32 members cap MUST be enforced.
	for i := len(job.Squad.MemberIDs); i < 32; i++ {
		id := fmt.Sprintf("sp-%d", i)
		job.Squad.MemberIDs = append(job.Squad.MemberIDs, id)
	}
	extra := model.DiagnosisAgent{ID: "sp-extra", Name: "Extra", Instructions: "x", Executor: "builtin"}
	if err := InviteSquadSpecialist(job, extra, nil, "leader", true, cfg.Agents[0], now); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected max-32 error, got: %v", err)
	}

	// Terminal job MUST reject invites.
	job.Issues[0].Status = "done"
	job.Squad.MemberIDs = []string{"leader"}
	if err := InviteSquadSpecialist(job, extra, nil, "leader", true, cfg.Agents[0], now); err == nil {
		t.Fatalf("expected terminal job invite to fail")
	}

	// Tool catalog exposes invite_specialist.
	foundTool := false
	for _, tool := range SquadToolCatalog() {
		if tool.Name == "invite_specialist" {
			foundTool = true
			break
		}
	}
	if !foundTool {
		t.Fatalf("expected invite_specialist in SquadToolCatalog")
	}
}
