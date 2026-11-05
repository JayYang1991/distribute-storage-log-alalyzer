package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
	"time"
)

func TestMemoryJournalSurvivesSummaryOverwriteAndSerialization(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	now := time.Now()
	record := model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "keep rollback reason"}
	if err := AppendMemory(j, r.ID, r.RuntimeID, record, now); err != nil {
		t.Fatal(err)
	}
	if err := AppendMemory(j, r.ID, r.RuntimeID, record, now); err != nil {
		t.Fatal(err)
	}
	i := Issue(j, r.IssueID)
	if len(i.MemoryRecords) != 1 {
		t.Fatal("retry duplicated record")
	}
	record.Content = "silently replace"
	if AppendMemory(j, r.ID, r.RuntimeID, record, now) == nil {
		t.Fatal("overwrite accepted")
	}
	if err := Checkpoint(j, r.ID, r.RuntimeID, "new summary omitting decision", "reasoning", "", i.MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(j)
	var restored model.DiagnosisJob
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if Issue(&restored, r.IssueID).MemoryRecords[0].Content != "keep rollback reason" {
		t.Fatal("memory lost")
	}
	if AppendMemory(j, r.ID, r.RuntimeID, model.DiagnosisMemoryRecord{ID: "F1", Kind: "fact", Content: "unverified"}, now) == nil {
		t.Fatal("unsupported fact accepted")
	}
	record.ID = "D2"
	record.Supersedes = "missing"
	if AppendMemory(j, r.ID, r.RuntimeID, record, now) == nil {
		t.Fatal("dangling replacement accepted")
	}
}

func TestSquadCrossMemberEvidenceMemoryAllowed(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	now := time.Now()

	// Register an evidence item belonging to another component/file
	ev := model.DiagnosisEvidence{
		ID:        "ev-cross-comp",
		IssueID:   "other-issue",
		File:      "network/switch.log",
		LineStart: 10,
		LineEnd:   12,
		Content:   "switch port dropped",
		SHA256:    "dummy-hash",
		CreatedAt: now,
		Verified:  true,
	}
	j.Evidence = append(j.Evidence, ev)

	// Append memory referencing this evidence
	record := model.DiagnosisMemoryRecord{
		ID:          "F-cross",
		Kind:        "fact",
		Content:     "Network switch packet loss caused heartbeat loss",
		EvidenceIDs: []string{"ev-cross-comp"},
	}
	if err := AppendMemory(j, r.ID, r.RuntimeID, record, now); err != nil {
		t.Fatalf("cross-member squad evidence citation must be allowed in squad job, got: %v", err)
	}

	i := Issue(j, r.IssueID)
	if len(i.MemoryRecords) != 1 || i.MemoryRecords[0].ID != "F-cross" {
		t.Fatalf("memory record not appended properly")
	}
}
