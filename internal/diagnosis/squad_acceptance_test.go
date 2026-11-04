package diagnosis

import (
	"context"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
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
	if !strings.Contains(squadExecutorInstructions, "队长的【首轮执行】必须且仅能") || !strings.Contains(squadExecutorInstructions, "严禁替换、删除或降低标准") {
		t.Fatal("automatic acceptance protocol not injected")
	}
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	task := MakeTask(j, *r)
	hasFirstTurnGuidance := false
	for _, g := range task.HumanGuidance {
		if strings.Contains(g.Content, "首轮任务契约") && strings.Contains(g.Content, "workflow_action='plan'") {
			hasFirstTurnGuidance = true
			break
		}
	}
	if !hasFirstTurnGuidance {
		t.Fatal("expected first turn criteria planning guidance injected into leader task")
	}
	plan := acceptancePlan()
	plan.AcceptanceCriteria[0].Verification = ""
	if Complete(j, r.ID, r.RuntimeID, plan, 0, time.Now()) == nil {
		t.Fatal("criterion with no verification method accepted")
	}
}

func TestSquadDiagnosticWorkflow_QualityGates(t *testing.T) {
	cfg := squadConfig()
	// Add diagnostic squad
	cfg.Squads = append(cfg.Squads, model.AgentSquad{
		ID:            "diag-squad",
		Name:          "Storage Diagnostic Squad",
		MemberIDs:     []string{"leader", "worker"},
		LeaderAgentID: "leader",
		WorkflowType:  "diagnostic",
		DiagnosticCfg: &model.SquadDiagnosticConfig{
			EnableAutoTriage:         true,
			EnableEvidenceGate:       true,
			EnableTemporalCausalGate: true,
			ClockSkewToleranceSec:    3,
		},
	})
	cfg.Bindings = append(cfg.Bindings, model.DiagnosisBinding{
		AgentID:   "worker",
		Component: "Storage",
		FileAccess: &model.ComponentFileAccess{
			Mode:    "custom",
			Include: []string{"storage.log"},
		},
	})

	// 1. Diagnostic squad requires archive
	_, err := NewSquadJobWithArchive("admin", "Diagnostic task", "Investigate timeout", "diag-squad", "", cfg)
	if err == nil || !strings.Contains(err.Error(), "专业日志诊断流程小队必须关联具体的日志归档") {
		t.Fatalf("expected error creating diagnostic squad job without archive, got: %v", err)
	}

	// 2. Create with archive
	j, err := NewSquadJobWithArchive("admin", "Diagnostic task", "Investigate timeout", "diag-squad", "arch-1", cfg)
	if err != nil {
		t.Fatalf("failed to create diagnostic squad job: %v", err)
	}
	if j.EffectiveWorkflowType() != "diagnostic" {
		t.Fatalf("expected effective workflow_type diagnostic, got %s", j.EffectiveWorkflowType())
	}

	r := squadClaim(t, j)
	finishSquad(t, j, r, acceptancePlan())

	// 3. Register valid evidence
	evCause := model.DiagnosisEvidence{
		ID:        "ev-cause",
		IssueID:   r.IssueID,
		File:      "storage.log",
		LineStart: 10,
		LineEnd:   20,
		SHA256:    "hash-cause",
		Content:   "2026-10-28 10:05:00.000 [ERROR] disk timeout on /dev/sdb",
	}
	evEffect := model.DiagnosisEvidence{
		ID:        "ev-effect",
		IssueID:   r.IssueID,
		File:      "network.log",
		LineStart: 30,
		LineEnd:   40,
		SHA256:    "hash-effect",
		Content:   "2026-10-28 10:10:00.000 [WARN] client dropped connection due to heartbeat expiration",
	}
	j.Evidence = append(j.Evidence, evCause, evEffect)

	lead := squadClaim(t, j)
	for n := range j.Evidence {
		j.Evidence[n].IssueID = lead.IssueID
	}

	// 4. Test Anti-Hallucination Evidence Gate: Passing check without EvidenceIDs
	badEvidenceCheck := squadResult("complete")
	badEvidenceCheck.Report = "Diagnosed root cause as disk timeout"
	badEvidenceCheck.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "Observed disk timeout in storage",
			EvidenceIssueIDs: []string{lead.IssueID},
			// EvidenceIDs is missing!
		},
	}
	err = Complete(j, lead.ID, lead.RuntimeID, badEvidenceCheck, 0, time.Now())
	if err == nil || !strings.Contains(err.Error(), "反幻觉门禁拦截") || !strings.Contains(err.Error(), "必须提供至少一条经过平台校验的物理日志证据") {
		t.Fatalf("expected anti-hallucination gate error for missing evidence_ids, got: %v", err)
	}

	// 5. Test Anti-Hallucination Evidence Gate: Fake EvidenceID
	fakeEvidenceCheck := squadResult("complete")
	fakeEvidenceCheck.Report = "Diagnosed root cause as disk timeout"
	fakeEvidenceCheck.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "Observed disk timeout in storage",
			EvidenceIssueIDs: []string{lead.IssueID},
			EvidenceIDs:      []string{"non-existent-ev-999"},
		},
	}
	err = Complete(j, lead.ID, lead.RuntimeID, fakeEvidenceCheck, 0, time.Now())
	if err == nil || !strings.Contains(err.Error(), "未在平台登记") {
		t.Fatalf("expected anti-hallucination gate error for fake evidence_id, got: %v", err)
	}

	// 6. Test Temporal Causal Gate: Inverted timeline (Cause: 10:10, Effect: 10:05)
	invertedCausalCheck := squadResult("complete")
	invertedCausalCheck.Report = "Diagnosed root cause"
	invertedCausalCheck.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "Verified with evidence",
			EvidenceIssueIDs: []string{lead.IssueID},
			EvidenceIDs:      []string{"ev-cause"},
			CausalLinks: []model.DiagnosisCausalLink{
				{
					From:        "network", // network.log was 10:10
					To:          "storage", // storage.log was 10:05 -> Cause is AFTER effect!
					Explanation: "Asserting network timeout caused storage failure earlier",
					EvidenceIDs: []string{"ev-effect", "ev-cause"},
				},
			},
		},
	}
	err = Complete(j, lead.ID, lead.RuntimeID, invertedCausalCheck, 0, time.Now())
	if err == nil || !strings.Contains(err.Error(), "因果时序审查未通过") || !strings.Contains(err.Error(), "存在逆时序违例") {
		t.Fatalf("expected temporal causal gate error for inverted causal link, got: %v", err)
	}

	// 7. Valid Diagnostic Completion: Evidence verified and temporal order respected (storage 10:05 -> network 10:10)
	validDiagnosticCheck := squadResult("complete")
	validDiagnosticCheck.Report = "Confirmed storage disk timeout at 10:05 caused client heartbeat drop at 10:10"
	validDiagnosticCheck.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "Verified with physical log lines and correct causal ordering",
			EvidenceIssueIDs: []string{lead.IssueID},
			EvidenceIDs:      []string{"ev-cause", "ev-effect"},
			CausalLinks: []model.DiagnosisCausalLink{
				{
					From:        "storage", // 10:05
					To:          "network", // 10:10 -> Cause is BEFORE effect!
					Explanation: "Storage disk stall triggered subsequent client heartbeat timeout",
					EvidenceIDs: []string{"ev-cause", "ev-effect"},
				},
			},
		},
	}
	if err := Complete(j, lead.ID, lead.RuntimeID, validDiagnosticCheck, 0, time.Now()); err != nil {
		t.Fatalf("valid diagnostic completion rejected: %v", err)
	}
	if j.Acceptance.Status != "passed" {
		t.Fatalf("expected acceptance status passed, got %s", j.Acceptance.Status)
	}
}

func TestSquadAcceptanceRequiresExplicitEvidence(t *testing.T) {
	cfg := squadConfig()
	j, err := NewSquadJobWithArchive("admin", "Investigate storage timeout", "node-c storage failure", "delivery", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j.Squad.WorkflowType = "diagnostic"
	j.Squad.DiagnosticCfg = &model.SquadDiagnosticConfig{
		EnableEvidenceGate:       true,
		EnableTemporalCausalGate: false,
	}

	leadRun := squadClaim(t, j)
	plan := acceptancePlan()
	if err := Complete(j, leadRun.ID, leadRun.RuntimeID, plan, 0, time.Now()); err != nil {
		t.Fatalf("planning failed: %v", err)
	}

	// 1. Dispatch stage to worker
	leadDispatchRun := squadClaim(t, j)
	dispatch := squadResult("dispatch")
	dispatch.Assignments = []model.SquadAssignment{
		{RequestID: "req-store", AgentID: "worker", Title: "Investigate disk", Instructions: "Inspect node-c storage log"},
	}
	if err := Complete(j, leadDispatchRun.ID, leadDispatchRun.RuntimeID, dispatch, 0, time.Now()); err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}

	// Find the created member stage
	var memberIssue *model.DiagnosisIssue
	for idx := range j.Issues {
		if j.Issues[idx].Kind == "squad_member" {
			memberIssue = &j.Issues[idx]
			break
		}
	}
	if memberIssue == nil {
		t.Fatal("expected member issue to be created")
	}

	// Worker claims and finishes stage, collecting physical log evidence
	memberRun := squadClaim(t, j)
	memberFinding := squadResult("complete")
	memberFinding.Report = "Found disk read timeout at 2026-10-28 10:00:00"
	evDisk := model.DiagnosisEvidence{
		ID:        "ev-disk-timeout-001",
		IssueID:   memberIssue.ID,
		File:      "node-c/storage.log",
		LineStart: 12,
		LineEnd:   12,
		Content:   "2026-10-28 10:00:00 [ERROR] disk read timeout",
		Verified:  true,
	}
	j.Evidence = append(j.Evidence, evDisk)
	if err := Complete(j, memberRun.ID, memberRun.RuntimeID, memberFinding, 0, time.Now()); err != nil {
		t.Fatalf("member complete failed: %v", err)
	}

	// Now leader resumes for final review
	leadReviewRun := squadClaim(t, j)
	finalCheck := squadResult("complete")
	finalCheck.Report = "Synthesized root cause: disk timeout confirmed by storage specialist"
	finalCheck.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID:      "C1",
			Status:           "passed",
			Reason:           "Verified via member stage findings",
			EvidenceIssueIDs: []string{memberIssue.ID},
			// EvidenceIDs left empty: must auto-inherit from memberIssue.ID
		},
	}

	if err := Complete(j, leadReviewRun.ID, leadReviewRun.RuntimeID, finalCheck, 0, time.Now()); err == nil {
		t.Fatal("missing explicit evidence accepted")
	}
	finalCheck.AcceptanceChecks[0].EvidenceIDs = []string{"ev-disk-timeout-001"}
	if err := Complete(j, leadReviewRun.ID, leadReviewRun.RuntimeID, finalCheck, 0, time.Now()); err != nil {
		t.Fatalf("expected auto-inheritance of EvidenceIDs from member issue, but got: %v", err)
	}
	if j.Acceptance.Status != "passed" {
		t.Fatalf("expected acceptance status passed, got %s", j.Acceptance.Status)
	}
	if len(j.Acceptance.Checks) == 0 || len(j.Acceptance.Checks[0].EvidenceIDs) == 0 || j.Acceptance.Checks[0].EvidenceIDs[0] != "ev-disk-timeout-001" {
		t.Fatalf("expected check to retain inherited EvidenceID ev-disk-timeout-001, got %+v", j.Acceptance.Checks)
	}
}

func TestSquadMakeTask_LargeReportUsesExplicitPreview(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	finishSquad(t, j, r, acceptancePlan())

	// Dispatch worker
	dispatch := squadResult("dispatch")
	dispatch.Assignments = []model.SquadAssignment{{RequestID: "step1", AgentID: "worker", Title: "analyze logs", Instructions: "analyze"}}
	finishSquad(t, j, squadClaim(t, j), dispatch)

	// Worker outputs a large report (e.g. 50,000 characters)
	memberRun := squadClaim(t, j)
	memberFinding := squadResult("complete")
	largeReport := "### Detailed Analysis Report\n" + strings.Repeat("Log trace evidence details C1-C6...\n", 1500)
	memberFinding.Report = largeReport
	if err := Complete(j, memberRun.ID, memberRun.RuntimeID, memberFinding, 0, time.Now()); err != nil {
		t.Fatalf("member complete failed: %v", err)
	}

	// Leader claims review issue
	leadRun := squadClaim(t, j)
	task := MakeTask(j, *leadRun)
	if task.Squad == nil || len(task.Squad.Tasks) == 0 {
		t.Fatal("expected squad tasks in leader context")
	}

	var foundMemberTask *SquadTaskView
	for idx := range task.Squad.Tasks {
		if task.Squad.Tasks[idx].ID == memberRun.IssueID {
			foundMemberTask = &task.Squad.Tasks[idx]
			break
		}
	}
	if foundMemberTask == nil {
		t.Fatal("expected member task in squad task views")
	}
	if !foundMemberTask.Truncated {
		t.Errorf("expected member task report to not be truncated, got Truncated=true")
	}
	if len(foundMemberTask.Report) > 2000 || !strings.HasPrefix(largeReport, foundMemberTask.Report) {
		t.Errorf("expected member task report length %d, got %d", len(largeReport), len(foundMemberTask.Report))
	}
}

func TestSquadValidateResult_RejectsFalseTruncationBlocked(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	finishSquad(t, j, r, acceptancePlan())

	// Dispatch worker
	dispatch := squadResult("dispatch")
	dispatch.Assignments = []model.SquadAssignment{{RequestID: "step1", AgentID: "worker", Title: "analyze logs", Instructions: "analyze"}}
	finishSquad(t, j, squadClaim(t, j), dispatch)

	// Worker completes with real report
	memberRun := squadClaim(t, j)
	memberFinding := squadResult("complete")
	memberFinding.Report = "C1-C6 full evidence chain analysis complete"
	if err := Complete(j, memberRun.ID, memberRun.RuntimeID, memberFinding, 0, time.Now()); err != nil {
		t.Fatalf("member complete failed: %v", err)
	}

	// Leader attempts to return blocked claiming report was truncated
	leadRun := squadClaim(t, j)
	falseBlocked := squadResult("blocked")
	falseBlocked.Summary = "报告被截断，需读取完整报告以核对C1-C6全部验收标准证据链后决定是否完成或补充排查"
	falseBlocked.Memory = "因报告截断无法继续"

	err := Complete(j, leadRun.ID, leadRun.RuntimeID, falseBlocked, 0, time.Now())
	if err == nil {
		t.Fatal("expected Complete to reject false truncation blocked finding, but got nil")
	}
	if !strings.Contains(err.Error(), "阶段交付报告已在平台完整记录") && !strings.Contains(err.Error(), "严禁因报告截断返回 blocked") {
		t.Fatalf("expected rejection message about full report / false truncation, got: %v", err)
	}
	if j.Issues[0].Status == "blocked" {
		t.Fatal("job status should not have transitioned to blocked")
	}
}

func TestSquadExecutor_InLoopFalseTruncationBlockedCorrection(t *testing.T) {
	// Test that Executor in-loop check catches false truncation blocked and asks for correction
	task := Task{
		JobID: "job-1",
		Kind:  "squad",
		Agent: model.DiagnosisAgent{ID: "leader", Name: "Leader"},
		Squad: &SquadContext{
			Tasks: []SquadTaskView{
				{
					ID:      "stage-1",
					AgentID: "worker",
					Title:   "worker task",
					Status:  "done",
					Report:  "Full C1-C6 evidence report from member specialist",
				},
			},
		},
	}

	callCount := 0
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		callCount++
		if callCount == 1 {
			// First turn: mistakenly claims truncation blocked
			return `{"result":{"workflow_action":"blocked","summary":"报告被截断，需读取完整报告以核对C1-C6全部验收标准证据链","memory":"waiting"}}`, nil
		}
		// Second turn: in-loop correction prompt received, correctly completes
		if !strings.Contains(prompt, "严禁因报告截断返回 blocked") {
			t.Errorf("expected correction prompt to contain anti-truncation reminder, got: %s", prompt)
		}
		return `{"result":{"workflow_action":"complete","summary":"验收通过","memory":"done","report":"final deliverable"}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return nil, errors.New("no tools")
	}
	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("expected Execute to succeed after in-loop correction, got error: %v", err)
	}
	if callCount != 2 {
		t.Fatalf("expected 2 complete calls (1 rejected + 1 corrected), got %d", callCount)
	}
	if finding.WorkflowAction != "complete" {
		t.Fatalf("expected corrected finding workflow_action complete, got: %s", finding.WorkflowAction)
	}
}

func TestSquadMemberDeliverableWithSuperfluousChecksAccepted(t *testing.T) {
	j := acceptanceJob(t)
	planRun := squadClaim(t, j)
	finishSquad(t, j, planRun, acceptancePlan())

	// Leader dispatches to worker
	dispatchRun := squadClaim(t, j)
	dispatchFinding := squadResult("dispatch")
	dispatchFinding.Assignments = []model.SquadAssignment{
		{
			RequestID:    "worker-stage-1",
			AgentID:      "worker",
			Title:        "Inspect worker logs",
			Instructions: "Inspect disk timeout in worker logs",
		},
	}
	finishSquad(t, j, dispatchRun, dispatchFinding)

	// Worker claims the stage
	memberRun := squadClaim(t, j)
	if Issue(j, memberRun.IssueID).AgentID != "worker" {
		t.Fatalf("expected worker agent to claim, got %s", Issue(j, memberRun.IssueID).AgentID)
	}

	// Worker finishes with complete and report, but LLM also included superfluous AcceptanceChecks
	memberFinding := squadResult("complete")
	memberFinding.Report = "Worker completed analysis: disk read timeout verified on node-c."
	memberFinding.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{
			CriterionID: "C1",
			Status:      "passed",
			Reason:      "Worker thinks C1 is passed",
		},
	}

	// Must fail with "只有队长可以生成标准或提交任务验收"
	err := Complete(j, memberRun.ID, memberRun.RuntimeID, memberFinding, 0, time.Now())
	if err == nil || !strings.Contains(err.Error(), "只有队长可以生成标准或提交任务验收") {
		t.Fatalf("expected error containing '只有队长可以生成标准或提交任务验收', got: %v", err)
	}

	// Once member corrects output by removing acceptance checks, Complete must succeed
	correctedFinding := squadResult("complete")
	correctedFinding.Report = "Worker completed analysis: disk read timeout verified on node-c."
	if err := Complete(j, memberRun.ID, memberRun.RuntimeID, correctedFinding, 0, time.Now()); err != nil {
		t.Fatalf("expected member completion without checks to succeed, got error: %v", err)
	}

	// Verify member issue is done
	var memberIssue *model.DiagnosisIssue
	for idx := range j.Issues {
		if j.Issues[idx].ID == memberRun.IssueID {
			memberIssue = &j.Issues[idx]
			break
		}
	}
	if memberIssue == nil || memberIssue.Status != "done" {
		t.Fatalf("expected member issue to be done, got: %+v", memberIssue)
	}

	// Next claim must unblock leader review
	reviewRun := squadClaim(t, j)
	if Issue(j, reviewRun.IssueID).AgentID != j.Squad.LeaderAgentID {
		t.Fatalf("expected leader to claim review stage, got: %s", Issue(j, reviewRun.IssueID).AgentID)
	}
}

func TestSquadMemberCannotPlan(t *testing.T) {
	j := acceptanceJob(t)
	planRun := squadClaim(t, j)
	finishSquad(t, j, planRun, acceptancePlan())

	dispatchRun := squadClaim(t, j)
	dispatchFinding := squadResult("dispatch")
	dispatchFinding.Assignments = []model.SquadAssignment{
		{
			RequestID:    "stage-worker",
			AgentID:      "worker",
			Title:        "Worker stage",
			Instructions: "Analyze logs",
		},
	}
	finishSquad(t, j, dispatchRun, dispatchFinding)

	memberRun := squadClaim(t, j)
	invalidPlanFinding := squadResult("plan")
	invalidPlanFinding.AcceptanceCriteria = []model.SquadAcceptanceCriterion{
		{ID: "C2", Description: "Member trying to plan", Verification: "None"},
	}

	err := Complete(j, memberRun.ID, memberRun.RuntimeID, invalidPlanFinding, 0, time.Now())
	if err == nil || !strings.Contains(err.Error(), "只有队长") {
		t.Fatalf("expected error containing '只有队长', got: %v", err)
	}
}

func TestSquadAcceptanceRejectsOutOfScopeExemption(t *testing.T) {
	cfg := squadConfig()
	cfg.Squads = append(cfg.Squads, model.AgentSquad{
		ID:            "diag-squad",
		Name:          "Diagnostic Squad",
		MemberIDs:     []string{"leader", "worker"},
		LeaderAgentID: "leader",
		WorkflowType:  "diagnostic",
		DiagnosticCfg: &model.SquadDiagnosticConfig{
			EnableEvidenceGate: true,
		},
	})
	cfg.Bindings = append(cfg.Bindings, model.DiagnosisBinding{
		AgentID:   "worker",
		Component: "Storage",
		FileAccess: &model.ComponentFileAccess{
			Mode:    "custom",
			Include: []string{"storage.log"},
		},
	})

	j, err := NewSquadJobWithArchive("admin", "Diagnostic task", "Investigate timeout", "diag-squad", "arch-1", cfg)
	if err != nil {
		t.Fatalf("failed to create squad job: %v", err)
	}
	r := squadClaim(t, j)
	plan := squadResult("plan")
	plan.AcceptanceCriteria = []model.SquadAcceptanceCriterion{
		{ID: "C1", Description: "内部组件排查", Verification: "检查内部日志"},
		{ID: "C2", Description: "外部交换机排查", Verification: "检查外部网络设备"},
	}
	finishSquad(t, j, r, plan)

	leadRun := squadClaim(t, j)
	j.Evidence = append(j.Evidence, model.DiagnosisEvidence{
		ID:        "ev-c1",
		IssueID:   leadRun.IssueID,
		File:      "storage.log",
		LineStart: 1,
		LineEnd:   10,
		Content:   "storage ok",
	})

	// 1. Without out-of-scope exemption, unknown should fail complete
	f1 := squadResult("complete")
	f1.Report = "Final deliverable report"
	f1.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "C1", Status: "passed", Reason: "内部组件正常", EvidenceIssueIDs: []string{leadRun.IssueID}, EvidenceIDs: []string{"ev-c1"}},
		{CriterionID: "C2", Status: "unknown", Reason: "未完成核验", EvidenceIssueIDs: []string{leadRun.IssueID}},
	}
	err1 := validateSquadAcceptance(j, Issue(j, leadRun.IssueID), &f1)
	if err1 == nil || !strings.Contains(err1.Error(), "未通过") {
		t.Fatalf("expected failure for standard unknown check, got: %v", err1)
	}

	// 2. With out-of-scope exemption (Status: unknown, Reason mentions 超出授权范围/外部设备)
	f2 := squadResult("complete")
	f2.Report = "Final deliverable report"
	f2.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "C1", Status: "passed", Reason: "内部组件正常", EvidenceIssueIDs: []string{leadRun.IssueID}, EvidenceIDs: []string{"ev-c1"}},
		{CriterionID: "C2", Status: "unknown", Reason: "仅剩网络层直接证据需外部设备日志（超出授权组件范围），不构成阻塞", EvidenceIssueIDs: []string{leadRun.IssueID}},
	}
	err2 := validateSquadAcceptance(j, Issue(j, leadRun.IssueID), &f2)
	if err2 == nil {
		t.Fatalf("out-of-scope unknown must not pass: %v", err2)
	}

	// 3. With out-of-scope exemption for passed without physical EvidenceIDs in diagnostic workflow
	f3 := squadResult("complete")
	f3.Report = "Final deliverable report"
	f3.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "C1", Status: "passed", Reason: "内部组件正常 (超出授权范围：无内部日志)", EvidenceIssueIDs: []string{leadRun.IssueID}},
		{CriterionID: "C2", Status: "passed", Reason: "外部依赖确认 EVIDENCE_OUT_OF_SCOPE", EvidenceIssueIDs: []string{leadRun.IssueID}},
	}
	err3 := validateSquadAcceptance(j, Issue(j, leadRun.IssueID), &f3)
	if err3 == nil {
		t.Fatalf("out-of-scope passed must not bypass evidence gate: %v", err3)
	}
}

func TestSquadWorkflowActionNormalization(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"complete", "complete"},
		{"completed", "complete"},
		{"  Completed  ", "complete"},
		{"finish", "complete"},
		{"finished", "complete"},
		{"done", "complete"},
		{"dispatch", "dispatch"},
		{"dispatching", "dispatch"},
		{"dispatched", "dispatch"},
		{"plan", "plan"},
		{"planning", "plan"},
		{"planned", "plan"},
		{"blocked", "blocked"},
		{"block", "blocked"},
		{"blocking", "blocked"},
	} {
		got := normalizeWorkflowAction(tc.input)
		if got != tc.want {
			t.Errorf("normalizeWorkflowAction(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	j := acceptanceJob(t)
	r := squadClaim(t, j)
	finishSquad(t, j, r, acceptancePlan())
	leadRun := squadClaim(t, j)
	leadIssue := Issue(j, leadRun.IssueID)

	// Test validateSquadResult normalizes and accepts "Completed"
	f := acceptanceComplete(leadRun.IssueID)
	f.WorkflowAction = "Completed"
	if err := validateSquadResult(j, leadIssue, &f); err != nil {
		t.Fatalf("expected 'Completed' to be normalized and accepted, got: %v", err)
	}
	if f.WorkflowAction != "complete" {
		t.Fatalf("expected f.WorkflowAction normalized to 'complete', got: %q", f.WorkflowAction)
	}

	// Test invalid action reports actual value received
	fInvalid := acceptanceComplete(leadRun.IssueID)
	fInvalid.WorkflowAction = "unknown_action_xyz"
	err := validateSquadResult(j, leadIssue, &fInvalid)
	if err == nil || !strings.Contains(err.Error(), `"unknown_action_xyz"`) || !strings.Contains(err.Error(), "必须为 plan、complete、dispatch 或 blocked") {
		t.Fatalf("expected error containing actual value and valid options, got: %v", err)
	}
}

func TestSquadPromptDeduplicationAndStructure(t *testing.T) {
	task := Task{
		JobID: "job-dedup",
		Kind:  "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-lead",
			Kind: "squad_leader",
		},
		Agent: model.DiagnosisAgent{
			ID:           "leader",
			Name:         "Squad Leader",
			Instructions: "LEADER_EXCLUSIVE_INSTRUCTIONS",
			Knowledge:    "LEADER_EXCLUSIVE_KNOWLEDGE",
			Executor:     "builtin",
		},
		Skills: []model.DiagnosisSkill{
			{ID: "skill-1", Name: "Skill 1", Content: "SKILL_CONTENT_SECRET"},
		},
		HumanGuidance: []model.DiagnosisHumanGuidance{
			{Author: "admin", Content: "HIGH_PRIORITY_GUIDANCE"},
		},
		ArchiveID:       "arch-sample",
		ConfiguredFiles: []string{"node1.log"},
		Tools:           SquadToolCatalog(),
	}

	var capturedSystem, capturedPrompt string
	_, err := Execute(context.Background(), task, func(ctx context.Context, system, prompt string) (string, error) {
		capturedSystem = system
		capturedPrompt = prompt
		return `{"result":{"summary":"done","memory":"done","workflow_action":"complete"}}`, nil
	}, nil, nil)
	if err != nil {
		t.Fatalf("execute failed: %v", err)
	}

	// 1. Leader prompt must have leader instructions, but NOT member instructions
	if !strings.Contains(capturedSystem, "队长的【首轮执行】必须且仅能") {
		t.Errorf("expected leader instructions in system prompt")
	}
	if strings.Contains(capturedSystem, "成员执行指南 (MEMBER)") || strings.Contains(capturedSystem, "【小队成员执行职责】") {
		t.Errorf("leader system prompt should not contain member guide")
	}

	// 2. Structured memory instructions must be placed before EXPERT ROLE, not after SHARED SKILL
	memIdx := strings.Index(capturedSystem, "【结构化记忆协议】")
	roleIdx := strings.Index(capturedSystem, "## [专家角色与职责 / EXPERT ROLE]")
	skillIdx := strings.Index(capturedSystem, "## [共享技能")
	if memIdx < 0 || roleIdx < 0 || skillIdx < 0 {
		t.Fatalf("missing required sections in system prompt")
	}
	if memIdx > roleIdx || memIdx > skillIdx {
		t.Errorf("structured memory protocol should be inside PLATFORM PROTOCOL before EXPERT ROLE and SHARED SKILL")
	}

	// 3. Prompt JSON must NOT duplicate large knowledge or skill bodies already injected into System
	promptJSONStart := strings.Index(capturedPrompt, "{")
	promptJSONEnd := strings.LastIndex(capturedPrompt, "}")
	if promptJSONStart >= 0 && promptJSONEnd > promptJSONStart {
		jsonPart := capturedPrompt[promptJSONStart : promptJSONEnd+1]
		if strings.Contains(jsonPart, "LEADER_EXCLUSIVE_KNOWLEDGE") {
			t.Errorf("prompt JSON should not duplicate Agent.Knowledge")
		}
		if strings.Contains(jsonPart, "SKILL_CONTENT_SECRET") {
			t.Errorf("prompt JSON should not duplicate Skills.Content")
		}
	}

	// 4. HumanGuidance is rendered in markdown section
	if !strings.Contains(capturedPrompt, "HIGH_PRIORITY_GUIDANCE") {
		t.Errorf("prompt should contain human guidance in markdown")
	}

	// 5. Builtin executor should not advertise local $TASK_INPUTS directory
	if strings.Contains(capturedPrompt, "$TASK_INPUTS (inputs/)") {
		t.Errorf("builtin executor prompt must not promise local $TASK_INPUTS")
	}
	if !strings.Contains(capturedPrompt, "受控只读访问") {
		t.Errorf("builtin executor prompt should mention platform tool read access")
	}

	// 6. Remote executor should advertise $TASK_INPUTS
	taskRemote := task
	taskRemote.Agent.Executor = "remote"
	_, _ = Execute(context.Background(), taskRemote, func(ctx context.Context, system, prompt string) (string, error) {
		if !strings.Contains(prompt, "$TASK_INPUTS (inputs/)") {
			t.Errorf("remote executor prompt should advise local $TASK_INPUTS")
		}
		return `{"result":{"summary":"done","memory":"done","workflow_action":"complete"}}`, nil
	}, nil, nil)
}

func TestSquadDiagnosticPromptIncludesGatesAndCausalContract(t *testing.T) {
	if !strings.Contains(squadLeaderExecutorInstructions, "反幻觉物理证据门禁") {
		t.Errorf("leader instructions must describe anti-hallucination evidence gate")
	}
	if !strings.Contains(squadLeaderExecutorInstructions, "时序因果审查门禁") {
		t.Errorf("leader instructions must describe temporal causal gate")
	}
	if !strings.Contains(squadLeaderExecutorInstructions, "artifact_issue_ids") {
		t.Errorf("leader instructions must describe cross-batch artifact_issue_ids")
	}
	if !strings.Contains(squadLeaderExecutorInstructions, "depends_on") {
		t.Errorf("leader instructions must describe depends_on DAG constraints")
	}
}

func TestSquadValidateFinding_SquadJobRoutesCorrectlyWithoutVerdictError(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	leadIssue := Issue(j, r.IssueID)

	// Step 1: Initial plan
	planFinding := squadResult("plan")
	planFinding.AcceptanceCriteria = []model.SquadAcceptanceCriterion{
		{ID: "CRIT_ALPHA", Description: "Verify alpha component", Verification: "Check alpha logs"},
		{ID: "CRIT_BETA", Description: "Verify beta component", Verification: "Check beta logs"},
	}
	// ValidateFinding on squad job in plan phase (with empty Verdict)
	if err := ValidateFinding(j, leadIssue, planFinding); err != nil {
		t.Fatalf("ValidateFinding rejected valid squad plan: %v", err)
	}
	finishSquad(t, j, r, planFinding)

	// Step 2: Next turn (lead review/complete)
	revRun := squadClaim(t, j)
	revIssue := Issue(j, revRun.IssueID)

	completeFinding := squadResult("complete")
	completeFinding.Report = "All checks passed successfully."
	completeFinding.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "CRIT_ALPHA", Status: "passed", Reason: "Alpha verified ok", EvidenceIssueIDs: []string{revIssue.ID}},
		{CriterionID: "CRIT_BETA", Status: "passed", Reason: "Beta verified ok", EvidenceIssueIDs: []string{revIssue.ID}},
	}
	// Verdict is deliberately empty (squad results do NOT use Verdict)
	if completeFinding.Verdict != "" {
		t.Fatalf("expected empty verdict for squad finding")
	}

	// ValidateFinding MUST route to ValidateSquadFinding and succeed without 'invalid verdict'
	if err := ValidateFinding(j, revIssue, completeFinding); err != nil {
		t.Fatalf("ValidateFinding should accept valid squad complete finding without verdict error, got: %v", err)
	}

	// ValidateSquadFinding directly must also succeed
	if err := ValidateSquadFinding(j, revIssue, completeFinding); err != nil {
		t.Fatalf("ValidateSquadFinding should accept valid squad complete finding, got: %v", err)
	}
}

func TestSquadAcceptance_DetailedErrorMessages(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)

	// Plan with SPEC_1 and SPEC_2
	planFinding := squadResult("plan")
	planFinding.AcceptanceCriteria = []model.SquadAcceptanceCriterion{
		{ID: "SPEC_1", Description: "Target 1", Verification: "Method 1"},
		{ID: "SPEC_2", Description: "Target 2", Verification: "Method 2"},
	}
	finishSquad(t, j, r, planFinding)

	revRun := squadClaim(t, j)
	revIssue := Issue(j, revRun.IssueID)

	// Case 1: Unknown Criterion ID
	fUnknown := squadResult("complete")
	fUnknown.Report = "Done"
	fUnknown.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "INVALID_ID", Status: "passed", Reason: "ok", EvidenceIssueIDs: []string{revIssue.ID}},
	}
	err1 := validateSquadAcceptance(j, revIssue, &fUnknown)
	if err1 == nil || !strings.Contains(err1.Error(), "INVALID_ID") || !strings.Contains(err1.Error(), "SPEC_1, SPEC_2") {
		t.Fatalf("expected error mentioning INVALID_ID and valid IDs SPEC_1, SPEC_2, got: %v", err1)
	}

	// Case 2: Duplicate Criterion ID
	fDup := squadResult("complete")
	fDup.Report = "Done"
	fDup.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "SPEC_1", Status: "passed", Reason: "ok", EvidenceIssueIDs: []string{revIssue.ID}},
		{CriterionID: "SPEC_1", Status: "passed", Reason: "ok again", EvidenceIssueIDs: []string{revIssue.ID}},
	}
	err2 := validateSquadAcceptance(j, revIssue, &fDup)
	if err2 == nil || !strings.Contains(err2.Error(), "重复") || !strings.Contains(err2.Error(), "SPEC_1") {
		t.Fatalf("expected duplicate error for SPEC_1, got: %v", err2)
	}

	// Case 3: Empty Reason
	fEmptyReason := squadResult("complete")
	fEmptyReason.Report = "Done"
	fEmptyReason.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "SPEC_1", Status: "passed", Reason: "   ", EvidenceIssueIDs: []string{revIssue.ID}},
	}
	err3 := validateSquadAcceptance(j, revIssue, &fEmptyReason)
	if err3 == nil || !strings.Contains(err3.Error(), "缺少核验理由") || !strings.Contains(err3.Error(), "SPEC_1") {
		t.Fatalf("expected empty reason error for SPEC_1, got: %v", err3)
	}

	// Case 4: Missing Evidence Issue IDs on passed check
	fNoEv := squadResult("complete")
	fNoEv.Report = "Done"
	fNoEv.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "SPEC_1", Status: "passed", Reason: "looks good", EvidenceIssueIDs: nil},
	}
	err4 := validateSquadAcceptance(j, revIssue, &fNoEv)
	if err4 == nil || !strings.Contains(err4.Error(), "必须提供阶段交付依据") || !strings.Contains(err4.Error(), "SPEC_1") {
		t.Fatalf("expected missing evidence issue error for SPEC_1, got: %v", err4)
	}

	// Case 5: Missing one of the criteria on complete
	fMissing := squadResult("complete")
	fMissing.Report = "Done"
	fMissing.AcceptanceChecks = []model.SquadAcceptanceCheck{
		{CriterionID: "SPEC_1", Status: "passed", Reason: "ok", EvidenceIssueIDs: []string{revIssue.ID}},
	}
	err5 := validateSquadAcceptance(j, revIssue, &fMissing)
	if err5 == nil || !strings.Contains(err5.Error(), "缺少: SPEC_2") {
		t.Fatalf("expected error indicating missing SPEC_2, got: %v", err5)
	}
}

func TestSquadDynamicPromptCriteria_ReviewHint(t *testing.T) {
	task := Task{
		Kind: "squad",
		Squad: &SquadContext{
			Acceptance: &model.SquadAcceptance{
				Criteria: []model.SquadAcceptanceCriterion{
					{ID: "PERF_01", Description: "Latency check"},
					{ID: "MEM_02", Description: "Memory check"},
				},
			},
		},
	}
	hint := squadReviewFormatHint(task)
	if !strings.Contains(hint, "PERF_01, MEM_02") {
		t.Errorf("expected criteria list in review hint, got: %s", hint)
	}
	if !strings.Contains(hint, `"criterion_id":"PERF_01"`) {
		t.Errorf("expected sample criterion PERF_01 in review hint, got: %s", hint)
	}
}

func TestSquadMemberTaskView_AcceptanceIsolation(t *testing.T) {
	j := acceptanceJob(t)
	planRun := squadClaim(t, j)
	finishSquad(t, j, planRun, acceptancePlan())

	// Leader dispatches to worker
	dispatchRun := squadClaim(t, j)
	dispatchFinding := squadResult("dispatch")
	dispatchFinding.Assignments = []model.SquadAssignment{
		{
			RequestID:    "worker-stage-1",
			AgentID:      "worker",
			Title:        "Inspect worker logs",
			Instructions: "Inspect disk timeout in worker logs",
		},
	}
	finishSquad(t, j, dispatchRun, dispatchFinding)

	// Worker claims the stage
	memberRun := squadClaim(t, j)
	memberTask := MakeTask(j, *memberRun)

	// Member must NOT see the squad acceptance contract structure
	if memberTask.Squad == nil {
		t.Fatal("expected squad context to be populated")
	}
	if memberTask.Squad.Acceptance != nil {
		t.Fatalf("expected member task squad acceptance to be nil for isolation, got: %+v", memberTask.Squad.Acceptance)
	}

	// Verify leader task still has acceptance contract
	leaderTask := MakeTask(j, *dispatchRun)
	if leaderTask.Squad == nil || leaderTask.Squad.Acceptance == nil {
		t.Fatal("expected leader task to retain squad acceptance contract")
	}
}
