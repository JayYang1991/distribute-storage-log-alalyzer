package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"strings"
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

func TestMemoryRecordValidationMessagesAndDeliveryEdgeCases(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	now := time.Now()
	i := Issue(j, r.IssueID)

	// 1. Specific validation errors for each field/limit
	tooLongID := strings.Repeat("a", 161)
	tooLongContent := strings.Repeat("b", 8001)
	tooManyEv := make([]string, 33)
	tooManySrc := make([]string, 65)
	tooManyRefs := make([]model.DiagnosisMemoryReference, 65)
	cases := []struct {
		name string
		rec  model.DiagnosisMemoryRecord
		want string
	}{
		{"empty id", model.DiagnosisMemoryRecord{Kind: "decision", Content: "ok"}, "id is required"},
		{"oversized id", model.DiagnosisMemoryRecord{ID: tooLongID, Kind: "decision", Content: "ok"}, "id exceeds 160 bytes"},
		{"empty content", model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "   "}, "content is required"},
		{"oversized content", model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: tooLongContent}, "content exceeds 8000 bytes"},
		{"too many evidence_ids", model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "ok", EvidenceIDs: tooManyEv}, "evidence_ids exceeds 32"},
		{"too many source_issue_ids", model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "ok", SourceIssueIDs: tooManySrc}, "source_issue_ids exceeds 64"},
		{"too many memory_references", model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "ok", MemoryReferences: tooManyRefs}, "memory_references exceeds 64"},
	}
	for _, tc := range cases {
		_, err := prepareMemoryRecord(j, r, i, tc.rec, now)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.want, err)
		}
	}

	// 2. checkIncompleteResult catches invalid memory_records before /complete
	task := Task{Kind: "squad", Issue: model.DiagnosisIssue{Kind: "squad_member"}}
	finding := &model.DiagnosisFinding{
		Summary:        "summary",
		Memory:         "memory",
		WorkflowAction: "complete",
		MemoryRecords: []model.DiagnosisMemoryRecord{
			{ID: "D-big", Kind: "decision", Content: tooLongContent},
		},
	}
	if reason := checkIncompleteResult(task, finding); !strings.Contains(reason, "content exceeds 8000 bytes") {
		t.Fatalf("expected checkIncompleteResult to catch oversized content, got %q", reason)
	}

	// 3. prepareDeliveryMemory skips whitespace-only trailing chunk in legacy f.Memory
	legacyFinding := model.DiagnosisFinding{
		Summary:        "summary",
		Memory:         strings.Repeat("x", 8000) + "\n   \t ",
		WorkflowAction: "complete",
	}
	records, err := prepareDeliveryMemory(j, r, legacyFinding, now)
	if err != nil {
		t.Fatalf("expected legacy chunking with trailing whitespace to succeed, got %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 non-whitespace legacy record, got %d", len(records))
	}

	// 4. prepareDeliveryMemory deduplicates overlapping MemoryReferences
	var memRecs []model.DiagnosisMemoryRecord
	var refs []model.DiagnosisMemoryReference
	for k := 0; k < 64; k++ {
		id := fmt.Sprintf("R-%02d", k)
		memRecs = append(memRecs, model.DiagnosisMemoryRecord{
			ID: id, Kind: "decision", Content: "valid", Version: 1, Status: "valid",
			Sources: []model.DiagnosisMemorySource{{IssueID: "src-dep", Epoch: 0}},
		})
		refs = append(refs, model.DiagnosisMemoryReference{IssueID: "src-dep", RecordID: id})
	}
	j.Issues = append(j.Issues, model.DiagnosisIssue{
		ID: "src-dep", Kind: "squad_member", Status: "done", MemoryRecords: memRecs,
	})
	i.Dependencies = append(i.Dependencies, "src-dep")
	dedupFinding := model.DiagnosisFinding{
		Summary:          "summary",
		Memory:           "memory",
		WorkflowAction:   "complete",
		MemoryReferences: refs,
		MemoryRecords: []model.DiagnosisMemoryRecord{
			{ID: "D-dedup", Kind: "decision", Content: "merged", MemoryReferences: refs[:10]},
		},
	}
	if _, err := prepareDeliveryMemory(j, r, dedupFinding, now); err != nil {
		t.Fatalf("expected deduplicated references (total 64) to succeed, got %v", err)
	}
}
