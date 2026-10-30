package diagnosis

import (
	"crypto/sha256"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const reportGroupFanIn = 4
const reportHierarchyThreshold = 6

func contentHash(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func sourceReportHash(i *model.DiagnosisIssue) string {
	if i == nil {
		return "missing"
	}
	return contentHash(struct {
		Status string
		Epoch  int
		Result *model.DiagnosisFinding
	}{i.Status, i.MemoryEpoch, i.Result})
}
func reportHierarchy(j *model.DiagnosisJob) *model.SquadReportHierarchy {
	if j.Kind != "squad" {
		return nil
	}
	entries := []model.SquadReportEntry{}
	for _, i := range j.Issues {
		if i.Kind != "squad_member" {
			continue
		}
		entry := model.SquadReportEntry{ID: i.ID, Status: i.Status, Hash: sourceReportHash(&i)}
		if i.Result != nil {
			entry.Summary = boundedText(i.Result.Summary, 800)
			entry.UnknownCount = len(i.Result.Unknowns)
			entry.Truncated = entry.Summary != i.Result.Summary || i.Result.Report != ""
		}
		if i.Error != "" {
			entry.Summary = boundedText(i.Error, 800)
			entry.Truncated = true
		}
		entries = append(entries, entry)
	}
	if len(entries) <= reportHierarchyThreshold {
		return nil
	}
	h := &model.SquadReportHierarchy{Version: 1}
	for {
		next := []model.SquadReportEntry{}
		for start := 0; start < len(entries); start += reportGroupFanIn {
			end := start + reportGroupFanIn
			if end > len(entries) {
				end = len(entries)
			}
			children := append([]model.SquadReportEntry{}, entries[start:end]...)
			ids := []string{}
			unknowns := 0
			status := "done"
			for _, entry := range children {
				ids = append(ids, entry.ID)
				unknowns += entry.UnknownCount
				if entry.Status != "done" {
					status = "incomplete"
				}
			}
			group := model.SquadReportGroup{ID: "report-group-" + contentHash(ids)[:24], Entries: children}
			group.Hash = contentHash(children)
			h.Groups = append(h.Groups, group)
			next = append(next, model.SquadReportEntry{ID: group.ID, Group: true, Status: status, Hash: group.Hash, UnknownCount: unknowns, Summary: "平台报告索引；需逐层读取成员报告核验，不能作为独立证据", Truncated: true})
		}
		if len(next) <= reportGroupFanIn {
			for _, entry := range next {
				h.Roots = append(h.Roots, entry.ID)
			}
			break
		}
		entries = next
	}
	return h
}
func RefreshSquadReportHierarchy(j *model.DiagnosisJob) bool {
	next := reportHierarchy(j)
	if next == nil {
		if j.ReportHierarchy != nil {
			j.ReportHierarchy = nil
			return true
		}
		return false
	}
	generation := 1
	if old := j.ReportHierarchy; old != nil {
		next.Generation = old.Generation
		if contentHash(next) == contentHash(old) {
			return false
		}
		generation = old.Generation + 1
	}
	next.Generation = generation
	j.ReportHierarchy = next
	return true
}
func ReadSquadReportGroup(j *model.DiagnosisJob, issue *model.DiagnosisIssue, id, hash string) (model.SquadReportGroup, error) {
	h := reportHierarchy(j)
	if h == nil || issue == nil {
		return model.SquadReportGroup{}, fmt.Errorf("report hierarchy unavailable")
	}
	groups := map[string]model.SquadReportGroup{}
	for _, group := range h.Groups {
		groups[group.ID] = group
	}
	group, ok := groups[id]
	if !ok {
		return group, fmt.Errorf("report group not found")
	}
	if hash != "" && hash != group.Hash {
		return group, fmt.Errorf("%w: report group changed; reload current manifest", ErrConflict)
	}
	var permitted func(model.SquadReportGroup) bool
	permitted = func(g model.SquadReportGroup) bool {
		for _, entry := range g.Entries {
			if entry.Group {
				if !permitted(groups[entry.ID]) {
					return false
				}
			} else if issue.Kind != "squad_leader" && entry.ID != issue.ID && !containsString(issue.Dependencies, entry.ID) && !containsString(issue.ArtifactIssueIDs, entry.ID) {
				return false
			}
		}
		return true
	}
	if !permitted(group) {
		return model.SquadReportGroup{}, fmt.Errorf("report group is outside stage scope")
	}
	return group, nil
}
func sourceReportSnapshot(j *model.DiagnosisJob, issue *model.DiagnosisIssue) map[string]string {
	if j.Kind != "squad" {
		return nil
	}
	snapshot := map[string]string{}
	for n := range j.Issues {
		stage := &j.Issues[n]
		if stage.ID == issue.ID || stage.Kind == "root" {
			continue
		}
		if issue.Kind == "squad_leader" && squadTerminal(stage.Status) || containsString(issue.Dependencies, stage.ID) || containsString(issue.ArtifactIssueIDs, stage.ID) {
			snapshot[stage.ID] = sourceReportHash(stage)
		}
	}
	return snapshot
}
func validateSourceReportSnapshot(j *model.DiagnosisJob, run *model.DiagnosisRun, f model.DiagnosisFinding) error {
	if run.SourceReportHashes == nil {
		return nil
	} // Existing in-flight executions predate the fence.
	for id, hash := range run.SourceReportHashes {
		if sourceReportHash(Issue(j, id)) != hash {
			return fmt.Errorf("%w: source report %s changed; retry from refreshed task", ErrConflict, id)
		}
	}
	for _, check := range f.AcceptanceChecks {
		for _, id := range check.EvidenceIssueIDs {
			if id != run.IssueID && check.Status == "passed" {
				if _, ok := run.SourceReportHashes[id]; !ok {
					return fmt.Errorf("%w: acceptance source was not in the claimed task", ErrConflict)
				}
			}
		}
	}
	return nil
}

// Retrying a source invalidates all transitive consumers, including running
// attempts. Their former reports remain history and cannot satisfy acceptance.
func invalidateSquadConsumers(j *model.DiagnosisJob, source string, now time.Time) {
	invalid := map[string]bool{source: true}
	for changed := true; changed; {
		changed = false
		for n := range j.Issues {
			stage := &j.Issues[n]
			if stage.Kind == "root" || invalid[stage.ID] {
				continue
			}
			affected := invalid[stage.ParentID]
			for _, id := range append(append([]string{}, stage.Dependencies...), stage.ArtifactIssueIDs...) {
				affected = affected || invalid[id]
			}
			if !affected {
				continue
			}
			invalid[stage.ID] = true
			changed = true
			for n := range j.Runs {
				run := &j.Runs[n]
				if run.IssueID == stage.ID && run.Status == "running" {
					run.Status = "cancelled"
					run.CompletedAt = now
				}
			}
			stage.Status = "todo"
			stage.Phase = "queued"
			if stage.Kind == "squad_leader" {
				stage.Phase = "waiting_members"
			}
			stage.Error = ""
			stage.Attempts = 0
			stage.QueuedAt = time.Time{}
			stage.Memory = ""
			stage.MemoryRevision++
			pauseRecovery(stage, "source report invalidated", now)
			Event(j, stage.ID, "squad.source_invalidated", "依赖阶段重试，已作废下游执行与验收依据")
		}
	}
	invalidateMemorySources(j, invalid)
	if j.Acceptance != nil {
		for n := range j.Acceptance.Checks {
			check := &j.Acceptance.Checks[n]
			for _, id := range check.EvidenceIssueIDs {
				if invalid[id] {
					check.Status = "unknown"
					check.Reason = "source stage retried; verification must be repeated"
					check.EvidenceHashes = nil
					break
				}
			}
		}
		j.Acceptance.Status = "pending"
	}
}

// ContentHash binds paginated text to an immutable content version.
func ContentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
