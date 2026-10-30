package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"errors"
	"reflect"
	"time"
)

// AppendMemory validates the whole update before changing durable state.
func AppendMemory(j *model.DiagnosisJob, runID, runtime string, record model.DiagnosisMemoryRecord, now time.Time) error {
	run, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	i := Issue(j, run.IssueID)
	switch record.Kind {
	case "fact", "hypothesis", "excluded", "decision", "todo", "unknown", "legacy":
	default:
		return errors.New("invalid memory kind")
	}
	if record.ID == "" || len(record.ID) > 160 || record.Content == "" || len(record.Content) > 8000 || len(record.EvidenceIDs) > 32 {
		return errors.New("invalid memory record size")
	}
	if record.Kind == "fact" && len(record.EvidenceIDs) == 0 {
		return errors.New("fact requires registered evidence")
	}
	for _, id := range record.EvidenceIDs {
		found := false
		for _, ev := range j.Evidence {
			if ev.ID == id && IsFileAllowedForIssue(j, i, ev.File) {
				found = true
				break
			}
		}
		if !found {
			return errors.New("memory evidence unavailable or unauthorized")
		}
	}
	replaced := record.Supersedes == ""
	for _, old := range i.MemoryRecords {
		if old.ID == record.ID {
			if old.Kind == record.Kind && old.Content == record.Content && old.Supersedes == record.Supersedes && reflect.DeepEqual(old.EvidenceIDs, record.EvidenceIDs) {
				return nil
			}
			return errors.New("memory ID already has different content")
		}
		if old.ID == record.Supersedes {
			replaced = true
		}
	}
	if !replaced {
		return errors.New("superseded memory not found")
	}
	if len(i.MemoryRecords) >= 4096 {
		return errors.New("memory record storage budget exhausted")
	}
	record.Revision = len(i.MemoryRecords) + 1
	record.RunID = runID
	record.CreatedAt = now.UTC()
	record.EvidenceIDs = append([]string(nil), record.EvidenceIDs...)
	i.MemoryRecords = append(i.MemoryRecords, record)
	j.Revision++
	return nil
}
