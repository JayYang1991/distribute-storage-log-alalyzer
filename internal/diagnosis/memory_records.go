package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

func memoryStageAllowed(i *model.DiagnosisIssue, source *model.DiagnosisIssue) bool {
	return source != nil && source.Kind != "root" && (source.ID == i.ID || i.Kind == "squad_leader" || containsString(i.Dependencies, source.ID) || containsString(i.ArtifactIssueIDs, source.ID))
}

// MemoryRecordView never upgrades unversioned history to verified/current data.
// "valid" describes provenance freshness, not the semantic truth of an assertion.
func MemoryRecordView(j *model.DiagnosisJob, record model.DiagnosisMemoryRecord) model.DiagnosisMemoryRecord {
	remaining := 4096
	return memoryRecordView(j, record, 0, &remaining)
}
func memoryRecordView(j *model.DiagnosisJob, record model.DiagnosisMemoryRecord, depth int, remaining *int) model.DiagnosisMemoryRecord {
	*remaining = *remaining - 1
	if depth > 64 || *remaining < 0 {
		record.Status = "stale"
		record.InvalidReason = "memory reference depth exceeded"
		return record
	}
	if record.Status == "stale" || record.Status == "superseded" {
		return record
	}
	if record.Version != 1 || len(record.Sources) == 0 {
		record.Status = "unverified"
		record.InvalidReason = "legacy record has no source version"
		return record
	}
	for _, source := range record.Sources {
		i := Issue(j, source.IssueID)
		if i == nil || i.MemoryEpoch != source.Epoch || (source.ReportHash != "" && sourceReportHash(i) != source.ReportHash) {
			record.Status = "stale"
			record.InvalidReason = "source stage version changed"
			return record
		}
	}
	for id, hash := range record.EvidenceHashes {
		found := false
		for _, ev := range j.Evidence {
			if ev.ID == id {
				found = contentHash(ev) == hash
				break
			}
		}
		if !found {
			record.Status = "stale"
			record.InvalidReason = "source evidence changed or disappeared"
			return record
		}
	}
	for _, ref := range record.MemoryReferences {
		source := Issue(j, ref.IssueID)
		found := false
		if source != nil {
			for _, parent := range source.MemoryRecords {
				if parent.ID == ref.RecordID {
					view := memoryRecordView(j, parent, depth+1, remaining)
					found = view.Status == "valid" && ref.SourceHash != "" && contentHash(view) == ref.SourceHash
					break
				}
			}
		}
		if !found {
			record.Status = "stale"
			record.InvalidReason = "referenced memory changed or is no longer valid"
			return record
		}
	}
	record.Status = "valid"
	record.InvalidReason = ""
	if record.Kind == "legacy" {
		record.Status = "unverified"
		record.InvalidReason = "free-text memory requires verification"
	}
	return record
}

// ValidateDeliveryMemoryInput validates the structural and size constraints of
// memory_records and memory_references on a finding before delivery.
func ValidateDeliveryMemoryInput(f *model.DiagnosisFinding) error {
	if f == nil {
		return nil
	}
	if len(f.MemoryRecords) > 32 || len(f.MemoryReferences) > 64 {
		return errors.New("too many delivery memory records or references")
	}
	for _, record := range f.MemoryRecords {
		if err := validateMemoryRecordFields(record); err != nil {
			return err
		}
	}
	return nil
}

func validateMemoryRecordFields(record model.DiagnosisMemoryRecord) error {
	switch record.Kind {
	case "fact", "hypothesis", "excluded", "decision", "todo", "unknown", "legacy":
	default:
		return errors.New("invalid memory kind")
	}
	if strings.TrimSpace(record.ID) == "" {
		return errors.New("invalid memory record: id is required")
	}
	if len(record.ID) > 160 {
		return fmt.Errorf("invalid memory record %q: id exceeds 160 bytes (got %d)", record.ID, len(record.ID))
	}
	if strings.TrimSpace(record.Content) == "" {
		return fmt.Errorf("invalid memory record %q: content is required", record.ID)
	}
	if len(record.Content) > 8000 {
		return fmt.Errorf("invalid memory record %q: content exceeds 8000 bytes (got %d)", record.ID, len(record.Content))
	}
	if len(record.EvidenceIDs) > 32 {
		return fmt.Errorf("invalid memory record %q: evidence_ids exceeds 32 (got %d)", record.ID, len(record.EvidenceIDs))
	}
	if len(record.SourceIssueIDs) > 64 {
		return fmt.Errorf("invalid memory record %q: source_issue_ids exceeds 64 (got %d)", record.ID, len(record.SourceIssueIDs))
	}
	if len(record.MemoryReferences) > 64 {
		return fmt.Errorf("invalid memory record %q: memory_references exceeds 64 (got %d)", record.ID, len(record.MemoryReferences))
	}
	if record.Kind == "fact" && len(record.EvidenceIDs) == 0 {
		return errors.New("fact requires registered evidence")
	}
	return nil
}

func prepareMemoryRecord(j *model.DiagnosisJob, run *model.DiagnosisRun, i *model.DiagnosisIssue, record model.DiagnosisMemoryRecord, now time.Time) ([]model.DiagnosisMemoryRecord, error) {
	if err := validateMemoryRecordFields(record); err != nil {
		return nil, err
	}
	// Manager stamps all provenance and validity metadata; callers cannot bless stale memory.
	record.Version = 1
	record.Status = "valid"
	record.InvalidReason = ""
	record.Sources = nil
	record.EvidenceHashes = map[string]string{}
	if record.Kind == "legacy" {
		record.Status = "unverified"
	}
	sourceIDs := append([]string{i.ID}, i.Dependencies...)
	sourceIDs = append(sourceIDs, i.ArtifactIssueIDs...)
	sourceIDs = append(sourceIDs, record.SourceIssueIDs...)
	for _, id := range record.EvidenceIDs {
		found := false
		for _, ev := range j.Evidence {
			if ev.ID == id {
				// In standard runs, verify the file is authorized for this issue.
				// In squad runs, verified evidence registered in the squad job is authoritative
				// cross-component factual evidence and can be cited by any squad member or leader.
				allowed := IsFileAllowedForIssue(j, i, ev.File)
				if !allowed && j.Kind == "squad" {
					allowed = true
				}
				if allowed {
					found = true
					record.EvidenceHashes[id] = contentHash(ev)
					if ev.IssueID != "" && memoryStageAllowed(i, Issue(j, ev.IssueID)) {
						sourceIDs = append(sourceIDs, ev.IssueID)
					}
					break
				}
			}
		}
		if !found {
			return nil, errors.New("memory evidence unavailable or unauthorized")
		}
	}
	references := make([]model.DiagnosisMemoryReference, 0, len(record.MemoryReferences))
	for _, ref := range record.MemoryReferences {
		source := Issue(j, ref.IssueID)
		if !memoryStageAllowed(i, source) {
			return nil, errors.New("memory reference source unavailable or unauthorized")
		}
		found := false
		for _, parent := range source.MemoryRecords {
			if parent.ID == ref.RecordID {
				view := MemoryRecordView(j, parent)
				if view.Status != "valid" {
					return nil, errors.New("referenced memory is not valid")
				}
				ref.SourceHash = contentHash(view)
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("referenced memory not found")
		}
		references = append(references, ref)
		sourceIDs = append(sourceIDs, ref.IssueID)
	}
	record.MemoryReferences = references
	seen := map[string]bool{}
	for _, id := range sourceIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		source := Issue(j, id)
		if source == nil {
			continue
		}
		if !memoryStageAllowed(i, source) {
			return nil, errors.New("memory source stage unavailable or unauthorized")
		}
		version := model.DiagnosisMemorySource{IssueID: id, Epoch: source.MemoryEpoch}
		if id != i.ID {
			version.ReportHash = sourceReportHash(source)
		}
		record.Sources = append(record.Sources, version)
	}
	if len(record.Sources) > 128 {
		return nil, errors.New("too many memory source stages")
	}
	records := append([]model.DiagnosisMemoryRecord{}, i.MemoryRecords...)
	replaced := record.Supersedes == ""
	for n, old := range records {
		if old.ID == record.ID {
			if old.Kind != record.Kind || old.Content != record.Content || old.Supersedes != record.Supersedes || !slices.Equal(old.EvidenceIDs, record.EvidenceIDs) || !slices.Equal(old.SourceIssueIDs, record.SourceIssueIDs) || !slices.Equal(old.MemoryReferences, record.MemoryReferences) {
				return nil, errors.New("memory ID already has different content")
			}
			if view := MemoryRecordView(j, old); view.Status != "valid" && !(view.Status == "unverified" && old.Version == 1 && old.Kind == "legacy") {
				return nil, errors.New("memory no longer current; append a new ID with supersedes after revalidation")
			}
			return records, nil
		}
		if old.ID == record.Supersedes {
			replaced = true
			records[n].Status = "superseded"
			records[n].InvalidReason = "replaced by " + record.ID
		}
	}
	if !replaced {
		return nil, errors.New("superseded memory not found")
	}
	if len(records) >= 4096 {
		return nil, errors.New("memory record storage budget exhausted")
	}
	record.Revision = len(records) + 1
	record.RunID = run.ID
	record.CreatedAt = now.UTC()
	record.EvidenceIDs = append([]string(nil), record.EvidenceIDs...)
	record.SourceIssueIDs = append([]string(nil), record.SourceIssueIDs...)
	records = append(records, record)
	clone := *j
	clone.Issues = append([]model.DiagnosisIssue{}, j.Issues...)
	candidate := *i
	candidate.MemoryRecords = records
	*Issue(&clone, i.ID) = candidate
	if record.Status == "valid" && MemoryRecordView(&clone, record).Status != "valid" {
		return nil, errors.New("memory update invalidates its own dependencies")
	}
	return records, nil
}

// AppendMemory validates the whole update before changing durable state.
func AppendMemory(j *model.DiagnosisJob, runID, runtime string, record model.DiagnosisMemoryRecord, now time.Time) error {
	run, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	if err := validateSourceReportSnapshot(j, run, model.DiagnosisFinding{}); err != nil {
		return err
	}
	i := Issue(j, run.IssueID)
	records, err := prepareMemoryRecord(j, run, i, record, now)
	if err != nil {
		return err
	}
	i.MemoryRecords = records
	j.Revision++
	return nil
}

// prepareDeliveryMemory is side-effect free: failed batches cannot partially append records.
func prepareDeliveryMemory(j *model.DiagnosisJob, run *model.DiagnosisRun, f model.DiagnosisFinding, now time.Time) ([]model.DiagnosisMemoryRecord, error) {
	if len(f.MemoryRecords) > 32 || len(f.MemoryReferences) > 64 {
		return nil, errors.New("too many delivery memory records or references")
	}
	i := *Issue(j, run.IssueID)
	for _, ref := range f.MemoryReferences {
		source := Issue(j, ref.IssueID)
		if !memoryStageAllowed(&i, source) {
			return nil, errors.New("delivery memory source unavailable or unauthorized")
		}
		found := false
		for _, record := range source.MemoryRecords {
			if record.ID == ref.RecordID {
				found = MemoryRecordView(j, record).Status == "valid"
				break
			}
		}
		if !found {
			return nil, errors.New("delivery references missing, stale, superseded or unverified memory")
		}
	}
	updates := f.MemoryRecords
	if len(updates) == 0 {
		// Old clients remain compatible; free text is archived but never promoted to facts.
		remaining := f.Memory
		for part := 0; remaining != ""; part++ {
			text := boundedText(remaining, 8000)
			if len(text) == 0 {
				break
			}
			remaining = remaining[len(text):]
			if strings.TrimSpace(text) == "" {
				continue
			}
			updates = append(updates, model.DiagnosisMemoryRecord{ID: fmt.Sprintf("legacy-%s-%d", run.ID, part), Kind: "legacy", Content: text})
		}
	}
	for _, record := range updates {
		// Remember every declared delivery dependency, even when it is not a DAG edge,
		// deduplicating references already present on the record.
		seenRefs := make(map[string]bool, len(record.MemoryReferences)+len(f.MemoryReferences))
		mergedRefs := make([]model.DiagnosisMemoryReference, 0, len(record.MemoryReferences)+len(f.MemoryReferences))
		for _, ref := range record.MemoryReferences {
			key := ref.IssueID + "\x00" + ref.RecordID
			if !seenRefs[key] {
				seenRefs[key] = true
				mergedRefs = append(mergedRefs, ref)
			}
		}
		for _, ref := range f.MemoryReferences {
			key := ref.IssueID + "\x00" + ref.RecordID
			if !seenRefs[key] {
				seenRefs[key] = true
				mergedRefs = append(mergedRefs, ref)
			}
		}
		record.MemoryReferences = mergedRefs
		record.SourceIssueIDs = append([]string{}, record.SourceIssueIDs...)
		for _, ref := range f.MemoryReferences {
			if !containsString(record.SourceIssueIDs, ref.IssueID) {
				record.SourceIssueIDs = append(record.SourceIssueIDs, ref.IssueID)
			}
		}
		records, err := prepareMemoryRecord(j, run, &i, record, now)
		if err != nil {
			return nil, err
		}
		i.MemoryRecords = records
	}
	// Validate the proposed final journal, including replacements within this delivery.
	clone := *j
	clone.Issues = append([]model.DiagnosisIssue{}, j.Issues...)
	*Issue(&clone, i.ID) = i
	updated := map[string]bool{}
	for _, record := range updates {
		updated[record.ID] = true
	}
	for _, ref := range f.MemoryReferences {
		source := Issue(&clone, ref.IssueID)
		found := false
		for _, record := range source.MemoryRecords {
			if record.ID == ref.RecordID {
				found = MemoryRecordView(&clone, record).Status == "valid"
				break
			}
		}
		if !found {
			return nil, errors.New("delivery invalidates its declared memory references")
		}
	}
	for _, record := range i.MemoryRecords {
		if updated[record.ID] && record.Status == "valid" && MemoryRecordView(&clone, record).Status != "valid" {
			return nil, errors.New("delivery invalidates its own memory dependencies")
		}
	}
	return i.MemoryRecords, nil
}

func invalidateMemorySources(j *model.DiagnosisJob, invalid map[string]bool) {
	for n := range j.Issues {
		i := &j.Issues[n]
		if invalid[i.ID] {
			// Tool receipts remain authoritative; stale free-text conclusions must
			// not bootstrap a retry as if they were current working memory.
			if i.Memory != "" {
				i.Memory = ""
				i.MemoryRevision++
			}
			i.MemoryEpoch++
		}
	}
	for n := range j.Issues {
		i := &j.Issues[n]
		for k, record := range i.MemoryRecords {
			if invalid[i.ID] {
				record.Status = "stale"
				record.InvalidReason = "stage or prerequisite retried"
			} else {
				record = MemoryRecordView(j, record)
			}
			i.MemoryRecords[k] = record
		}
	}
}
