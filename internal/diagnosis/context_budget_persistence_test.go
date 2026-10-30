package diagnosis

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRecoveryBudgetSurvivesMemoryReplacementAndReload(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		i := Issue(j, r.IssueID)
		if err := Checkpoint(j, r.ID, "builtin", "model memory overwritten", "context_recovery", "", i.MemoryRevision, now); err != nil {
			t.Fatal(err)
		}
		if err := Checkpoint(j, r.ID, "builtin", "", "context_resuming", "", i.MemoryRevision, now); err != nil {
			t.Fatal(err)
		}
		if err := Checkpoint(j, r.ID, "builtin", "", "context_recovery_failed", "", i.MemoryRevision, now); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(j)
	if err := json.Unmarshal(raw, j); err != nil {
		t.Fatal(err)
	}
	i := Issue(j, r.IssueID)
	if i.ContextRecoveries != 2 {
		t.Fatal(i.ContextRecoveries)
	}
	if err := Checkpoint(j, r.ID, "builtin", "fresh model memory", "context_recovery", "", i.MemoryRevision, now); err == nil {
		t.Fatal("recovery budget reset")
	}
	if err := Checkpoint(j, r.ID, "builtin", "ordinary checkpoint", "running", "", i.MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	if i.ContextRecoveries != 2 {
		t.Fatal("ordinary checkpoint changed budget")
	}
}
