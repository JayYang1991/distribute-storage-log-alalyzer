package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestRecordRunSessionAndResumeTaskField(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "remote", RuntimeIDs: []string{"rt-1", "rt-2"}},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	j, err := NewSquadJob("alice", "resume-test", "desc", "sq1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j.Issues[1].QueuedAt = now.Add(-2 * time.Second)
	r1, err := ClaimWithOptions(j, "rt-1", nil, now, 1, ClaimOptions{})
	if err != nil || r1 == nil {
		t.Fatalf("claim failed: %v", err)
	}
	if r1.QueueWaitMs < 1500 {
		t.Fatalf("expected queue_wait_ms >= 1500, got %d", r1.QueueWaitMs)
	}
	sessID := "11111111-2222-3333-4444-555555555555"
	RecordRunSession(j, r1.ID, "rt-1", sessID, "codex")
	if j.Runs[0].ExecutorSessionID != sessID || j.Runs[0].ExecutorKind != "codex" {
		t.Fatalf("expected session persisted on run, got %+v", j.Runs[0])
	}
	if j.Issues[1].LastSessionID != sessID || j.Issues[1].LastRuntimeID != "rt-1" {
		t.Fatalf("expected session persisted on issue, got %+v", j.Issues[1])
	}

	// Simulate requeue on the same issue -> MakeTask carries ResumeSessionID and prefers rt-1 for 10s.
	j.Runs[0].Status = "succeeded"
	j.Issues[1].Status = "todo"
	j.Issues[1].QueuedAt = now.Add(time.Second)
	rOther, err := ClaimWithOptions(j, "rt-2", nil, now.Add(2*time.Second), 1, ClaimOptions{})
	if err != nil || rOther != nil {
		t.Fatalf("expected rt-2 deferred within 10s warm-session affinity window, got %+v err=%v", rOther, err)
	}
	rWarm, err := ClaimWithOptions(j, "rt-1", nil, now.Add(2*time.Second), 1, ClaimOptions{})
	if err != nil || rWarm == nil {
		t.Fatalf("expected rt-1 to reclaim warm session immediately, got %+v err=%v", rWarm, err)
	}
	task := MakeTask(j, *rWarm)
	if task.ResumeSessionID != sessID {
		t.Fatalf("expected Task.ResumeSessionID=%s, got %s", sessID, task.ResumeSessionID)
	}
}

func TestMentionReactiveInquiryAndEmailIgnored(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD Expert", Instructions: "osd", Executor: "builtin"},
			{ID: "mon", Name: "MON Expert", Instructions: "mon", Executor: "builtin", A2APolicy: "disabled"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd", "mon"}},
		},
	}
	j, _ := NewSquadJob("alice", "mention-test", "desc", "sq1", cfg)

	// Emails must not trigger mentions.
	if got := ExtractMentionedAgents(j, "contact osd@example.com for help"); len(got) != 0 {
		t.Fatalf("expected email address ignored, got %+v", got)
	}

	// Human @osd triggers a lightweight mention_inquiry stage.
	spawned, err := PostSquadDiscussionWithMentions(j, "alice", "", "请 @osd 协助核查慢 IO", now)
	if err != nil {
		t.Fatalf("PostSquadDiscussionWithMentions failed: %v", err)
	}
	if len(spawned) != 1 || spawned[0].AgentID != "osd" || spawned[0].Phase != "mention_inquiry" {
		t.Fatalf("expected 1 mention_inquiry for osd, got %+v", spawned)
	}

	// Duplicate comment while inquiry active should not duplicate the stage.
	dup, err := PostSquadDiscussionWithMentions(j, "alice", "", "请 @osd 协助核查慢 IO", now.Add(time.Second))
	if err != nil || len(dup) != 0 {
		t.Fatalf("expected duplicate active mention suppressed, got %+v err=%v", dup, err)
	}

	// Agent mentioning an A2A-disabled member (@mon) must NOT spawn an inquiry.
	rLeader, _ := Claim(j, "builtin/0", now.Add(2*time.Second))
	beforeCount := len(j.Issues)
	if err := PostSquadAgentMessage(j, rLeader.ID, "builtin/0", "@mon 请复核", now.Add(3*time.Second)); err != nil {
		t.Fatalf("PostSquadAgentMessage failed: %v", err)
	}
	if len(j.Issues) != beforeCount {
		t.Fatalf("expected A2A-disabled @mon mention not to spawn inquiry")
	}
}
