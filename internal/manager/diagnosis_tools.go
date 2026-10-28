package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func diagnosisFileAllowed(issue model.DiagnosisIssue, path string) bool {
	return diagnosis.IsFileAllowedForIssue(&model.DiagnosisJob{}, &issue, path)
}

func (s *Server) diagnosisTool(ctx context.Context, jobID, runID, runtime string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	timeout := 60 * time.Second
	if req.Name == "run_log_analysis" {
		timeout = 2 * time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	j, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return nil, err
	}
	r, err := diagnosis.ActiveRun(j, runID, runtime, time.Now())
	if err != nil {
		return nil, err
	}
	u, err := s.diagnosisOwner(j)
	if err != nil {
		return nil, err
	}
	if j.Kind == "squad" {
		issue := diagnosis.Issue(j, r.IssueID)
		if req.Name == "list_tools" || diagnosis.FindTool(diagnosis.SquadToolCatalog(), req.Name) != nil {
			return s.squadTool(j, runID, runtime, req)
		}
		if diagnosis.FindTool(diagnosis.SquadTaskToolCatalog(j, issue), req.Name) == nil {
			return nil, errors.New("tool unavailable for this squad stage; select an archive and configure this agent's component scope")
		}
	}
	i := diagnosis.Issue(j, r.IssueID)
	// Count calls before I/O, including invalid requests, to bound remote clients with categorized budgets.
	var budgetWarning string
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(job, runID, runtime, time.Now()); e != nil {
			return e
		}
		// Categorized budget enforcement (metadata, scanning, collaboration)
		_, warn, bErr := diagnosis.ConsumeToolBudget(job, i.ID, req.Name)
		if bErr != nil {
			return bErr
		}
		budgetWarning = warn
		diagnosis.Event(job, i.ID, "tool.called", runID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if req.Name == "list_tools" {
		if req.Query != "" {
			if help := diagnosis.FindTool(diagnosisToolsForOwner(u), req.Query); help != nil {
				return json.Marshal(help)
			}
			return nil, errors.New("unknown or unavailable tool; omit query to list tools")
		}
		return json.Marshal(diagnosisToolsForOwner(u))
	}
	if diagnosis.FindTool(diagnosis.ToolCatalog(), req.Name) == nil {
		return nil, fmt.Errorf("unsupported diagnosis tool %q; use list_tools for exact names and parameters", req.Name)
	}
	if req.Name == "list_collaborators" || req.Name == "list_specialists" || req.Name == "read_collaboration" || req.Name == "request_verification" ||
		req.Name == "read_blackboard" || req.Name == "post_blackboard_event" || req.Name == "post_blackboard_hypothesis" || req.Name == "spawn_specialist_inquiry" {
		var result any
		err = s.updateDiagnosisWithProblems(jobID, func(job *model.DiagnosisJob) error {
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
				result = diagnosis.ReadBlackboardPaged(job, i, req)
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
						if ev.ID == id && !diagnosis.IsFileAllowedForIssue(job, i, ev.File) {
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
						if ev.ID == id && !diagnosis.IsFileAllowedForIssue(job, i, ev.File) {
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
	if req.Name == "read_evidence" {
		for _, e := range j.Evidence {
			if e.ID == req.EvidenceID {
				if !diagnosis.IsFileAllowedForIssue(j, i, e.File) {
					return nil, errors.New("evidence file outside assigned component scope")
				}
				return json.Marshal(e)
			}
		}
		return nil, errors.New("unknown evidence ID")
	}
	files, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(ctx, u, j.ArchiveID)
	if err != nil {
		return nil, err
	}
	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	allowed := []string{}
	for _, f := range files {
		if f.IsDirectory {
			continue
		}
		if archive.StorageNodeIP == "" || archive.StorageNodePort <= 0 || archive.StorageNodeID == "manager_primary" {
			base, e := filepath.EvalSymlinks(archive.ExtractPath)
			if e != nil {
				return nil, e
			}
			full, e := filepath.EvalSymlinks(filepath.Join(base, f.RelativePath))
			if e != nil || !model.IsSafeSubpath(base, full) {
				continue
			}
		}
		if diagnosis.IsFileAllowedForIssue(j, i, f.RelativePath) {
			allowed = append(allowed, f.RelativePath)
		}
	}
	sort.Strings(allowed)
	scopeFiles := append([]string{}, allowed...)
	if req.Name == "plan_log_analysis" {
		limit := req.Limit
		if limit == 0 {
			limit = 20
		}
		if req.Offset < 0 || limit < 1 || limit > 100 {
			return nil, errors.New("invalid plan pagination")
		}
		var entries []map[string]any
		for _, file := range files {
			if file.IsDirectory || !diagnosis.IsFileAllowedForIssue(j, i, file.RelativePath) || req.File != "" && req.File != file.RelativePath {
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
			entries = append(entries, map[string]any{"file": file.RelativePath, "size_bytes": file.Size, "source_version": fmt.Sprintf("%d-%d", file.Size, file.ModTime.UnixNano()), "strategy": strategy, "reusable_analysis_ids": reused, "required_checks": []string{"input hash/version validated", "complete scan of the task time scope", "exact count and explicit parsing exclusions", "first/last and distinct anomaly evidence", "counter-evidence and recovery checks", "independent platform coverage before final root cause"}})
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
		return json.Marshal(map[string]any{"entries": entries[start:end], "total": total, "next_offset": end, "has_more": end < total, "notice": "A plan is not completion evidence; use registered raw evidence and complete analysis records."})
	}

	if req.Name == "run_log_analysis" || req.Name == "export_match_results" {
		return s.runFullLogTool(ctx, j, *i, runID, runtime, req)
	}
	if req.Name == "list_directory" || req.Name == "find_files" {
		return diagnosisFileCatalog(req, allowed, files)
	}
	if req.Name == "find_evidence" {
		var matched []model.DiagnosisEvidence
		for _, ev := range j.Evidence {
			if !diagnosis.IsFileAllowedForIssue(j, i, ev.File) {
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
	if req.Name == "get_analysis_coverage" {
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
	if req.Name == "list_metrics" {
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		catalog, err := diagnosis.ListMetricsCatalog(base, allowed)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"total_metric_files": len(catalog),
			"metrics":            catalog,
		})
	}
	if req.Name == "query_metrics" {
		if req.File == "" {
			return nil, errors.New("file is required for query_metrics")
		}
		if !diagnosis.IsFileAllowedForIssue(j, i, req.File) {
			return nil, errors.New("file outside assigned component scope")
		}
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		metricRes, err := diagnosis.QueryMetricsStream(ctx, base, req.File, req.Metric, req.Device, req.StartTime, req.EndTime, req.Aggregation, req.StepSeconds, req.Limit)
		if err != nil {
			return nil, err
		}
		return json.Marshal(metricRes)
	}
	if req.Name == "resolve_entity" {
		if strings.TrimSpace(req.Entity) == "" {
			return nil, errors.New("entity is required for resolve_entity")
		}
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		res := diagnosis.ResolveEntity(base, allowed, req.Entity)
		return json.Marshal(res)
	}
	if req.Name == "query_event_timeline" {
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		targetFiles := allowed
		if req.File != "" {
			if !diagnosis.IsFileAllowedForIssue(j, i, req.File) {
				return nil, errors.New("file outside assigned component scope")
			}
			targetFiles = []string{req.File}
		}
		start, end, err := diagnosisTimeBounds(j, req.StartTime, req.EndTime)
		if err != nil {
			return nil, err
		}
		coverage := diagnosis.TimelineCoverage{}
		events, total, hasMore, err := diagnosis.QueryEventTimelineWithCoverage(base, targetFiles, req.Query, start, end, req.Level, req.Offset, req.Limit, &coverage)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"total":             total,
			"offset":            req.Offset,
			"limit":             req.Limit,
			"has_more":          hasMore,
			"events":            events,
			"clock_sync_status": "unsynchronized_or_unknown",
			"coverage":          coverage,
			"scan_complete":     true,
			"coverage_warning":  "Unparseable timestamps are excluded; missing timezone assumes UTC for sorting. Keyword-filtered coverage is not whole-archive health evidence.",
			"causality_warning": "without clock synchronization evidence, millisecond-level cross-node ordering must NOT be assumed as definitive causal sequence",
		})
	}
	if req.Name == "trace_request" {
		if strings.TrimSpace(req.TraceID) == "" {
			return nil, errors.New("trace_id is required for trace_request")
		}
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		targetFiles := allowed
		if req.File != "" {
			if !diagnosis.IsFileAllowedForIssue(j, i, req.File) {
				return nil, errors.New("file outside assigned component scope")
			}
			targetFiles = []string{req.File}
		}
		traceRes, err := diagnosis.TraceRequestAggregator(base, targetFiles, req.TraceID, req.Offset, req.Limit)
		if err != nil {
			return nil, err
		}
		return json.Marshal(traceRes)
	}
	if req.Name == "search_diagnostic_knowledge" {
		rules, _ := s.store.ListRules()
		glossary, _ := s.store.GetAIGlossary()
		noiseRules, _ := s.store.GetAINoiseRules()
		agentKnowledge := ""
		for _, ag := range j.Config.Agents {
			if ag.ID == i.AgentID {
				agentKnowledge = ag.Knowledge
				break
			}
		}
		items, err := diagnosis.SearchDiagnosticKnowledge(rules, glossary, noiseRules, agentKnowledge, req.Query, req.Component, req.SoftwareVersion, req.ErrorCode, req.ConfigKey, req.Limit)
		if err != nil {
			return nil, err
		}
		res := map[string]any{
			"total":      len(items),
			"count":      len(items),
			"disclaimer": "知识库仅作为解释依据与诊断线索，不替代当前故障的真实日志证据；未连接外部未授权网络",
			"results":    items,
		}
		if budgetWarning != "" {
			res["budget_warning"] = budgetWarning
		}
		return json.Marshal(res)
	}
	if req.Name == "discover_baselines" {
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
	if req.Name == "compare_baseline" {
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
		baseCur, err := filepath.EvalSymlinks(curArch.ExtractPath)
		if err != nil {
			return nil, err
		}
		baseBL, err := filepath.EvalSymlinks(baselineArch.ExtractPath)
		if err != nil {
			return nil, err
		}
		diffRes, err := diagnosis.CompareBaselineFiles(baseCur, baseBL, req.File, req.BaselineFile, j, i)
		if err != nil {
			return nil, err
		}
		if budgetWarning != "" {
			diffRes["budget_warning"] = budgetWarning
		}
		return json.Marshal(diffRes)
	}
	if req.Name == "request_additional_evidence" {
		var createdReq *model.AdditionalEvidenceRequest
		err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			var rErr error
			createdReq, rErr = diagnosis.RecordAdditionalEvidenceRequest(job, i.ID, i.AgentID, req.MissingType, req.TargetNode, req.TargetIdentifier, req.TimeWindow, req.Reason, req.HypothesisID, req.SuggestedReadOnlyCommand, time.Now())
			return rErr
		})
		if err != nil {
			return nil, err
		}
		res := map[string]any{
			"status":        "registered",
			"request":       createdReq,
			"safety_notice": "仅生成结构化只读采集建议与补采请求，不自动执行远程修复或命令动作",
		}
		if budgetWarning != "" {
			res["budget_warning"] = budgetWarning
		}
		return json.Marshal(res)
	}
	if req.Name == "list_component_logs" {
		if len(allowed) > 512 {
			return nil, errors.New("legacy listing exceeds 512 files; use paged list_directory or find_files")
		}
		return json.Marshal(map[string]interface{}{"files": allowed, "coverage": "catalog only; files not yet fully analyzed"})
	}
	if len(allowed) == 0 {
		return nil, errors.New("no component logs matched; cannot infer health")
	}
	if req.File != "" {
		found := false
		for _, f := range allowed {
			if f == req.File {
				found = true
			}
		}
		if !found {
			return nil, errors.New("file outside assigned component scope")
		}
		allowed = []string{req.File}
	}
	var samples []model.DiagnosisEvidence
	var stats *model.SingleFileAIScanStats
	details := map[string]any{}
	coverage := "bounded samples; not an exhaustive analysis"
	switch req.Name {
	case "get_log_statistics":
		if req.File == "" {
			return nil, errors.New("file required for statistics")
		}
		scan, e := s.scanDiagnosisFile(ctx, archive, *i, req.File, j.WindowStart, j.WindowEnd)
		if e != nil {
			return nil, e
		}
		stats = scan.Stats
		for _, event := range scan.Events {
			if len(event.Content) > 16000 || event.LineNumber < 1 || event.IsStackTruncated {
				continue
			}
			end := event.LineNumber + int64(strings.Count(event.Content, "\n"))
			samples = append(samples, newDiagnosisEvidence(i.ID, req.File, event.LineNumber, end, event.Content))
		}
		coverage = "noise-filtered scan; truncated stack samples omitted: use read_log_context for original lines; inspect stats for selected clusters and scan windows; no alerts does not establish health"
	case "compare_files", "compare_time_ranges", "compare_scopes":
		if !u.HasPermission(model.PermDiffView) {
			return nil, errors.New("owner lacks diff permission")
		}
		var e error
		samples, details, coverage, e = s.diagnosisDiff(ctx, j, *i, archive, req, scopeFiles, files)
		if e != nil {
			return nil, e
		}
	case "search_logs", "global_search":
		q, meta, e := diagnosisSearchQuery(j, req, allowed)
		if e != nil {
			return nil, e
		}
		details = meta
		// Empty query retrieves warning/error samples instead of the entire archive.
		if strings.TrimSpace(req.Query) == "" && len(req.Terms) == 0 {
			q.Keyword = "(?i)warn|error|fatal|panic|timeout"
			q.IsRegex = true
		}
		out, e := s.searchArchiveOnStorage(ctx, archive, q)
		if e != nil {
			return nil, e
		}
		if !out.ExactFilePaths {
			return nil, errors.New("storage Worker lacks exact-path search support; upgrade Worker before running diagnosis search")
		}
		coverage = fmt.Sprintf("%d total matches; returned %d samples; truncated=%t", out.TotalHits, len(out.Hits), out.Truncated)
		details["total_hits"], details["page"], details["truncated"] = out.TotalHits, q.Page, out.Truncated
		details["match_count_exact"] = false
		details["scan_complete"] = false
		details["completeness_notice"] = "Legacy bounded search preview; use run_log_analysis for authoritative complete scans/counts and full match export."
		details["has_more"] = int64(q.Page*q.PageSize) < out.TotalHits
		if int64(q.Page*q.PageSize) < out.TotalHits && q.Page < 1000 {
			details["next_page"] = q.Page + 1
		}
		if q.Page == 1000 && int64(q.Page*q.PageSize) < out.TotalHits {
			details["pagination_limit_reached"] = true
		}
		details["excluded_no_time_count"] = out.ExcludedNoTimeCount
		details["histogram"], details["facets"], details["extracted_traces"] = out.Histogram, out.Facets, out.ExtractedTraces
		if data, _ := json.Marshal(details); len(data) > 16000 {
			delete(details, "histogram")
			delete(details, "facets")
			delete(details, "extracted_traces")
			details["aggregations_omitted"] = true
		}
		coverage += "; totals apply to this file batch and time filter only; follow pagination; absent hits do not prove health"
		for _, hit := range out.Hits {
			found := false
			for _, f := range allowed {
				if filepath.Clean(f) == filepath.Clean(hit.FilePath) {
					found = true
				}
			}
			if !found || hit.LineNumber < 1 {
				details["samples_omitted"] = true
				continue
			}
			if len(hit.Content) > 16000 {
				details["samples_omitted"] = true
				continue
			} // Do not silently label truncated text as complete evidence.
			samples = append(samples, newDiagnosisEvidence(i.ID, hit.FilePath, hit.LineNumber, hit.LineNumber, hit.Content))
		}
	case "read_log_context":
		if req.File == "" || req.StartLine < 1 {
			return nil, errors.New("file and positive 64-bit start_line required")
		}
		lines, more, e := s.readDiagnosisLines(ctx, archive, req.File, req.StartLine)
		if e != nil {
			return nil, e
		}
		if req.LineCount < 0 || req.LineCount > 100 {
			return nil, errors.New("line_count must be 1..100 or omitted")
		}
		if req.LineCount > 0 && len(lines) > req.LineCount {
			lines, more = lines[:req.LineCount], true
		}
		text := strings.Join(lines, "\n")
		if len(text) > 64000 {
			return nil, errors.New("log context exceeds 64 KiB; use search")
		}
		if len(lines) > 0 {
			samples = append(samples, newDiagnosisEvidence(i.ID, req.File, int64(req.StartLine), int64(req.StartLine+len(lines)-1), text))
		}
		coverage = fmt.Sprintf("100-line window; has_more=%t", more)
		details["has_more"] = more
		if more {
			details["next_start_line"] = req.StartLine + len(lines)
		}
	default:
		return nil, errors.New("unsupported diagnosis tool")
	}
	for n := range samples {
		for _, file := range files {
			if file.RelativePath == samples[n].File {
				samples[n].FileVersion = fmt.Sprintf("%d_%d", file.Size, file.ModTime.UnixNano())
			}
		}
	}
	bounded := samples[:0]
	sampleBytes := 0
	for _, sample := range samples {
		if sampleBytes+len(sample.Content) > 64000 {
			continue
		}
		sampleBytes += len(sample.Content)
		bounded = append(bounded, sample)
	}
	if len(bounded) < len(samples) {
		coverage += "; additional samples omitted by 64 KiB response budget"
		details["samples_omitted"] = true
	}
	samples = bounded
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(job, runID, runtime, time.Now()); e != nil {
			return e
		}
		if len(job.Evidence)+len(samples) > 1000 {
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
			rec := model.AnalysisCoverageRecord{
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
			}
			updateCoverage(rec)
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
				rec := model.AnalysisCoverageRecord{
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
				}
				updateCoverage(rec)
			}
		} else if req.Name == "read_log_context" && req.File != "" {
			more, _ := details["has_more"].(bool)
			rec := model.AnalysisCoverageRecord{
				File:                 req.File,
				Tool:                 "read_log_context",
				LinesScanned:         int64(len(samples)),
				Hits:                 int64(len(samples)),
				Sampled:              int64(len(samples)),
				PaginationIncomplete: more,
				LastScannedAt:        now,
			}
			updateCoverage(rec)
		}

		diagnosis.Event(job, i.ID, "evidence.collected", fmt.Sprintf("%s: %d samples", req.Name, len(samples)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Evidence dedup may replace IDs; expose final IDs, not provisional ones.
	if req.Name == "compare_files" {
		ids := []string{}
		for _, sample := range samples {
			ids = append(ids, sample.ID)
		}
		details["evidence_ids"] = ids
	}
	return json.Marshal(map[string]interface{}{"evidence": samples, "coverage": coverage, "stats": stats, "details": details})
}

func (s *Server) scanDiagnosisFile(ctx context.Context, a *model.LogArchive, i model.DiagnosisIssue, file, start, end string) (*model.WorkerScanFileResponse, error) {
	rules, err := s.store.GetAINoiseRules()
	if err != nil {
		return nil, err
	}
	levels := []string{"WARN", "ERROR", "CRITICAL", "FATAL"}
	options := model.SingleFileAIScanOptions{StartTime: start, EndTime: end}
	if a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary" {
		body, _ := json.Marshal(model.WorkerScanFileRequest{ArchiveID: a.ID, ExtractPath: a.ExtractPath, FilePath: file, TargetLevels: levels, MaxEvents: 20, NoiseRules: rules, Options: options})
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/scan-file", a.StorageNodeIP, a.StorageNodePort)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if e != nil {
			return nil, e
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := &http.Client{Timeout: 60 * time.Second}
		resp, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("worker scan failed: HTTP %d", resp.StatusCode)
		}
		var out model.WorkerScanFileResponse
		e = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out)
		if e != nil {
			return nil, e
		}
		if out.Stats == nil {
			return nil, errors.New("worker returned no scan statistics")
		}
		return &out, nil
	}
	base, e := filepath.EvalSymlinks(a.ExtractPath)
	if e != nil {
		return nil, e
	}
	full, e := filepath.EvalSymlinks(filepath.Join(base, file))
	if e != nil {
		return nil, e
	}
	if !model.IsSafeSubpath(base, full) {
		return nil, errors.New("unsafe scan path")
	}
	stats, events, e := ai.ScanAndFilterSingleFileWithOptions(ctx, full, file, levels, ai.NewNoiseIndex(rules), 20, options)
	if e != nil {
		return nil, e
	}
	return &model.WorkerScanFileResponse{Stats: stats, Events: events, FileVersion: stats.FileVersion}, nil
}

func newDiagnosisEvidence(issue, file string, start, end int64, content string) model.DiagnosisEvidence {
	h := sha256.Sum256([]byte(content))
	// All callers supply content read by Manager or its authenticated Worker,
	// including locally reported excerpts re-read from server materialization.
	return model.DiagnosisEvidence{ID: diagnosis.ID("ev-"), IssueID: issue, File: file, LineStart: start, LineEnd: end, Content: content, SHA256: hex.EncodeToString(h[:]), Verified: true, CreatedAt: time.Now().UTC()}
}

func (s *Server) readDiagnosisLines(ctx context.Context, a *model.LogArchive, file string, start int) ([]string, bool, error) {
	return s.readDiagnosisLineWindow(ctx, a, file, start, 100)
}

func (s *Server) readDiagnosisLineWindow(ctx context.Context, a *model.LogArchive, file string, start, count int) ([]string, bool, error) {
	if count < 1 || count > 20000 {
		return nil, false, errors.New("line window must contain 1..20000 lines")
	}
	if a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary" {
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%d&limit=%d", a.StorageNodeIP, a.StorageNodePort, url.QueryEscape(file), url.QueryEscape(a.ExtractPath), start, count)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, false, err
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.controlClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, false, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, false, fmt.Errorf("worker read failed: HTTP %d", resp.StatusCode)
		}
		var out struct {
			Lines   []string `json:"lines"`
			HasMore bool     `json:"has_more"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&out)
		return out.Lines, out.HasMore, err
	}
	base, err := filepath.EvalSymlinks(a.ExtractPath)
	if err != nil {
		return nil, false, err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, file))
	if err != nil {
		return nil, false, err
	}
	if !model.IsSafeSubpath(base, full) {
		return nil, false, errors.New("unsafe log path")
	}
	lines, more, _, err := worker.ReadFileLinesWithIndex(full, start, count)
	return lines, more, err
}
