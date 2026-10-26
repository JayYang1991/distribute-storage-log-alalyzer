package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func (s *Server) logAnalysisDir() string {
	return filepath.Join(filepath.Dir(s.materializationDataPath("analysis")), "analysis-results")
}
func (s *Server) runFullLogTool(ctx context.Context, j *model.DiagnosisJob, issue model.DiagnosisIssue, runID, runtime string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	if req.Name == "export_match_results" {
		for _, record := range j.LogAnalyses {
			if record.ID == req.ID && diagnosis.IsFileAllowedForIssue(j, &issue, record.File) {
				return json.Marshal(map[string]any{"analysis_id": record.ID, "result_key": record.ResultKey, "match_count": record.Result.MatchCount, "result_set_complete": record.Result.ResultSetComplete, "download_api": fmt.Sprintf("/api/diagnosis/jobs/%s/log-analyses/%s/content", j.ID, record.ID)})
			}
		}
		return nil, errors.New("unknown or unauthorized analysis ID")
	}
	if !diagnosis.IsFileAllowedForIssue(j, &issue, req.File) || req.File == "" {
		return nil, errors.New("exact authorized file required")
	}
	opts, e := logdata.BoundOptions(logdata.ScanOptions{Query: req.Query, Terms: req.Terms, Operator: req.Operator, Regex: req.IsRegex, CaseSensitive: req.CaseSensitive, WholeWord: req.WholeWord, Level: req.Level, StartTime: req.StartTime, EndTime: req.EndTime, Timezone: req.Timezone}, j.WindowStart, j.WindowEnd)
	if e != nil {
		return nil, e
	}
	a, e := s.store.GetArchive(j.ArchiveID)
	if e != nil {
		return nil, e
	}
	record := model.LogAnalysisRecord{ID: diagnosis.ID("analysis-"), IssueID: issue.ID, RunID: runID, File: req.File, Execution: "platform", CreatedAt: time.Now().UTC()}
	if a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary" {
		payload, _ := json.Marshal(map[string]any{"extract_path": a.ExtractPath, "file": req.File, "scope": j.Owner + "/" + j.ArchiveID, "options": opts})
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/tasks/log-analysis", a.StorageNodeIP, a.StorageNodePort)
		request, e := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(payload))
		if e != nil {
			return nil, e
		}
		request.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, e := client.Do(request)
		if e != nil {
			return nil, e
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			detail, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			return nil, fmt.Errorf("Worker full analysis failed: HTTP %d %s", response.StatusCode, detail)
		}
		if e = json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&record); e != nil {
			return nil, e
		}
		if _, e = logdata.ResultPath(s.logAnalysisDir(), record.ResultKey); e != nil {
			return nil, e
		}
		request, e = http.NewRequestWithContext(ctx, "GET", endpoint+"?id="+url.QueryEscape(record.ResultKey), nil)
		if e != nil {
			return nil, e
		}
		request.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		data, e := client.Do(request)
		if e != nil {
			return nil, e
		}
		defer data.Body.Close()
		if data.StatusCode != 200 {
			return nil, errors.New("Worker result dataset unavailable")
		}
		if e = s.saveAnalysisDataset(ctx, record.ResultKey, data.Body, record.Result); e != nil {
			return nil, e
		}
	} else {
		source, hash, _, version, e := s.stageLargeLog(ctx, a, req.File, j.Owner)
		if e != nil {
			return nil, e
		}
		record.SourceVersion = version
		result, path, e := logdata.RunCached(ctx, source, s.logAnalysisDir(), j.Owner+"/"+j.ArchiveID+"/"+req.File+"/"+hash, opts)
		if e != nil {
			return nil, e
		}
		record.Result = result
		record.ResultKey = filepath.Base(path[:len(path)-len(".jsonl")])
	}
	record.DatasetAvailable = true
	if e = s.recordLogAnalysis(j.ID, runID, runtime, &record); e != nil {
		return nil, e
	}
	return compactLogAnalysis(record)
}
func compactLogAnalysis(record model.LogAnalysisRecord) (json.RawMessage, error) {
	result := record.Result
	if len(result.Clusters) > 8 {
		result.Clusters = result.Clusters[:8]
	}
	if len(result.Preview) > 20 {
		result.Preview = result.Preview[:20]
	}
	result.Histogram = nil
	result.Traces = nil
	return json.Marshal(map[string]any{"analysis_id": record.ID, "file": record.File, "execution": record.Execution, "summary": result, "full_result_key": record.ResultKey, "notice": "Preview is bounded; full JSONL includes every matching parseable record. Counts and coverage apply only to options/scope. Local reports are not independently verified until platform analysis matches. Cite registered raw evidence, not this summary."})
}
func (s *Server) recordLogAnalysis(jobID, runID, runtime string, record *model.LogAnalysisRecord) error {
	return s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(j, runID, runtime, time.Now()); e != nil {
			return e
		}
		if len(j.LogAnalyses) >= 64 {
			return errors.New("analysis history budget reached; reuse existing analysis IDs")
		}
		j.LogAnalyses = append(j.LogAnalyses, *record)
		r := record.Result
		j.CoverageRecords = append(j.CoverageRecords, model.AnalysisCoverageRecord{File: record.File, Tool: "run_log_analysis/" + record.Execution, StartTime: r.Options.StartTime, EndTime: r.Options.EndTime, LinesScanned: r.LinesScanned, Hits: r.MatchCount, Sampled: int64(len(r.Preview)), Truncated: !r.MatchCountExact, NoTimestampCount: r.ExcludedNoTimestamp, LastScannedAt: time.Now().UTC()})
		diagnosis.Event(j, record.IssueID, "log.analysis", fmt.Sprintf("%s %s: scanned=%d bytes, matches=%d, scan_complete=%t exact=%t cache_hit=%t", record.Execution, record.File, r.BytesScanned, r.MatchCount, r.ScanComplete, r.MatchCountExact, r.CacheHit))
		return nil
	})
}

var analysisDatasetMu sync.Mutex

func (s *Server) saveAnalysisDataset(ctx context.Context, key string, input io.Reader, result logdata.ScanResult) error {
	analysisDatasetMu.Lock()
	defer analysisDatasetMu.Unlock()
	path, e := logdata.ResultPath(s.logAnalysisDir(), key)
	if e != nil {
		return e
	}
	if e = logdata.Reserve(s.logAnalysisDir(), result.ResultBytes); e != nil {
		return e
	}
	out, e := os.OpenFile(path+".upload", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	n, e := io.Copy(logdata.BudgetWriter(out, s.logAnalysisDir(), result.ResultBytes+1), logdata.ContextReader{Ctx: ctx, Reader: io.LimitReader(input, result.ResultBytes+1)})
	ce := out.Close()
	if e == nil {
		e = ce
	}
	if e != nil || n != result.ResultBytes {
		_ = os.Remove(path + ".upload")
		return fmt.Errorf("incomplete analysis dataset: %d/%d: %v", n, result.ResultBytes, e)
	}
	// Hash-verified publication uses the same streaming helper as input data.
	if !verifyLogDataset(path+".upload", result.ResultSHA256) {
		_ = os.Remove(path + ".upload")
		return errors.New("analysis dataset hash mismatch")
	}
	return os.Rename(path+".upload", path)
}

func verifyLogDataset(path, expected string) bool {
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, e = io.Copy(h, f)
	return e == nil && hex.EncodeToString(h.Sum(nil)) == expected
}
