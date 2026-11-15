package manager

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (s *Server) isRemoteStorageArchive(a *model.LogArchive) bool {
	return a != nil && a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary"
}

func (s *Server) forwardStructuredQueryToWorker(ctx context.Context, archive *model.LogArchive, tool string, allowed []string, req diagnosis.ToolRequest) ([]byte, error) {
	payload := map[string]any{
		"extract_path": archive.ExtractPath,
		"tool":         tool,
		"allowed":      allowed,
		"file":         req.File,
		"query":        req.Query,
		"trace_id":     req.TraceID,
		"entity":       req.Entity,
		"metric_name":  req.Metric,
		"device":       req.Device,
		"aggregation":  req.Aggregation,
		"step_sec":     req.StepSeconds,
		"start_time":   req.StartTime,
		"end_time":     req.EndTime,
		"level":        req.Level,
		"offset":       req.Offset,
		"limit":        req.Limit,
		"timestamp":    req.Timestamp,
		"window_sec":   req.WindowSec,
		"pattern":      req.Pattern,
		"group_by":     req.GroupBy,
		"metric_field": req.MetricField,
		"top_k":        req.TopK,
		"sort_by":      req.SortBy,
		"process":      req.Process,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/structured-query", archive.StorageNodeIP, archive.StorageNodePort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	client := s.controlClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("worker structured query failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("worker structured query HTTP %d: %s", resp.StatusCode, string(errBody))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func (s *Server) structuredArchiveTool(ctx context.Context, j *model.DiagnosisJob, i *model.DiagnosisIssue, archive *model.LogArchive, allowed []string, req diagnosis.ToolRequest, budgetWarning string) (json.RawMessage, error) {
	if s.isRemoteStorageArchive(archive) && req.Name != "search_diagnostic_knowledge" {
		respBytes, err := s.forwardStructuredQueryToWorker(ctx, archive, req.Name, allowed, req)
		if err != nil {
			return nil, err
		}
		if req.Name == "query_event_timeline" {
			var tlOut struct {
				Events []diagnosis.TimelineEvent `json:"events"`
			}
			if json.Unmarshal(respBytes, &tlOut) == nil && len(tlOut.Events) > 0 {
				var newEvs []model.DiagnosisEvidence
				for idx := range tlOut.Events {
					ev := newDiagnosisEvidence(i.ID, tlOut.Events[idx].File, tlOut.Events[idx].LineNumber, tlOut.Events[idx].LineNumber, tlOut.Events[idx].Content)
					tlOut.Events[idx].EvidenceID = ev.ID
					newEvs = append(newEvs, ev)
				}
				if len(newEvs) > 0 && j != nil {
					_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
						maxEv := job.Config.GetMaxEvidencePerJob()
						for _, ev := range newEvs {
							if len(job.Evidence) < maxEv {
								job.Evidence = append(job.Evidence, ev)
							}
						}
						return nil
					})
					j.Evidence = append(j.Evidence, newEvs...)
				}
				var fullMap map[string]any
				if json.Unmarshal(respBytes, &fullMap) == nil {
					fullMap["events"] = tlOut.Events
					return json.Marshal(fullMap)
				}
			}
		} else if req.Name == "trace_request" {
			var trOut diagnosis.RequestTraceResult
			if json.Unmarshal(respBytes, &trOut) == nil {
				var traceEvs []model.DiagnosisEvidence
				for idx := range trOut.Stages {
					ev := newDiagnosisEvidence(i.ID, trOut.Stages[idx].File, trOut.Stages[idx].LineNumber, trOut.Stages[idx].LineNumber, trOut.Stages[idx].Content)
					trOut.Stages[idx].EvidenceID = ev.ID
					traceEvs = append(traceEvs, ev)
				}
				for idx := range trOut.FailurePoints {
					ev := newDiagnosisEvidence(i.ID, trOut.FailurePoints[idx].File, trOut.FailurePoints[idx].LineNumber, trOut.FailurePoints[idx].LineNumber, trOut.FailurePoints[idx].Content)
					trOut.FailurePoints[idx].EvidenceID = ev.ID
					traceEvs = append(traceEvs, ev)
				}
				if len(traceEvs) > 0 && j != nil {
					_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
						maxEv := job.Config.GetMaxEvidencePerJob()
						for _, ev := range traceEvs {
							if len(job.Evidence) < maxEv {
								job.Evidence = append(job.Evidence, ev)
							}
						}
						return nil
					})
					j.Evidence = append(j.Evidence, traceEvs...)
				}
				return json.Marshal(trOut)
			}
		} else if req.Name == "query_perf_hotspots" {
			var perfOut diagnosis.PerfHotspotResult
			if json.Unmarshal(respBytes, &perfOut) == nil && len(perfOut.TopFunctions) > 0 {
				topFn := perfOut.TopFunctions[0]
				evText := fmt.Sprintf("perf hotspot: %s (self=%.2f%%, total=%.2f%%, samples=%d) in %s", topFn.Name, topFn.SelfPercent, topFn.TotalPercent, topFn.SelfSamples, req.File)
				ev := newDiagnosisEvidence(i.ID, req.File, 1, 1, evText)
				perfOut.EvidenceID = ev.ID
				if j != nil {
					_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
						if len(job.Evidence) < 1000 {
							job.Evidence = append(job.Evidence, ev)
						}
						return nil
					})
					j.Evidence = append(j.Evidence, ev)
				}
				return json.Marshal(perfOut)
			}
		}
		return respBytes, nil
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
		var newEvs []model.DiagnosisEvidence
		for idx := range events {
			ev := newDiagnosisEvidence(i.ID, events[idx].File, events[idx].LineNumber, events[idx].LineNumber, events[idx].Content)
			events[idx].EvidenceID = ev.ID
			newEvs = append(newEvs, ev)
		}
		if len(newEvs) > 0 && j != nil {
			_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
				for _, ev := range newEvs {
					if len(job.Evidence) < 1000 {
						job.Evidence = append(job.Evidence, ev)
					}
				}
				return nil
			})
			j.Evidence = append(j.Evidence, newEvs...)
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
		var traceEvs []model.DiagnosisEvidence
		if traceRes != nil {
			for idx := range traceRes.Stages {
				ev := newDiagnosisEvidence(i.ID, traceRes.Stages[idx].File, traceRes.Stages[idx].LineNumber, traceRes.Stages[idx].LineNumber, traceRes.Stages[idx].Content)
				traceRes.Stages[idx].EvidenceID = ev.ID
				traceEvs = append(traceEvs, ev)
			}
			for idx := range traceRes.FailurePoints {
				ev := newDiagnosisEvidence(i.ID, traceRes.FailurePoints[idx].File, traceRes.FailurePoints[idx].LineNumber, traceRes.FailurePoints[idx].LineNumber, traceRes.FailurePoints[idx].Content)
				traceRes.FailurePoints[idx].EvidenceID = ev.ID
				traceEvs = append(traceEvs, ev)
			}
		}
		if len(traceEvs) > 0 && j != nil {
			_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
				maxEv := job.Config.GetMaxEvidencePerJob()
				for _, ev := range traceEvs {
					if len(job.Evidence) < maxEv {
						job.Evidence = append(job.Evidence, ev)
					}
				}
				return nil
			})
			j.Evidence = append(j.Evidence, traceEvs...)
		}
		return json.Marshal(traceRes)
	}
	if req.Name == "query_perf_hotspots" {
		if req.File == "" {
			return nil, errors.New("file is required for query_perf_hotspots")
		}
		if !diagnosis.IsFileAllowedForIssue(j, i, req.File) {
			return nil, errors.New("file outside assigned component scope")
		}
		base, err := filepath.EvalSymlinks(archive.ExtractPath)
		if err != nil {
			return nil, err
		}
		perfRes, err := diagnosis.QueryPerfHotspots(base, allowed, req.File, req.TopK, req.SortBy, req.Process)
		if err != nil {
			return nil, err
		}
		if perfRes != nil && len(perfRes.TopFunctions) > 0 {
			topFn := perfRes.TopFunctions[0]
			evText := fmt.Sprintf("perf hotspot: %s (self=%.2f%%, total=%.2f%%, samples=%d) in %s", topFn.Name, topFn.SelfPercent, topFn.TotalPercent, topFn.SelfSamples, req.File)
			ev := newDiagnosisEvidence(i.ID, req.File, 1, 1, evText)
			perfRes.EvidenceID = ev.ID
			if j != nil {
				_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
					if len(job.Evidence) < 1000 {
						job.Evidence = append(job.Evidence, ev)
					}
					return nil
				})
				j.Evidence = append(j.Evidence, ev)
			}
		}
		return json.Marshal(perfRes)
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
		var bundleKBItems []model.DiagnosticKnowledgeItem
		// 1. 优先从已注册并映射组件的 LogKB Bundle 资产执行混合检索（支持模板正则 + 词法 + TEI 向量 RRF）
		var squadAllowedComps []string
		targetComp := req.Component
		if j.Kind == "squad" && targetComp == "" {
			if i.Kind == "squad_member" && strings.TrimSpace(i.Component) != "" {
				targetComp = strings.TrimSpace(i.Component)
			} else {
				for _, b := range j.Config.Bindings {
					if b.Component != "" {
						squadAllowedComps = append(squadAllowedComps, b.Component)
					}
				}
			}
		}
		bundleHits := s.searchLogKBBundles(ctx, req.Query, targetComp, squadAllowedComps, req.Limit)
		for _, h := range bundleHits {
			suggestion := strings.Join(h.CandidateCauses, "; ")
			if len(h.VerifySteps) > 0 {
				if suggestion != "" {
					suggestion += " | 排查步骤: " + strings.Join(h.VerifySteps, "; ")
				} else {
					suggestion = "排查步骤: " + strings.Join(h.VerifySteps, "; ")
				}
			}
			if len(h.RecoverySignals) > 0 {
				if suggestion != "" {
					suggestion += " | 恢复信号: " + strings.Join(h.RecoverySignals, ", ")
				} else {
					suggestion = "恢复信号: " + strings.Join(h.RecoverySignals, ", ")
				}
			}
			services := append([]string{}, h.Components...)
			if h.RepoID != "" {
				services = append(services, h.RepoID)
			}
			if h.Module != "" {
				services = append(services, h.Module)
			}
			bundleKBItems = append(bundleKBItems, model.DiagnosticKnowledgeItem{
				Source:             "logkb",
				Key:                h.CardID,
				Title:              fmt.Sprintf("[%s] %s", h.BundleName, h.RawFormat),
				Content:            fmt.Sprintf("组件: %s | 源码: %s:%d (%s) | 触发条件: %s", strings.Join(h.Components, ","), h.SourceFile, h.StartLine, h.Symbol, h.DirectTrigger),
				ApplicableServices: services,
				KnowledgeVersion:   "logkb.card/v1",
				Suggestion:         suggestion,
			})
		}

		// 2. 兼容目录级静态 LogKB 卡片/包扫描
		var extraKB []model.DiagnosticKnowledgeItem
		kbPaths := []string{
			filepath.Join(s.cfg.DataDir, "logkb"),
			"tools/logkb/testdata",
			"../../tools/logkb/testdata",
		}
		for _, dir := range kbPaths {
			extraKB = append(extraKB, loadLogKBCardsFromDir(dir)...)
		}
		items, err := diagnosis.SearchDiagnosticKnowledge(rules, glossary, noiseRules, agentKnowledge, req.Query, req.Component, req.SoftwareVersion, req.ErrorCode, req.ConfigKey, req.Limit, extraKB...)
		if err != nil {
			return nil, err
		}
		if len(bundleKBItems) > 0 {
			seenKey := make(map[string]bool, len(bundleKBItems))
			merged := make([]model.DiagnosticKnowledgeItem, 0, len(bundleKBItems)+len(items))
			for _, it := range bundleKBItems {
				seenKey[it.Key] = true
				merged = append(merged, it)
			}
			for _, it := range items {
				if !seenKey[it.Key] {
					merged = append(merged, it)
				}
			}
			limit := req.Limit
			if limit <= 0 {
				limit = 10
			}
			if len(merged) > limit {
				merged = merged[:limit]
			}
			items = merged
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

func parseLogKBCardJSON(data []byte) (model.DiagnosticKnowledgeItem, bool) {
	var card struct {
		CardID          string   `json:"card_id"`
		RepoID          string   `json:"repo_id"`
		Module          string   `json:"module"`
		SourceCommit    string   `json:"source_commit"`
		ProductVersions []string `json:"product_versions"`
		Log             struct {
			RawFormat string `json:"raw_format"`
			Level     string `json:"level"`
		} `json:"log"`
		DirectTrigger struct {
			Text string `json:"text"`
		} `json:"direct_trigger"`
		CandidateCauses []struct {
			Description string `json:"description"`
		} `json:"candidate_causes"`
		RecoverySignals     []string `json:"recovery_signals"`
		RecoverySuggestions []string `json:"recovery_suggestions"`
	}
	if json.Unmarshal(data, &card) != nil || card.CardID == "" {
		return model.DiagnosticKnowledgeItem{}, false
	}
	suggestion := ""
	if len(card.CandidateCauses) > 0 {
		suggestion = card.CandidateCauses[0].Description
	}
	recovery := card.RecoverySignals
	if len(recovery) == 0 {
		recovery = card.RecoverySuggestions
	}
	if len(recovery) > 0 {
		if suggestion != "" {
			suggestion += "; 建议: " + strings.Join(recovery, ", ")
		} else {
			suggestion = strings.Join(recovery, ", ")
		}
	}
	return model.DiagnosticKnowledgeItem{
		Source:             "logkb",
		Key:                card.CardID,
		Title:              card.Log.RawFormat,
		Content:            fmt.Sprintf("[%s/%s] %s: %s", card.RepoID, card.Module, card.Log.RawFormat, card.DirectTrigger.Text),
		ApplicableServices: []string{card.RepoID, card.Module},
		ApplicableVersion:  card.SourceCommit,
		KnowledgeVersion:   "logkb.card/v1",
		Suggestion:         suggestion,
	}, true
}

func loadLogKBCardsFromJSONL(r io.Reader) []model.DiagnosticKnowledgeItem {
	var items []model.DiagnosticKnowledgeItem
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if item, ok := parseLogKBCardJSON(line); ok {
			items = append(items, item)
		}
	}
	return items
}

func loadLogKBCardsFromDir(dir string) []model.DiagnosticKnowledgeItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var items []model.DiagnosticKnowledgeItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		fullPath := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(name, ".json") && strings.Contains(name, "card"):
			if data, err := os.ReadFile(fullPath); err == nil {
				if item, ok := parseLogKBCardJSON(data); ok {
					items = append(items, item)
				}
			}
		case strings.HasSuffix(name, ".jsonl"):
			if f, err := os.Open(fullPath); err == nil {
				items = append(items, loadLogKBCardsFromJSONL(f)...)
				_ = f.Close()
			}
		case strings.HasSuffix(name, ".tar.gz"):
			if f, err := os.Open(fullPath); err == nil {
				if gz, gErr := gzip.NewReader(f); gErr == nil {
					tr := tar.NewReader(gz)
					for {
						hdr, tErr := tr.Next()
						if tErr != nil {
							break
						}
						if hdr.Typeflag == tar.TypeReg && strings.HasPrefix(hdr.Name, "cards/") && strings.HasSuffix(hdr.Name, ".jsonl") {
							items = append(items, loadLogKBCardsFromJSONL(tr)...)
						}
					}
					_ = gz.Close()
				}
				_ = f.Close()
			}
		}
	}
	return items
}

func isStructuredArchiveTool(name string) bool {
	switch name {
	case "list_metrics", "query_metrics", "resolve_entity", "query_event_timeline", "trace_request", "query_perf_hotspots", "search_diagnostic_knowledge":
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
		if req.ContextLines > 0 {
			cLines := req.ContextLines
			if cLines > 10 {
				cLines = 10
			}
			details["context_lines"] = cLines
			hitsByFile := make(map[string][]int64)
			for _, hit := range out.Hits {
				found := false
				for _, f := range allowed {
					if filepath.Clean(f) == filepath.Clean(hit.FilePath) {
						found = true
						break
					}
				}
				if found && hit.LineNumber >= 1 {
					hitsByFile[hit.FilePath] = append(hitsByFile[hit.FilePath], hit.LineNumber)
				}
			}
			for fPath, lineNums := range hitsByFile {
				sort.Slice(lineNums, func(a, b int) bool { return lineNums[a] < lineNums[b] })
				type interval struct {
					start int64
					end   int64
				}
				var intervals []interval
				for _, l := range lineNums {
					st := l - int64(cLines)
					if st < 1 {
						st = 1
					}
					ed := l + int64(cLines)
					if len(intervals) > 0 && st <= intervals[len(intervals)-1].end+1 {
						if ed > intervals[len(intervals)-1].end {
							intervals[len(intervals)-1].end = ed
						}
					} else {
						intervals = append(intervals, interval{start: st, end: ed})
					}
				}
				for _, iv := range intervals {
					cnt := int(iv.end - iv.start + 1)
					if cnt > 100 {
						cnt = 100
					}
					cLinesRead, _, _, _, rErr := s.readDiagnosisLineWindowWithDetails(ctx, archive, fPath, int(iv.start), cnt)
					if rErr == nil && len(cLinesRead) > 0 {
						ctxText := strings.Join(cLinesRead, "\n")
						if len(ctxText) <= 16000 {
							samples = append(samples, newDiagnosisEvidence(i.ID, fPath, iv.start, iv.start+int64(len(cLinesRead))-1, ctxText))
						}
					}
				}
			}
		} else {
			for _, hit := range out.Hits {
				found := false
				for _, f := range allowed {
					if filepath.Clean(f) == filepath.Clean(hit.FilePath) {
						found = true
						break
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
		}
	case "read_log_context":
		if req.File == "" || req.StartLine == 0 {
			return nil, errors.New("file and non-zero start_line required")
		}
		count := req.LineCount
		if count <= 0 || count > 100 {
			count = 100
		}
		lines, more, actualStart, totalLines, e := s.readDiagnosisLineWindowWithDetails(ctx, archive, req.File, req.StartLine, count)
		if e != nil {
			return nil, e
		}
		text := strings.Join(lines, "\n")
		if len(text) > 64000 {
			return nil, errors.New("log context exceeds 64 KiB; use search")
		}
		if len(lines) > 0 {
			samples = append(samples, newDiagnosisEvidence(i.ID, req.File, int64(actualStart), int64(actualStart+len(lines)-1), text))
		}
		coverage = fmt.Sprintf("window %d lines; has_more=%t", len(lines), more)
		details["has_more"] = more
		details["actual_start_line"] = actualStart
		if totalLines > 0 {
			details["total_lines"] = totalLines
		}
		if more {
			details["next_start_line"] = actualStart + len(lines)
		}
	case "read_log_by_time":
		targetFile := req.File
		if targetFile == "" && req.Entity != "" {
			base, bErr := filepath.EvalSymlinks(archive.ExtractPath)
			if bErr == nil {
				res := diagnosis.ResolveEntity(base, allowed, req.Entity)
				if len(res.Candidates) > 0 && len(res.Candidates[0].RelevantFiles) > 0 {
					targetFile = res.Candidates[0].RelevantFiles[0]
				}
			}
		}
		if targetFile == "" {
			return nil, errors.New("file or valid entity required for read_log_by_time")
		}
		found := false
		for _, f := range allowed {
			if f == targetFile {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("file outside assigned component scope")
		}
		if strings.TrimSpace(req.Timestamp) == "" {
			return nil, errors.New("timestamp is required for read_log_by_time")
		}
		winSec := req.WindowSec
		if winSec <= 0 {
			winSec = 30
		} else if winSec > 300 {
			winSec = 300
		}
		limit := req.Limit
		if limit <= 0 {
			limit = 50
		} else if limit > 100 {
			limit = 100
		}
		if s.isRemoteStorageArchive(archive) {
			respBytes, err := s.forwardStructuredQueryToWorker(ctx, archive, "read_log_by_time", allowed, req)
			if err != nil {
				return nil, err
			}
			var resMap map[string]any
			if err := json.Unmarshal(respBytes, &resMap); err != nil {
				return nil, err
			}
			details = resMap
			lines, _ := resMap["lines"].([]any)
			startLine, _ := resMap["start_line"].(float64)
			var strLines []string
			for _, l := range lines {
				if s, ok := l.(string); ok {
					strLines = append(strLines, s)
				}
			}
			text := strings.Join(strLines, "\n")
			if len(strLines) > 0 {
				samples = append(samples, newDiagnosisEvidence(i.ID, targetFile, int64(startLine), int64(startLine)+int64(len(strLines))-1, text))
			}
			coverage = fmt.Sprintf("read %d lines around timestamp %s; time_diff=%vms", len(strLines), req.Timestamp, resMap["time_diff_ms"])
			break
		}
		timeRes, tErr := s.readLogByTime(ctx, archive, targetFile, req.Timestamp, req.Query, winSec, limit, i.ID)
		if tErr != nil {
			return nil, tErr
		}
		samples = append(samples, timeRes.Evidence...)
		details["resolved_file"] = targetFile
		details["target_timestamp"] = req.Timestamp
		details["window_sec"] = winSec
		details["matched_count"] = len(timeRes.Lines)
		if timeRes.ClockSkewHint != "" {
			details["clock_skew_hint"] = timeRes.ClockSkewHint
		}
		coverage = fmt.Sprintf("time window ±%ds centered at %s; returned %d lines", winSec, req.Timestamp, len(timeRes.Lines))
	case "aggregate_log_pattern":
		if strings.TrimSpace(req.Pattern) == "" {
			return nil, errors.New("pattern is required for aggregate_log_pattern")
		}
		var targetFiles []string
		if req.File != "" {
			found := false
			for _, f := range allowed {
				if f == req.File {
					found = true
					break
				}
			}
			if !found {
				return nil, errors.New("file outside assigned component scope")
			}
			targetFiles = []string{req.File}
		} else {
			targetFiles = allowed
			if len(targetFiles) > 100 {
				targetFiles = targetFiles[:100]
			}
		}

		if s.isRemoteStorageArchive(archive) {
			respBytes, err := s.forwardStructuredQueryToWorker(ctx, archive, "aggregate_log_pattern", allowed, req)
			if err != nil {
				return nil, err
			}
			var resMap map[string]any
			if err := json.Unmarshal(respBytes, &resMap); err != nil {
				return nil, err
			}
			details = resMap
			if groups, ok := resMap["groups"].([]any); ok {
				for _, gRaw := range groups {
					if grpMap, ok := gRaw.(map[string]any); ok {
						sFile, _ := grpMap["sample_file"].(string)
						sLine, _ := grpMap["sample_line"].(float64)
						sContent, _ := grpMap["sample_content"].(string)
						if sFile != "" && sLine > 0 && sContent != "" {
							ev := newDiagnosisEvidence(i.ID, sFile, int64(sLine), int64(sLine), sContent)
							samples = append(samples, ev)
							grpMap["sample_evidence_id"] = ev.ID
						}
					}
				}
			}
			coverage = fmt.Sprintf("scanned %v lines, %v matches across %v groups on worker", resMap["lines_scanned"], resMap["total_matches"], resMap["group_count"])
			break
		}

		base, bErr := filepath.EvalSymlinks(archive.ExtractPath)
		if bErr != nil {
			return nil, bErr
		}
		var fullPaths []string
		for _, f := range targetFiles {
			fullPaths = append(fullPaths, filepath.Join(base, f))
		}

		aggRes, aggErr := logdata.AggregateLogPattern(ctx, fullPaths, targetFiles, req.Pattern, req.GroupBy, req.MetricField, req.StartTime, req.EndTime, req.Limit)
		if aggErr != nil {
			return nil, aggErr
		}

		for idx := range aggRes.Groups {
			grp := &aggRes.Groups[idx]
			if grp.SampleContent != "" && grp.SampleLine > 0 {
				ev := newDiagnosisEvidence(i.ID, grp.SampleFile, grp.SampleLine, grp.SampleLine, grp.SampleContent)
				samples = append(samples, ev)
				grp.EvidenceID = ev.ID
			}
			if grp.MaxValContent != "" && grp.MaxValLine > 0 && (grp.MaxValLine != grp.SampleLine || grp.MaxValFile != grp.SampleFile) {
				maxEv := newDiagnosisEvidence(i.ID, grp.MaxValFile, grp.MaxValLine, grp.MaxValLine, grp.MaxValContent)
				samples = append(samples, maxEv)
				grp.MaxValEvidenceID = maxEv.ID
			} else if grp.MaxValContent != "" && grp.EvidenceID != "" {
				grp.MaxValEvidenceID = grp.EvidenceID
			}
		}

		details["pattern"] = req.Pattern
		details["group_by"] = req.GroupBy
		details["metric_field"] = req.MetricField
		details["files_scanned"] = aggRes.FilesScanned
		details["lines_scanned"] = aggRes.LinesScanned
		details["total_matches"] = aggRes.TotalMatches
		details["groups"] = aggRes.Groups
		coverage = fmt.Sprintf("scanned %d files (%d lines), matched %d events across %d groups", aggRes.FilesScanned, aggRes.LinesScanned, aggRes.TotalMatches, len(aggRes.Groups))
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

type readLogByTimeResult struct {
	Lines         []string
	Evidence      []model.DiagnosisEvidence
	ClockSkewHint string
}

func (s *Server) readLogByTime(ctx context.Context, archive *model.LogArchive, relPath, timestampStr, query string, windowSec, limit int, issueID string) (*readLogByTimeResult, error) {
	parsedTarget, ok := logdata.ParseTimestamp(timestampStr, time.UTC)
	if !ok {
		return nil, fmt.Errorf("invalid timestamp format: %q", timestampStr)
	}

	winDuration := time.Duration(windowSec) * time.Second
	lower := parsedTarget.Add(-winDuration)
	upper := parsedTarget.Add(winDuration)

	qLower := strings.ToLower(strings.TrimSpace(query))

	type matchedEntry struct {
		lineNum int64
		content string
		t       time.Time
	}
	var inWindow []matchedEntry
	var nearestTime time.Time
	var nearestDiff time.Duration = 1000 * time.Hour

	startLine := 1
	pageSize := 1000
	maxScanLines := 50000

	for startLine <= maxScanLines {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lines, more, actualStart, _, err := s.readDiagnosisLineWindowWithDetails(ctx, archive, relPath, startLine, pageSize)
		if err != nil {
			return nil, err
		}
		if len(lines) == 0 {
			break
		}

		for idx, line := range lines {
			curLineNum := int64(actualStart + idx)
			tLine, hasT := logdata.ParseTimestamp(line, time.UTC)
			if hasT {
				diff := tLine.Sub(parsedTarget)
				if diff < 0 {
					diff = -diff
				}
				if diff < nearestDiff {
					nearestDiff = diff
					nearestTime = tLine
				}

				if (tLine.Equal(lower) || tLine.After(lower)) && (tLine.Equal(upper) || tLine.Before(upper)) {
					if qLower == "" || strings.Contains(strings.ToLower(line), qLower) {
						inWindow = append(inWindow, matchedEntry{lineNum: curLineNum, content: line, t: tLine})
						if len(inWindow) >= limit {
							break
						}
					}
				}
			}
		}

		if len(inWindow) >= limit || !more {
			break
		}
		startLine += len(lines)
	}

	result := &readLogByTimeResult{}
	for _, m := range inWindow {
		result.Lines = append(result.Lines, fmt.Sprintf("L%d: %s", m.lineNum, m.content))
	}

	if len(inWindow) > 0 {
		startL := inWindow[0].lineNum
		endL := inWindow[len(inWindow)-1].lineNum
		var contentLines []string
		for _, m := range inWindow {
			contentLines = append(contentLines, m.content)
		}
		result.Evidence = append(result.Evidence, newDiagnosisEvidence(issueID, relPath, startL, endL, strings.Join(contentLines, "\n")))
	} else if !nearestTime.IsZero() {
		skewSec := int(nearestTime.Sub(parsedTarget).Seconds())
		direction := "+"
		if skewSec < 0 {
			direction = "-"
			skewSec = -skewSec
		}
		result.ClockSkewHint = fmt.Sprintf("窗口 ±%ds 内无匹配日志；检测到最临近日志时间为 %s (时钟偏移 %s%ds)，建议增大 window_sec 或核查节点时钟同步", windowSec, nearestTime.Format("2006-01-02 15:04:05"), direction, skewSec)
	}

	return result, nil
}
