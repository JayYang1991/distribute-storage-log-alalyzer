package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDebateRoundsDefaultLimit(t *testing.T) {
	j := fixture(t)
	// DebateRoundsLimit not explicitly set -> defaults to 2
	if limit := j.Config.GetDebateRoundsLimit(); limit != 2 {
		t.Fatalf("expected default debate rounds limit to be 2, got %d", limit)
	}

	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatalf("claim failed: %v", err)
	}

	// Round 1
	id1, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Round 1 verification",
	}, now)
	if err != nil {
		t.Fatalf("round 1 verification error: %v", err)
	}
	if Issue(j, id1).Unverified {
		t.Fatalf("round 1 should not be unverified")
	}
	completeRun(t, j, r, now)

	// Claim round 1 child
	r1, err := Claim(j, "builtin", now)
	if err != nil || r1 == nil || r1.IssueID != id1 {
		t.Fatalf("failed to claim round 1 child")
	}

	// Round 2
	id2, err := RequestVerification(j, r1.ID, r1.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Round 2 challenge",
	}, now)
	if err != nil {
		t.Fatalf("round 2 verification error: %v", err)
	}
	if Issue(j, id2).Unverified {
		t.Fatalf("round 2 should not be unverified")
	}
	completeRun(t, j, r1, now)

	// Claim round 2 child
	r2, err := Claim(j, "builtin", now)
	if err != nil || r2 == nil || r2.IssueID != id2 {
		t.Fatalf("failed to claim round 2 child")
	}

	// Round 3 (exceeds default limit 2)
	id3, err := RequestVerification(j, r2.ID, r2.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Round 3 challenge should be blocked",
	}, now)
	if err != nil {
		t.Fatalf("round 3 verification error: %v", err)
	}
	issue3 := Issue(j, id3)
	if !issue3.Unverified {
		t.Fatalf("expected round 3 to be unverified due to debate rounds limit")
	}
	if !strings.Contains(issue3.Error, "互证辩论轮次已达上限（2 轮）") {
		t.Fatalf("unexpected error message: %s", issue3.Error)
	}
}

func TestDebateRoundsConfigurableLimit(t *testing.T) {
	// 1-round limit
	j := fixture(t)
	j.Config.DebateRoundsLimit = 1
	now := time.Now()

	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}

	// Round 1 is allowed
	id1, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Round 1",
	}, now)
	if err != nil || Issue(j, id1).Unverified {
		t.Fatalf("round 1 should be allowed with limit 1")
	}
	completeRun(t, j, r, now)

	r1, err := Claim(j, "builtin", now)
	if err != nil || r1 == nil {
		t.Fatal(err)
	}

	// Round 2 exceeds 1-round limit
	id2, err := RequestVerification(j, r1.ID, r1.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Round 2 should be rejected",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !Issue(j, id2).Unverified {
		t.Fatalf("round 2 should be unverified with limit 1")
	}
}

func TestDebateMessageRoundsAndStatus(t *testing.T) {
	j := fixture(t)
	j.Config.DebateRoundsLimit = 2
	now := time.Now()

	r, _ := Claim(j, "builtin", now)
	id, _ := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{
		TargetIssueID: j.Issues[1].ID,
		Question:      "Verification check",
	}, now)

	// Check request message round
	if len(j.Messages) == 0 {
		t.Fatalf("expected at least 1 message")
	}
	reqMsg := j.Messages[len(j.Messages)-1]
	if reqMsg.Round != 1 || reqMsg.Status != "pending" {
		t.Fatalf("expected round 1 pending, got round %d status %s", reqMsg.Round, reqMsg.Status)
	}

	// Complete child issue with supported verdict
	childIssue := Issue(j, id)
	childIssue.Status = "in_review"
	childIssue.Result = &model.DiagnosisFinding{
		Summary: "Agreed",
		Verdict: "supported",
		Memory:  "done",
	}
	publishVerificationReply(j, childIssue, now)

	replyMsg := j.Messages[len(j.Messages)-1]
	if replyMsg.Round != 1 || replyMsg.Status != "agreed" {
		t.Fatalf("expected round 1 agreed, got round %d status %s", replyMsg.Round, replyMsg.Status)
	}
}

func TestBlackboardEventsAndHypotheses(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	// 1. Anti-hallucination check: unknown evidence ID should be rejected
	badEvent := model.BlackboardEvent{
		Source:      "storage",
		Summary:     "Fake event",
		EvidenceIDs: []string{"ev-non-existent"},
	}
	if _, err := PostBlackboardEvent(j, badEvent, now); err == nil {
		t.Fatalf("expected anti-hallucination error for non-existent evidence")
	}

	// 2. Add real evidence first
	realEv := model.DiagnosisEvidence{
		ID:        "ev-real-1",
		IssueID:   j.Issues[0].ID,
		File:      "storage.log",
		LineStart: 10,
		LineEnd:   20,
		Content:   "disk write error at block 500",
		SHA256:    "dummy",
		CreatedAt: now,
	}
	j.Evidence = append(j.Evidence, realEv)

	// 3. Post valid blackboard event
	goodEvent := model.BlackboardEvent{
		Source:      "storage",
		Summary:     "Confirmed disk I/O error",
		EvidenceIDs: []string{"ev-real-1"},
	}
	evID, err := PostBlackboardEvent(j, goodEvent, now)
	if err != nil {
		t.Fatalf("failed to post valid blackboard event: %v", err)
	}
	if evID == "" || len(j.Blackboard.Events) != 1 {
		t.Fatalf("blackboard event was not saved")
	}

	// 4. Post blackboard hypothesis with anti-hallucination check
	badHyp := model.BlackboardHypothesis{
		Statement:   "Disk failure caused timeout",
		Component:   "storage",
		Status:      "verified",
		EvidenceIDs: []string{"ev-fake-id"},
	}
	if _, err := PostBlackboardHypothesis(j, badHyp, now); err == nil {
		t.Fatalf("expected error for hypothesis with unknown evidence")
	}

	// 5. Post verified hypothesis with real evidence
	goodHyp := model.BlackboardHypothesis{
		Statement:   "Disk failure caused timeout",
		Component:   "storage",
		Status:      "verified",
		Confidence:  0.95,
		EvidenceIDs: []string{"ev-real-1"},
	}
	hypID, err := PostBlackboardHypothesis(j, goodHyp, now)
	if err != nil {
		t.Fatalf("failed to post valid hypothesis: %v", err)
	}
	if hypID == "" || len(j.Blackboard.Hypotheses) != 1 {
		t.Fatalf("hypothesis was not saved")
	}

	// 6. Update existing hypothesis
	goodHyp.ID = hypID
	goodHyp.Confidence = 0.99
	goodHyp.Status = "verified"
	updatedID, err := PostBlackboardHypothesis(j, goodHyp, now)
	if err != nil || updatedID != hypID {
		t.Fatalf("failed to update hypothesis: %v", err)
	}
	if j.Blackboard.Hypotheses[0].Confidence != 0.99 {
		t.Fatalf("hypothesis confidence was not updated")
	}
}

func TestSpawnSpecialistInquiry(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	r, _ := Claim(j, "builtin", now)

	// 1. Spawning unregistered specialist fails
	_, err := SpawnSpecialistInquiry(j, r.ID, r.RuntimeID, "unknown-agent", "network", "Is network lagging?", nil, now)
	if err == nil {
		t.Fatalf("expected error when spawning unknown agent")
	}

	// 2. Spawning registered specialist succeeds
	childID, err := SpawnSpecialistInquiry(j, r.ID, r.RuntimeID, "expert", "storage", "Is disk degraded?", nil, now)
	if err != nil {
		t.Fatalf("failed to spawn specialist inquiry: %v", err)
	}
	child := Issue(j, childID)
	if child == nil || child.AgentID != "expert" || !strings.Contains(child.Title, "专员咨询") {
		t.Fatalf("spawned child issue was not properly configured: %+v", child)
	}
}

func TestHumanGuidanceNonBlocking(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	// 1. Post guidance
	err := PostHumanGuidance(j, "sre-engineer", j.Issues[0].ID, "Please check the write latency at 10:15", now)
	if err != nil {
		t.Fatalf("failed to post human guidance: %v", err)
	}
	if len(j.HumanGuidance) != 1 {
		t.Fatalf("human guidance was not recorded")
	}

	// 2. Task includes human guidance
	r, _ := Claim(j, "builtin", now)
	task := MakeTask(j, *r)
	if len(task.HumanGuidance) != 1 || task.HumanGuidance[0].Author != "sre-engineer" {
		t.Fatalf("task did not inherit human guidance")
	}

	// 3. Executor prompt includes human guidance
	called := false
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		called = true
		if !strings.Contains(prompt, "Human Expert Guidance (High Priority Non-blocking Advice):") {
			t.Fatalf("prompt missing human guidance section: %s", prompt)
		}
		if !strings.Contains(prompt, "Please check the write latency at 10:15") {
			t.Fatalf("prompt missing guidance content")
		}
		resp := map[string]any{
			"result": model.DiagnosisFinding{
				Summary:  "Followed guidance and found disk latency",
				Verdict:  "insufficient",
				Unknowns: []string{"need network logs"},
				Memory:   "latency confirmed",
			},
		}
		data, _ := json.Marshal(resp)
		return string(data), nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return nil, nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("execution failed: %v", err)
	}
	if !called || finding.Summary != "Followed guidance and found disk latency" {
		t.Fatalf("executor did not complete with guidance-driven finding")
	}
}
