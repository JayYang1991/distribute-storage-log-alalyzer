package diagnosis

import (
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
	"time"
)

func TestRecoveryStateSurvivesReloadAndRejectsStaleTransitions(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, err := Claim(j, "builtin", now)
	if err != nil || run == nil {
		t.Fatal(err)
	}
	issue := Issue(j, run.IssueID)
	if err := Checkpoint(j, run.ID, "builtin", "saved memory", "context_recovery", "", 0, now); err != nil {
		t.Fatal(err)
	}
	if issue.Recovery == nil || issue.Recovery.State != "prepared" || issue.Recovery.Generation != 1 {
		t.Fatal(issue.Recovery)
	}
	if err := Checkpoint(j, run.ID, "builtin", "", "context_resuming", "", 0, now); err != ErrConflict {
		t.Fatal("stale transition accepted", err)
	}
	raw, _ := json.Marshal(j)
	if err := json.Unmarshal(raw, j); err != nil {
		t.Fatal(err)
	}
	issue = Issue(j, run.IssueID)
	if err := Checkpoint(j, run.ID, "builtin", "", "context_resuming", "", issue.MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	if err := Checkpoint(j, run.ID, "builtin", "model replacement memory", "context_recovered", "", issue.MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	if issue.Recovery.State != "running" || issue.ContextRecoveries != 1 {
		t.Fatal(issue)
	}
	if err := Fail(j, run.ID, "builtin", "network interrupted", now); err != nil {
		t.Fatal(err)
	}
	if issue.Recovery.State != "paused" || issue.Recovery.LastError != "network interrupted" {
		t.Fatal(issue.Recovery)
	}
}
func TestRecoveryPreparationIsIdempotent(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		if err := Checkpoint(j, r.ID, "builtin", "", "context_recovery", "", 0, now); err != nil {
			t.Fatal(err)
		}
	}
	i := Issue(j, r.IssueID)
	if i.ContextRecoveries != 1 || i.Recovery.Generation != 1 {
		t.Fatal(i)
	}
}

func TestUnverifiedOperationBlocksFindingCompletion(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	issue := Issue(j, r.IssueID)
	issue.UnverifiedOperations = 1
	if err := Complete(j, r.ID, "builtin", finding(), issue.MemoryRevision, now); !aicontext.IsPersistence(err) {
		t.Fatal("unverified effect accepted as completed", err)
	}
	if issue.Status == "done" || r.Status != "running" {
		t.Fatal("completion gate changed execution state")
	}
}

func TestLeaderActionAliasesCannotBypassUnverifiedOperationGate(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, err := Claim(j, "builtin", now)
	if err != nil || run == nil {
		t.Fatal(err)
	}
	j.Kind = "squad"
	Issue(j, run.IssueID).Kind = "squad_leader"
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "old-stage", UnverifiedOperations: 1})
	result := finding()
	result.WorkflowAction = " done "
	if err := Complete(j, run.ID, "builtin", result, 0, now); !aicontext.IsPersistence(err) {
		t.Fatal("alias bypassed global operation gate", err)
	}
}
