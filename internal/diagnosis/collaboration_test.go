package diagnosis

import (
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"testing"
	"time"
)

func completeRun(t *testing.T, j *model.DiagnosisJob, r *model.DiagnosisRun, now time.Time) {
	t.Helper()
	if r == nil {
		t.Fatal("missing run")
	}
	if err := Complete(j, r.ID, r.RuntimeID, finding(), Issue(j, r.IssueID).MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
}

func TestCollaborationCrossRequestsDoNotCreateComponentCycle(t *testing.T) {
	j := fixture(t)
	second := model.DiagnosisIssue{ID: "component-network", ParentID: j.Issues[0].ID, Kind: "component", Component: "network", AgentID: "expert", Status: "todo"}
	j.Issues = append(j.Issues, second)
	j.Issues[2].Dependencies = append(j.Issues[2].Dependencies, second.ID)
	now := time.Now()
	a, _ := Claim(j, "builtin/0", now)
	b, _ := Claim(j, "builtin/1", now)
	if a == nil || b == nil || b.IssueID != second.ID {
		t.Fatal("missing parallel components")
	}
	for _, pair := range [][2]*model.DiagnosisRun{{a, b}, {b, a}} {
		if _, err := RequestVerification(j, pair[0].ID, pair[0].RuntimeID, model.DiagnosisFollowup{TargetIssueID: pair[1].IssueID, Question: "核对对方证据"}, now); err != nil {
			t.Fatal(err)
		}
	}
	completeRun(t, j, a, now)
	completeRun(t, j, b, now)
	for n := 0; j.Issues[0].Status == "in_progress" && n < 10; n++ {
		r, _ := Claim(j, "builtin/0", now)
		if r == nil {
			t.Fatal("cross-verification dependency deadlock")
		}
		completeRun(t, j, r, now)
	}
	if j.Issues[0].Status != "done" || len(j.Messages) != 4 {
		t.Fatal("cross requests did not settle")
	}
}

func TestCollaborationExhaustedRequesterFencesActiveChild(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin/0", now)
	id, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetIssueID: r.IssueID, Question: "active child"}, now)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := Claim(j, "builtin/1", now)
	if child == nil || child.IssueID != id {
		t.Fatal("child did not start")
	}
	Issue(j, r.IssueID).Attempts = 3
	completeRun(t, j, r, now)
	if !Issue(j, id).Unverified || len(j.Messages) != 2 || j.Messages[1].Kind != "unavailable" {
		t.Fatal("abandoned child has no gap/reply")
	}
	if err := Complete(j, child.ID, child.RuntimeID, finding(), 0, now); err != ErrConflict {
		t.Fatal("abandoned child wrote late result", err)
	}
	for _, run := range j.Runs {
		if run.ID == child.ID && run.Status != "cancelled" {
			t.Fatal("child slot still occupied")
		}
	}
	sre, _ := Claim(j, "builtin/0", now)
	if sre == nil || Issue(j, sre.IssueID).Kind != "synthesis" {
		t.Fatal("exhausted requester stalled SRE")
	}
	completeRun(t, j, sre, now)
	if Issue(j, sre.IssueID).Result.Verdict != "insufficient" {
		t.Fatal("SRE omitted cancelled verification")
	}
}

func TestCollaborationPersistsAcrossManagerRestart(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	q := model.DiagnosisFollowup{RequestID: "persisted", TargetIssueID: r.IssueID, Question: "保存并恢复"}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != nil {
		t.Fatal(err)
	}
	completeRun(t, j, r, now)
	child, _ := Claim(j, "builtin", now)
	completeRun(t, j, child, now)
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetDiagnosis(j.ID)
	if err != nil || len(got.Messages) != 2 {
		t.Fatal("lost persisted conversation", err)
	}
	resumed, err := Claim(got, "builtin", now)
	if err != nil || resumed == nil || resumed.IssueID != r.IssueID || resumed.MessageSequence != 2 {
		t.Fatal("continuation did not recover", err)
	}
	if _, err = RequestVerification(got, resumed.ID, resumed.RuntimeID, q, now); err != nil || len(got.Messages) != 2 {
		t.Fatal("restart lost idempotency", err)
	}
	completeRun(t, got, resumed, now)
	if Issue(got, resumed.IssueID).Status != "in_review" {
		t.Fatal("replayed request triggered itself")
	}
}

func TestCollaborationToolYieldResumeAndReply(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	q := model.DiagnosisFollowup{RequestID: "disk-clock", TargetIssueID: r.IssueID, Question: "检查磁盘时间"}
	childID, err := RequestVerification(j, r.ID, r.RuntimeID, q, now)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := Claim(j, "builtin", now); next != nil || err != ErrConflict {
		t.Fatal("runtime slot was not fenced")
	}
	completeRun(t, j, r, now)
	if i := Issue(j, r.IssueID); i.Status != "todo" || i.Phase != "waiting_verification" || Ready(j, i) {
		t.Fatal("requester did not yield", i)
	}
	child, _ := Claim(j, "builtin", now)
	if child == nil || child.IssueID != childID {
		t.Fatal("same runtime could not take child")
	}
	completeRun(t, j, child, now)
	if len(j.Messages) != 2 || j.Messages[1].Kind != "reply" || j.Messages[1].ToIssueID != r.IssueID {
		t.Fatal("missing typed reply", j.Messages)
	}
	resumed, _ := Claim(j, "builtin", now)
	if resumed == nil || resumed.IssueID != r.IssueID {
		t.Fatal("requester session identity changed")
	}
	task := MakeTask(j, *resumed)
	if len(task.Collaborators) != 2 || len(task.Collaboration.Messages) != 2 || task.Issue.Memory != finding().Memory {
		t.Fatal("missing collaboration context", task)
	}
	completeRun(t, j, resumed, now)
	sre, _ := Claim(j, "builtin", now)
	if sre == nil || Issue(j, sre.IssueID).Kind != "synthesis" {
		t.Fatal("SRE bypassed requester or got stuck")
	}
	completeRun(t, j, sre, now)
	if j.Issues[0].Status != "done" {
		t.Fatal("job not finished")
	}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != ErrConflict {
		t.Fatal("stale run dispatched child", err)
	}
}

func TestCollaborationDedupIncludesEvidenceAndRetryKey(t *testing.T) {
	j := fixture(t)
	j.Evidence = []model.DiagnosisEvidence{{ID: "ev-a"}, {ID: "ev-b"}}
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	q := model.DiagnosisFollowup{RequestID: "same", TargetIssueID: r.IssueID, Question: " timing? ", EvidenceIDs: []string{"ev-b", "ev-a", "ev-a"}}
	id, err := RequestVerification(j, r.ID, r.RuntimeID, q, now)
	if err != nil {
		t.Fatal(err)
	}
	q.Question = "timing?"
	q.EvidenceIDs = []string{"ev-a", "ev-b"}
	if again, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != nil || again != id || len(j.Messages) != 1 {
		t.Fatal("non-idempotent request", again, err)
	}
	q.EvidenceIDs = []string{"ev-a"}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != ErrConflict {
		t.Fatal("retry key allowed changed payload", err)
	}
	q.RequestID = "new-evidence"
	if another, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != nil || another == id {
		t.Fatal("new evidence was deduplicated", another, err)
	}
	// A later child's key must not be hidden by an earlier matching payload.
	q.EvidenceIDs = []string{"ev-a", "ev-b"}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != ErrConflict {
		t.Fatal("content dedup hid a later key conflict", err)
	}
	q.RequestID = "alias"
	if again, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != nil || again != id {
		t.Fatal("alias did not deduplicate", err)
	}
	q.EvidenceIDs = []string{"ev-b"}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != ErrConflict {
		t.Fatal("alias lost its payload binding", err)
	}
	q.EvidenceIDs = []string{"invented"}
	if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err == nil {
		t.Fatal("fabricated evidence accepted")
	}
	if _, err := RequestVerification(j, r.ID, "wrong-runtime", q, now); err != ErrConflict {
		t.Fatal("foreign runtime accepted")
	}
}

func TestCollaborationLastAttemptLateReplyRequiresExplicitGap(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin/0", now)
	_, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetIssueID: r.IssueID, Question: "late last turn"}, now)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := Claim(j, "builtin/1", now)
	completeRun(t, j, child, now)
	Issue(j, r.IssueID).Attempts = 3
	completeRun(t, j, r, now)
	if !Issue(j, r.IssueID).Unverified {
		t.Fatal("unread last-attempt reply silently dropped")
	}
	sre, _ := Claim(j, "builtin/0", now)
	completeRun(t, j, sre, now)
	if Issue(j, sre.IssueID).Result.Verdict != "insufficient" {
		t.Fatal("unreviewed reply promoted to confirmed result")
	}
}

func TestCollaborationLateReplyAndRetryRedelivery(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin/0", now)
	id, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetIssueID: r.IssueID, Question: "verify while requester runs"}, now)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := Claim(j, "builtin/1", now)
	if child == nil || child.IssueID != id {
		t.Fatal("child did not run concurrently")
	}
	completeRun(t, j, child, now)
	// Reply arrived after the requester's snapshot; it must get a continuation.
	completeRun(t, j, r, now)
	resumed, _ := Claim(j, "builtin/0", now)
	if resumed == nil || resumed.IssueID != r.IssueID {
		t.Fatal("reply lost at completion boundary")
	}
	before := MakeTask(j, *resumed).Collaboration
	timeout := j.Config.GetAgentTimeout()
	Reap(j, now.Add(timeout+time.Minute))
	retry, _ := Claim(j, "builtin/0", now.Add(timeout+time.Minute))
	if retry == nil || retry.IssueID != r.IssueID || len(MakeTask(j, *retry).Collaboration.Messages) != len(before.Messages) {
		t.Fatal("failed turn consumed replies")
	}
	completeRun(t, j, retry, now.Add(timeout+time.Minute))
}

func TestCollaborationUnavailableReplyResumesRequester(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	id, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetIssueID: r.IssueID, Question: "offline verify"}, now)
	if err != nil {
		t.Fatal(err)
	}
	completeRun(t, j, r, now)
	MaintainQueues(j, now.Add(QueueTimeout(j.Config)), func(model.DiagnosisAgent) string { return "offline" })
	if !Issue(j, id).Unverified || len(j.Messages) != 2 || j.Messages[1].Kind != "unavailable" {
		t.Fatal("gap did not reply", j.Messages)
	}
	resumed, _ := Claim(j, "builtin", now.Add(QueueTimeout(j.Config)))
	if resumed == nil || resumed.IssueID != r.IssueID {
		t.Fatal("offline peer stalled requester")
	}
	completeRun(t, j, resumed, now.Add(QueueTimeout(j.Config)))
	// A replay of maintenance must not emit another reply or re-open the source.
	MaintainQueues(j, now.Add(QueueTimeout(j.Config)), func(model.DiagnosisAgent) string { return "offline" })
	if len(j.Messages) != 2 || Issue(j, r.IssueID).Status != "in_review" {
		t.Fatal("self-trigger loop")
	}
}

func TestCollaborationPagingAndBudget(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	for n := 0; n < 8; n++ {
		q := model.DiagnosisFollowup{TargetComponent: "outside", Question: time.Duration(n).String()}
		if _, err := RequestVerification(j, r.ID, r.RuntimeID, q, now); err != nil {
			t.Fatal(err)
		}
	}
	p := ReadCollaboration(j, r.IssueID, 0)
	if len(p.Messages) != 12 || !p.HasMore {
		t.Fatal("unbounded page", p)
	}
	p2 := ReadCollaboration(j, r.IssueID, p.NextSequence)
	if len(p2.Messages) != 4 || p2.HasMore {
		t.Fatal("cursor lost messages", p2)
	}
	if id, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetComponent: "outside", Question: "one more"}, now); err != nil || id != "" || !Issue(j, r.IssueID).Unverified {
		t.Fatal("child budget not enforced", err)
	}
	if len(j.Messages) != 16 || !MakeTask(j, *r).Collaboration.EarlierMessages {
		t.Fatal("budget/context was not bounded")
	}
	completeRun(t, j, r, now)
	resumed, _ := Claim(j, "builtin", now)
	if resumed == nil || resumed.IssueID != r.IssueID || Issue(j, resumed.IssueID).Error == "" {
		t.Fatal("continuation erased budget failure reason")
	}
}

func TestCollaborationDepthAndAbandonedChildrenAreBounded(t *testing.T) {
	j := fixture(t)
	j.Config.DebateRoundsLimit = 3
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	for depth := 0; depth < 4; depth++ {
		id, err := RequestVerification(j, r.ID, r.RuntimeID, model.DiagnosisFollowup{TargetIssueID: j.Issues[1].ID, Question: "nested check"}, now)
		if err != nil {
			t.Fatal(err)
		}
		completeRun(t, j, r, now)
		if depth == 3 {
			if !Issue(j, id).Unverified {
				t.Fatal("unbounded verification depth")
			}
			break
		}
		r, _ = Claim(j, "builtin", now)
		if r == nil || r.IssueID != id {
			t.Fatal("nested child unavailable")
		}
	}
	// Drain resumed ancestors and SRE; no recursive dialogue can wait forever.
	for n := 0; j.Issues[0].Status == "in_progress" && n < 12; n++ {
		r, _ = Claim(j, "builtin", now)
		if r == nil {
			t.Fatal("dependency deadlock")
		}
		completeRun(t, j, r, now)
	}
	if j.Issues[0].Status != "done" {
		t.Fatal("bounded dialogue did not finish")
	}
}

func TestVerificationRejectsKnownSRETargetWithoutCreatingGap(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, _ := Claim(j, "builtin", now)
	if run == nil {
		t.Fatal("no component run")
	}
	var synthesis string
	for _, issue := range j.Issues {
		if issue.Kind == "synthesis" {
			synthesis = issue.ID
		}
	}
	before := len(j.Issues)
	_, err := RequestVerification(j, run.ID, run.RuntimeID, model.DiagnosisFollowup{TargetIssueID: synthesis, Question: "provide missing network evidence"}, now)
	if err == nil || len(j.Issues) != before || len(j.Problems) != 0 || len(Issue(j, run.IssueID).Dependencies) != 0 {
		t.Fatalf("invalid SRE target created a permanent gap: %v", err)
	}
	for _, peer := range Collaborators(j) {
		if peer.CanVerify != (peer.Kind == "component") {
			t.Fatalf("wrong verification capability: %+v", peer)
		}
	}
}
