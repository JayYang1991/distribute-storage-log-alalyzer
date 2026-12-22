package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSessionFingerprintAndResumeMetadata(t *testing.T) {
	now := time.Now().UTC()
	agent := model.DiagnosisAgent{ID: "osd", Name: "OSD", Instructions: "v1 instructions", Executor: "builtin"}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			agent,
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd"}},
		},
	}
	j, _ := NewSquadJob("alice", "fp-test", "desc", "sq1", cfg)
	j.Issues[1].LastSessionID = "11111111-2222-3333-4444-555555555555"
	j.Issues[1].LastRuntimeID = "rt-a"
	r, _ := Claim(j, "builtin/0", now)
	task1 := MakeTask(j, *r)
	if task1.ResumeRuntimeID != "rt-a" || task1.SessionFingerprint == "" {
		t.Fatalf("expected ResumeRuntimeID=rt-a and non-empty fingerprint, got %q %q", task1.ResumeRuntimeID, task1.SessionFingerprint)
	}
	fp2 := ComputeSessionFingerprint(model.DiagnosisAgent{ID: "osd", Instructions: "v2 instructions"}, nil)
	if fp2 == task1.SessionFingerprint {
		t.Fatalf("expected fingerprint to change when instructions change")
	}
}

func TestMentionInquiryWiredIntoLeaderBarrier(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin"},
			{ID: "mon", Name: "MON", Instructions: "mon", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd", "mon"}},
		},
	}
	j, _ := NewSquadJob("alice", "barrier-test", "desc", "sq1", cfg)
	j.Issues = append(j.Issues, model.DiagnosisIssue{
		ID:       "leader-wait",
		ParentID: j.Issues[0].ID,
		Kind:     "squad_leader",
		AgentID:  "leader",
		Status:   "todo",
		Phase:    "waiting_members",
	})
	spawned, err := PostSquadDiscussionWithMentions(j, "alice", "", "@mon 请帮忙核查仲裁状态", now)
	if err != nil || len(spawned) != 1 {
		t.Fatalf("expected 1 mention inquiry spawned, got %+v err=%v", spawned, err)
	}
	waitLeader := Issue(j, "leader-wait")
	if !containsString(waitLeader.Dependencies, spawned[0].ID) {
		t.Fatalf("expected mention inquiry %s wired into leader waiting_members barrier deps=%v", spawned[0].ID, waitLeader.Dependencies)
	}
}

func TestLeaderIncrementalReviewPromptInjected(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq1",
				Name:          "Squad",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader"},
				SchedulingPolicy: &model.SquadSchedulingPolicy{
					EnableIncrementalReview: true,
					EnableEarlyStop:         true,
				},
			},
		},
	}
	j, _ := NewSquadJob("alice", "prompt-test", "desc", "sq1", cfg)
	r, _ := Claim(j, "builtin/0", now)
	task := MakeTask(j, *r)
	found := false
	for _, g := range task.HumanGuidance {
		if strings.Contains(g.Content, "cancel_issue_ids") && strings.Contains(g.Content, `workflow_action="wait"`) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected leader task guidance to include incremental review wait/cancel_issue_ids instructions")
	}
}
