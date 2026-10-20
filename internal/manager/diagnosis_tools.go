package manager

import (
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

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func diagnosisFileAllowed(issue model.DiagnosisIssue, path string) bool {
	if issue.Stage == nil || filepath.IsAbs(path) || strings.Contains(path, "\\") || strings.Contains(path, "..") || model.IsInternalIndexFile(path) {
		return false
	}
	st := issue.Stage
	if st.FilePath != "" && filepath.ToSlash(filepath.Clean(st.FilePath)) == filepath.ToSlash(filepath.Clean(path)) {
		return true
	}
	for _, pat := range strings.FieldsFunc(st.FilePattern, func(r rune) bool { return r == '|' || r == ',' }) {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		p := strings.ToLower(filepath.ToSlash(path))
		if ok, _ := filepath.Match(pat, filepath.Base(p)); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, p); ok {
			return true
		}
		if !strings.ContainsAny(pat, "*?[") && strings.Contains(p, pat) {
			return true
		}
	}
	return false
}

func (s *Server) diagnosisTool(ctx context.Context, jobID, runID, runtime string, req diagnosis.ToolRequest) (json.RawMessage, error) {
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
	i := diagnosis.Issue(j, r.IssueID)
	// Count calls before I/O, including invalid requests, to bound remote clients.
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(job, runID, runtime, time.Now()); e != nil {
			return e
		}
		calls := 0
		for _, e := range job.Events {
			if e.Type == "tool.called" && e.Message == runID {
				calls++
			}
		}
		if calls >= 30 {
			return errors.New("tool call budget exhausted")
		}
		diagnosis.Event(job, i.ID, "tool.called", runID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if req.Name == "read_evidence" {
		for _, e := range j.Evidence {
			if e.ID == req.EvidenceID {
				return json.Marshal(e)
			}
		}
		return nil, errors.New("unknown evidence ID")
	}
	files, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(ctx, u, j.ArchiveID)
	if err != nil {
		return nil, err
	}
	allowed := []string{}
	for _, f := range files {
		if f.IsDirectory {
			continue
		}
		ok := diagnosisFileAllowed(*i, f.RelativePath)
		if i.Kind == "synthesis" {
			for _, component := range j.Issues {
				if component.Kind == "component" && diagnosisFileAllowed(component, f.RelativePath) {
					ok = true
				}
			}
		}
		if ok {
			allowed = append(allowed, f.RelativePath)
		}
	}
	if len(allowed) > 512 {
		return nil, errors.New("component scope exceeds 512 files; narrow administrator workflow patterns")
	}
	if req.Name == "list_component_logs" {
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
	coverage := "bounded samples; not an exhaustive analysis"
	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	switch req.Name {
	case "search_logs":
		if len(req.Query) > 256 {
			return nil, errors.New("query too long")
		}
		q := model.SearchQuery{ArchiveID: j.ArchiveID, FilePaths: allowed, Keyword: req.Query, Page: 1, PageSize: 20, Limit: 20, Level: "ALL"}
		// Empty query retrieves warning/error samples instead of the entire archive.
		if req.Query == "" {
			q.Keyword = "(?i)warn|error|fatal|panic|timeout"
			q.IsRegex = true
		}
		out, e := s.searchArchiveOnStorage(ctx, archive, q)
		if e != nil {
			return nil, e
		}
		coverage = fmt.Sprintf("%d total matches; returned %d samples; truncated=%t", out.TotalHits, len(out.Hits), out.Truncated)
		for _, hit := range out.Hits {
			found := false
			for _, f := range allowed {
				if filepath.Clean(f) == filepath.Clean(hit.FilePath) {
					found = true
				}
			}
			if !found || hit.LineNumber < 1 {
				continue
			}
			if len(hit.Content) > 16000 {
				continue
			} // Do not silently label truncated text as complete evidence.
			samples = append(samples, newDiagnosisEvidence(i.ID, hit.FilePath, hit.LineNumber, hit.LineNumber, hit.Content))
		}
	case "read_log_context":
		if req.File == "" || req.StartLine < 1 || req.StartLine > 10000000 {
			return nil, errors.New("file and start_line in 1..10000000 required")
		}
		lines, more, e := s.readDiagnosisLines(ctx, archive, req.File, req.StartLine)
		if e != nil {
			return nil, e
		}
		text := strings.Join(lines, "\n")
		if len(text) > 64000 {
			return nil, errors.New("log context exceeds 64 KiB; use search")
		}
		if len(lines) > 0 {
			samples = append(samples, newDiagnosisEvidence(i.ID, req.File, int64(req.StartLine), int64(req.StartLine+len(lines)-1), text))
		}
		coverage = fmt.Sprintf("100-line window; has_more=%t", more)
	default:
		return nil, errors.New("unsupported diagnosis tool")
	}
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if _, e := diagnosis.ActiveRun(job, runID, runtime, time.Now()); e != nil {
			return e
		}
		if len(job.Evidence)+len(samples) > 1000 {
			return errors.New("diagnosis evidence budget exhausted")
		}
		job.Evidence = append(job.Evidence, samples...)
		diagnosis.Event(job, i.ID, "evidence.collected", fmt.Sprintf("%s: %d samples", req.Name, len(samples)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]interface{}{"evidence": samples, "coverage": coverage})
}

func newDiagnosisEvidence(issue, file string, start, end int64, content string) model.DiagnosisEvidence {
	h := sha256.Sum256([]byte(content))
	return model.DiagnosisEvidence{ID: diagnosis.ID("ev-"), IssueID: issue, File: file, LineStart: start, LineEnd: end, Content: content, SHA256: hex.EncodeToString(h[:]), CreatedAt: time.Now().UTC()}
}

func (s *Server) readDiagnosisLines(ctx context.Context, a *model.LogArchive, file string, start int) ([]string, bool, error) {
	if a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary" {
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%d&limit=100", a.StorageNodeIP, a.StorageNodePort, url.QueryEscape(file), url.QueryEscape(a.ExtractPath), start)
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
		err = json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&out)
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
	lines, more, _, err := worker.ReadFileLinesWithIndex(full, start, 100)
	return lines, more, err
}
