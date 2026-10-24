package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"strings"
	"testing"
	"time"
)

func acceptanceJob(t *testing.T) *model.DiagnosisJob {
	t.Helper()
	j, err := NewSquadJob("admin", "Release checklist", "Cover version and rollback", "delivery", squadConfig())
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func acceptancePlan() model.DiagnosisFinding {
	f := squadResult("plan")
	f.AcceptanceCriteria = []model.SquadAcceptanceCriterion{{ID: "C1", Description: "Deliver a checklist covering version and rollback", Verification: "Review the final report against the original requested fields"}}
	return f
}
func acceptanceComplete(id string) model.DiagnosisFinding {
	f := squadResult("complete")
	f.Report = "Checklist: verify version and documented rollback procedure"
	f.AcceptanceChecks = []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "passed", Reason: "Verified version and rollback are included", EvidenceIssueIDs: []string{id}, EvidenceHashes: map[string]string{id: "untrusted-hash"}}}
	return f
}

func TestSquadAutoAcceptancePlanningAndCompletion(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	if j.Acceptance == nil || j.Acceptance.Status != "planning" || MakeTask(j, *r).Squad.Acceptance == nil {
		t.Fatal("new workflow has no acceptance contract")
	}
	for _, action := range []string{"complete", "dispatch"} {
		f := squadResult(action)
		if action == "dispatch" {
			f.Assignments = []model.SquadAssignment{{RequestID: "one", AgentID: "worker", Title: "work", Instructions: "work"}}
		}
		if Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()) == nil {
			t.Fatal("first turn skipped planning", action)
		}
	}
	plan := acceptancePlan()
	finishSquad(t, j, r, plan)
	count := len(j.Issues)
	if err := Complete(j, r.ID, r.RuntimeID, plan, 0, time.Now()); err != nil || len(j.Issues) != count {
		t.Fatal("plan replay duplicated coordinator", err)
	}
	if len(j.Acceptance.Criteria) != 1 || j.Acceptance.Status != "pending" || j.Issues[0].Status != "in_progress" {
		t.Fatal("planning marked job delivered")
	}
	next := squadClaim(t, j)
	if Complete(j, next.ID, next.RuntimeID, acceptancePlan(), 0, time.Now()) == nil {
		t.Fatal("frozen standard was replaced")
	}
	f := acceptanceComplete(next.IssueID)
	finishSquad(t, j, next, f)
	if j.Issues[0].Status != "done" || j.Acceptance.Status != "passed" {
		t.Fatal("complete contract not delivered")
	}
	hash := j.Acceptance.Checks[0].EvidenceHashes[next.IssueID]
	if len(hash) != 64 || hash == "untrusted-hash" {
		t.Fatal("evidence hash not computed by Manager")
	}
}

func TestSquadAcceptanceRejectsIncompleteOrInvalidEvidence(t *testing.T) {
	for _, scenario := range []string{"missing", "unknown", "failed", "no_evidence", "foreign_evidence", "running_evidence", "no_report", "duplicate", "unknown_criterion"} {
		t.Run(scenario, func(t *testing.T) {
			j := acceptanceJob(t)
			plan := squadClaim(t, j)
			finishSquad(t, j, plan, acceptancePlan())
			r := squadClaim(t, j)
			f := acceptanceComplete(r.IssueID)
			switch scenario {
			case "missing":
				f.AcceptanceChecks = nil
			case "unknown":
				f.AcceptanceChecks[0].Status = "unknown"
			case "failed":
				f.AcceptanceChecks[0].Status = "failed"
			case "no_evidence":
				f.AcceptanceChecks[0].EvidenceIssueIDs = nil
			case "foreign_evidence":
				f.AcceptanceChecks[0].EvidenceIssueIDs = []string{"foreign-task"}
			case "running_evidence":
				j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "busy", Kind: "squad_member", Status: "in_progress"})
				f.AcceptanceChecks[0].EvidenceIssueIDs = []string{"busy"}
			case "no_report":
				f.Report = ""
			case "duplicate":
				f.AcceptanceChecks = append(f.AcceptanceChecks, f.AcceptanceChecks[0])
			case "unknown_criterion":
				f.AcceptanceChecks[0].CriterionID = "invented"
			}
			if Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()) == nil {
				t.Fatal("invalid acceptance delivered")
			}
			if j.Issues[0].Status != "in_progress" || j.Acceptance.Status != "pending" || len(j.Acceptance.Checks) != 0 {
				t.Fatal("rejected result mutated acceptance state")
			}
		})
	}
}

func TestSquadAcceptanceDelegatedEvidenceAndRepair(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	finishSquad(t, j, r, acceptancePlan())
	lead := squadClaim(t, j)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "deliver", AgentID: "worker", Title: "Checklist", Instructions: "Include version and rollback"}}
	finishSquad(t, j, lead, f)
	worker := squadClaim(t, j)
	if Complete(j, worker.ID, worker.RuntimeID, acceptanceComplete(worker.IssueID), 0, time.Now()) == nil {
		t.Fatal("member accepted entire workflow")
	}
	result := squadResult("complete")
	result.Report = "Checklist: version and rollback"
	finishSquad(t, j, worker, result)
	review := squadClaim(t, j)
	bad := squadResult("blocked")
	bad.AcceptanceChecks = []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "unknown", Reason: "Need clarification before verification"}}
	finishSquad(t, j, review, bad)
	if j.Acceptance.Status == "passed" || j.Issues[0].Status != "blocked" {
		t.Fatal("unknown acceptance was treated as passed")
	}
	if err := ResumeSquad(j, "Confirmed required fields", time.Now()); err != nil {
		t.Fatal(err)
	}
	next := squadClaim(t, j)
	accepted := acceptanceComplete(worker.IssueID)
	finishSquad(t, j, next, accepted)
	if j.Acceptance.Status != "passed" || j.Acceptance.Checks[0].EvidenceHashes[worker.IssueID] == "" {
		t.Fatal("delegated report not bound to acceptance")
	}
}

func TestSquadAutoAcceptancePromptInjected(t *testing.T) {
	if !strings.Contains(squadExecutorInstructions, "your FIRST leader turn must generate") || !strings.Contains(squadExecutorInstructions, "Never replace, remove or lower criteria") {
		t.Fatal("automatic acceptance protocol not injected")
	}
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	plan := acceptancePlan()
	plan.AcceptanceCriteria[0].Verification = ""
	if Complete(j, r.ID, r.RuntimeID, plan, 0, time.Now()) == nil {
		t.Fatal("criterion with no verification method accepted")
	}
}
