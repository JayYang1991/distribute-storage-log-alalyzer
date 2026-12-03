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
	"unicode/utf8"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

func (s *Server) diagnosisTool(ctx context.Context, jobID, runID, runtime string, req diagnosis.ToolRequest) (output json.RawMessage, toolErr error) {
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
	var operationKey, savedResultRef string
	if managedMutation(req.Name) {
		op, acquired, e := s.beginManagedOperation(jobID, r.IssueID, runID, runtime, req)
		if e != nil {
			return nil, e
		}
		if !acquired {
			return s.replayManagedOperation(jobID, r.IssueID, op.ResultRef)
		}
		operationKey = op.Key
		defer func() {
			operationError := ""
			if toolErr != nil {
				operationError = toolErr.Error()
			}
			// These Manager mutations use atomic bbolt callbacks. A rejected callback
			// has no committed effect; a receipt persistence failure is uncertain.
			rejected := toolErr != nil && !aicontext.IsPersistence(toolErr)
			if e := s.store.FinishContextOperation(jobID, operationKey, runID, savedResultRef, operationError, rejected, s.operationValidator(runID, runtime, r.IssueID)); e != nil {
				output = nil
				toolErr = fmt.Errorf("%w: operation journal completion: %v", aicontext.ErrPersistence, e)
			}
		}()
	}
	if req.Name == "read_tool_result" {
		result, e := s.store.ReadContextResult(jobID, r.IssueID, req.ID)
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
		return json.Marshal(map[string]any{"result_ref": req.ID, "content": string(result.Content[offset:end]), "next_offset": end, "has_more": end < len(result.Content), "total_bytes": len(result.Content)})
	}
	{
		defer func() {
			request, _ := json.Marshal(req)
			receipt := model.DiagnosisToolReceipt{RunID: runID, Tool: req.Name, Request: string(request), Result: string(output)}
			if toolErr != nil {
				receipt.Error = toolErr.Error()
			}
			if len(receipt.Result) > 16000 {
				receipt.Result = receipt.Result[:16000]
				receipt.Truncated = true
			}
			saveErr := s.store.SaveContextResult(jobID, store.ContextResult{IssueID: r.IssueID, Tool: req.Name, Request: string(request), Content: output}, func(job *model.DiagnosisJob, resultID string) error {
				receipt.ResultRef = resultID
				savedResultRef = resultID
				run, e := diagnosis.ActiveRun(job, runID, runtime, time.Now())
				if e != nil {
					return e
				}
				issue := diagnosis.Issue(job, run.IssueID)
				issue.ToolReceipts = append(issue.ToolReceipts, receipt)
				if len(issue.ToolReceipts) > 20 {
					issue.ToolReceipts = issue.ToolReceipts[len(issue.ToolReceipts)-20:]
				}
				return nil
			})
			if saveErr != nil {
				output = nil
				toolErr = fmt.Errorf("%w: %v", aicontext.ErrPersistence, saveErr)
			} else if toolErr == nil {
				var object map[string]json.RawMessage
				if json.Unmarshal(output, &object) == nil && object != nil {
					object["_result_ref"], _ = json.Marshal(savedResultRef)
					output, _ = json.Marshal(object)
				}
			}
		}()
	}
	if j.Kind == "squad" {
		issue := diagnosis.Issue(j, r.IssueID)
		if req.Name == "list_tools" || (req.Name != "search_diagnostic_knowledge" && diagnosis.FindTool(diagnosis.SquadToolCatalog(), req.Name) != nil) {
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
	if req.Name == "search_diagnostic_knowledge" {
		return s.structuredArchiveTool(ctx, j, i, nil, nil, req, budgetWarning)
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

	if req.Name == "run_log_analysis" || req.Name == "export_match_results" || req.Name == "query_analysis_results" {
		return s.runFullLogTool(ctx, j, *i, runID, runtime, req)
	}
	if req.Name == "get_archive_version" {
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
	if isStructuredArchiveTool(req.Name) {
		return s.structuredArchiveTool(ctx, j, i, archive, allowed, req, budgetWarning)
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
		curLines, _, err := s.readDiagnosisLineWindow(ctx, curArch, req.File, 1, 20000)
		if err != nil {
			return nil, fmt.Errorf("read current file %q: %w", req.File, err)
		}
		baseLines, _, err := s.readDiagnosisLineWindow(ctx, baselineArch, req.BaselineFile, 1, 20000)
		if err != nil {
			return nil, fmt.Errorf("read baseline file %q: %w", req.BaselineFile, err)
		}
		diffRes, err := diagnosis.CompareBaselineLines(curLines, baseLines, req.File, req.BaselineFile, j, i)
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
	probe, err := s.archiveEvidenceTool(ctx, j, i, u, archive, req, allowed, scopeFiles, files)
	if err != nil {
		return nil, err
	}
	samples, stats, details, coverage := probe.Samples, probe.Stats, probe.Details, probe.Coverage
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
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
	lines, more, _, _, err := s.readDiagnosisLineWindowWithDetails(ctx, a, file, start, count)
	return lines, more, err
}

func (s *Server) readDiagnosisLineWindowWithDetails(ctx context.Context, a *model.LogArchive, file string, start, count int) ([]string, bool, int, int64, error) {
	if count < 1 || count > 20000 {
		return nil, false, start, 0, errors.New("line window must contain 1..20000 lines")
	}
	if a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary" {
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%d&limit=%d", a.StorageNodeIP, a.StorageNodePort, url.QueryEscape(file), url.QueryEscape(a.ExtractPath), start, count)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, false, start, 0, err
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.controlClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, false, start, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, false, start, 0, fmt.Errorf("worker read failed: HTTP %d", resp.StatusCode)
		}
		var out struct {
			Lines      []string `json:"lines"`
			HasMore    bool     `json:"has_more"`
			StartLine  int      `json:"start_line"`
			TotalLines int64    `json:"total_lines"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&out)
		actualStart := out.StartLine
		if actualStart == 0 {
			actualStart = start
		}
		return out.Lines, out.HasMore, actualStart, out.TotalLines, err
	}
	base, err := filepath.EvalSymlinks(a.ExtractPath)
	if err != nil {
		return nil, false, start, 0, err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, file))
	if err != nil {
		return nil, false, start, 0, err
	}
	if !model.IsSafeSubpath(base, full) {
		return nil, false, start, 0, errors.New("unsafe log path")
	}
	lines, more, actualStart, total, err := worker.ReadFileLinesWithIndexAndStart(full, start, count)
	return lines, more, actualStart, total, err
}
