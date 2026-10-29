package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSquadMemorySurvivesLeaderTransition(t *testing.T) {
	j := acceptanceJob(t)
	run := squadClaim(t, j)
	plan := acceptancePlan()
	plan.Memory = "Decision: rollback must be documented; rejected unsupported deployment"
	finishSquad(t, j, run, plan)
	next := squadClaim(t, j)
	task := MakeTask(j, *next)
	if len(task.Squad.Memory) != 1 || task.Squad.Memory[0].Content != plan.Memory {
		t.Fatal("leader lost planning memory")
	}
	if task.Squad.Memory[0].IssueID != run.IssueID {
		t.Fatal("memory provenance lost")
	}
}

func TestSquadUnknownCanCiteFailedStageWithoutPassing(t *testing.T) {
	j := acceptanceJob(t)
	finishSquad(t, j, squadClaim(t, j), acceptancePlan())
	r := squadClaim(t, j)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "failed-member", Kind: "squad_member", AgentID: "worker", Status: "failed", Result: &model.DiagnosisFinding{Report: "No authorization for external resource"}})
	f := squadResult("blocked")
	f.BlockingReason = "authorization"
	f.BlockingResource = "external resource"
	f.AcceptanceChecks = []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "passed", Reason: "unverified", EvidenceIssueIDs: []string{"failed-member"}}}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err == nil {
		t.Fatal("failed member accepted as passing evidence")
	}
	f.AcceptanceChecks[0].Status = "unknown"
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j.Acceptance.Status == "passed" || j.Issues[0].Status != "blocked" {
		t.Fatal("unknown was promoted to passed")
	}
}

func TestSquadExplicitAuthorizationBlockIsNotTruncation(t *testing.T) {
	j := acceptanceJob(t)
	finishSquad(t, j, squadClaim(t, j), acceptancePlan())
	r := squadClaim(t, j)
	f := squadResult("blocked")
	f.Summary = "已阅读完整报告，但没有授权访问外部输入"
	f.BlockingReason = "authorization"
	f.BlockingResource = "external storage logs"
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j.Issues[0].Status != "blocked" || j.Acceptance.Status == "passed" {
		t.Fatal("block not preserved")
	}
}

func TestSquadCrossBatchArtifactVisibility(t *testing.T) {
	j := newSquadFixture(t)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "first", AgentID: "worker", Title: "first", Instructions: "inspect"}}
	finishSquad(t, j, squadClaim(t, j), f)
	member := squadClaim(t, j)
	finishSquad(t, j, member, squadResult("complete"))
	leader := squadClaim(t, j)
	f.Assignments = []model.SquadAssignment{{RequestID: "fix", AgentID: "worker", Title: "fix", Instructions: "fix previous result", ArtifactIssueIDs: []string{member.IssueID}}}
	f.Assignments[0].ArtifactIssueIDs = []string{"foreign-stage"}
	if err := Complete(j, leader.ID, leader.RuntimeID, f, Issue(j, leader.IssueID).MemoryRevision, time.Now()); err == nil {
		t.Fatal("foreign artifact accepted")
	}
	f.Assignments[0].ArtifactIssueIDs = []string{member.IssueID}
	finishSquad(t, j, leader, f)
	next := squadClaim(t, j)
	task := MakeTask(j, *next)
	found := false
	for _, v := range task.Squad.Tasks {
		if v.ID == member.IssueID {
			found = true
		}
	}
	if !found {
		t.Fatal("prior artifact absent from rectification task")
	}
}

func TestSquadToolOutcomeCheckpointFailureStopsExecution(t *testing.T) {
	j := acceptanceJob(t)
	r := squadClaim(t, j)
	task := MakeTask(j, *r)
	calls := 0
	_, err := Execute(context.Background(), task, func(context.Context, string, string) (string, error) {
		calls++
		return `{"tool":{"name":"list_squad_members"},"memory":"checking"}`, nil
	}, func(context.Context, ToolRequest) (json.RawMessage, error) { return []byte(`{"members":[]}`), nil }, func(memory, phase string, logs ...string) error {
		if strings.HasPrefix(phase, "工具完成") {
			return errors.New("store unavailable")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "persist tool outcome") || calls != 1 {
		t.Fatalf("failed result save ignored: %v, calls=%d", err, calls)
	}
}

func TestSquadMemberCorrectionAndLargeContext(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		j := newSquadFixture(t)
		f := squadResult("dispatch")
		f.Assignments = []model.SquadAssignment{{RequestID: "worker", AgentID: "worker", Title: "check", Instructions: "check"}}
		finishSquad(t, j, squadClaim(t, j), f)
		r := squadClaim(t, j)
		task := MakeTask(j, *r)
		task.Agent.Knowledge = strings.Repeat("x", 260000)
		calls := 0
		_, err := Execute(context.Background(), task, func(_ context.Context, system, prompt string) (string, error) {
			calls++
			if strings.Contains(prompt, "授权组件日志文件预置") {
				t.Fatal("non archive squad promised local inputs")
			}
			if calls == 1 {
				if invalid {
					return "not JSON", nil
				}
				return `{"tool":{"name":"list_squad_members"},"memory":"read roster"}`, nil
			}
			if invalid && (strings.Contains(prompt, `"acceptance_checks":[`) || !strings.Contains(prompt, "Members must not")) {
				t.Fatal("member correction used leader format")
			}
			return `{"result":{"summary":"done","memory":"done","report":"checked","workflow_action":"complete"}}`, nil
		}, func(context.Context, ToolRequest) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		}, func(string, string, ...string) error { return nil })
		if err != nil || calls != 2 {
			t.Fatalf("invalid=%v calls=%d: %v", invalid, calls, err)
		}
	}
}
