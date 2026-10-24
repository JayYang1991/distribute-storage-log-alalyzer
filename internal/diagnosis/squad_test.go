package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func squadConfig() model.DiagnosisConfig {
	return model.DiagnosisConfig{SREAgentID: "leader", Agents: []model.DiagnosisAgent{{ID: "leader", Name: "Lead", Executor: "builtin", Instructions: "coordinate"}, {ID: "worker", Name: "Worker", Executor: "builtin", Instructions: "implement"}, {ID: "outsider", Executor: "builtin", Instructions: "outside"}}, Squads: []model.AgentSquad{{ID: "delivery", Name: "Delivery", LeaderAgentID: "leader", MemberIDs: []string{"leader", "worker"}, Instructions: "PRIVATE_ROUTING_RULE"}}}
}
func newSquadFixture(t *testing.T) *model.DiagnosisJob {
	t.Helper()
	j, err := NewSquadJob("admin", "Deliver a plan", "No archive required", "delivery", squadConfig())
	if err != nil {
		t.Fatal(err)
	}
	j.Acceptance = nil // Exercise backward compatibility for pre-contract workflows.
	return j
}
func squadResult(action string) model.DiagnosisFinding {
	return model.DiagnosisFinding{Summary: "stage outcome", Memory: "notes", Report: "deliverable", WorkflowAction: action}
}
func squadClaim(t *testing.T, j *model.DiagnosisJob) *model.DiagnosisRun {
	t.Helper()
	r, err := Claim(j, "builtin", time.Now())
	if err != nil || r == nil {
		t.Fatalf("no ready stage: %v %+v", err, j.Issues)
	}
	copy := *r
	return &copy
}
func finishSquad(t *testing.T, j *model.DiagnosisJob, r *model.DiagnosisRun, f model.DiagnosisFinding) {
	t.Helper()
	if err := Complete(j, r.ID, r.RuntimeID, f, Issue(j, r.IssueID).MemoryRevision, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestSquadLeaderControlsStages(t *testing.T) {
	j := newSquadFixture(t)
	if j.ArchiveID != "" || len(j.Issues) != 2 || len(j.Config.Agents) != 2 {
		t.Fatal("general squad incorrectly seeded diagnosis tasks")
	}
	lead := squadClaim(t, j)
	if Issue(j, lead.IssueID).AgentID != "leader" {
		t.Fatal("default receiver was not first")
	}
	if r, _ := Claim(j, "builtin/1", time.Now()); r != nil {
		t.Fatal("members activated before leader dispatch")
	}
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "write", AgentID: "worker", Title: "Write", Instructions: "Write the plan"}, {RequestID: "check", AgentID: "worker", Title: "Check", Instructions: "Check the plan", DependsOn: []string{"write"}}}
	finishSquad(t, j, lead, f)
	count := len(j.Issues)
	if err := Complete(j, lead.ID, lead.RuntimeID, f, 0, time.Now()); err != nil || len(j.Issues) != count {
		t.Fatal("completion replay duplicated child work", err)
	}
	if j.Issues[0].Status != "in_progress" {
		t.Fatal("dispatch finished parent")
	}
	worker := squadClaim(t, j)
	task := MakeTask(j, *worker)
	if task.Squad.Instructions != "" || len(task.Squad.Tasks) != 1 {
		t.Fatal("member received leader-only rules or sibling outputs")
	}
	malicious := squadResult("dispatch")
	malicious.Assignments = f.Assignments
	if Complete(j, worker.ID, worker.RuntimeID, malicious, 0, time.Now()) == nil {
		t.Fatal("member delegated work")
	}
	finishSquad(t, j, worker, squadResult("complete"))
	check := squadClaim(t, j)
	if Issue(j, check.IssueID).Title != "Check" {
		t.Fatal("dependency order incorrect")
	}
	checkTask := MakeTask(j, *check)
	if len(checkTask.Squad.Tasks) != 2 || checkTask.Squad.Tasks[0].Report != "deliverable" {
		t.Fatal("prerequisite deliverable not handed off")
	}
	finishSquad(t, j, check, squadResult("complete"))
	review := squadClaim(t, j)
	if Issue(j, review.IssueID).Kind != "squad_leader" || review.IssueID == lead.IssueID {
		t.Fatal("leader was not reawakened for review")
	}
	if MakeTask(j, *review).Squad.Instructions != "PRIVATE_ROUTING_RULE" {
		t.Fatal("leader not briefed")
	}
	finishSquad(t, j, review, squadResult("complete"))
	if j.Issues[0].Status != "done" || j.Issues[0].Result.Report != "deliverable" {
		t.Fatal("leader failed to deliver parent")
	}
}

func TestSquadInvalidDispatchIsAtomic(t *testing.T) {
	for _, kind := range []string{"outsider", "cycle", "missing_dependency", "duplicate"} {
		t.Run(kind, func(t *testing.T) {
			j := newSquadFixture(t)
			r := squadClaim(t, j)
			f := squadResult("dispatch")
			f.Assignments = []model.SquadAssignment{{RequestID: "one", AgentID: "worker", Title: "task", Instructions: "do work"}}
			switch kind {
			case "outsider":
				f.Assignments[0].AgentID = "outsider"
			case "cycle":
				f.Assignments[0].DependsOn = []string{"one"}
			case "missing_dependency":
				f.Assignments[0].DependsOn = []string{"missing"}
			case "duplicate":
				f.Assignments = append(f.Assignments, f.Assignments[0])
			}
			if Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()) == nil {
				t.Fatal("invalid delegation accepted")
			}
			if len(j.Issues) != 2 || j.Runs[0].Status != "running" {
				t.Fatal("invalid result mutated workflow")
			}
		})
	}
}

func TestSquadFailureReturnsToLeaderAndResume(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "one", AgentID: "worker", Title: "task", Instructions: "do work"}, {RequestID: "two", AgentID: "worker", Title: "dependent", Instructions: "depends on work", DependsOn: []string{"one"}}}
	finishSquad(t, j, r, f)
	worker := squadClaim(t, j)
	if err := Fail(j, worker.ID, worker.RuntimeID, "executor failed", time.Now()); err != nil {
		t.Fatal(err)
	}
	MaintainQueues(j, time.Now(), func(model.DiagnosisAgent) string { return "" })
	if j.Issues[2].Status != "failed" || j.Issues[3].Status != "failed" {
		t.Fatal("failed stage or dependents not terminated")
	}
	review := squadClaim(t, j)
	finishSquad(t, j, review, squadResult("blocked"))
	if j.Issues[0].Status != "blocked" {
		t.Fatal("leader did not request human input")
	}
	if err := ResumeSquad(j, "Use corrected input", time.Now()); err != nil {
		t.Fatal(err)
	}
	next := squadClaim(t, j)
	finishSquad(t, j, next, squadResult("complete"))
	if j.Issues[0].Status != "done" {
		t.Fatal("resume did not complete")
	}
}

func TestSquadConfigSnapshotAndValidation(t *testing.T) {
	cfg := squadConfig()
	j, err := NewSquadJob("admin", "title", "description", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Squads[0].MemberIDs[0] = "outsider"
	cfg.Agents[0].Instructions = "modified"
	if j.Squad.MemberIDs[0] != "leader" || j.Config.Agents[0].Instructions == "modified" {
		t.Fatal("live config mutated job snapshot")
	}
	if ValidateConfig(cfg) == nil {
		t.Fatal("leader outside roster accepted")
	}
	cfg = squadConfig()
	cfg.Squads[0].MemberIDs = append(cfg.Squads[0].MemberIDs, "missing")
	if ValidateConfig(cfg) == nil {
		t.Fatal("dangling member accepted")
	}
	cfg = squadConfig()
	cfg.Agents = cfg.Agents[1:]
	if ValidateConfig(cfg) == nil {
		t.Fatal("referenced agent removed")
	}
}

func TestSquadLeaderExecutionFailureCanResume(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	_ = Fail(j, r.ID, r.RuntimeID, "leader executable missing", time.Now())
	MaintainQueues(j, time.Now(), func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "blocked" {
		t.Fatal("failed leader workflow not blocked")
	}
	if err := ResumeSquad(j, "Executable repaired", time.Now()); err != nil {
		t.Fatal(err)
	}
	MaintainQueues(j, time.Now(), func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "in_progress" {
		t.Fatal("old failed leader reblocked resumed workflow")
	}
	if err := Cancel(j); err != nil {
		t.Fatal(err)
	}
	if r, _ := Claim(j, "builtin", time.Now()); r != nil {
		t.Fatal("cancelled workflow runnable")
	}
}

func TestSquadExecuteUsesGeneralProtocol(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	task := MakeTask(j, *r)
	f, err := Execute(context.Background(), task, func(_ context.Context, system, prompt string) (string, error) {
		if !strings.Contains(system, "general-purpose squad workflow") || strings.Contains(system, "You are a component diagnosis expert") {
			t.Fatal("diagnostic prompt used for squad")
		}
		b, _ := json.Marshal(map[string]any{"result": squadResult("complete")})
		return string(b), nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil || f.WorkflowAction != "complete" {
		t.Fatal("general executor protocol failed", err)
	}
}

func TestSquadLeaseAndRoundLimits(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	f := squadResult("complete")
	if Complete(j, r.ID, "wrong-runtime", f, 0, time.Now()) == nil {
		t.Fatal("wrong runtime completed squad task")
	}
	if Complete(j, r.ID, r.RuntimeID, f, 0, r.LeaseUntil.Add(time.Second)) == nil {
		t.Fatal("expired lease completed squad task")
	}
	for n := 1; n < maxSquadRounds; n++ {
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), Kind: "squad_leader", AgentID: "leader", Status: "done"})
	}
	f = squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "more", AgentID: "worker", Title: "more", Instructions: "more"}}
	if Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()) == nil {
		t.Fatal("unbounded leader rounds allowed")
	}
	finishSquad(t, j, r, squadResult("complete"))
	timeout := newSquadFixture(t)
	MaintainQueues(timeout, timeout.CreatedAt.Add(timeout.Config.GetJobTimeout()), func(model.DiagnosisAgent) string { return "" })
	if timeout.Issues[0].Status != "failed" {
		t.Fatal("generic workflow ignored job timeout")
	}
}
