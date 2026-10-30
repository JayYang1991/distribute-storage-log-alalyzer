package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func seedVersionedMemory(t *testing.T, j *model.DiagnosisJob, id, recordID string, sources ...string) {
	t.Helper()
	i := Issue(j, id)
	records, err := prepareMemoryRecord(j, &model.DiagnosisRun{ID: "seed-" + id}, i, model.DiagnosisMemoryRecord{ID: recordID, Kind: "decision", Content: "derived decision", SourceIssueIDs: sources}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	i.MemoryRecords = records
}

func TestRetryInvalidatesSourceAndTransitiveMemoryWithoutErasingHistory(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues,
		model.DiagnosisIssue{ID: "source", Kind: "squad_member", AgentID: "worker", Status: "failed", Result: &model.DiagnosisFinding{Report: "old result"}},
		model.DiagnosisIssue{ID: "consumer", Kind: "squad_member", AgentID: "worker", Status: "done", Dependencies: []string{"source"}},
		model.DiagnosisIssue{ID: "descendant", Kind: "squad_member", AgentID: "worker", Status: "done", ArtifactIssueIDs: []string{"consumer"}},
		model.DiagnosisIssue{ID: "unrelated", Kind: "squad_member", AgentID: "worker", Status: "done"},
		model.DiagnosisIssue{ID: "reader", Kind: "squad_leader", AgentID: "leader", Status: "done"})
	for _, id := range []string{"source", "consumer", "descendant", "unrelated"} {
		seedVersionedMemory(t, j, id, "D1")
	}
	seedVersionedMemory(t, j, "reader", "D1", "source")
	Issue(j, "source").Memory = "old checkpoint conclusions"
	before, _ := json.Marshal(Issue(j, "source").MemoryRecords[0].Sources)
	if err := RetrySquadStage(j, "source", time.Now()); err != nil {
		t.Fatal(err)
	}
	if Issue(j, "source").Memory != "" {
		t.Fatal("stale checkpoint bootstraps retry")
	}
	for _, id := range []string{"source", "consumer", "descendant", "reader"} {
		i := Issue(j, id)
		v := MemoryRecordView(j, i.MemoryRecords[0])
		if v.Status != "stale" || v.InvalidReason == "" {
			t.Fatal("old memory still usable", id, v)
		}
		if v.Content != "derived decision" {
			t.Fatal("historical content erased")
		}
	}
	if MemoryRecordView(j, Issue(j, "unrelated").MemoryRecords[0]).Status != "valid" {
		t.Fatal("unrelated memory invalidated")
	}
	after, _ := json.Marshal(Issue(j, "source").MemoryRecords[0].Sources)
	if string(before) != string(after) {
		t.Fatal("source history rewritten")
	}
	raw, _ := json.Marshal(j)
	var restored model.DiagnosisJob
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if Issue(&restored, "source").MemoryEpoch != 1 || MemoryRecordView(&restored, Issue(&restored, "consumer").MemoryRecords[0]).Status != "stale" {
		t.Fatal("invalidity lost on restart")
	}
	i := Issue(j, "consumer")
	run := &model.DiagnosisRun{ID: "retry"}
	old := i.MemoryRecords[0]
	old.Status = "valid"
	old.Sources = nil
	if _, err := prepareMemoryRecord(j, run, i, old, time.Now()); err == nil {
		t.Fatal("stale ID silently revalidated")
	}
	replacement := model.DiagnosisMemoryRecord{ID: "D2", Kind: "decision", Content: "rechecked decision", Supersedes: "D1"}
	records, err := prepareMemoryRecord(j, run, i, replacement, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if records[0].Status != "superseded" || MemoryRecordView(j, records[1]).Status != "valid" {
		t.Fatal("replacement failed")
	}
}

func TestMemoryDetectsReportChangesAndRejectsUnauthorizedSources(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "source", Kind: "squad_member", Status: "done", Result: &model.DiagnosisFinding{Report: "original"}}, model.DiagnosisIssue{ID: "member", Kind: "squad_member", Dependencies: []string{"source"}}, model.DiagnosisIssue{ID: "outside", Kind: "squad_member"})
	seedVersionedMemory(t, j, "member", "D1")
	Issue(j, "source").Result.Report = "changed without retry"
	if MemoryRecordView(j, Issue(j, "member").MemoryRecords[0]).Status != "stale" {
		t.Fatal("source report change unnoticed")
	}
	record := model.DiagnosisMemoryRecord{ID: "D2", Kind: "decision", Content: "leak", SourceIssueIDs: []string{"outside"}}
	if _, err := prepareMemoryRecord(j, &model.DiagnosisRun{}, Issue(j, "member"), record, time.Now()); err == nil {
		t.Fatal("unauthorized source accepted")
	}
	legacy := model.DiagnosisMemoryRecord{ID: "old", Kind: "fact", Content: "historical assertion", Status: "valid"}
	if MemoryRecordView(j, legacy).Status != "unverified" {
		t.Fatal("legacy fact automatically trusted")
	}
}

func TestDeliveryMemoryValidationIsAtomicAndIdempotent(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	f := squadResult("complete")
	good := model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "decision", Status: "forged", Version: 999, Sources: []model.DiagnosisMemorySource{{IssueID: "fake", Epoch: 99}}}
	f.MemoryRecords = []model.DiagnosisMemoryRecord{good, {ID: "F1", Kind: "fact", Content: "no evidence"}}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err == nil {
		t.Fatal("invalid structured delivery accepted")
	}
	i := Issue(j, r.IssueID)
	if len(i.MemoryRecords) != 0 || i.Result != nil || i.Status != "in_progress" {
		t.Fatal("failed batch partially committed")
	}
	f.MemoryRecords = f.MemoryRecords[:1]
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	record := i.MemoryRecords[0]
	if record.Version != 1 || record.Status != "valid" || record.RunID != r.ID || len(record.Sources) != 1 || record.Sources[0].IssueID != i.ID {
		t.Fatal("client-controlled provenance", record)
	}
	if i.Result.MemoryRecords[0].Status != "valid" {
		t.Fatal("forged metadata remained in delivered report")
	}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(i.MemoryRecords) != 1 {
		t.Fatal("delivery replay duplicated memory")
	}
}

func TestDeliveryRejectsStaleMemoryReference(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "source", Kind: "squad_member", Status: "done"})
	seedVersionedMemory(t, j, "source", "D1")
	Issue(j, "source").MemoryEpoch++
	r := squadClaim(t, j)
	f := squadResult("complete")
	f.MemoryReferences = []model.DiagnosisMemoryReference{{IssueID: "source", RecordID: "D1"}}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err == nil {
		t.Fatal("stale memory accepted for delivery")
	}
}

func TestLegacyDeliveryArchivesTextWithoutPromotingFacts(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	f := squadResult("complete")
	f.Memory = strings.Repeat("中文记忆", 3000)
	finishSquad(t, j, r, f)
	var all strings.Builder
	for _, record := range Issue(j, r.IssueID).MemoryRecords {
		if !utf8.ValidString(record.Content) || len(record.Content) > 8000 || MemoryRecordView(j, record).Status != "unverified" {
			t.Fatal("invalid legacy conversion", record)
		}
		all.WriteString(record.Content)
	}
	if all.String() != f.Memory {
		t.Fatal("legacy text lost")
	}
}

func TestMemorySourceFenceIncludesEpochEvenWhenReportTextMatches(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "source", Kind: "squad_member", Status: "done", Result: &model.DiagnosisFinding{Report: "identical result"}})
	r := squadClaim(t, j)
	Issue(j, "source").MemoryEpoch++
	if err := validateSourceReportSnapshot(j, r, squadResult("complete")); err == nil {
		t.Fatal("same-text source retry bypassed version fence")
	}
}

func TestSquadSummaryViewLabelsRetriedAndLegacyMemory(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "source", Kind: "squad_member", AgentID: "worker", Status: "failed", MemoryEpoch: 1, MemoryRevision: 2})
	j.SquadMemory = []model.SquadMemoryEntry{{IssueID: "source", Revision: 1, Content: "old summary", Version: 1, SourceEpoch: 0}, {IssueID: j.Issues[1].ID, Content: "legacy summary"}}
	r := squadClaim(t, j)
	task := MakeTask(j, *r)
	found := map[string]string{}
	for _, entry := range task.Squad.Memory {
		found[entry.Content] = entry.Status
	}
	if found["old summary"] != "stale" || found["legacy summary"] != "unverified" {
		t.Fatal("summary validity omitted", found)
	}
}

func TestMemoryReplacementInvalidatesDerivedRecords(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	i := Issue(j, r.IssueID)
	if err := AppendMemory(j, r.ID, r.RuntimeID, model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "first"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	derived := model.DiagnosisMemoryRecord{ID: "D2", Kind: "decision", Content: "derived", MemoryReferences: []model.DiagnosisMemoryReference{{IssueID: i.ID, RecordID: "D1", SourceHash: "forged"}}}
	if err := AppendMemory(j, r.ID, r.RuntimeID, derived, time.Now()); err != nil {
		t.Fatal(err)
	}
	if MemoryRecordView(j, i.MemoryRecords[1]).Status != "valid" || i.MemoryRecords[1].MemoryReferences[0].SourceHash == "forged" {
		t.Fatal("reference not stamped")
	}
	if err := AppendMemory(j, r.ID, r.RuntimeID, model.DiagnosisMemoryRecord{ID: "D3", Kind: "decision", Content: "rechecked", Supersedes: "D1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if MemoryRecordView(j, i.MemoryRecords[1]).Status != "stale" {
		t.Fatal("derived memory survived replacement")
	}
	f := squadResult("complete")
	f.MemoryReferences = []model.DiagnosisMemoryReference{{IssueID: i.ID, RecordID: "D2"}}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err == nil {
		t.Fatal("invalid derived memory accepted at delivery")
	}
}

func TestFactEvidenceVersionCannotBeForged(t *testing.T) {
	j := newSquadFixture(t)
	j.Kind = "diagnostic"
	i := &j.Issues[1]
	i.Component = "comp"
	j.Config.Bindings = []model.DiagnosisBinding{{Component: "comp", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"**/*.log"}}}}
	j.Evidence = []model.DiagnosisEvidence{{ID: "E1", IssueID: i.ID, File: "node/test.log", Content: "physical evidence"}}
	record := model.DiagnosisMemoryRecord{ID: "F1", Kind: "fact", Content: "observation", EvidenceIDs: []string{"E1"}, EvidenceHashes: map[string]string{"E1": "forged"}}
	records, err := prepareMemoryRecord(j, &model.DiagnosisRun{ID: "test"}, i, record, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	i.MemoryRecords = records
	if records[0].EvidenceHashes["E1"] == "forged" || MemoryRecordView(j, records[0]).Status != "valid" {
		t.Fatal("evidence provenance not stamped")
	}
	j.Evidence[0].Content = "changed evidence"
	if MemoryRecordView(j, records[0]).Status != "stale" {
		t.Fatal("evidence changed unnoticed")
	}
}

func TestDeliveryCannotReplaceItsOwnDeclaredEvidence(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	i := Issue(j, r.IssueID)
	if err := AppendMemory(j, r.ID, r.RuntimeID, model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "first"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f := squadResult("complete")
	f.MemoryReferences = []model.DiagnosisMemoryReference{{IssueID: i.ID, RecordID: "D1"}}
	f.MemoryRecords = []model.DiagnosisMemoryRecord{{ID: "D2", Kind: "decision", Content: "replace", Supersedes: "D1"}}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err == nil {
		t.Fatal("self-invalidating delivery accepted")
	}
	if len(i.MemoryRecords) != 1 || i.MemoryRecords[0].Status != "valid" {
		t.Fatal("failed delivery changed journal")
	}
}

func TestDeliveryStampsMemoryReferenceVersions(t *testing.T) {
	j := newSquadFixture(t)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "source", Kind: "squad_member", AgentID: "worker", Status: "done"})
	seedVersionedMemory(t, j, "source", "D1")
	r := squadClaim(t, j)
	f := squadResult("complete")
	f.MemoryRecords = []model.DiagnosisMemoryRecord{{ID: "D2", Kind: "decision", Content: "derived decision"}}
	f.MemoryReferences = []model.DiagnosisMemoryReference{{IssueID: "source", RecordID: "D1", SourceHash: "forged"}}
	finishSquad(t, j, r, f)
	i := Issue(j, r.IssueID)
	want := contentHash(MemoryRecordView(j, Issue(j, "source").MemoryRecords[0]))
	if i.Result.MemoryReferences[0].SourceHash != want || i.MemoryRecords[0].MemoryReferences[0].SourceHash != want {
		t.Fatal("untrusted reference hash persisted")
	}
	if err := Complete(j, r.ID, r.RuntimeID, f, 0, time.Now()); err != nil {
		t.Fatal("canonicalization broke delivery replay", err)
	}
}
