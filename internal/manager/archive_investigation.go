package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

func (s *Server) structuredArchiveTool(ctx context.Context, j *model.DiagnosisJob, i *model.DiagnosisIssue, archive *model.LogArchive, allowed []string, req diagnosis.ToolRequest, budgetWarning string) (json.RawMessage, error) {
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
	return nil, errors.New("unsupported structured archive tool")
}

func isStructuredArchiveTool(name string) bool {
	switch name {
	case "list_metrics", "query_metrics", "resolve_entity", "query_event_timeline", "trace_request", "search_diagnostic_knowledge":
		return true
	}
	return false
}

type archiveEvidenceResult struct {
	Samples  []model.DiagnosisEvidence
	Stats    *model.SingleFileAIScanStats
	Details  map[string]any
	Coverage string
}

func (s *Server) archiveEvidenceTool(ctx context.Context, j *model.DiagnosisJob, i *model.DiagnosisIssue, u *model.User, archive *model.LogArchive, req diagnosis.ToolRequest, allowed, scopeFiles []string, files []*model.LogFileItem) (*archiveEvidenceResult, error) {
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
	return &archiveEvidenceResult{samples, stats, details, coverage}, nil
}
