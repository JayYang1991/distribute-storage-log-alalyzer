package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// handleDiagnosisMaterializations handles materialization creation, status check, and content download.
func (s *Server) handleDiagnosisMaterializations(w http.ResponseWriter, r *http.Request, parts []string, rt model.DiagnosisRuntime) {
	if len(parts) == 0 || (len(parts) == 1 && parts[0] == "") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleCreateMaterialization(w, r, rt)
		return
	}

	matID := parts[0]
	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleGetMaterializationStatus(w, r, matID, rt)
		return
	}

	if len(parts) == 2 && parts[1] == "content" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleDownloadMaterializationContent(w, r, matID, rt)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) validateActiveRun(j *model.DiagnosisJob, runID string, rt model.DiagnosisRuntime) (*model.DiagnosisRun, error) {
	if !rt.Approved {
		return nil, fmt.Errorf("runtime %s is not approved", rt.ID)
	}
	var targetRun *model.DiagnosisRun
	for idx := range j.Runs {
		if j.Runs[idx].ID == runID {
			targetRun = &j.Runs[idx]
			break
		}
	}
	if targetRun == nil || targetRun.RuntimeID != rt.ID {
		return nil, fmt.Errorf("forbidden: run does not belong to calling runtime")
	}
	if targetRun.Status != "running" && targetRun.Status != "claimed" {
		return nil, fmt.Errorf("run is not active (status: %s)", targetRun.Status)
	}
	if !targetRun.LeaseUntil.IsZero() && time.Now().UTC().After(targetRun.LeaseUntil) {
		return nil, fmt.Errorf("lease expired")
	}
	return targetRun, nil
}

func (s *Server) materializationDataPath(matID string) string {
	base := os.TempDir()
	if s.cfg != nil && s.cfg.DataDir != "" {
		base = s.cfg.DataDir
	}
	dir := filepath.Join(base, "materializations")
	_ = os.MkdirAll(dir, 0700)
	return filepath.Join(dir, matID+".data")
}

func (s *Server) artifactDataPath(artID string) string {
	base := os.TempDir()
	if s.cfg != nil && s.cfg.DataDir != "" {
		base = s.cfg.DataDir
	}
	dir := filepath.Join(base, "artifacts")
	_ = os.MkdirAll(dir, 0700)
	return filepath.Join(dir, artID+".bin")
}

func (s *Server) handleCreateMaterialization(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var req struct {
		JobID          string                         `json:"job_id"`
		RunID          string                         `json:"run_id"`
		FileID         string                         `json:"file_id"`
		Selection      model.MaterializationSelection `json:"selection"`
		IdempotencyKey string                         `json:"idempotency_key,omitempty"`
	}
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	if req.JobID == "" || req.RunID == "" || req.FileID == "" {
		http.Error(w, "job_id, run_id, and file_id are required", http.StatusBadRequest)
		return
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	targetRun, err := s.validateActiveRun(j, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	issue := diagnosis.Issue(j, targetRun.IssueID)
	if issue == nil {
		http.Error(w, "issue not found", http.StatusBadRequest)
		return
	}

	reqFileClean := path.Clean(strings.TrimPrefix(req.FileID, "/"))
	if !diagnosis.IsFileAllowedForIssue(j, issue, reqFileClean) {
		http.Error(w, fmt.Sprintf("scope_denied: file %s is not in authorized component scope", req.FileID), http.StatusForbidden)
		return
	}

	// Check idempotency key if provided
	if req.IdempotencyKey != "" && j.Materializations != nil {
		for _, existing := range j.Materializations {
			if existing.IdempotencyKey == req.IdempotencyKey && existing.RunID == req.RunID {
				if existing.Manifest.FileID != reqFileClean || existing.Manifest.Selection != req.Selection {
					http.Error(w, "idempotency key conflict: parameters do not match previous request", http.StatusConflict)
					return
				}
				diagnosisJSON(w, http.StatusOK, existing.Manifest)
				return
			}
		}
	}

	if req.Selection.Kind == "time_window" {
		http.Error(w, "unsupported selection kind: time_window is not implemented yet; please use line_window or full", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		diagnosisError(w, fmt.Errorf("archive not found: %w", err))
		return
	}

	isRemoteWorker := archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary"
	var contentBytes []byte
	isComplete := false
	sourceVer := ""

	if isRemoteWorker {
		client := s.controlClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		switch req.Selection.Kind {
		case "line_window":
			if req.Selection.StartLine <= 0 {
				req.Selection.StartLine = 1
			}
			if req.Selection.EndLine < req.Selection.StartLine {
				http.Error(w, "end_line must be greater than or equal to start_line", http.StatusBadRequest)
				return
			}
			count := int(req.Selection.EndLine - req.Selection.StartLine + 1)
			if count > 20000 {
				http.Error(w, "requested line window exceeds maximum of 20000 lines", http.StatusBadRequest)
				return
			}
			lines, _, readErr := s.readDiagnosisLineWindow(r.Context(), archive, reqFileClean, int(req.Selection.StartLine), count)
			if readErr != nil {
				diagnosisError(w, fmt.Errorf("reading file lines from worker failed: %w", readErr))
				return
			}
			if len(lines) > count {
				lines = lines[:count]
			}
			contentBytes = []byte(strings.Join(lines, "\n"))
			isComplete = false
			sourceVer = fmt.Sprintf("%d", archive.UploadTime.Unix())
		case "full", "":
			req.Selection.Kind = "full"
			endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(reqFileClean), url.QueryEscape(archive.ExtractPath))
			headReq, headErr := http.NewRequestWithContext(r.Context(), http.MethodHead, endpoint, nil)
			if headErr != nil {
				diagnosisError(w, headErr)
				return
			}
			headReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			headResp, headErr := client.Do(headReq)
			if headErr != nil {
				diagnosisError(w, fmt.Errorf("worker head request failed: %w", headErr))
				return
			}
			headResp.Body.Close()
			if headResp.StatusCode != http.StatusOK {
				http.Error(w, fmt.Sprintf("worker download-file returned HTTP %d", headResp.StatusCode), headResp.StatusCode)
				return
			}
			szStr := headResp.Header.Get("X-File-Size")
			if sz, parseErr := strconv.ParseInt(szStr, 10, 64); parseErr == nil && sz > 64<<20 {
				http.Error(w, fmt.Sprintf("file size (%d bytes) exceeds 64 MiB limit for full materialization; please use line_window to request relevant ranges", sz), http.StatusBadRequest)
				return
			}
			sourceVer = headResp.Header.Get("X-File-Version")
			if sourceVer == "" {
				sourceVer = fmt.Sprintf("%s-%s", szStr, headResp.Header.Get("X-File-ModTime-Nano"))
			}

			getReq, getErr := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
			if getErr != nil {
				diagnosisError(w, getErr)
				return
			}
			getReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			getResp, getErr := client.Do(getReq)
			if getErr != nil {
				diagnosisError(w, fmt.Errorf("worker get request failed: %w", getErr))
				return
			}
			defer getResp.Body.Close()
			data, readErr := io.ReadAll(io.LimitReader(getResp.Body, (64<<20)+1))
			if readErr != nil {
				diagnosisError(w, fmt.Errorf("reading worker download body: %w", readErr))
				return
			}
			if len(data) > 64<<20 {
				http.Error(w, "file size exceeds 64 MiB limit for full materialization; please use line_window to request relevant ranges", http.StatusBadRequest)
				return
			}
			contentBytes = data
			isComplete = true
		default:
			http.Error(w, fmt.Sprintf("unsupported selection kind: %s", req.Selection.Kind), http.StatusBadRequest)
			return
		}
	} else {
		base, evalErr := filepath.EvalSymlinks(archive.ExtractPath)
		if evalErr != nil {
			diagnosisError(w, fmt.Errorf("extract path evaluation failed: %w", evalErr))
			return
		}
		fullPath, evalErr := filepath.EvalSymlinks(filepath.Join(base, reqFileClean))
		if evalErr != nil {
			diagnosisError(w, fmt.Errorf("file path evaluation failed: %w", evalErr))
			return
		}
		if !model.IsSafeSubpath(base, fullPath) {
			http.Error(w, "unsafe file path", http.StatusForbidden)
			return
		}

		info, statErr := os.Stat(fullPath)
		if statErr != nil {
			diagnosisError(w, fmt.Errorf("file stat failed: %w", statErr))
			return
		}
		sourceVer = fmt.Sprintf("%d-%d", info.Size(), info.ModTime().UnixNano())

		switch req.Selection.Kind {
		case "line_window":
			if req.Selection.StartLine <= 0 {
				req.Selection.StartLine = 1
			}
			if req.Selection.EndLine < req.Selection.StartLine {
				http.Error(w, "end_line must be greater than or equal to start_line", http.StatusBadRequest)
				return
			}
			count := int(req.Selection.EndLine - req.Selection.StartLine + 1)
			if count > 20000 {
				http.Error(w, "requested line window exceeds maximum of 20000 lines", http.StatusBadRequest)
				return
			}
			lines, _, _, readErr := worker.ReadFileLinesWithIndex(fullPath, int(req.Selection.StartLine), count)
			if readErr != nil {
				diagnosisError(w, fmt.Errorf("reading file lines failed: %w", readErr))
				return
			}
			contentBytes = []byte(strings.Join(lines, "\n"))
			isComplete = false
		case "full", "":
			req.Selection.Kind = "full"
			if info.Size() > 64<<20 {
				http.Error(w, fmt.Sprintf("file size (%d bytes) exceeds 64 MiB limit for full materialization; please use line_window to request relevant ranges", info.Size()), http.StatusBadRequest)
				return
			}
			fileData, readErr := os.ReadFile(fullPath)
			if readErr != nil {
				diagnosisError(w, fmt.Errorf("reading file failed: %w", readErr))
				return
			}
			contentBytes = fileData
			isComplete = true
		default:
			http.Error(w, fmt.Sprintf("unsupported selection kind: %s", req.Selection.Kind), http.StatusBadRequest)
			return
		}
	}

	h := sha256.Sum256(contentBytes)
	contentHash := hex.EncodeToString(h[:])
	matID := diagnosis.ID("mat-")

	var localPath string
	if req.Selection.Kind == "full" {
		localPath = fmt.Sprintf("inputs/%s/%s", matID, filepath.Base(reqFileClean))
	} else {
		localPath = fmt.Sprintf("inputs/%s/content.log", matID)
	}

	manifest := model.MaterializationManifest{
		SchemaVersion:      1,
		MaterializationID:  matID,
		JobID:              j.ID,
		IssueID:            targetRun.IssueID,
		PolicyRevision:     j.Revision,
		ArchiveID:          j.ArchiveID,
		FileID:             reqFileClean,
		SourceRelativePath: reqFileClean,
		SourceVersion:      sourceVer,
		ContentSHA256:      contentHash,
		ContentSize:        int64(len(contentBytes)),
		Selection:          req.Selection,
		LocalRelativePath:  localPath,
		LineMapID:          "map-" + matID,
		Complete:           isComplete,
		Encoding:           "utf-8",
	}

	// Persist materialized content to disk to avoid holding large payload in store JSON
	diskPath := s.materializationDataPath(matID)
	_ = os.WriteFile(diskPath, contentBytes, 0600)

	rec := &model.MaterializationRecord{
		Manifest:       manifest,
		Status:         "ready",
		ExpiresAt:      time.Now().UTC().Add(2 * time.Hour),
		CreatedAt:      time.Now().UTC(),
		IdempotencyKey: req.IdempotencyKey,
		RuntimeID:      rt.ID,
		RunID:          req.RunID,
		SourceData:     nil, // Saved to disk via materializationDataPath
	}

	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		if job.Materializations == nil {
			job.Materializations = make(map[string]*model.MaterializationRecord)
		}
		job.Materializations[matID] = rec
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}

	diagnosisJSON(w, http.StatusOK, manifest)
}

func (s *Server) findJobForMaterialization(r *http.Request, matID string) (*model.DiagnosisJob, error) {
	if jobID := r.Header.Get("X-Job-ID"); jobID != "" {
		return s.store.GetDiagnosis(jobID)
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		if jobs[i].Materializations != nil {
			if _, ok := jobs[i].Materializations[matID]; ok {
				return &jobs[i], nil
			}
		}
	}
	return nil, errors.New("materialization not found")
}

func (s *Server) findJobForArtifact(r *http.Request, artID string) (*model.DiagnosisJob, error) {
	if jobID := r.Header.Get("X-Job-ID"); jobID != "" {
		return s.store.GetDiagnosis(jobID)
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		for _, a := range jobs[i].Artifacts {
			if a.ID == artID {
				return &jobs[i], nil
			}
		}
	}
	return nil, errors.New("artifact not found")
}

func (s *Server) handleGetMaterializationStatus(w http.ResponseWriter, r *http.Request, matID string, rt model.DiagnosisRuntime) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	j, err := s.findJobForMaterialization(r, matID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	rec, ok := j.Materializations[matID]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if rec.RuntimeID != rt.ID {
		http.Error(w, "forbidden: materialization does not belong to calling runtime", http.StatusForbidden)
		return
	}

	_, err = s.validateActiveRun(j, rec.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	if !rec.ExpiresAt.IsZero() && time.Now().UTC().After(rec.ExpiresAt) {
		http.Error(w, "materialization expired", http.StatusGone)
		return
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"status":   rec.Status,
		"manifest": rec.Manifest,
	})
}

func (s *Server) handleDownloadMaterializationContent(w http.ResponseWriter, r *http.Request, matID string, rt model.DiagnosisRuntime) {
	s.diagnosisMu.Lock()
	j, err := s.findJobForMaterialization(r, matID)
	if err != nil {
		s.diagnosisMu.Unlock()
		http.NotFound(w, r)
		return
	}
	rec, ok := j.Materializations[matID]
	if !ok {
		s.diagnosisMu.Unlock()
		http.NotFound(w, r)
		return
	}
	if rec.RuntimeID != rt.ID {
		s.diagnosisMu.Unlock()
		http.Error(w, "forbidden: materialization does not belong to calling runtime", http.StatusForbidden)
		return
	}

	_, err = s.validateActiveRun(j, rec.RunID, rt)
	if err != nil {
		s.diagnosisMu.Unlock()
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	if !rec.ExpiresAt.IsZero() && time.Now().UTC().After(rec.ExpiresAt) {
		s.diagnosisMu.Unlock()
		http.Error(w, "materialization expired", http.StatusGone)
		return
	}

	data, err := s.resolveMaterializationData(j, rec)
	if err != nil {
		s.diagnosisMu.Unlock()
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Unlock()

	etag := fmt.Sprintf("\"%s\"", rec.Manifest.ContentSHA256)
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Accept-Ranges", "bytes")

	if match := r.Header.Get("If-None-Match"); match != "" && (match == etag || match == "*") {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	totalSize := int64(len(data))
	rangeHeader := r.Header.Get("Range")
	if rangeHeader == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}

	// Check If-Range header
	if ifRange := r.Header.Get("If-Range"); ifRange != "" && ifRange != etag && ifRange != rec.Manifest.ContentSHA256 {
		// Mismatch: serve full content per RFC 7233
		w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}

	// Handle Range request e.g. bytes=0-1023
	if !strings.HasPrefix(rangeHeader, "bytes=") {
		http.Error(w, "invalid range header", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	rangeSpec := strings.TrimPrefix(rangeHeader, "bytes=")
	parts := strings.Split(rangeSpec, "-")
	if len(parts) != 2 {
		http.Error(w, "invalid range specification", http.StatusRequestedRangeNotSatisfiable)
		return
	}

	var start, end int64
	if parts[0] == "" {
		// Suffix range e.g. bytes=-500
		suffixLen, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || suffixLen <= 0 {
			http.Error(w, "invalid suffix range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if suffixLen > totalSize {
			suffixLen = totalSize
		}
		start = totalSize - suffixLen
		end = totalSize - 1
	} else {
		start, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || start < 0 || start >= totalSize {
			http.Error(w, "start range exceeds size", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if parts[1] == "" {
			end = totalSize - 1
		} else {
			end, err = strconv.ParseInt(parts[1], 10, 64)
			if err != nil || end < start {
				http.Error(w, "invalid end range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			if end >= totalSize {
				end = totalSize - 1
			}
		}
	}

	contentLen := end - start + 1
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, totalSize))
	w.Header().Set("Content-Length", strconv.FormatInt(contentLen, 10))
	w.WriteHeader(http.StatusPartialContent)

	if r.Method != http.MethodHead {
		_, _ = w.Write(data[start : end+1])
	}
}

// handleRegisterLocalEvidence validates locally observed log fragments against server authoritative content.
func (s *Server) handleRegisterLocalEvidence(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var req model.LocalEvidenceRegisterRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	if req.JobID == "" || req.RunID == "" || req.MaterializationID == "" {
		http.Error(w, "job_id, run_id, and materialization_id are required", http.StatusBadRequest)
		return
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	targetRun, err := s.validateActiveRun(j, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	matRec, ok := j.Materializations[req.MaterializationID]
	if !ok {
		http.Error(w, "materialization_not_found: evidence references unknown materialization", http.StatusNotFound)
		return
	}

	if matRec.RunID != targetRun.ID || matRec.RuntimeID != rt.ID {
		http.Error(w, "scope_denied: materialization does not belong to this run", http.StatusForbidden)
		return
	}

	issue := diagnosis.Issue(j, targetRun.IssueID)
	if issue == nil || !diagnosis.IsFileAllowedForIssue(j, issue, matRec.Manifest.SourceRelativePath) {
		http.Error(w, "scope_denied: materialization source is not in authorized component scope", http.StatusForbidden)
		return
	}

	sourceData, err := s.resolveMaterializationData(j, matRec)
	if err != nil {
		http.Error(w, "failed reading source data: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Calculate absolute original file line numbers
	lines := strings.Split(string(sourceData), "\n")
	if req.LocalStartLine <= 0 {
		req.LocalStartLine = 1
	}
	if req.LocalEndLine <= 0 {
		req.LocalEndLine = req.LocalStartLine
	}
	if req.LocalStartLine > int64(len(lines)) || req.LocalEndLine > int64(len(lines)) || req.LocalStartLine > req.LocalEndLine {
		http.Error(w, "local line range exceeds materialized content", http.StatusBadRequest)
		return
	}

	selectedSlice := lines[req.LocalStartLine-1 : req.LocalEndLine]
	serverContent := strings.Join(selectedSlice, "\n")

	// If client provided excerpt, verify consistency
	if req.Excerpt != "" {
		cleanClient := strings.TrimSpace(req.Excerpt)
		cleanServer := strings.TrimSpace(serverContent)
		if cleanClient != cleanServer && !strings.Contains(cleanServer, cleanClient) && !strings.Contains(cleanClient, cleanServer) {
			http.Error(w, "evidence_unverifiable: local excerpt does not match server content", http.StatusBadRequest)
			return
		}
	}

	origStart := req.LocalStartLine
	origEnd := req.LocalEndLine
	if matRec.Manifest.Selection.Kind == "line_window" {
		origStart = matRec.Manifest.Selection.StartLine + req.LocalStartLine - 1
		origEnd = matRec.Manifest.Selection.StartLine + req.LocalEndLine - 1
	}

	ev := newDiagnosisEvidence(targetRun.IssueID, matRec.Manifest.SourceRelativePath, origStart, origEnd, serverContent)
	ev.FileVersion = matRec.Manifest.SourceVersion
	ev.Verified = true

	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Evidence = append(job.Evidence, ev)
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"evidence_id": ev.ID,
		"evidence":    ev,
		"verified":    true,
	})
}

// handleDiagnosisArtifacts handles artifact upload preparation, content upload, and finalization.
func (s *Server) handleDiagnosisArtifacts(w http.ResponseWriter, r *http.Request, parts []string, rt model.DiagnosisRuntime) {
	if len(parts) == 0 {
		http.NotFound(w, r)
		return
	}

	op := parts[0]
	if op == "prepare" && r.Method == http.MethodPost {
		var req model.AnalysisArtifactPrepareRequest
		if err := diagnosisDecode(w, r, &req); err != nil {
			diagnosisError(w, err)
			return
		}
		if req.JobID == "" || req.RunID == "" || req.Filename == "" {
			http.Error(w, "job_id, run_id, and filename are required", http.StatusBadRequest)
			return
		}
		if req.SizeBytes > 32<<20 {
			http.Error(w, "artifact size exceeds 32 MiB budget", http.StatusBadRequest)
			return
		}

		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()

		j, err := s.store.GetDiagnosis(req.JobID)
		if err != nil {
			diagnosisError(w, err)
			return
		}

		targetRun, err := s.validateActiveRun(j, req.RunID, rt)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		// Verify source materializations belong to current run
		for _, smID := range req.SourceMaterialization {
			if rec, ok := j.Materializations[smID]; !ok || rec.RunID != targetRun.ID {
				http.Error(w, fmt.Sprintf("scope_denied: source materialization %s does not belong to current run", smID), http.StatusForbidden)
				return
			}
		}

		artID := diagnosis.ID("art-")
		artifact := model.AnalysisArtifact{
			ID:                    artID,
			JobID:                 req.JobID,
			RunID:                 req.RunID,
			RuntimeID:             rt.ID,
			Filename:              filepath.Base(req.Filename),
			FileType:              req.FileType,
			SizeBytes:             0,
			SHA256:                "",
			ExpectedSizeBytes:     req.SizeBytes,
			ExpectedSHA256:        req.SHA256,
			SourceMaterialization: req.SourceMaterialization,
			ReproducibleScript:    req.ReproducibleScript,
			Status:                "prepared",
			CreatedAt:             time.Now().UTC(),
		}

		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			job.Artifacts = append(job.Artifacts, artifact)
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"artifact_id": artID,
			"upload_url":  fmt.Sprintf("/api/diagnosis/client/artifacts/%s/content", artID),
			"artifact":    artifact,
		})
		return
	}

	if len(parts) == 2 && parts[1] == "content" && r.Method == http.MethodPut {
		artID := parts[0]
		data, err := io.ReadAll(io.LimitReader(r.Body, (32<<20)+1))
		if err != nil {
			http.Error(w, "failed reading body", http.StatusBadRequest)
			return
		}
		if len(data) > 32<<20 {
			http.Error(w, "artifact size exceeds 32 MiB budget", http.StatusRequestEntityTooLarge)
			return
		}
		h := sha256.Sum256(data)
		actualHash := hex.EncodeToString(h[:])

		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()

		j, err := s.findJobForArtifact(r, artID)
		if err != nil {
			http.NotFound(w, r)
			return
		}

		var targetArt *model.AnalysisArtifact
		for idx := range j.Artifacts {
			if j.Artifacts[idx].ID == artID {
				targetArt = &j.Artifacts[idx]
				break
			}
		}
		if targetArt == nil {
			http.NotFound(w, r)
			return
		}

		_, err = s.validateActiveRun(j, targetArt.RunID, rt)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		if targetArt.Status == "finalized" {
			http.Error(w, "cannot upload to finalized artifact", http.StatusBadRequest)
			return
		}

		if targetArt.ExpectedSizeBytes > 0 && int64(len(data)) > targetArt.ExpectedSizeBytes {
			http.Error(w, fmt.Sprintf("size exceeds reserved quota: expected max %d bytes, got %d bytes", targetArt.ExpectedSizeBytes, len(data)), http.StatusBadRequest)
			return
		}
		if targetArt.ExpectedSHA256 != "" && actualHash != targetArt.ExpectedSHA256 {
			http.Error(w, fmt.Sprintf("sha256 mismatch: expected %s, got %s", targetArt.ExpectedSHA256, actualHash), http.StatusBadRequest)
			return
		}

		diskPath := s.artifactDataPath(artID)
		if writeErr := os.WriteFile(diskPath, data, 0600); writeErr != nil {
			diagnosisError(w, fmt.Errorf("persisting artifact data: %w", writeErr))
			return
		}

		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			for idx := range job.Artifacts {
				if job.Artifacts[idx].ID == artID {
					job.Artifacts[idx].SizeBytes = int64(len(data))
					job.Artifacts[idx].SHA256 = actualHash
					job.Artifacts[idx].Status = "uploaded"
					job.Artifacts[idx].StoragePath = diskPath
					return nil
				}
			}
			return errors.New("artifact not found")
		})
		if err != nil {
			http.NotFound(w, r)
			return
		}

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"artifact_id": artID,
			"sha256":      actualHash,
			"size_bytes":  len(data),
			"status":      "uploaded",
		})
		return
	}

	if len(parts) == 2 && parts[1] == "finalize" && r.Method == http.MethodPost {
		artID := parts[0]
		var req struct {
			JobID string `json:"job_id"`
			RunID string `json:"run_id"`
		}
		if err := diagnosisDecode(w, r, &req); err != nil {
			diagnosisError(w, err)
			return
		}

		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()

		j, err := s.store.GetDiagnosis(req.JobID)
		if err != nil {
			diagnosisError(w, err)
			return
		}

		var targetArt *model.AnalysisArtifact
		for idx := range j.Artifacts {
			if j.Artifacts[idx].ID == artID {
				targetArt = &j.Artifacts[idx]
				break
			}
		}
		if targetArt == nil {
			http.NotFound(w, r)
			return
		}

		_, err = s.validateActiveRun(j, targetArt.RunID, rt)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		if targetArt.Status != "uploaded" {
			http.Error(w, fmt.Sprintf("cannot finalize artifact in %q status; must be uploaded", targetArt.Status), http.StatusBadRequest)
			return
		}

		diskPath := s.artifactDataPath(artID)
		info, statErr := os.Stat(diskPath)
		if statErr != nil || info.Size() != targetArt.SizeBytes {
			http.Error(w, "artifact storage verification failed", http.StatusInternalServerError)
			return
		}

		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			for idx := range job.Artifacts {
				if job.Artifacts[idx].ID == artID {
					job.Artifacts[idx].Status = "finalized"
					return nil
				}
			}
			return errors.New("artifact not found")
		})
		if err != nil {
			http.NotFound(w, r)
			return
		}

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"artifact_id": artID,
			"status":      "finalized",
		})
		return
	}

	http.NotFound(w, r)
}

// handleCleanupStatus records task directory cleanup state reported by client execution instances.
func (s *Server) handleCleanupStatus(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var req model.CleanupStatusReport
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	if req.JobID == "" || req.RunID == "" {
		http.Error(w, "job_id and run_id are required", http.StatusBadRequest)
		return
	}

	validStatuses := map[string]bool{
		"pending":        true,
		"cleaning":       true,
		"cleaned":        true,
		"cleanup_failed": true,
	}
	if !validStatuses[req.Status] {
		http.Error(w, fmt.Sprintf("invalid cleanup status: %q", req.Status), http.StatusBadRequest)
		return
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	var targetRun *model.DiagnosisRun
	for idx := range j.Runs {
		if j.Runs[idx].ID == req.RunID {
			targetRun = &j.Runs[idx]
			break
		}
	}
	if targetRun == nil {
		http.Error(w, "run not found", http.StatusNotFound)
		return
	}
	if targetRun.RuntimeID != rt.ID {
		http.Error(w, "forbidden: run does not belong to calling runtime", http.StatusForbidden)
		return
	}

	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == req.RunID {
				job.Runs[idx].CleanupStatus = req.Status
				job.Runs[idx].CleanupError = req.ErrorSummary
				if req.CleanedAt.IsZero() {
					job.Runs[idx].CleanedAt = time.Now().UTC()
				} else {
					job.Runs[idx].CleanedAt = req.CleanedAt
				}
				if req.ExecutionInstanceID != "" {
					job.Runs[idx].ExecutionInstanceID = req.ExecutionInstanceID
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"status": "recorded",
	})
}

func (s *Server) resolveMaterializationData(j *model.DiagnosisJob, rec *model.MaterializationRecord) ([]byte, error) {
	diskPath := s.materializationDataPath(rec.Manifest.MaterializationID)
	if data, err := os.ReadFile(diskPath); err == nil {
		h := sha256.Sum256(data)
		if hex.EncodeToString(h[:]) == rec.Manifest.ContentSHA256 {
			return data, nil
		}
	}
	if len(rec.SourceData) > 0 {
		h := sha256.Sum256(rec.SourceData)
		if hex.EncodeToString(h[:]) == rec.Manifest.ContentSHA256 {
			return rec.SourceData, nil
		}
	}

	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	cleanFile := path.Clean(strings.TrimPrefix(rec.Manifest.SourceRelativePath, "/"))

	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		client := s.controlClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		if rec.Manifest.Selection.Kind == "line_window" {
			count := int(rec.Manifest.Selection.EndLine - rec.Manifest.Selection.StartLine + 1)
			lines, _, err := s.readDiagnosisLineWindow(context.Background(), archive, cleanFile, int(rec.Manifest.Selection.StartLine), count)
			if err != nil {
				return nil, err
			}
			if len(lines) > count {
				lines = lines[:count]
			}
			data := []byte(strings.Join(lines, "\n"))
			h := sha256.Sum256(data)
			if hex.EncodeToString(h[:]) != rec.Manifest.ContentSHA256 {
				return nil, errors.New("source_changed: remote worker content sha256 mismatch with manifest")
			}
			_ = os.WriteFile(diskPath, data, 0600)
			return data, nil
		}
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanFile), url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, (64<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 64<<20 {
			return nil, errors.New("source file exceeds 64 MiB limit")
		}
		h := sha256.Sum256(data)
		if hex.EncodeToString(h[:]) != rec.Manifest.ContentSHA256 {
			return nil, errors.New("source_changed: remote worker content sha256 mismatch with manifest")
		}
		_ = os.WriteFile(diskPath, data, 0600)
		return data, nil
	}

	base, err := filepath.EvalSymlinks(archive.ExtractPath)
	if err != nil {
		return nil, err
	}
	fullPath, err := filepath.EvalSymlinks(filepath.Join(base, cleanFile))
	if err != nil {
		return nil, err
	}
	if !model.IsSafeSubpath(base, fullPath) {
		return nil, errors.New("unsafe file path")
	}
	if rec.Manifest.Selection.Kind == "line_window" {
		count := int(rec.Manifest.Selection.EndLine - rec.Manifest.Selection.StartLine + 1)
		lines, _, _, err := worker.ReadFileLinesWithIndex(fullPath, int(rec.Manifest.Selection.StartLine), count)
		if err != nil {
			return nil, err
		}
		data := []byte(strings.Join(lines, "\n"))
		h := sha256.Sum256(data)
		if hex.EncodeToString(h[:]) != rec.Manifest.ContentSHA256 {
			return nil, errors.New("source_changed: file content sha256 mismatch with manifest")
		}
		_ = os.WriteFile(diskPath, data, 0600)
		return data, nil
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}
	if info.Size() > 64<<20 {
		return nil, errors.New("source file exceeds 64 MiB limit")
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(data)
	if hex.EncodeToString(h[:]) != rec.Manifest.ContentSHA256 {
		return nil, errors.New("source_changed: file content sha256 mismatch with manifest")
	}
	_ = os.WriteFile(diskPath, data, 0600)
	return data, nil
}
