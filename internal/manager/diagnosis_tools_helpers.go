package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) diagnosisToolReadResult(jobID, issueID string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	result, e := s.store.ReadContextResult(jobID, issueID, req.ID)
	if e != nil {
		return nil, e
	}
	offset, limit := req.Offset, req.Limit
	if offset < 0 || offset > len(result.Content) || (offset < len(result.Content) && !utf8.RuneStart(result.Content[offset])) {
		return nil, errors.New("invalid result offset")
	}
	if limit <= 0 || limit > 16000 {
		limit = 16000
	}
	if limit < 4 {
		return nil, errors.New("result page limit must be at least 4 bytes")
	}
	end := offset + limit
	if end > len(result.Content) {
		end = len(result.Content)
	}
	for end < len(result.Content) && end > offset && !utf8.RuneStart(result.Content[end]) {
		end--
	}
	return json.Marshal(map[string]any{
		"result_ref":  req.ID,
		"content":     string(result.Content[offset:end]),
		"next_offset": end,
		"has_more":    end < len(result.Content),
		"total_bytes": len(result.Content),
	})
}

func isCollabOrBlackboardTool(name string) bool {
	switch name {
	case "list_collaborators", "list_specialists", "read_collaboration", "request_verification",
		"read_blackboard", "post_blackboard_event", "post_blackboard_hypothesis", "spawn_specialist_inquiry":
		return true
	default:
		return false
	}
}

func (s *Server) diagnosisToolCollabAndBlackboard(jobID, runID, runtime string, issue *model.DiagnosisIssue, req diagnosis.ToolRequest) (json.RawMessage, error) {
	var result any
	err := s.updateDiagnosisWithProblems(jobID, func(job *model.DiagnosisJob) error {
		run, e := diagnosis.ActiveRun(job, runID, runtime, time.Now())
		if e != nil {
			return e
		}
		switch req.Name {
		case "list_collaborators":
			result = diagnosis.Collaborators(job)
		case "list_specialists":
			runtimes, _ := s.store.ListDiagnosisRuntimes()
			result = diagnosis.ListSpecialists(job, runtimes)
		case "read_collaboration":
			if req.AfterSequence < 0 || req.AfterSequence > len(job.Messages) {
				return errors.New("invalid collaboration cursor")
			}
			result = diagnosis.ReadCollaboration(job, run.IssueID, req.AfterSequence)
		case "request_verification":
			if req.Verification == nil {
				return errors.New("verification payload required")
			}
			id, e := diagnosis.RequestVerification(job, runID, runtime, *req.Verification, time.Now())
			if e != nil {
				return e
			}
			result = map[string]any{"issue_id": id, "yield_required": id != "", "budget_exhausted": id == ""}
		case "read_blackboard":
			result = diagnosis.ReadBlackboardPaged(job, issue, req)
		case "post_blackboard_event":
			event := model.BlackboardEvent{
				Timestamp:   req.Timestamp,
				EventTime:   req.EventTime,
				Source:      req.Source,
				Summary:     req.Summary,
				EvidenceIDs: req.EvidenceIDs,
			}
			if event.Source == "" {
				event.Source = run.IssueID
			}
			// Verify all cited evidence is within caller's authorized scope
			for _, id := range event.EvidenceIDs {
				for _, ev := range job.Evidence {
					if ev.ID == id && !diagnosis.IsFileAllowedForIssue(job, issue, ev.File) {
						return fmt.Errorf("blackboard event cites evidence %q outside assigned scope", id)
					}
				}
			}
			id, e := diagnosis.PostBlackboardEvent(job, event, time.Now())
			if e != nil {
				return e
			}
			result = map[string]any{"event_id": id, "ok": true}
		case "post_blackboard_hypothesis":
			hyp := model.BlackboardHypothesis{
				ID:                    req.ID,
				ParentID:              req.ParentID,
				Version:               req.Version,
				Statement:             req.Statement,
				Component:             req.Component,
				Status:                req.Status,
				Confidence:            req.Confidence,
				EvidenceIDs:           req.EvidenceIDs,
				CounterEvidenceIDs:    req.CounterEvidenceIDs,
				VerifiedBy:            req.VerifiedBy,
				UnexcludedAlternative: req.UnexcludedAlternative,
				ProposedBy:            run.IssueID,
			}
			// Verify all cited evidence is within caller's authorized scope
			for _, id := range append(append([]string{}, hyp.EvidenceIDs...), hyp.CounterEvidenceIDs...) {
				for _, ev := range job.Evidence {
					if ev.ID == id && !diagnosis.IsFileAllowedForIssue(job, issue, ev.File) {
						return fmt.Errorf("blackboard hypothesis cites evidence %q outside assigned scope", id)
					}
				}
			}
			id, e := diagnosis.PostBlackboardHypothesis(job, hyp, time.Now())
			if e != nil {
				return e
			}
			result = map[string]any{"hypothesis_id": id, "ok": true}
		case "spawn_specialist_inquiry":
			id, e := diagnosis.SpawnSpecialistInquiry(job, runID, runtime, req.AgentID, req.Component, req.Question, req.EvidenceIDs, time.Now())
			if e != nil {
				return e
			}
			result = map[string]any{"issue_id": id, "yield_required": id != "", "budget_exhausted": id == ""}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func (s *Server) diagnosisToolCollectAllowedFiles(ctx context.Context, u *model.User, j *model.DiagnosisJob, issue *model.DiagnosisIssue) ([]*model.LogFileItem, *model.LogArchive, []string, error) {
	files, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(ctx, u, j.ArchiveID)
	if err != nil {
		return nil, nil, nil, err
	}
	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, nil, nil, err
	}
	allowed := []string{}
	for _, f := range files {
		if f.IsDirectory {
			continue
		}
		if archive.StorageNodeIP == "" || archive.StorageNodePort <= 0 || archive.StorageNodeID == "manager_primary" {
			base, e := filepath.EvalSymlinks(archive.ExtractPath)
			if e != nil {
				return nil, nil, nil, e
			}
			full, e := filepath.EvalSymlinks(filepath.Join(base, f.RelativePath))
			if e != nil || !model.IsSafeSubpath(base, full) {
				continue
			}
		}
		if diagnosis.IsFileAllowedForIssue(j, issue, f.RelativePath) {
			allowed = append(allowed, f.RelativePath)
		}
	}
	sort.Strings(allowed)
	return files, archive, allowed, nil
}

func diagnosisToolPlanLogAnalysis(j *model.DiagnosisJob, issue *model.DiagnosisIssue, files []*model.LogFileItem, req diagnosis.ToolRequest) (json.RawMessage, error) {
	limit := req.Limit
	if limit == 0 {
		limit = 20
	}
	if req.Offset < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("invalid plan pagination")
	}
	var entries []map[string]any
	for _, file := range files {
		if file.IsDirectory || !diagnosis.IsFileAllowedForIssue(j, issue, file.RelativePath) || req.File != "" && req.File != file.RelativePath {
			continue
		}
		var reused []string
		for _, analysis := range j.LogAnalyses {
			if analysis.File == file.RelativePath {
				reused = append(reused, analysis.ID)
			}
		}
		strategy := "reuse cached deterministic results, otherwise complete local or Worker scan"
		if file.Size >= 500<<20 {
			strategy = "large file: full streaming materialization with disk quota, then native local scan; use Worker full scan if local resources are insufficient"
		}
		entries = append(entries, map[string]any{
			"file":                  file.RelativePath,
			"size_bytes":            file.Size,
			"source_version":        fmt.Sprintf("%d-%d", file.Size, file.ModTime.UnixNano()),
			"strategy":              strategy,
			"reusable_analysis_ids": reused,
			"required_checks": []string{
				"input hash/version validated",
				"complete scan of the task time scope",
				"exact count and explicit parsing exclusions",
				"first/last and distinct anomaly evidence",
				"counter-evidence and recovery checks",
				"independent platform coverage before final root cause",
			},
		})
	}
	total := len(entries)
	start := req.Offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	return json.Marshal(map[string]any{
		"entries":     entries[start:end],
		"total":       total,
		"next_offset": end,
		"has_more":    end < total,
		"notice":      "A plan is not completion evidence; use registered raw evidence and complete analysis records.",
	})
}

func (s *Server) diagnosisToolGetArchiveVersion(j *model.DiagnosisJob) (json.RawMessage, error) {
	if j.ArchiveID == "" {
		return json.Marshal(map[string]any{
			"archive_id":              "",
			"software_version":        "",
			"software_version_source": "",
			"detected_versions":       []model.DetectedSoftwareVersion{},
			"notice":                  "当前诊断任务未关联日志归档包",
		})
	}
	arc, aErr := s.store.GetArchive(j.ArchiveID)
	if aErr != nil || arc == nil {
		return nil, fmt.Errorf("未找到归档包 %s: %v", j.ArchiveID, aErr)
	}
	detected := arc.DetectedVersions
	if detected == nil {
		detected = []model.DetectedSoftwareVersion{}
	}
	return json.Marshal(map[string]any{
		"archive_id":              arc.ID,
		"filename":                arc.Filename,
		"category":                arc.Category,
		"software_version":        arc.SoftwareVersion,
		"software_version_source": arc.SoftwareVersionSource,
		"detected_versions":       detected,
	})
}

func diagnosisToolFindEvidence(j *model.DiagnosisJob, issue *model.DiagnosisIssue, allowed []string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	var matched []model.DiagnosisEvidence
	for _, ev := range j.Evidence {
		if !diagnosis.IsFileAllowedForIssue(j, issue, ev.File) {
			continue
		}
		if req.File != "" && !strings.Contains(strings.ToLower(ev.File), strings.ToLower(req.File)) {
			continue
		}
		if req.IssueID != "" && ev.IssueID != req.IssueID {
			continue
		}
		if req.Query != "" && !strings.Contains(strings.ToLower(ev.Content), strings.ToLower(req.Query)) {
			continue
		}
		if req.Entity != "" && !strings.Contains(strings.ToLower(ev.Content), strings.ToLower(req.Entity)) && !strings.Contains(strings.ToLower(ev.File), strings.ToLower(req.Entity)) {
			continue
		}
		matched = append(matched, ev)
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	total := len(matched)
	hasMore := false
	paged := []model.DiagnosisEvidence{}
	if offset < total {
		end := offset + limit
		if end >= total {
			end = total
		} else {
			hasMore = true
		}
		paged = matched[offset:end]
	}
	return json.Marshal(map[string]any{
		"total":             total,
		"offset":            offset,
		"limit":             limit,
		"has_more":          hasMore,
		"evidence":          paged,
		"scope_files_count": len(allowed),
	})
}

func diagnosisToolGetAnalysisCoverage(j *model.DiagnosisJob, allowed []string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	type FileCoverageItem struct {
		File                 string `json:"file"`
		Status               string `json:"status"` // covered, partially_covered, uncovered, failed
		Tool                 string `json:"last_tool,omitempty"`
		LinesScanned         int64  `json:"lines_scanned,omitempty"`
		Hits                 int64  `json:"hits,omitempty"`
		Truncated            bool   `json:"truncated,omitempty"`
		PaginationIncomplete bool   `json:"pagination_incomplete,omitempty"`
		NoiseFiltered        int64  `json:"noise_filtered,omitempty"`
		Failed               bool   `json:"failed,omitempty"`
		FailureReason        string `json:"failure_reason,omitempty"`
		LastScannedAt        string `json:"last_scanned_at,omitempty"`
	}

	covMap := map[string]model.AnalysisCoverageRecord{}
	for _, rec := range j.CoverageRecords {
		covMap[rec.File] = rec
	}

	var items []FileCoverageItem
	coveredCount := 0
	partiallyCoveredCount := 0
	uncoveredCount := 0
	failedCount := 0

	for _, f := range allowed {
		if req.File != "" && !strings.Contains(strings.ToLower(f), strings.ToLower(req.File)) {
			continue
		}
		if req.Path != "" && !strings.HasPrefix(f, strings.TrimPrefix(req.Path, "/")) {
			continue
		}
		item := FileCoverageItem{File: f, Status: "uncovered"}
		if rec, ok := covMap[f]; ok {
			item.Tool = rec.Tool
			item.LinesScanned = rec.LinesScanned
			item.Hits = rec.Hits
			item.Truncated = rec.Truncated
			item.PaginationIncomplete = rec.PaginationIncomplete
			item.NoiseFiltered = rec.NoiseFiltered
			item.Failed = rec.Failed
			item.FailureReason = rec.FailureReason
			if !rec.LastScannedAt.IsZero() {
				item.LastScannedAt = rec.LastScannedAt.Format(time.RFC3339)
			}
			if rec.Failed {
				item.Status = "failed"
				failedCount++
			} else if rec.Truncated || rec.PaginationIncomplete || rec.NoiseFiltered > 0 {
				item.Status = "partially_covered"
				partiallyCoveredCount++
			} else {
				item.Status = "covered"
				coveredCount++
			}
		} else {
			uncoveredCount++
		}
		items = append(items, item)
	}

	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	total := len(items)
	hasMore := false
	paged := []FileCoverageItem{}
	if offset < total {
		end := offset + limit
		if end >= total {
			end = total
		} else {
			hasMore = true
		}
		paged = items[offset:end]
	}

	return json.Marshal(map[string]any{
		"total_authorized_files":  len(allowed),
		"matched_files":           total,
		"offset":                  offset,
		"limit":                   limit,
		"has_more":                hasMore,
		"covered_count":           coveredCount,
		"partially_covered_count": partiallyCoveredCount,
		"uncovered_count":         uncoveredCount,
		"failed_count":            failedCount,
		"window_start":            j.WindowStart,
		"window_end":              j.WindowEnd,
		"summary_health_warning":  "未命中日志警告或存在未分析文件不代表系统健康；必须核查未覆盖文件与采样截断情况",
		"files":                   paged,
	})
}

func (s *Server) diagnosisToolDiscoverBaselines(u *model.User, j *model.DiagnosisJob, budgetWarning string) (json.RawMessage, error) {
	allArchs, err := s.store.ListArchives(u.Username, u.Role == model.RoleAdmin)
	if err != nil {
		return nil, err
	}
	curArch, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	var accessibleIDs []string
	for _, a := range allArchs {
		accessibleIDs = append(accessibleIDs, a.ID)
	}
	candidates, err := diagnosis.DiscoverBaselines(curArch, allArchs, accessibleIDs)
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"current_archive_id": j.ArchiveID,
		"candidates":         candidates,
		"health_notice":      "不得默认选择最新归档为健康基线；需核验基线健康状态与采集完整度",
	}
	if budgetWarning != "" {
		res["budget_warning"] = budgetWarning
	}
	return json.Marshal(res)
}

func (s *Server) diagnosisToolCompareBaseline(ctx context.Context, u *model.User, j *model.DiagnosisJob, issue *model.DiagnosisIssue, req diagnosis.ToolRequest, budgetWarning string) (json.RawMessage, error) {
	if strings.TrimSpace(req.BaselineArchiveID) == "" {
		return nil, errors.New("baseline_archive_id is required")
	}
	if req.File == "" || req.BaselineFile == "" {
		return nil, errors.New("file and baseline_file are required for compare_baseline")
	}
	allArchs, err := s.store.ListArchives(u.Username, u.Role == model.RoleAdmin)
	if err != nil {
		return nil, err
	}
	var baselineArch *model.LogArchive
	for _, a := range allArchs {
		if a.ID == req.BaselineArchiveID {
			baselineArch = a
			break
		}
	}
	if baselineArch == nil {
		return nil, fmt.Errorf("baseline archive %q not found or not accessible", req.BaselineArchiveID)
	}
	curArch, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	curLines, _, err := s.readDiagnosisLineWindow(ctx, curArch, req.File, 1, 20000)
	if err != nil {
		return nil, fmt.Errorf("read current file %q: %w", req.File, err)
	}
	baseLines, _, err := s.readDiagnosisLineWindow(ctx, baselineArch, req.BaselineFile, 1, 20000)
	if err != nil {
		return nil, fmt.Errorf("read baseline file %q: %w", req.BaselineFile, err)
	}
	diffRes, err := diagnosis.CompareBaselineLines(curLines, baseLines, req.File, req.BaselineFile, j, issue)
	if err != nil {
		return nil, err
	}
	if budgetWarning != "" {
		diffRes["budget_warning"] = budgetWarning
	}
	return json.Marshal(diffRes)
}

func (s *Server) diagnosisToolPersistEvidenceAndCoverage(jobID, runID, runtime string, j *model.DiagnosisJob, issue *model.DiagnosisIssue, req diagnosis.ToolRequest, allowed []string, samples []model.DiagnosisEvidence, stats *model.SingleFileAIScanStats, details map[string]any) ([]model.DiagnosisEvidence, error) {
	err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(job, runID, runtime, time.Now()); e != nil {
			return e
		}
		if len(job.Evidence)+len(samples) > job.Config.GetMaxEvidencePerJob() {
			return errors.New("diagnosis evidence budget exhausted")
		}
		for _, sample := range samples {
			for _, old := range job.Evidence {
				if old.File == sample.File && old.FileVersion != "" && old.FileVersion != sample.FileVersion {
					return errors.New("archive file changed during diagnosis; start a new job")
				}
			}
		}
		for n, sample := range samples {
			duplicate := false
			for oldIndex, old := range job.Evidence {
				if old.File == sample.File && old.FileVersion == sample.FileVersion && old.LineStart == sample.LineStart && old.LineEnd == sample.LineEnd && old.SHA256 == sample.SHA256 {
					// Matching a fresh authoritative read also verifies an older
					// record without changing its stable evidence ID.
					old.Verified = old.Verified || sample.Verified
					job.Evidence[oldIndex] = old
					samples[n] = old
					duplicate = true
					break
				}
			}
			if !duplicate {
				job.Evidence = append(job.Evidence, sample)
			}
		}
		// Track analysis coverage from tool execution
		now := time.Now()
		updateCoverage := func(rec model.AnalysisCoverageRecord) {
			found := false
			for idx := range job.CoverageRecords {
				if job.CoverageRecords[idx].File == rec.File {
					job.CoverageRecords[idx] = rec
					found = true
					break
				}
			}
			if !found {
				job.CoverageRecords = append(job.CoverageRecords, rec)
			}
		}

		if req.Name == "get_log_statistics" && stats != nil {
			updateCoverage(model.AnalysisCoverageRecord{
				File:          req.File,
				Tool:          "get_log_statistics",
				StartTime:     j.WindowStart,
				EndTime:       j.WindowEnd,
				LinesScanned:  stats.TotalLinesScanned,
				Hits:          int64(len(samples)),
				Sampled:       int64(len(samples)),
				Truncated:     stats.IsTruncated,
				NoiseFiltered: int64(stats.SuppressedNoises),
				LastScannedAt: now,
			})
		} else if req.Name == "search_logs" || req.Name == "global_search" {
			for _, f := range allowed {
				fHits := int64(0)
				for _, sample := range samples {
					if sample.File == f {
						fHits++
					}
				}
				trunc, _ := details["truncated"].(bool)
				hasMore, _ := details["has_more"].(bool)
				noTime, _ := details["excluded_no_time_count"].(int)
				updateCoverage(model.AnalysisCoverageRecord{
					File:                 f,
					Tool:                 req.Name,
					StartTime:            req.StartTime,
					EndTime:              req.EndTime,
					Hits:                 fHits,
					Sampled:              fHits,
					Truncated:            trunc,
					PaginationIncomplete: hasMore,
					NoTimestampCount:     int64(noTime),
					LastScannedAt:        now,
				})
			}
		} else if req.Name == "read_log_context" && req.File != "" {
			more, _ := details["has_more"].(bool)
			updateCoverage(model.AnalysisCoverageRecord{
				File:                 req.File,
				Tool:                 "read_log_context",
				LinesScanned:         int64(len(samples)),
				Hits:                 int64(len(samples)),
				Sampled:              int64(len(samples)),
				PaginationIncomplete: more,
				LastScannedAt:        now,
			})
		}

		diagnosis.Event(job, issue.ID, "evidence.collected", fmt.Sprintf("%s: %d samples", req.Name, len(samples)))
		return nil
	})
	return samples, err
}
