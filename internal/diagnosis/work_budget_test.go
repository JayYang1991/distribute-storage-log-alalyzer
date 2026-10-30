package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"testing"
	"time"
)

func TestWorkContinuationPreservesTaskLedgerAndMemory(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	i := Issue(j, r.IssueID)
	i.Memory = "evidence anchor"
	j.InferenceBudget = &model.InferenceBudgetState{Calls: 20, InputTokens: 100, OutputTokens: 50}
	if err := Fail(j, r.ID, r.RuntimeID, ErrWorkSlice.Error(), now); err != nil {
		t.Fatal(err)
	}
	if i.Status != "todo" || i.Phase != "continuation_queued" || i.Memory != "evidence anchor" || j.InferenceBudget.Calls != 20 || j.WorkContinuations != 1 {
		t.Fatal("continuation lost state", i)
	}
	if resumeWorkSlice(j, i, ErrWorkSlice.Error(), now.Add(j.Config.GetAgentTimeout())) {
		t.Fatal("execution horizon reset")
	}
	j.WorkContinuations = 8
	if resumeWorkSlice(j, i, ErrWorkSlice.Error(), now) {
		t.Fatal("task continuation cap bypassed")
	}
	j.WorkContinuations = 0
	i.UnverifiedOperations = 1
	if resumeWorkSlice(j, i, ErrWorkSlice.Error(), now) {
		t.Fatal("uncertain operation replay allowed")
	}
	i.UnverifiedOperations = 0
	j.InferenceBudget.Calls = 512
	if resumeWorkSlice(j, i, ErrWorkSlice.Error(), now) {
		t.Fatal("inference cap bypassed")
	}
}
func TestSquadNavigationCapacityIsBounded(t *testing.T) {
	if ToolSliceLimit(Task{}) != 20 {
		t.Fatal("legacy bound changed")
	}
	task := Task{Squad: &SquadContext{Tasks: make([]SquadTaskView, 30)}}
	if ToolSliceLimit(task) != 80 {
		t.Fatal("navigation not budgeted")
	}
	task.Squad.Tasks = make([]SquadTaskView, 1000)
	if ToolSliceLimit(task) != 120 {
		t.Fatal("unbounded slice")
	}
}
