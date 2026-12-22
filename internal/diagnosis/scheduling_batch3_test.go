package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func batch3TestConfig(policy *model.SquadSchedulingPolicy) model.DiagnosisConfig {
	return model.DiagnosisConfig{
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
				ID:               "sq-opt",
				Name:             "Optimized Squad",
				LeaderAgentID:    "leader",
				MemberIDs:        []string{"leader", "osd", "mon"},
				SchedulingPolicy: policy,
			},
		},
	}
}

func TestSquadIncrementalReviewWaitCancelAndEarlyStop(t *testing.T) {
	now := time.Now().UTC()
	cfg := batch3TestConfig(&model.SquadSchedulingPolicy{
		EnableIncrementalReview: true,
		EnableEarlyStop:         true,
	})
	j, err := NewSquadJobWithOptions("alice", "multi-check", "osd and mon", "sq-opt", "arc-1", cfg, SquadJobOptions{
		TemplateKey: "sq-opt|generic|prod",
		TemplateCriteria: []model.SquadAcceptanceCriterion{
			{ID: "c1", Description: "Find root cause", Verification: "Verify logs"},
		},
	})
	if err != nil {
		t.Fatalf("NewSquadJobWithOptions: %v", err)
	}
	if j.Acceptance == nil || j.Acceptance.Status != "frozen" || len(j.Acceptance.Criteria) != 1 {
		t.Fatalf("expected template reuse to freeze acceptance criteria, got %+v", j.Acceptance)
	}

	// Claim and dispatch directly (skipping plan turn thanks to template reuse!).
	rLeader, err := Claim(j, "builtin/0", now)
	if err != nil || rLeader == nil {
		t.Fatalf("leader claim failed: %v", err)
	}
	dispatchFinding := model.DiagnosisFinding{
		Summary:        "dispatched osd and mon",
		Memory:         "dispatched",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "r-osd", AgentID: "osd", Component: "osd", Title: "Check OSD", Instructions: "check osd"},
			{RequestID: "r-mon", AgentID: "mon", Component: "mon", Title: "Check MON", Instructions: "check mon"},
		},
	}
	if err := CompleteSquad(j, rLeader.ID, "builtin/0", dispatchFinding, 0, now.Add(time.Second)); err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}

	// Find member issues.
	var osdIssueID, monIssueID string
	for _, iss := range j.Issues {
		if iss.RequestKey == "r-osd" {
			osdIssueID = iss.ID
		} else if iss.RequestKey == "r-mon" {
			monIssueID = iss.ID
		}
	}
	if osdIssueID == "" || monIssueID == "" {
		t.Fatalf("expected both member issues created")
	}

	// Claim both members concurrently.
	rOSD, err := Claim(j, "builtin/1", now.Add(2*time.Second))
	if err != nil || rOSD == nil {
		t.Fatalf("osd claim failed: %v", err)
	}
	rMON, err := Claim(j, "builtin/2", now.Add(2*time.Second))
	if err != nil || rMON == nil {
		t.Fatalf("mon claim failed: %v", err)
	}

	// OSD completes with Verdict="supported" while MON is still running -> triggers incremental review!
	osdFinding := model.DiagnosisFinding{
		Summary:        "OSD root cause confirmed",
		Memory:         "osd confirmed",
		Report:         "detailed osd report",
		Verdict:        "supported",
		WorkflowAction: "complete",
	}
	if err := CompleteSquad(j, rOSD.ID, "builtin/1", osdFinding, 0, now.Add(3*time.Second)); err != nil {
		t.Fatalf("osd complete failed: %v", err)
	}

	var incLeader *model.DiagnosisIssue
	for i := range j.Issues {
		if j.Issues[i].Kind == "squad_leader" && j.Issues[i].Phase == "incremental_review" {
			incLeader = &j.Issues[i]
			break
		}
	}
	if incLeader == nil {
		t.Fatalf("expected incremental_review leader stage to be scheduled while MON is still running")
	}

	// Leader claims incremental review and completes early, triggering early-stop on MON!
	rInc, err := Claim(j, "builtin/3", now.Add(4*time.Second))
	if err != nil || rInc == nil || rInc.IssueID != incLeader.ID {
		t.Fatalf("expected incremental leader claimed, got run=%+v err=%v", rInc, err)
	}
	completeFinding := model.DiagnosisFinding{
		Summary:        "early stop delivery",
		Memory:         "done early",
		Report:         "final report based on OSD",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{
			{CriterionID: "c1", Status: "passed", Reason: "confirmed", EvidenceIssueIDs: []string{osdIssueID}},
		},
	}
	if err := CompleteSquad(j, rInc.ID, "builtin/3", completeFinding, 0, now.Add(5*time.Second)); err != nil {
		t.Fatalf("early-stop complete failed: %v", err)
	}
	if j.Issues[0].Status != "done" {
		t.Fatalf("expected root done after early-stop, got %s", j.Issues[0].Status)
	}
	monIss := Issue(j, monIssueID)
	if monIss.Status != "cancelled" || monIss.Phase != "early_stopped" {
		t.Fatalf("expected MON early_stopped, got status=%s phase=%s", monIss.Status, monIss.Phase)
	}
}

func TestSquadIncrementalWaitAndSelectiveCancel(t *testing.T) {
	now := time.Now().UTC()
	cfg := batch3TestConfig(&model.SquadSchedulingPolicy{
		EnableIncrementalReview: true,
	})
	j, _ := NewSquadJobWithOptions("alice", "wait-test", "desc", "sq-opt", "arc-1", cfg, SquadJobOptions{
		TemplateCriteria: []model.SquadAcceptanceCriterion{{ID: "c1", Description: "d", Verification: "v"}},
	})
	rLeader, _ := Claim(j, "builtin/0", now)
	_ = CompleteSquad(j, rLeader.ID, "builtin/0", model.DiagnosisFinding{
		Summary:        "dispatch",
		Memory:         "dispatch",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "r1", AgentID: "osd", Component: "osd", Title: "OSD", Instructions: "i"},
			{RequestID: "r2", AgentID: "mon", Component: "mon", Title: "MON", Instructions: "i"},
		},
	}, 0, now.Add(time.Second))

	var m1, m2 string
	for _, iss := range j.Issues {
		if iss.RequestKey == "r1" {
			m1 = iss.ID
		} else if iss.RequestKey == "r2" {
			m2 = iss.ID
		}
	}
	r1, _ := Claim(j, "builtin/1", now.Add(2*time.Second))
	_, _ = Claim(j, "builtin/2", now.Add(2*time.Second))
	_ = CompleteSquad(j, r1.ID, "builtin/1", model.DiagnosisFinding{
		Summary: "blocked", Memory: "blocked", WorkflowAction: "blocked",
	}, 0, now.Add(3*time.Second))

	rInc, _ := Claim(j, "builtin/3", now.Add(4*time.Second))
	if rInc == nil {
		t.Fatalf("expected member_blocked to wake leader for incremental review")
	}
	if err := CompleteSquad(j, rInc.ID, "builtin/3", model.DiagnosisFinding{
		Summary:        "cancel nothing, keep waiting",
		Memory:         "waiting on m2",
		WorkflowAction: "wait",
	}, 0, now.Add(5*time.Second)); err != nil {
		t.Fatalf("wait action failed: %v", err)
	}
	if Issue(j, m2).Status != "in_progress" {
		t.Fatalf("expected m2 still in_progress after wait, got %s", Issue(j, m2).Status)
	}
	_ = m1
}

func TestEvaluateSquadFastPath(t *testing.T) {
	cfg := batch3TestConfig(&model.SquadSchedulingPolicy{EnableFastPathSolo: true})
	sq := &cfg.Squads[0]

	agID, comp, ok := EvaluateSquadFastPath("OSD latency spike", "check osd logs", sq, cfg)
	if !ok || agID != "osd" || comp != "osd" {
		t.Fatalf("expected single-component fast-path to osd, got ok=%v ag=%s comp=%s", ok, agID, comp)
	}

	if _, _, ok := EvaluateSquadFastPath("Cluster issue", "both osd and mon failing", sq, cfg); ok {
		t.Fatalf("expected multi-component task NOT to downgrade to solo")
	}

	disabledCfg := batch3TestConfig(nil)
	if _, _, ok := EvaluateSquadFastPath("OSD latency spike", "check osd logs", &disabledCfg.Squads[0], disabledCfg); ok {
		t.Fatalf("expected disabled policy NOT to downgrade to solo")
	}
}
