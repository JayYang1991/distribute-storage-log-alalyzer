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
