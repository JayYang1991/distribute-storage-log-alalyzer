package diagnosis

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSquadToolCatalogIncludesSearchDiagnosticKnowledge(t *testing.T) {
	if FindTool(SquadToolCatalog(), "search_diagnostic_knowledge") == nil {
		t.Fatal("expected search_diagnostic_knowledge to be present in SquadToolCatalog")
	}
}

func TestMakeSquadTaskInjectsLogKBPreTriageGuidance(t *testing.T) {
	job := &model.DiagnosisJob{
		ID:              "job-kb-1",
		Kind:            "squad",
		TaskDescription: "cluster latency spike",
		Squad: &model.AgentSquad{
			ID:            "sq-1",
			Name:          "Storage Squad",
			LeaderAgentID: "leader-1",
			Instructions:  "base leader rule",
		},
		LogKBPreTriage: []model.LogKBScopeCandidate{
			{
				Component:       "osd",
				BundleID:        "kb-osd",
				BundleName:      "OSD KB",
				ConfidenceScore: 0.92,
				MatchedCards:    []string{"c-osd-1"},
				TopTriggers:     []string{"osd heartbeat timeout"},
				CandidateCauses: []string{"network packet loss"},
				VerifySteps:     []string{"check ping latency"},
			},
			{
				Component:       "mon",
				BundleID:        "kb-mon",
				BundleName:      "MON KB",
				ConfidenceScore: 0.31,
				MatchedCards:    []string{"c-mon-1"},
				TopTriggers:     []string{"mon election timeout"},
			},
		},
		Issues: []model.DiagnosisIssue{
			{ID: "iss-leader", Kind: "squad_leader", AgentID: "leader-1"},
			{ID: "iss-osd", Kind: "squad_member", AgentID: "member-osd", Component: "osd"},
		},
	}

	leaderTask := MakeSquadTask(job, model.DiagnosisRun{ID: "run-1", IssueID: "iss-leader"}, Task{Issue: job.Issues[0]})
	if leaderTask.Squad == nil || len(leaderTask.Squad.LogKBPreTriage) != 2 {
		t.Fatalf("expected LogKBPreTriage on leader task, got %+v", leaderTask.Squad)
	}
	if !strings.Contains(leaderTask.Squad.Instructions, "Stage 0 Pre-Triage") ||
		!strings.Contains(leaderTask.Squad.Instructions, "osd") ||
		!strings.Contains(leaderTask.Squad.Instructions, "mon") {
		t.Fatalf("expected leader instructions to include both candidate components, got: %s", leaderTask.Squad.Instructions)
	}

	memberTask := MakeSquadTask(job, model.DiagnosisRun{ID: "run-2", IssueID: "iss-osd"}, Task{Issue: job.Issues[1]})
	if memberTask.Squad == nil {
		t.Fatal("expected SquadContext on member task")
	}
	if !strings.Contains(memberTask.Squad.Instructions, "osd heartbeat timeout") {
		t.Fatalf("expected osd member instructions to contain osd triggers, got: %s", memberTask.Squad.Instructions)
	}
	if strings.Contains(memberTask.Squad.Instructions, "mon election timeout") {
		t.Fatalf("expected osd member instructions to exclude mon triggers, got: %s", memberTask.Squad.Instructions)
	}
}
