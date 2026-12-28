package manager

import (
	"bufio"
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
	"regexp"
	"sort"
	"strings"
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
	if req.Name == "query_analysis_results" {
		return s.queryAnalysisResults(ctx, j, issue, runID, runtime, req)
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
		if s.httpClient != nil && s.httpClient.Transport != nil {
			client.Transport = s.httpClient.Transport
		}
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
	if updated, err := s.store.GetDiagnosis(j.ID); err == nil && updated != nil {
		j.Evidence = updated.Evidence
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
		for idx := range record.Result.Preview {
			m := &record.Result.Preview[idx]
			if m.Line > 0 && m.Content != "" {
				ev := newDiagnosisEvidence(record.IssueID, record.File, m.Line, m.Line, m.Content)
				m.EvidenceID = ev.ID
				if len(j.Evidence) < 1000 {
					j.Evidence = append(j.Evidence, ev)
				}
			}
		}
		for idx := range record.Result.Clusters {
			cl := &record.Result.Clusters[idx]
			if cl.First.Line > 0 && cl.First.Content != "" {
				ev := newDiagnosisEvidence(record.IssueID, record.File, cl.First.Line, cl.First.Line, cl.First.Content)
				cl.First.EvidenceID = ev.ID
				if len(j.Evidence) < 1000 {
					j.Evidence = append(j.Evidence, ev)
				}
			}
			if cl.Last.Line > 0 && cl.Last.Content != "" && cl.Last.Line != cl.First.Line {
				ev := newDiagnosisEvidence(record.IssueID, record.File, cl.Last.Line, cl.Last.Line, cl.Last.Content)
				cl.Last.EvidenceID = ev.ID
				if len(j.Evidence) < 1000 {
					j.Evidence = append(j.Evidence, ev)
				}
			}
		}
		j.LogAnalyses = append(j.LogAnalyses, *record)
		r := record.Result
		j.CoverageRecords = append(j.CoverageRecords, model.AnalysisCoverageRecord{File: record.File, Tool: "run_log_analysis/" + record.Execution, StartTime: r.Options.StartTime, EndTime: r.Options.EndTime, LinesScanned: r.LinesScanned, Hits: r.MatchCount, Sampled: int64(len(r.Preview)), Truncated: !r.MatchCountExact, NoTimestampCount: r.ExcludedNoTimestamp, LastScannedAt: time.Now().UTC()})
		diagnosis.Event(j, record.IssueID, "log.analysis", fmt.Sprintf("%s %s: scanned=%d bytes, matches=%d, scan_complete=%t exact=%t cache_hit=%t", record.Execution, record.File, r.BytesScanned, r.MatchCount, r.ScanComplete, r.MatchCountExact, r.CacheHit))
		return nil
	})
}

var analysisDatasetKeyedMu keyedMutex

func (s *Server) saveAnalysisDataset(ctx context.Context, key string, input io.Reader, result logdata.ScanResult) error {
	path, e := logdata.ResultPath(s.logAnalysisDir(), key)
	if e != nil {
		return e
	}
	unlock := analysisDatasetKeyedMu.Lock(path)
	defer unlock()
	if e = logdata.Reserve(s.logAnalysisDir(), result.ResultBytes); e != nil {
		return e
	}
	tmpPath := path + ".upload"
	out, e := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	h := sha256.New()
	bw := logdata.BudgetWriter(out, s.logAnalysisDir(), result.ResultBytes+1)
	n, e := io.Copy(io.MultiWriter(bw, h), logdata.ContextReader{Ctx: ctx, Reader: io.LimitReader(input, result.ResultBytes+1)})
	ce := out.Close()
	if e == nil {
		e = ce
	}
	if e != nil || n != result.ResultBytes {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("incomplete analysis dataset: %d/%d: %v", n, result.ResultBytes, e)
	}
	if hex.EncodeToString(h.Sum(nil)) != result.ResultSHA256 {
		_ = os.Remove(tmpPath)
		return errors.New("analysis dataset hash mismatch")
	}
	return os.Rename(tmpPath, path)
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

func (s *Server) queryAnalysisResults(ctx context.Context, j *model.DiagnosisJob, issue model.DiagnosisIssue, runID, runtime string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	if req.ID == "" {
		return nil, errors.New("analysis ID required")
	}
	var record *model.LogAnalysisRecord
	for idx := range j.LogAnalyses {
		if j.LogAnalyses[idx].ID == req.ID {
			if diagnosis.IsFileAllowedForIssue(j, &issue, j.LogAnalyses[idx].File) {
				record = &j.LogAnalyses[idx]
			}
			break
		}
	}
	if record == nil {
		return nil, errors.New("unknown or unauthorized analysis ID")
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "matches"
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	switch mode {
	case "histogram":
		hist := record.Result.Histogram
		if hist == nil {
			hist = map[string]int64{}
		}
		qLower := strings.ToLower(strings.TrimSpace(req.Query))
		resHist := make(map[string]int64)
		for k, v := range hist {
			if qLower == "" || strings.Contains(strings.ToLower(k), qLower) {
				resHist[k] = v
			}
		}
		return json.Marshal(map[string]any{
			"analysis_id":   record.ID,
			"file":          record.File,
			"mode":          "histogram",
			"total_buckets": len(resHist),
			"histogram":     resHist,
		})

	case "traces":
		traces := record.Result.Traces
		if traces == nil {
			traces = map[string]int64{}
		}
		type traceItem struct {
			TraceID string `json:"trace_id"`
			Count   int64  `json:"count"`
		}
		var traceList []traceItem
		qLower := strings.ToLower(strings.TrimSpace(req.Query))
		for k, v := range traces {
			if qLower == "" || strings.Contains(strings.ToLower(k), qLower) {
				traceList = append(traceList, traceItem{TraceID: k, Count: v})
			}
		}
		sort.Slice(traceList, func(i, j int) bool {
			if traceList[i].Count != traceList[j].Count {
				return traceList[i].Count > traceList[j].Count
			}
			return traceList[i].TraceID < traceList[j].TraceID
		})
		total := len(traceList)
		hasMore := false
		paged := []traceItem{}
		if offset < total {
			end := offset + limit
			if end >= total {
				end = total
			} else {
				hasMore = true
			}
			paged = traceList[offset:end]
		}
		return json.Marshal(map[string]any{
			"analysis_id": record.ID,
			"file":        record.File,
			"mode":        "traces",
			"total":       total,
			"offset":      offset,
			"limit":       limit,
			"has_more":    hasMore,
			"traces":      paged,
		})

	case "clusters":
		clusters := record.Result.Clusters
		var filtered []logdata.LogCluster
		qLower := strings.ToLower(strings.TrimSpace(req.Query))
		lvlUpper := strings.ToUpper(strings.TrimSpace(req.Level))
		for _, c := range clusters {
			if lvlUpper != "" && lvlUpper != "ALL" {
				if strings.ToUpper(c.First.Level) != lvlUpper && strings.ToUpper(c.Last.Level) != lvlUpper {
					continue
				}
			}
			if qLower != "" {
				if !strings.Contains(strings.ToLower(c.Template), qLower) &&
					!strings.Contains(strings.ToLower(c.First.Content), qLower) &&
					!strings.Contains(strings.ToLower(c.Last.Content), qLower) {
					continue
				}
			}
			filtered = append(filtered, c)
		}
		sort.Slice(filtered, func(i, j int) bool {
			return filtered[i].Count > filtered[j].Count
		})
		total := len(filtered)
		hasMore := false
		paged := []logdata.LogCluster{}
		if offset < total {
			end := offset + limit
			if end >= total {
				end = total
			} else {
				hasMore = true
			}
			paged = filtered[offset:end]
		}
		return json.Marshal(map[string]any{
			"analysis_id": record.ID,
			"file":        record.File,
			"mode":        "clusters",
			"total":       total,
			"offset":      offset,
			"limit":       limit,
			"has_more":    hasMore,
			"clusters":    paged,
		})

	case "matches":
		path, err := logdata.ResultPath(s.logAnalysisDir(), record.ResultKey)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("analysis dataset file not found: %w", err)
		}
		defer f.Close()

		var re *regexp.Regexp
		q := strings.TrimSpace(req.Query)
		if q != "" {
			if req.IsRegex {
				re, _ = regexp.Compile("(?i)" + q)
			}
		}

		lvlUpper := strings.ToUpper(strings.TrimSpace(req.Level))
		var startT, endT time.Time
		if req.StartTime != "" {
			startT, _ = logdata.ParseTimestamp(req.StartTime, time.UTC)
		}
		if req.EndTime != "" {
			endT, _ = logdata.ParseTimestamp(req.EndTime, time.UTC)
		}

		scanner := bufio.NewScanner(f)
		buf := make([]byte, 64*1024)
		scanner.Buffer(buf, 1024*1024)

		type matchWithEvidence struct {
			logdata.LogMatch
			EvidenceID string `json:"evidence_id,omitempty"`
		}

		var matchedCount int
		var paged []matchWithEvidence
		hasMore := false

		for scanner.Scan() {
			lineBytes := scanner.Bytes()
			if len(lineBytes) == 0 {
				continue
			}
			var m logdata.LogMatch
			if err := json.Unmarshal(lineBytes, &m); err != nil {
				continue
			}

			if lvlUpper != "" && lvlUpper != "ALL" && strings.ToUpper(m.Level) != lvlUpper {
				continue
			}
			if (!startT.IsZero() || !endT.IsZero()) && m.Time != "" {
				tLine, ok := logdata.ParseTimestamp(m.Time, time.UTC)
				if ok {
					if !startT.IsZero() && tLine.Before(startT) {
						continue
					}
					if !endT.IsZero() && tLine.After(endT) {
						continue
					}
				}
			}
			if q != "" {
				if re != nil {
					if !re.MatchString(m.Content) {
						continue
					}
				} else {
					if !strings.Contains(strings.ToLower(m.Content), strings.ToLower(q)) {
						continue
					}
				}
			}

			if matchedCount >= offset && len(paged) < limit {
				paged = append(paged, matchWithEvidence{LogMatch: m})
			} else if matchedCount >= offset+limit {
				hasMore = true
				matchedCount++
				break
			}
			matchedCount++
		}

		// 为当前页匹配行自动登记平台验证证据
		var evidencesToSave []model.DiagnosisEvidence
		for idx := range paged {
			ev := newDiagnosisEvidence(issue.ID, record.File, paged[idx].Line, paged[idx].Line, paged[idx].Content)
			evidencesToSave = append(evidencesToSave, ev)
		}

		if len(evidencesToSave) > 0 {
			_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
				maxEv := job.Config.GetMaxEvidencePerJob()
				for _, sample := range evidencesToSave {
					duplicate := false
					for _, old := range job.Evidence {
						if old.File == sample.File && old.LineStart == sample.LineStart && old.LineEnd == sample.LineEnd && old.SHA256 == sample.SHA256 {
							duplicate = true
							break
						}
					}
					if !duplicate && len(job.Evidence) < maxEv {
						job.Evidence = append(job.Evidence, sample)
					}
				}
				return nil
			})
			jobFresh, _ := s.store.GetDiagnosis(j.ID)
			if jobFresh != nil {
				for idx := range paged {
					for _, ev := range jobFresh.Evidence {
						if ev.File == record.File && ev.LineStart == paged[idx].Line && ev.LineEnd == paged[idx].Line {
							paged[idx].EvidenceID = ev.ID
							break
						}
					}
				}
			}
		}

		return json.Marshal(map[string]any{
			"analysis_id": record.ID,
			"file":        record.File,
			"mode":        "matches",
			"offset":      offset,
			"limit":       limit,
			"count":       len(paged),
			"has_more":    hasMore,
			"matches":     paged,
		})

	default:
		return nil, fmt.Errorf("unsupported mode %q for query_analysis_results; supported modes: matches, clusters, histogram, traces", mode)
	}
}
