package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func largeReportFixture(t *testing.T, count int) *model.DiagnosisJob {
	j := newSquadFixture(t)
	for n := 0; n < count; n++ {
		id := fmt.Sprintf("member-%02d", n)
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: id, Kind: "squad_member", AgentID: "worker", Title: id, Question: strings.Repeat("instruction", 1000), Status: "done", Memory: strings.Repeat("memory", 1000), Result: &model.DiagnosisFinding{Summary: strings.Repeat("summary", 2000), Report: strings.Repeat("source-report-", 10000), Unknowns: []string{"unverified external state"}}})
		j.Issues[1].Dependencies = append(j.Issues[1].Dependencies, id)
	}
	return j
}
func TestReportHierarchyBoundsFanInAndKeepsSources(t *testing.T) {
	j := largeReportFixture(t, 64)
	if !RefreshSquadReportHierarchy(j) {
		t.Fatal("hierarchy not created")
	}
	generation := j.ReportHierarchy.Generation
	if RefreshSquadReportHierarchy(j) || j.ReportHierarchy.Generation != generation {
		t.Fatal("unchanged sources produced new generation")
	}
	if len(j.ReportHierarchy.Roots) > 4 {
		t.Fatal("root fan-in unbounded")
	}
	for _, group := range j.ReportHierarchy.Groups {
		if len(group.Entries) > 4 {
			t.Fatal("group fan-in unbounded")
		}
	}
	for n := 0; n < 3000; n++ {
		j.SquadMemory = append(j.SquadMemory, model.SquadMemoryEntry{IssueID: fmt.Sprintf("member-%02d", n%64), Revision: n, Content: strings.Repeat("memory", 1000)})
	}
	run := squadClaim(t, j)
	Issue(j, run.IssueID).Result = &model.DiagnosisFinding{Report: strings.Repeat("prior-own-report", 100000)}
	task := MakeTask(j, *run)
	if len(task.Squad.ReportGroups) > 4 || len(task.Squad.Memory) > 12 || !task.Squad.MemoryHasMore {
		t.Fatal("unbounded report/memory view")
	}
	raw, _ := json.Marshal(task)
	if len(raw) > 70000 {
		t.Fatal("large collaboration prompt grew with source reports", len(raw))
	}
	if strings.Contains(string(raw), "source-report-") {
		t.Fatal("full source body copied into task")
	}
	if len(Issue(j, "member-00").Result.Report) < 100000 {
		t.Fatal("source report was destructively compacted")
	}
	root := task.Squad.ReportGroups[0]
	group, err := ReadSquadReportGroup(j, Issue(j, run.IssueID), root.ID, root.Hash)
	if err != nil || len(group.Entries) == 0 {
		t.Fatal(group, err)
	}
	if _, err := ReadSquadReportGroup(j, Issue(j, "member-00"), root.ID, root.Hash); err == nil {
		t.Fatal("member gained sibling report visibility")
	}
	Issue(j, "member-00").Result.Unknowns = append(Issue(j, "member-00").Result.Unknowns, "new contradiction")
	if !RefreshSquadReportHierarchy(j) || j.ReportHierarchy.Generation != generation+1 {
		t.Fatal("source update failed to invalidate hierarchy")
	}
	if _, err := ReadSquadReportGroup(j, Issue(j, run.IssueID), root.ID, root.Hash); err == nil {
		t.Fatal("stale group hash accepted")
	}
	if err := Complete(j, run.ID, run.RuntimeID, squadResult("complete"), 0, time.Now()); err == nil {
		t.Fatal("stale claimed source accepted")
	}
}
func TestSquadRetryInvalidatesTransitiveReportsAndActiveRuns(t *testing.T) {
	j := newSquadFixture(t)
	now := time.Now()
	j.InferenceBudget = &model.InferenceBudgetState{Calls: 12}
	j.Issues = append(j.Issues,
		model.DiagnosisIssue{ID: "source", Kind: "squad_member", AgentID: "worker", Status: "failed"},
		model.DiagnosisIssue{ID: "consumer", Kind: "squad_member", AgentID: "worker", Status: "done", Dependencies: []string{"source"}, Result: &model.DiagnosisFinding{Report: "old report"}},
		model.DiagnosisIssue{ID: "review", Kind: "squad_leader", AgentID: "leader", Status: "in_progress", Dependencies: []string{"consumer"}},
		model.DiagnosisIssue{ID: "later", ParentID: "review", Kind: "squad_member", AgentID: "worker", Status: "done"},
		model.DiagnosisIssue{ID: "artifact-consumer", Kind: "squad_member", AgentID: "worker", Status: "done", ArtifactIssueIDs: []string{"later"}})
	j.Runs = append(j.Runs, model.DiagnosisRun{ID: "stale", IssueID: "review", RuntimeID: "builtin", Status: "running", LeaseUntil: now.Add(time.Minute), Deadline: now.Add(time.Hour)})
	j.Acceptance = &model.SquadAcceptance{Status: "passed", Checks: []model.SquadAcceptanceCheck{{Status: "passed", EvidenceIssueIDs: []string{"artifact-consumer"}}}}
	if err := RetrySquadStage(j, "source", now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"consumer", "review", "later", "artifact-consumer"} {
		if Issue(j, id).Status != "todo" {
			t.Fatal("stale consumer not invalidated", id)
		}
	}
	if j.Runs[0].Status != "cancelled" || j.Acceptance.Checks[0].Status != "unknown" || j.Acceptance.Status != "pending" || j.InferenceBudget.Calls != 12 {
		t.Fatal("invalidated evidence or budget state incorrect")
	}
	if err := Complete(j, "stale", "builtin", squadResult("complete"), Issue(j, "review").MemoryRevision, now); err == nil {
		t.Fatal("stale result from cancelled run accepted")
	}
}
func TestLongRunningSquadRemainsBoundedAcrossSerialization(t *testing.T) {
	j := newSquadFixture(t)
	for round := 0; round < 14; round++ {
		leader := squadClaim(t, j)
		f := squadResult("dispatch")
		for member := 0; member < 4; member++ {
			f.Assignments = append(f.Assignments, model.SquadAssignment{RequestID: fmt.Sprintf("r%d-m%d", round, member), AgentID: "worker", Title: "isolated synthetic work", Instructions: "Produce a synthetic report, no external operations"})
		}
		finishSquad(t, j, leader, f)
		for member := 0; member < 4; member++ {
			run := squadClaim(t, j)
			result := squadResult("complete")
			result.Summary = strings.Repeat("summary ", 1000)
			result.Report = strings.Repeat("synthetic-source ", 10000)
			finishSquad(t, j, run, result)
		}
		encoded, _ := json.Marshal(j)
		var restored model.DiagnosisJob
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		j = &restored
		r := model.DiagnosisRun{IssueID: j.Issues[len(j.Issues)-1].ID}
		task := MakeTask(j, r)
		raw, _ := json.Marshal(task)
		if len(raw) > 100000 || len(task.Squad.Memory) > 12 {
			t.Fatal("multi-round context grew unbounded", round, len(raw))
		}
	}
	finishSquad(t, j, squadClaim(t, j), squadResult("complete"))
	if j.Issues[0].Status != "done" {
		t.Fatal("long run lost continuity")
	}
}
