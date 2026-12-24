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

func TestSquadRetryBeforeTimeoutRefreshesClock(t *testing.T) {
	j := newSquadFixture(t)
	j.Config.JobTimeoutHours = 8
	baseTime := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	j.CreatedAt = baseTime

	// 1. Leader claims initial planning stage
	lead := squadClaim(t, j)
	failTime := baseTime.Add(2 * time.Hour)

	// 2. Leader encounters failure at T+2h
	if err := Fail(j, lead.ID, lead.RuntimeID, "gateway timeout", failTime); err != nil {
		t.Fatalf("Fail failed: %v", err)
	}
	MaintainQueues(j, failTime, func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "blocked" {
		t.Fatalf("expected root job status blocked, got %s", j.Issues[0].Status)
	}

	// 3. User retries at T+6h (BEFORE 8h timeout has expired!)
	retryTime := baseTime.Add(6 * time.Hour)
	if err := RetrySquadJob(j, "Retry after investigation", retryTime); err != nil {
		t.Fatalf("RetrySquadJob failed: %v", err)
	}

	// CreatedAt MUST be refreshed to retryTime, NOT stuck at baseTime!
	if !j.CreatedAt.Equal(retryTime) {
		t.Fatalf("expected CreatedAt refreshed to retryTime %v, got %v", retryTime, j.CreatedAt)
	}

	// Leader claims the retried stage
	leadRetry, err := Claim(j, "builtin", retryTime)
	if err != nil || leadRetry == nil {
		t.Fatalf("expected retried leader stage claimed: %v", err)
	}

	// 4. Run queue maintenance at T+7h (which would be 7h from baseTime, but only 1h from retryTime)
	checkTime := baseTime.Add(7 * time.Hour)
	changed := MaintainQueues(j, checkTime, func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job to remain in_progress at checkTime, but got status=%s, error=%q (changed=%v)", j.Issues[0].Status, j.Issues[0].Error, changed)
	}
}

func TestSquadResumeRefreshesClock(t *testing.T) {
	j := newSquadFixture(t)
	j.Config.JobTimeoutHours = 8
	baseTime := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	j.CreatedAt = baseTime

	// Simulate initial planning stage failed or blocked
	j.Issues[1].Status = "failed"
	j.Issues[0].Status = "blocked"
	j.Issues[0].Phase = "human_input_required"

	// User provides guidance at T+7h (after 5h wait, before 8h timeout)
	resumeTime := baseTime.Add(7 * time.Hour)
	if err := ResumeSquad(j, "continue with new config", resumeTime); err != nil {
		t.Fatalf("ResumeSquad failed: %v", err)
	}

	// CreatedAt must be refreshed to resumeTime
	if !j.CreatedAt.Equal(resumeTime) {
		t.Fatalf("expected CreatedAt refreshed to resumeTime %v, got %v", resumeTime, j.CreatedAt)
	}

	// Claim resumed leader stage
	resumedRun, err := Claim(j, "builtin", resumeTime)
	if err != nil || resumedRun == nil {
		t.Fatalf("expected resumed leader stage claimed: %v", err)
	}

	// At T+8.5h (1.5h after resume, but 8.5h from original baseTime), it must NOT time out!
	checkTime := baseTime.Add(8*time.Hour + 30*time.Minute)
	MaintainQueues(j, checkTime, func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job to remain in_progress after resume, got %s: %s", j.Issues[0].Status, j.Issues[0].Error)
	}
}

func TestSquadFailureReapAndRetryClearLastSessionID(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	sessID := "11111111-2222-3333-4444-555555555555"

	// 1. Fail() clears issue LastSessionID/LastRuntimeID while preserving run.ExecutorSessionID for audit.
	j := newSquadFixture(t)
	leadRun := squadClaim(t, j)
	RecordRunSession(j, leadRun.ID, leadRun.RuntimeID, sessID, "codex")
	if err := Fail(j, leadRun.ID, leadRun.RuntimeID, "resume crashed", now); err != nil {
		t.Fatalf("Fail failed: %v", err)
	}
	leadIssue := Issue(j, leadRun.IssueID)
	if leadIssue.LastSessionID != "" || leadIssue.LastRuntimeID != "" {
		t.Fatalf("expected Fail to clear issue LastSessionID/LastRuntimeID, got id=%q rt=%q", leadIssue.LastSessionID, leadIssue.LastRuntimeID)
	}
	if j.Runs[len(j.Runs)-1].ExecutorSessionID != sessID {
		t.Fatalf("expected Fail to preserve run ExecutorSessionID for audit, got %q", j.Runs[len(j.Runs)-1].ExecutorSessionID)
	}
	retryTask := MakeTask(j, model.DiagnosisRun{ID: "run-next", IssueID: leadIssue.ID, RuntimeID: leadRun.RuntimeID})
	if retryTask.ResumeSessionID != "" || retryTask.ResumeRuntimeID != "" {
		t.Fatalf("expected MakeTask after Fail not to carry stale ResumeSessionID, got %q / %q", retryTask.ResumeSessionID, retryTask.ResumeRuntimeID)
	}

	// 2. Reap() clears issue LastSessionID/LastRuntimeID on timeout.
	j2 := newSquadFixture(t)
	r2 := squadClaim(t, j2)
	RecordRunSession(j2, r2.ID, r2.RuntimeID, sessID, "claude")
	Reap(j2, r2.LeaseUntil.Add(time.Second))
	iss2 := Issue(j2, r2.IssueID)
	if iss2.LastSessionID != "" || iss2.LastRuntimeID != "" {
		t.Fatalf("expected Reap to clear issue LastSessionID/LastRuntimeID, got id=%q rt=%q", iss2.LastSessionID, iss2.LastRuntimeID)
	}

	// 3. RetrySquadStage() clears stale LastSessionID/LastRuntimeID on failed/blocked stage.
	j3 := newSquadFixture(t)
	r3 := squadClaim(t, j3)
	iss3 := Issue(j3, r3.IssueID)
	iss3.Status = "failed"
	iss3.LastSessionID = sessID
	iss3.LastRuntimeID = r3.RuntimeID
	if err := RetrySquadStage(j3, iss3.ID, now); err != nil {
		t.Fatalf("RetrySquadStage failed: %v", err)
	}
	if iss3.LastSessionID != "" || iss3.LastRuntimeID != "" {
		t.Fatalf("expected RetrySquadStage to clear LastSessionID/LastRuntimeID, got id=%q rt=%q", iss3.LastSessionID, iss3.LastRuntimeID)
	}

	// 4. RetrySquadJob() clears stale LastSessionID/LastRuntimeID on both failed leader and failed member stages.
	j4 := newSquadFixture(t)
	r4 := squadClaim(t, j4)
	iss4 := Issue(j4, r4.IssueID)
	iss4.Status = "failed"
	iss4.LastSessionID = sessID
	iss4.LastRuntimeID = r4.RuntimeID
	j4.Issues[0].Status = "failed"
	if err := RetrySquadJob(j4, "retry leader", now); err != nil {
		t.Fatalf("RetrySquadJob leader failed: %v", err)
	}
	if iss4.LastSessionID != "" || iss4.LastRuntimeID != "" {
		t.Fatalf("expected RetrySquadJob to clear leader LastSessionID/LastRuntimeID, got id=%q rt=%q", iss4.LastSessionID, iss4.LastRuntimeID)
	}

	j5 := newSquadFixture(t)
	r5 := squadClaim(t, j5)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{
		{RequestID: "m1", AgentID: "worker", Title: "Member 1", Instructions: "Investigate"},
	}
	finishSquad(t, j5, r5, f)
	mRun := squadClaim(t, j5)
	mIss := Issue(j5, mRun.IssueID)
	mIss.Status = "failed"
	mIss.LastSessionID = sessID
	mIss.LastRuntimeID = mRun.RuntimeID
	j5.Issues[0].Status = "failed"
	if err := RetrySquadJob(j5, "retry member", now); err != nil {
		t.Fatalf("RetrySquadJob member failed: %v", err)
	}
	if mIss.LastSessionID != "" || mIss.LastRuntimeID != "" {
		t.Fatalf("expected RetrySquadJob to clear member LastSessionID/LastRuntimeID, got id=%q rt=%q", mIss.LastSessionID, mIss.LastRuntimeID)
	}
}
