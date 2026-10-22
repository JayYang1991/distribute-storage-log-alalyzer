package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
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

	var targetRun *model.DiagnosisRun
	for idx := range j.Runs {
		if j.Runs[idx].ID == req.RunID {
			targetRun = &j.Runs[idx]
			break
		}
	}
	if targetRun == nil || targetRun.RuntimeID != rt.ID {
		http.Error(w, "run does not belong to calling runtime", http.StatusForbidden)
		return
	}
	if targetRun.Status != "running" && targetRun.Status != "claimed" {
		http.Error(w, "run is not active", http.StatusForbidden)
		return
	}
	if !targetRun.LeaseUntil.IsZero() && time.Now().UTC().After(targetRun.LeaseUntil) {
		http.Error(w, "lease expired", http.StatusForbidden)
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
				diagnosisJSON(w, http.StatusOK, existing.Manifest)
				return
			}
		}
	}

	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		diagnosisError(w, fmt.Errorf("archive not found: %w", err))
		return
	}

	base, err := filepath.EvalSymlinks(archive.ExtractPath)
	if err != nil {
		diagnosisError(w, fmt.Errorf("extract path evaluation failed: %w", err))
		return
	}
	fullPath, err := filepath.EvalSymlinks(filepath.Join(base, reqFileClean))
	if err != nil {
		diagnosisError(w, fmt.Errorf("file path evaluation failed: %w", err))
		return
	}
	if !model.IsSafeSubpath(base, fullPath) {
		http.Error(w, "unsafe file path", http.StatusForbidden)
		return
	}

	var contentBytes []byte
	isComplete := false
	sourceVer := fmt.Sprintf("%d", archive.UploadTime.Unix())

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
		fileData, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			diagnosisError(w, fmt.Errorf("reading file failed: %w", readErr))
			return
		}
		if len(fileData) > 64<<20 {
			fileData = fileData[:64<<20]
		}
		contentBytes = fileData
		isComplete = true
	default:
		http.Error(w, fmt.Sprintf("unsupported selection kind: %s", req.Selection.Kind), http.StatusBadRequest)
		return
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

	rec := &model.MaterializationRecord{
		Manifest:       manifest,
		Status:         "ready",
		ExpiresAt:      time.Now().UTC().Add(2 * time.Hour),
		CreatedAt:      time.Now().UTC(),
		IdempotencyKey: req.IdempotencyKey,
		RuntimeID:      rt.ID,
		RunID:          req.RunID,
		SourceData:     contentBytes,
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
		if jobs[i].Materializations != nil && jobs[i].Materializations[matID] != nil {
			return &jobs[i], nil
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
		http.Error(w, "forbidden", http.StatusForbidden)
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
		http.Error(w, "forbidden", http.StatusForbidden)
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
		suffixLen, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || suffixLen <= 0 {
			http.Error(w, "invalid range suffix", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start = totalSize - suffixLen
		if start < 0 {
			start = 0
		}
		end = totalSize - 1
	} else {
		var err error
		start, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || start < 0 || start >= totalSize {
			http.Error(w, "invalid range start", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if parts[1] == "" {
			end = totalSize - 1
		} else {
			end, err = strconv.ParseInt(parts[1], 10, 64)
			if err != nil || end < start {
				http.Error(w, "invalid range end", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			if end >= totalSize {
				end = totalSize - 1
			}
		}
	}

	chunkLen := end - start + 1
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, totalSize))
	w.Header().Set("Content-Length", strconv.FormatInt(chunkLen, 10))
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

	var targetRun *model.DiagnosisRun
	for idx := range j.Runs {
		if j.Runs[idx].ID == req.RunID {
			targetRun = &j.Runs[idx]
			break
		}
	}
	if targetRun == nil || targetRun.RuntimeID != rt.ID {
		http.Error(w, "run does not belong to calling runtime", http.StatusForbidden)
		return
	}

	matRec, ok := j.Materializations[req.MaterializationID]
	if !ok {
		http.Error(w, "materialization_not_found: evidence references unknown materialization", http.StatusNotFound)
		return
	}

	sourceData, err := s.resolveMaterializationData(j, matRec)
	if err != nil {
		http.Error(w, "failed reading source data", http.StatusInternalServerError)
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

		artID := diagnosis.ID("art-")
		artifact := model.AnalysisArtifact{
			ID:                    artID,
			JobID:                 req.JobID,
			RunID:                 req.RunID,
			Filename:              filepath.Base(req.Filename),
			FileType:              req.FileType,
			SizeBytes:             req.SizeBytes,
			SHA256:                req.SHA256,
			SourceMaterialization: req.SourceMaterialization,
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
		data, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			http.Error(w, "failed reading body", http.StatusBadRequest)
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

		found := false
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			for idx := range job.Artifacts {
				if job.Artifacts[idx].ID == artID {
					job.Artifacts[idx].SizeBytes = int64(len(data))
					job.Artifacts[idx].SHA256 = actualHash
					job.Artifacts[idx].Status = "uploaded"
					found = true
					break
				}
			}
			if !found {
				return errors.New("artifact not found")
			}
			return nil
		})
		if err != nil {
			http.NotFound(w, r)
			return
		}

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"artifact_id": artID,
			"sha256":      actualHash,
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

		found := false
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			for idx := range job.Artifacts {
				if job.Artifacts[idx].ID == artID {
					job.Artifacts[idx].Status = "finalized"
					found = true
					break
				}
			}
			if !found {
				return errors.New("artifact not found")
			}
			return nil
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

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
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
	if len(rec.SourceData) > 0 {
		return rec.SourceData, nil
	}
	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		return nil, err
	}
	base, err := filepath.EvalSymlinks(archive.ExtractPath)
	if err != nil {
		return nil, err
	}
	cleanFile := path.Clean(strings.TrimPrefix(rec.Manifest.SourceRelativePath, "/"))
	fullPath, err := filepath.EvalSymlinks(filepath.Join(base, cleanFile))
	if err != nil {
		return nil, err
	}
	if rec.Manifest.Selection.Kind == "line_window" {
		count := int(rec.Manifest.Selection.EndLine - rec.Manifest.Selection.StartLine + 1)
		lines, _, _, err := worker.ReadFileLinesWithIndex(fullPath, int(rec.Manifest.Selection.StartLine), count)
		if err != nil {
			return nil, err
		}
		data := []byte(strings.Join(lines, "\n"))
		rec.SourceData = data
		return data, nil
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<20 {
		data = data[:64<<20]
	}
	rec.SourceData = data
	return data, nil
}
