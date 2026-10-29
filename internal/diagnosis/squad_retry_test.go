package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSquadRetryFailedMemberStage(t *testing.T) {
	j := newSquadFixture(t)
	lead := squadClaim(t, j)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{
		{RequestID: "step1", AgentID: "worker", Title: "Step 1", Instructions: "First step"},
		{RequestID: "step2", AgentID: "worker", Title: "Step 2", Instructions: "Second step", DependsOn: []string{"step1"}},
	}
	finishSquad(t, j, lead, f)

	// Claim step1 and simulate failure
	w1 := squadClaim(t, j)
	now := time.Now().UTC()
	if err := Fail(j, w1.ID, w1.RuntimeID, "model gateway timeout", now); err != nil {
		t.Fatalf("Fail failed: %v", err)
	}
	MaintainQueues(j, now, func(model.DiagnosisAgent) string { return "" })

	step1 := Issue(j, w1.IssueID)
	if step1.Status != "failed" {
		t.Fatalf("expected step1 status failed, got %s", step1.Status)
	}

	// Verify step2 cascaded to dependency_failed
	var step2 *model.DiagnosisIssue
	for n := range j.Issues {
		if j.Issues[n].Title == "Step 2" {
			step2 = &j.Issues[n]
			break
		}
	}
	if step2 == nil || step2.Phase != "dependency_failed" {
		t.Fatalf("expected step2 phase dependency_failed, got %+v", step2)
	}

	// Retry step1
	retryTime := now.Add(5 * time.Second)
	if err := RetrySquadStage(j, step1.ID, retryTime); err != nil {
		t.Fatalf("RetrySquadStage failed: %v", err)
	}

	if step1.Status != "todo" || step1.Phase != "retry_queued" || step1.Error != "" {
		t.Fatalf("step1 not properly reset: %+v", step1)
	}
	if step2.Status != "todo" || step2.Phase != "queued" || step2.Error != "" {
		t.Fatalf("step2 not unblocked: %+v", step2)
	}
	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("job root status not in_progress: %s", j.Issues[0].Status)
	}

	// Now step1 can be claimed and completed
	w1Retry := squadClaim(t, j)
	if w1Retry.IssueID != step1.ID {
		t.Fatalf("expected step1 to be claimed, got %s", w1Retry.IssueID)
	}
	finishSquad(t, j, w1Retry, squadResult("complete"))

	// Now step2 should be runnable
	w2 := squadClaim(t, j)
	if w2.IssueID != step2.ID {
		t.Fatalf("expected step2 to be claimed, got %s", w2.IssueID)
	}
	finishSquad(t, j, w2, squadResult("complete"))
}

func TestSquadRetryFailedLeaderStage(t *testing.T) {
	j := newSquadFixture(t)
	lead := squadClaim(t, j)
	now := time.Now().UTC()
	if err := Fail(j, lead.ID, lead.RuntimeID, "JSON parse failure", now); err != nil {
		t.Fatalf("Fail failed: %v", err)
	}
	MaintainQueues(j, now, func(model.DiagnosisAgent) string { return "" })

	if j.Issues[0].Status != "blocked" {
		t.Fatalf("expected root blocked, got %s", j.Issues[0].Status)
	}

	// Retry leader stage via RetrySquadStage
	retryTime := now.Add(2 * time.Second)
	if err := RetrySquadStage(j, lead.IssueID, retryTime); err != nil {
		t.Fatalf("RetrySquadStage failed: %v", err)
	}

	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root in_progress after retry, got %s", j.Issues[0].Status)
	}
	leadIssue := Issue(j, lead.IssueID)
	if leadIssue.Status != "todo" || leadIssue.Phase != "retry_queued" {
		t.Fatalf("expected leadIssue todo/retry_queued, got %+v", leadIssue)
	}

	// Claim again
	leadRetry := squadClaim(t, j)
	if leadRetry.IssueID != lead.IssueID {
		t.Fatalf("expected original leader issue claimed, got %s", leadRetry.IssueID)
	}
	finishSquad(t, j, leadRetry, squadResult("complete"))
	if j.Issues[0].Status != "done" {
		t.Fatalf("expected job completed, got %s", j.Issues[0].Status)
	}
}

func TestSquadRetryTimedOutJob(t *testing.T) {
	j := newSquadFixture(t)
	timeoutTime := j.CreatedAt.Add(j.Config.GetJobTimeout() + time.Minute)
	MaintainQueues(j, timeoutTime, func(model.DiagnosisAgent) string { return "" })

	if j.Issues[0].Status != "failed" {
		t.Fatalf("expected root status failed on timeout, got %s", j.Issues[0].Status)
	}

	// Retry squad job
	retryTime := timeoutTime.Add(10 * time.Second)
	if err := RetrySquadJob(j, "Retry after timeout", retryTime); err != nil {
		t.Fatalf("RetrySquadJob failed: %v", err)
	}

	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root status in_progress after retry, got %s", j.Issues[0].Status)
	}
	if j.CreatedAt.Before(retryTime) {
		t.Fatalf("expected CreatedAt refreshed, got %v vs retryTime %v", j.CreatedAt, retryTime)
	}

	// Run MaintainQueues again; it should NOT fail immediately
	MaintainQueues(j, retryTime.Add(time.Second), func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("job immediately failed again after retry: %+v", j.Issues[0])
	}
}

func TestSquadResumeAllowsFailedAndEmptyGuidance(t *testing.T) {
	j := newSquadFixture(t)
	now := time.Now().UTC()
	// Simulate job failure
	j.Issues[0].Status = "failed"
	j.Issues[0].Error = "simulated fatal error"

	if err := ResumeSquad(j, "", now); err != nil {
		t.Fatalf("ResumeSquad on failed job with empty guidance should succeed, got: %v", err)
	}

	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root status in_progress, got %s", j.Issues[0].Status)
	}
	lastIssue := j.Issues[len(j.Issues)-1]
	if lastIssue.Kind != "squad_leader" || lastIssue.Question != "用户请求继续执行小队任务" {
		t.Fatalf("expected default guidance continuation, got %+v", lastIssue)
	}
}
