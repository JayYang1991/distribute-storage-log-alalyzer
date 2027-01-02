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
	"strings"
	"time"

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
	if iss := diagnosis.Issue(j, r.IssueID); diagnosis.IsReporterIssue(iss) {
		if !diagnosis.IsReporterToolAllowed(req.Name) && req.Name != "read_skill" && req.Name != "read_skill_file" && req.Name != "submit_analysis_artifact" {
			return nil, fmt.Errorf("reporter stage forbids tool %q (read-only + artifact submit only)", req.Name)
		}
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
		return s.diagnosisToolReadResult(jobID, r.IssueID, req)
	}
	if req.Name == "read_skill" || req.Name == "read_skill_file" {
		issue := diagnosis.Issue(j, r.IssueID)
		return s.diagnosisSkillTool(j, issue, req)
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
	if req.Name == "submit_analysis_artifact" {
		desc := strings.TrimSpace(req.Description)
		if desc == "" {
			desc = strings.TrimSpace(req.Summary)
		}
		content := req.Content
		if content == "" && req.Script != "" {
			content = req.Script
		}
		if strings.TrimSpace(req.Filename) == "" {
			return nil, errors.New("filename is required for submit_analysis_artifact")
		}
		if content == "" {
			return nil, errors.New("content is required when calling submit_analysis_artifact via builtin gateway")
		}
		art, aErr := s.createDirectTaskArtifact(j, runID, r.IssueID, runtime, model.TaskOutputFileSpec{
			Filename:        req.Filename,
			FileType:        req.FileType,
			Description:     desc,
			Content:         content,
			ContentEncoding: req.ContentEncoding,
		}, req.SourceMaterialization, req.Script)
		if aErr != nil {
			return nil, aErr
		}
		return json.Marshal(map[string]interface{}{
			"artifact_id":        art.ID,
			"artifact":           art,
			"filename":           art.Filename,
			"file_type":          art.FileType,
			"description":        art.Description,
			"size_bytes":         art.SizeBytes,
			"sha256":             art.SHA256,
			"download_url":       art.DownloadURL,
			"share_download_url": art.ShareDownloadURL,
			"status":             "finalized",
		})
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
	if isCollabOrBlackboardTool(req.Name) {
		return s.diagnosisToolCollabAndBlackboard(jobID, runID, runtime, i, req)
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
	files, archive, allowed, err := s.diagnosisToolCollectAllowedFiles(ctx, u, j, i)
	if err != nil {
		return nil, err
	}
	scopeFiles := append([]string{}, allowed...)
	switch req.Name {
	case "plan_log_analysis":
		return diagnosisToolPlanLogAnalysis(j, i, files, req)
	case "run_log_analysis", "export_match_results", "query_analysis_results":
		return s.runFullLogTool(ctx, j, *i, runID, runtime, req)
	case "get_archive_version":
		return s.diagnosisToolGetArchiveVersion(j)
	case "list_chat_media":
		return s.diagnosisToolListChatMedia(ctx, archive, budgetWarning)
	case "read_chat_image":
		return s.diagnosisToolReadChatImage(ctx, archive, req.ImageID, budgetWarning)
	case "list_directory", "find_files":
		return diagnosisFileCatalog(req, allowed, files)
	case "find_evidence":
		return diagnosisToolFindEvidence(j, i, allowed, req)
	case "get_analysis_coverage":
		return diagnosisToolGetAnalysisCoverage(j, allowed, req)
	case "discover_baselines":
		return s.diagnosisToolDiscoverBaselines(u, j, budgetWarning)
	case "compare_baseline":
		return s.diagnosisToolCompareBaseline(ctx, u, j, i, req, budgetWarning)
	case "request_additional_evidence":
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
	case "list_component_logs":
		if len(allowed) > 512 {
			return nil, errors.New("legacy listing exceeds 512 files; use paged list_directory or find_files")
		}
		return json.Marshal(map[string]interface{}{"files": allowed, "coverage": "catalog only; files not yet fully analyzed"})
	}
	if isStructuredArchiveTool(req.Name) {
		return s.structuredArchiveTool(ctx, j, i, archive, allowed, req, budgetWarning)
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
	samples, err = s.diagnosisToolPersistEvidenceAndCoverage(jobID, runID, runtime, j, i, req, allowed, samples, stats, details)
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
		if s.httpClient != nil && s.httpClient.Transport != nil {
			client.Transport = s.httpClient.Transport
		}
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
