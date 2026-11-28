package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func completedOrchestratedSquadForInvariantTest(t *testing.T, now time.Time) *model.DiagnosisJob {
	t.Helper()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Lead", Executor: "builtin", Instructions: "coordinate"},
			{ID: "worker", Name: "Worker", Executor: "builtin", Instructions: "investigate"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "worker"}},
		},
	}
	job, err := NewSquadJob("admin", "Check failure", "Initial request", "sq", cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Turn 1: leader plans acceptance criteria
	runPlan, err := Claim(job, "builtin", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteSquad(job, runPlan.ID, "builtin", model.DiagnosisFinding{
		Summary:            "planned",
		Memory:             "planned",
		WorkflowAction:     "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{{ID: "C1", Description: "Check log", Verification: "Verify report"}},
	}, job.Issues[1].MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	// Turn 2: leader dispatches worker
	runDispatch, err := Claim(job, "builtin", now.Add(time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteSquad(job, runDispatch.ID, "builtin", model.DiagnosisFinding{
		Summary:        "dispatched",
		Memory:         "dispatched",
		WorkflowAction: "dispatch",
		Assignments:    []model.SquadAssignment{{RequestID: "r1", AgentID: "worker", Title: "Investigate", Instructions: "Analyze logs"}},
	}, job.Issues[2].MemoryRevision, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// Turn 3: worker completes
	runMember, err := Claim(job, "builtin", now.Add(2*time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	memberID := runMember.IssueID
	if err := CompleteSquad(job, runMember.ID, "builtin", model.DiagnosisFinding{
		Summary:        "worker done",
		Memory:         "worker done",
		Report:         "worker initial findings",
		WorkflowAction: "complete",
	}, Issue(job, memberID).MemoryRevision, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Turn 4: leader completes and marks acceptance passed
	runReview, err := Claim(job, "builtin", now.Add(3*time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteSquad(job, runReview.ID, "builtin", model.DiagnosisFinding{
		Summary:        "delivered",
		Memory:         "delivered",
		Report:         "final accepted report",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "verified",
			EvidenceIssueIDs: []string{memberID},
		}},
	}, Issue(job, runReview.IssueID).MemoryRevision, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if job.Acceptance.Status != "passed" || job.Issues[0].Status != "done" {
		t.Fatalf("expected delivered job with passed acceptance, got root=%s acc=%s", job.Issues[0].Status, job.Acceptance.Status)
	}
	return job
}

func TestPassedAcceptanceResetsOnReopenAndSteer(t *testing.T) {
	now := time.Now().UTC()

	// Case 1: InjectSquadStage on a passed/done job resets Acceptance.Status to pending
	job1 := completedOrchestratedSquadForInvariantTest(t, now)
	if _, err := InjectSquadStage(job1, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Extra check",
		Instructions: "Verify additional logs",
		Author:       "admin",
	}, now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if job1.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root in_progress after inject, got %s", job1.Issues[0].Status)
	}
	if job1.Acceptance.Status != "pending" {
		t.Fatalf("expected Acceptance.Status reset to pending on inject, got %q", job1.Acceptance.Status)
	}

	// Case 2: SteerSquadStage on root of a passed/done job resets Acceptance.Status to pending
	job2 := completedOrchestratedSquadForInvariantTest(t, now)
	if err := SteerSquadStage(job2, job2.Issues[0].ID, "Re-verify latency spike", false, now.Add(10*time.Second), "admin"); err != nil {
		t.Fatal(err)
	}
	if job2.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root in_progress after root steer, got %s", job2.Issues[0].Status)
	}
	if job2.Acceptance.Status != "pending" {
		t.Fatalf("expected Acceptance.Status reset to pending on root steer, got %q", job2.Acceptance.Status)
	}
}

func TestStaleLeaderFailureDoesNotBlockRootWithActiveMember(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	// Inject a new member stage + pending review leader
	injected, err := InjectSquadStage(job, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Active follow-up",
		Instructions: "Check disk queue",
		Author:       "admin",
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// Mark the new member in_progress
	for idx := range job.Issues {
		if job.Issues[idx].ID == injected.ID {
			job.Issues[idx].Status = "in_progress"
			break
		}
	}
	// Simulate an older/stale squad_leader issue entering blocked state in queue maintenance
	job.Issues = append(job.Issues, model.DiagnosisIssue{
		ID:       ID("issue-"),
		ParentID: job.Issues[0].ID,
		Kind:     "squad_leader",
		Title:    "Stale leader",
		AgentID:  "leader",
		Status:   "blocked",
		Error:    "stale timeout",
	})

	MaintainSquadQueues(job, now.Add(20*time.Second), func(model.DiagnosisAgent) string { return "offline" })

	if job.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root to remain in_progress while active member runs, got %s (%s)", job.Issues[0].Status, job.Issues[0].Error)
	}
	staleLeader := job.Issues[len(job.Issues)-1]
	if staleLeader.Status != "failed" {
		t.Fatalf("expected stale leader closed as failed, got %s", staleLeader.Status)
	}
}

func TestRootBlockedSuspendsActiveMemberRuns(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	// Re-open with an active running member and another blocked leader turn
	injected, err := InjectSquadStage(job, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Running member",
		Instructions: "Analyze logs",
		Author:       "admin",
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	runM, err := Claim(job, "builtin", now.Add(11*time.Second), nil)
	if err != nil || runM.IssueID != injected.ID {
		t.Fatalf("expected claim on injected member, got %+v err=%v", runM, err)
	}

	// Simulate an independent leader turn returning workflow_action=blocked
	extraLeader := model.DiagnosisIssue{
		ID:       ID("issue-"),
		ParentID: job.Issues[0].ID,
		Kind:     "squad_leader",
		Title:    "Clarify goal",
		AgentID:  "leader",
		Status:   "todo",
		QueuedAt: now.Add(12 * time.Second),
	}
	job.Issues = append(job.Issues, extraLeader)
	runL, err := ClaimWithConcurrencyAndGroup(job, "builtin", "", now.Add(13*time.Second), 2)
	if err != nil || runL.IssueID != extraLeader.ID {
		t.Fatalf("expected claim on extra leader, got %+v err=%v", runL, err)
	}
	if err := CompleteSquad(job, runL.ID, "builtin", model.DiagnosisFinding{
		Summary:          "Need clarification",
		Memory:           "blocked",
		Report:           "waiting",
		WorkflowAction:   "blocked",
		BlockingReason:   "clarification",
		BlockingResource: "cluster topology",
	}, Issue(job, extraLeader.ID).MemoryRevision, now.Add(14*time.Second)); err != nil {
		t.Fatal(err)
	}

	if job.Issues[0].Status != "blocked" {
		t.Fatalf("expected root blocked, got %s", job.Issues[0].Status)
	}
	if job.Acceptance.Status != "pending" {
		t.Fatalf("expected acceptance reset to pending on root block, got %s", job.Acceptance.Status)
	}
	member := Issue(job, injected.ID)
	if member.Status == "in_progress" {
		t.Fatalf("active member must not remain in_progress after root becomes blocked")
	}
	for _, r := range job.Runs {
		if r.ID == runM.ID && r.Status == "running" {
			t.Fatalf("active member run must not remain running after root becomes blocked")
		}
	}
}

func TestRetrySquadJobHealsBlockedPassedStuckState(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	// Reproduce exact reported stuck state:
	// root=blocked, acceptance=passed, member=in_progress (no live run), review leader=todo (waiting_members)
	injected, err := InjectSquadStage(job, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Stuck member stage",
		Instructions: "Check osd logs",
		Author:       "admin",
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// Force exact stuck state as seen in production before this fix
	job.Issues[0].Status = "blocked"
	job.Issues[0].Phase = "human_input_required"
	job.Issues[0].Error = "old leader blocked"
	job.Acceptance.Status = "passed"
	for idx := range job.Issues {
		if job.Issues[idx].ID == injected.ID {
			job.Issues[idx].Status = "in_progress"
			job.Issues[idx].Phase = "claimed"
		}
	}
	leaderCountBefore := 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCountBefore++
		}
	}

	if err := RetrySquadJob(job, "retry stuck squad", now.Add(20*time.Second), "admin"); err != nil {
		t.Fatalf("RetrySquadJob failed: %v", err)
	}

	if job.Issues[0].Status != "in_progress" || job.Issues[0].Error != "" {
		t.Fatalf("expected root healed to in_progress, got %+v", job.Issues[0])
	}
	if job.Acceptance.Status != "pending" {
		t.Fatalf("expected acceptance healed to pending, got %s", job.Acceptance.Status)
	}
	healedMember := Issue(job, injected.ID)
	if healedMember.Status != "todo" || healedMember.Phase != "retry_queued" {
		t.Fatalf("expected zombie in_progress member healed to todo/retry_queued, got %+v", healedMember)
	}
	leaderCountAfter := 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCountAfter++
		}
	}
	if leaderCountAfter != leaderCountBefore {
		t.Fatalf("expected no duplicate squad_leader created during self-heal (before=%d after=%d)", leaderCountBefore, leaderCountAfter)
	}

	// Verify the healed member and waiting review leader can now run to completion
	runM, err := Claim(job, "builtin", now.Add(21*time.Second), nil)
	if err != nil || runM.IssueID != injected.ID {
		t.Fatalf("expected healed member to be claimed, got %+v err=%v", runM, err)
	}
	if err := CompleteSquad(job, runM.ID, "builtin", model.DiagnosisFinding{
		Summary:        "healed member complete",
		Memory:         "healed member complete",
		Report:         "verified additional findings",
		WorkflowAction: "complete",
	}, Issue(job, injected.ID).MemoryRevision, now.Add(22*time.Second)); err != nil {
		t.Fatal(err)
	}
	runReview, err := Claim(job, "builtin", now.Add(23*time.Second), nil)
	if err != nil {
		t.Fatalf("expected waiting review leader to be claimed after healed member completed: %v", err)
	}
	if err := CompleteSquad(job, runReview.ID, "builtin", model.DiagnosisFinding{
		Summary:        "all verified",
		Memory:         "all verified",
		Report:         "final healed report",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "verified after retry",
			EvidenceIssueIDs: []string{injected.ID},
		}},
	}, Issue(job, runReview.IssueID).MemoryRevision, now.Add(24*time.Second)); err != nil {
		t.Fatal(err)
	}
	if job.Issues[0].Status != "done" || job.Acceptance.Status != "passed" {
		t.Fatalf("expected healed job to complete cleanly, got root=%s acc=%s", job.Issues[0].Status, job.Acceptance.Status)
	}
}

func TestSteerSquadStagePreemptCancelsTargetRun(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	injected, err := InjectSquadStage(job, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Investigate disk",
		Instructions: "Scan all disks",
		Author:       "admin",
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	oldRun, err := Claim(job, "builtin", now.Add(11*time.Second), nil)
	if err != nil || oldRun.IssueID != injected.ID {
		t.Fatalf("expected Claim on injected member, got %+v err=%v", oldRun, err)
	}
	oldRev := Issue(job, injected.ID).MemoryRevision

	if err := SteerSquadStage(job, injected.ID, "Focus on nvme0 only", true, now.Add(12*time.Second), "admin"); err != nil {
		t.Fatalf("SteerSquadStage preempt failed: %v", err)
	}

	target := Issue(job, injected.ID)
	if target.Status != "todo" || target.MemoryRevision != oldRev+1 {
		t.Fatalf("expected preempted target reset to todo with incremented MemoryRevision, got status=%s rev=%d (old=%d)", target.Status, target.MemoryRevision, oldRev)
	}
	for _, r := range job.Runs {
		if r.ID == oldRun.ID && r.Status != "cancelled" {
			t.Fatalf("expected old running run %s to be cancelled on preempt, got %s", oldRun.ID, r.Status)
		}
	}
	// Late completion from preempted oldRun must be rejected
	if err := CompleteSquad(job, oldRun.ID, "builtin", model.DiagnosisFinding{
		Summary:        "stale result",
		Memory:         "stale",
		Report:         "stale",
		WorkflowAction: "complete",
	}, oldRev, now.Add(13*time.Second)); err == nil {
		t.Fatal("expected late completion from preempted run to be rejected")
	}
}

func TestResumeSquadWakesSuspendedMembersWithoutDuplicateLeader(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	injected, err := InjectSquadStage(job, model.SquadInjectStageRequest{
		AgentID:      "worker",
		Title:        "Follow-up check",
		Instructions: "Check osd.3",
		Author:       "admin",
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate root blocked while member was running -> member suspended, waiting leader remains todo
	for idx := range job.Issues {
		if job.Issues[idx].ID == injected.ID {
			job.Issues[idx].Status = "in_progress"
		}
	}
	suspendActiveMemberRunsOnRootBlocked(job, "", now.Add(11*time.Second))
	job.Issues[0].Status = "blocked"
	job.Issues[0].Phase = "human_input_required"

	leaderCountBefore := 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCountBefore++
		}
	}

	if err := ResumeSquad(job, "Please continue verification", now.Add(12*time.Second), "admin"); err != nil {
		t.Fatalf("ResumeSquad failed: %v", err)
	}

	leaderCountAfter := 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCountAfter++
		}
	}
	if leaderCountAfter != leaderCountBefore {
		t.Fatalf("expected ResumeSquad not to spawn duplicate squad_leader (before=%d after=%d)", leaderCountBefore, leaderCountAfter)
	}
	member := Issue(job, injected.ID)
	if member.Status != "todo" || member.Phase != "retry_queued" {
		t.Fatalf("expected suspended member woken to todo/retry_queued, got %+v", member)
	}

	// Claim and complete woken member + waiting review leader without deadlock
	runM, err := Claim(job, "builtin", now.Add(13*time.Second), nil)
	if err != nil || runM.IssueID != injected.ID {
		t.Fatalf("expected woken member claimed, got %+v err=%v", runM, err)
	}
	if err := CompleteSquad(job, runM.ID, "builtin", model.DiagnosisFinding{
		Summary:        "member done",
		Memory:         "member done",
		Report:         "osd.3 verified",
		WorkflowAction: "complete",
	}, Issue(job, injected.ID).MemoryRevision, now.Add(14*time.Second)); err != nil {
		t.Fatal(err)
	}
	runL, err := Claim(job, "builtin", now.Add(15*time.Second), nil)
	if err != nil {
		t.Fatalf("expected waiting review leader claimed: %v", err)
	}
	if err := CompleteSquad(job, runL.ID, "builtin", model.DiagnosisFinding{
		Summary:        "delivered",
		Memory:         "delivered",
		Report:         "final resumed report",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "verified after resume",
			EvidenceIssueIDs: []string{injected.ID},
		}},
	}, Issue(job, runL.IssueID).MemoryRevision, now.Add(16*time.Second)); err != nil {
		t.Fatalf("expected waiting leader completion to succeed without duplicate leader deadlock: %v", err)
	}
	if job.Issues[0].Status != "done" || job.Acceptance.Status != "passed" {
		t.Fatalf("expected resumed squad delivered, got root=%s acc=%s", job.Issues[0].Status, job.Acceptance.Status)
	}
}

func TestSteerInProgressLeaderDoesNotSpawnConcurrentLeader(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Lead", Executor: "builtin", Instructions: "coordinate"},
			{ID: "worker", Name: "Worker", Executor: "builtin", Instructions: "investigate"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "worker"}},
		},
	}
	job, err := NewSquadJob("admin", "Check failure", "Initial request", "sq", cfg)
	if err != nil {
		t.Fatal(err)
	}
	runL, err := Claim(job, "builtin", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	leaderID := runL.IssueID

	// Gentle steer on in_progress leader must not spawn a second leader
	if err := SteerSquadStage(job, leaderID, "include timeout threshold", false, now.Add(time.Second), "admin"); err != nil {
		t.Fatalf("gentle steer failed: %v", err)
	}
	leaderCount := 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCount++
		}
	}
	if leaderCount != 1 {
		t.Fatalf("expected exactly 1 squad_leader after gentle steer, got %d", leaderCount)
	}

	// Preemptive steer on in_progress leader cancels its running run and re-queues without spawning a second leader
	if err := SteerSquadStage(job, leaderID, "restart planning with new scope", true, now.Add(2*time.Second), "admin"); err != nil {
		t.Fatalf("preempt steer failed: %v", err)
	}
	leaderCount = 0
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			leaderCount++
		}
	}
	if leaderCount != 1 {
		t.Fatalf("expected exactly 1 squad_leader after preempt steer, got %d", leaderCount)
	}
	leader := Issue(job, leaderID)
	if leader.Status != "todo" || leader.Phase != "retry_queued" {
		t.Fatalf("expected preempted leader reset to todo/retry_queued, got %+v", leader)
	}
	if job.Runs[0].Status != "cancelled" {
		t.Fatalf("expected preempted leader run cancelled, got %s", job.Runs[0].Status)
	}
}

func TestMaintainSquadQueuesDetectsStalledAllTerminalJob(t *testing.T) {
	now := time.Now().UTC()
	job := completedOrchestratedSquadForInvariantTest(t, now)

	// Simulate abnormal state where root=in_progress but all non-root stages are terminal (done/failed)
	job.Issues[0].Status = "in_progress"
	job.Issues[0].Phase = "waiting_members"
	job.Acceptance.Status = "passed"
	job.Issues[1].Status = "failed"

	changed := MaintainSquadQueues(job, now.Add(time.Minute), func(model.DiagnosisAgent) string { return "offline" })
	if !changed {
		t.Fatal("expected MaintainSquadQueues to detect stalled all-terminal job")
	}
	if job.Issues[0].Status != "blocked" || job.Issues[0].Phase != "human_input_required" {
		t.Fatalf("expected stalled job transitioned to blocked/human_input_required, got %+v", job.Issues[0])
	}
	if job.Acceptance.Status != "pending" {
		t.Fatalf("expected acceptance reset from passed to pending on stalled transition, got %s", job.Acceptance.Status)
	}
}
