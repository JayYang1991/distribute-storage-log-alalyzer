package manager

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/logdata"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func normalizeEvidenceExcerpt(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	// Strip markdown code block wrapper if present
	if strings.HasPrefix(s, "```") {
		lines := strings.Split(s, "\n")
		if len(lines) >= 2 && strings.HasPrefix(lines[0], "```") {
			lines = lines[1:]
			if len(lines) > 0 && strings.HasPrefix(lines[len(lines)-1], "```") {
				lines = lines[:len(lines)-1]
			}
			s = strings.Join(lines, "\n")
		}
	}
	s = strings.Trim(s, "`")
	// Strip line prefix like "123: " or "123 | " on single/first line
	s = strings.TrimSpace(s)
	return s
}

func normalizeLineWords(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func matchesEvidenceExcerpt(serverContent, clientExcerpt string) bool {
	if clientExcerpt == "" {
		return true
	}
	normServer := normalizeEvidenceExcerpt(serverContent)
	normClient := normalizeEvidenceExcerpt(clientExcerpt)
	if normServer == normClient {
		return true
	}
	if strings.Contains(normServer, normClient) {
		return true
	}
	// If server content is a single or few lines and client excerpt quotes the whole context including server line
	if len(normServer) >= 12 && strings.Contains(normClient, normServer) {
		return true
	}
	// Try without common line-number prefixes on client lines
	var strippedClientLines []string
	for _, l := range strings.Split(normClient, "\n") {
		trimmed := strings.TrimSpace(l)
		// Strip "123: " or "123|"
		if idx := strings.IndexAny(trimmed, ":|\t"); idx > 0 && idx < 8 {
			prefix := strings.TrimSpace(trimmed[:idx])
			allDigits := true
			for _, ch := range prefix {
				if ch < '0' || ch > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				trimmed = strings.TrimSpace(trimmed[idx+1:])
			}
		}
		strippedClientLines = append(strippedClientLines, trimmed)
	}
	strippedClient := strings.Join(strippedClientLines, "\n")
	if strings.Contains(normServer, strippedClient) || (len(normServer) >= 12 && strings.Contains(strippedClient, normServer)) {
		return true
	}

	// Subsequence matching for multi-line excerpts with gaps/omissions:
	// When an agent extracts key anomaly lines from a wider line range (e.g. 3 key lines out of 21 lines),
	// check if all non-empty client lines appear in server lines in relative order.
	var effectiveClientLines []string
	for _, line := range strippedClientLines {
		norm := normalizeLineWords(line)
		if norm == "" || norm == "..." || norm == "…" || norm == "---" || norm == "***" {
			continue
		}
		effectiveClientLines = append(effectiveClientLines, norm)
	}
	if len(effectiveClientLines) == 0 {
		return true
	}

	rawServerLines := strings.Split(normServer, "\n")
	var normServerLines []string
	for _, sl := range rawServerLines {
		normServerLines = append(normServerLines, normalizeLineWords(sl))
	}

	serverIdx := 0
	matchedCount := 0
	for _, cLine := range effectiveClientLines {
		found := false
		for i := serverIdx; i < len(normServerLines); i++ {
			sLine := normServerLines[i]
			if sLine == cLine || strings.Contains(sLine, cLine) || (len(sLine) >= 12 && strings.Contains(cLine, sLine)) {
				serverIdx = i + 1
				matchedCount++
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	if matchedCount == len(effectiveClientLines) {
		return true
	}

	return false
}
func (s *Server) handleDiagnosisMaterializations(w http.ResponseWriter, r *http.Request, parts []string, rt model.DiagnosisRuntime) {
	if len(parts) == 0 || (len(parts) == 1 && parts[0] == "") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleCreateMaterialization(w, r, rt)
		return
	}

	if len(parts) == 1 && parts[0] == "bundle" {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleCreateMaterializationBundle(w, r, rt)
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

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	if _, e := s.diagnosisOwner(j); e != nil {
		http.Error(w, e.Error(), 403)
		return
	}
	targetRun, err := s.validateActiveRun(j, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	// Renew lease for active run while preparing materialization
	_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == req.RunID && job.Runs[idx].Status == "running" {
				job.Runs[idx].LeaseUntil = time.Now().UTC().Add(3 * time.Minute)
				break
			}
		}
		return nil
	})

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

	if req.Selection.Kind == "time_window" {
		if req.Selection.StartTime == "" && req.Selection.EndTime == "" {
			http.Error(w, "time_window requires at least one explicit bound", 400)
			return
		}
		opts, e := logdata.BoundOptions(logdata.ScanOptions{StartTime: req.Selection.StartTime, EndTime: req.Selection.EndTime, Timezone: req.Selection.Timezone}, j.WindowStart, j.WindowEnd)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		req.Selection.StartTime = opts.StartTime
		req.Selection.EndTime = opts.EndTime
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

	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		diagnosisError(w, fmt.Errorf("archive not found: %w", err))
		return
	}

	isRemoteWorker := archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary"
	var contentBytes []byte
	var stagedPath, stagedHash string
	var stagedSize int64
	var windowResult logdata.ScanResult
	isComplete := false
	sourceVer := ""

	if isRemoteWorker {
		switch req.Selection.Kind {
		case "time_window":
			if logdata.IsStaticSnapshotFile(reqFileClean) {
				req.Selection.Kind = "full"
				stagedPath, stagedHash, stagedSize, sourceVer, err = s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
				if err != nil {
					diagnosisError(w, err)
					return
				}
				isComplete = true
				break
			}
			source, sourceHash, _, version, e := s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
			if e != nil {
				diagnosisError(w, e)
				return
			}
			sourceVer = version
			stagedPath = s.materializationDataPath(diagnosis.ID("window-"))
			windowResult, stagedHash, stagedSize, err = logdata.MaterializeTimeWindow(r.Context(), source, stagedPath+".matches", stagedPath, logdata.ScanOptions{StartTime: req.Selection.StartTime, EndTime: req.Selection.EndTime, Timezone: req.Selection.Timezone, ExpectedSourceSHA256: sourceHash, SourceFile: reqFileClean})
			if err != nil {
				diagnosisError(w, err)
				return
			}
			if windowResult.SourceSHA256 != sourceHash {
				http.Error(w, "source_changed", 409)
				return
			}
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
				http.Error(w, fmt.Sprintf("requested line window (%d lines, inclusive %d-%d) exceeds maximum of 20000 lines; use end_line - start_line + 1 <= 20000 (e.g., 1-20000, 20001-40000)", count, req.Selection.StartLine, req.Selection.EndLine), http.StatusBadRequest)
				return
			}
			sourceVer, err = s.remoteLogVersion(r.Context(), archive, reqFileClean)
			if err != nil {
				diagnosisError(w, err)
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
			afterVersion, versionErr := s.remoteLogVersion(r.Context(), archive, reqFileClean)
			if versionErr != nil || afterVersion != sourceVer {
				http.Error(w, "source_changed during line window read", 409)
				return
			}
		case "full", "":
			req.Selection.Kind = "full"
			stagedPath, stagedHash, stagedSize, sourceVer, err = s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
			if err != nil {
				diagnosisError(w, err)
				return
			}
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
		case "time_window":
			if logdata.IsStaticSnapshotFile(reqFileClean) {
				req.Selection.Kind = "full"
				stagedPath, stagedHash, stagedSize, sourceVer, err = s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
				if err != nil {
					diagnosisError(w, err)
					return
				}
				isComplete = true
				break
			}
			source, sourceHash, _, version, e := s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
			if e != nil {
				diagnosisError(w, e)
				return
			}
			sourceVer = version
			stagedPath = s.materializationDataPath(diagnosis.ID("window-"))
			windowResult, stagedHash, stagedSize, err = logdata.MaterializeTimeWindow(r.Context(), source, stagedPath+".matches", stagedPath, logdata.ScanOptions{StartTime: req.Selection.StartTime, EndTime: req.Selection.EndTime, Timezone: req.Selection.Timezone, ExpectedSourceSHA256: sourceHash, SourceFile: reqFileClean})
			if err != nil {
				diagnosisError(w, err)
				return
			}
			if windowResult.SourceSHA256 != sourceHash {
				http.Error(w, "source_changed", 409)
				return
			}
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
				http.Error(w, fmt.Sprintf("requested line window (%d lines, inclusive %d-%d) exceeds maximum of 20000 lines; use end_line - start_line + 1 <= 20000 (e.g., 1-20000, 20001-40000)", count, req.Selection.StartLine, req.Selection.EndLine), http.StatusBadRequest)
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
			stagedPath, stagedHash, stagedSize, sourceVer, err = s.stageLargeLog(r.Context(), archive, reqFileClean, j.Owner)
			if err != nil {
				diagnosisError(w, err)
				return
			}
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
	baseName := filepath.Base(reqFileClean)
	if baseName == "" || baseName == "." || baseName == "/" {
		baseName = "content.log"
	}
	localPath = fmt.Sprintf("inputs/%s/%s", matID, baseName)

	manifest := model.MaterializationManifest{
		SchemaVersion:      2,
		Owner:              j.Owner,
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

	if stagedPath != "" {
		manifest.ContentSHA256 = stagedHash
		if req.Selection.Kind == "full" {
			manifest.SourceSHA256 = stagedHash
		} else {
			manifest.SourceSHA256 = windowResult.SourceSHA256
		}
		manifest.ContentSize = stagedSize
	}
	manifest.SelectionComplete = isComplete
	if req.Selection.Kind == "line_window" && len(contentBytes) > 0 {
		manifest.ActualStartLine = req.Selection.StartLine
		manifest.ActualEndLine = req.Selection.StartLine + int64(strings.Count(string(contentBytes), "\n"))
		manifest.SelectionComplete = manifest.ActualEndLine >= req.Selection.EndLine
	}
	if req.Selection.Kind == "time_window" {
		manifest.SelectionComplete = windowResult.ScanComplete && windowResult.UnparsedRecords == 0 && windowResult.ExcludedNoTimestamp == 0
		manifest.UnparsedRecords = windowResult.UnparsedRecords
		manifest.ExcludedNoTimestamp = windowResult.ExcludedNoTimestamp
	}
	// Persist materialized content to disk to avoid holding large payload in store JSON
	diskPath := s.materializationDataPath(matID)
	if stagedPath != "" {
		err = os.Link(stagedPath, diskPath)
		if err != nil {
			err = copyLogFile(r.Context(), stagedPath, diskPath)
		}
	} else {
		err = os.WriteFile(diskPath, contentBytes, 0600)
	}
	if err != nil {
		diagnosisError(w, err)
		return
	}

	if req.Selection.Kind == "time_window" {
		if err = os.Rename(stagedPath+".map", diskPath+".map"); err != nil {
			diagnosisError(w, err)
			return
		}
		_ = os.Remove(stagedPath)
	}
	matTTL := j.Config.GetJobTimeout()
	if matTTL <= 0 {
		matTTL = 12 * time.Hour
	}
	rec := &model.MaterializationRecord{
		Manifest:       manifest,
		Status:         "ready",
		ExpiresAt:      time.Now().UTC().Add(matTTL),
		CreatedAt:      time.Now().UTC(),
		IdempotencyKey: req.IdempotencyKey,
		RuntimeID:      rt.ID,
		RunID:          req.RunID,
		SourceData:     nil, // Saved to disk via materializationDataPath
	}

	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		if _, e := s.validateActiveRun(job, req.RunID, rt); e != nil {
			return e
		}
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
	s.matJobIndex.Store(matID, j.ID)

	diagnosisJSON(w, http.StatusOK, manifest)
}

func (s *Server) handleCreateMaterializationBundle(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var req model.MaterializationBundleRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	if req.JobID == "" || req.RunID == "" {
		http.Error(w, "job_id and run_id are required", http.StatusBadRequest)
		return
	}

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	if _, e := s.diagnosisOwner(j); e != nil {
		http.Error(w, e.Error(), 403)
		return
	}
	targetRun, err := s.validateActiveRun(j, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == req.RunID && job.Runs[idx].Status == "running" {
				job.Runs[idx].LeaseUntil = time.Now().UTC().Add(3 * time.Minute)
				break
			}
		}
		return nil
	})

	issue := diagnosis.Issue(j, targetRun.IssueID)
	if issue == nil {
		http.Error(w, "issue not found", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(j.ArchiveID)
	if err != nil {
		diagnosisError(w, fmt.Errorf("archive not found: %w", err))
		return
	}

	var candidateFiles []string
	if len(req.Files) > 0 {
		for _, f := range req.Files {
			clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(f), "/"))
			if clean != "" && clean != "." {
				candidateFiles = append(candidateFiles, clean)
			}
		}
	} else {
		catFiles, cErr := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(r.Context(), &model.User{ID: j.Owner, Username: j.Owner}, j.ArchiveID)
		if cErr == nil {
			compLower := strings.ToLower(req.Component)
			for _, f := range catFiles {
				if f.IsDirectory {
					continue
				}
				clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(f.RelativePath), "/"))
				if compLower == "" || strings.Contains(strings.ToLower(clean), compLower) {
					candidateFiles = append(candidateFiles, clean)
				}
			}
		}
	}

	var authorizedFiles []string
	var skippedFiles []string
	seen := make(map[string]bool)
	for _, f := range candidateFiles {
		if seen[f] {
			continue
		}
		seen[f] = true
		if !diagnosis.IsFileAllowedForIssue(j, issue, f) {
			skippedFiles = append(skippedFiles, fmt.Sprintf("%s (scope_denied)", f))
			continue
		}
		authorizedFiles = append(authorizedFiles, f)
	}

	if len(authorizedFiles) == 0 {
		http.Error(w, "no authorized files found for bundle", http.StatusNotFound)
		return
	}

	singleLimit := req.MaxSingleBytes
	if singleLimit <= 0 {
		singleLimit = 100 << 20
	}
	totalLimit := req.MaxTotalBytes
	if totalLimit <= 0 {
		totalLimit = 500 << 20
	}

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", "attachment; filename=\"bundle.tar.gz\"")
	w.WriteHeader(http.StatusOK)

	gw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(gw)

	var entries []model.MaterializationManifest
	var totalBytes int64
	newRecords := make(map[string]*model.MaterializationRecord, len(authorizedFiles))

	isRemoteWorker := archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary"
	base, _ := filepath.EvalSymlinks(archive.ExtractPath)

	for _, reqFileClean := range authorizedFiles {
		var fileSize int64
		var sourceVer string
		var readStream io.ReadCloser

		if isRemoteWorker {
			ver, verErr := s.remoteLogVersion(r.Context(), archive, reqFileClean)
			if verErr != nil {
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (stat failed: %v)", reqFileClean, verErr))
				continue
			}
			sourceVer = ver
			endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(reqFileClean), url.QueryEscape(archive.ExtractPath))
			wReq, wErr := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
			if wErr != nil {
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (worker req failed: %v)", reqFileClean, wErr))
				continue
			}
			wReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			client := s.httpClient
			if client == nil {
				client = &http.Client{Timeout: 30 * time.Second}
			}
			wResp, wErr := client.Do(wReq)
			if wErr != nil || wResp.StatusCode != 200 {
				if wResp != nil {
					wResp.Body.Close()
				}
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (worker download failed)", reqFileClean))
				continue
			}
			fileSize = wResp.ContentLength
			readStream = wResp.Body
		} else {
			fullPath := filepath.Join(base, reqFileClean)
			if !model.IsSafeSubpath(base, fullPath) {
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (unsafe path)", reqFileClean))
				continue
			}
			info, statErr := os.Stat(fullPath)
			if statErr != nil || !info.Mode().IsRegular() {
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (stat failed)", reqFileClean))
				continue
			}
			fileSize = info.Size()
			sourceVer = fmt.Sprintf("%d-%d", fileSize, info.ModTime().UnixNano())
			f, oErr := os.Open(fullPath)
			if oErr != nil {
				skippedFiles = append(skippedFiles, fmt.Sprintf("%s (open failed: %v)", reqFileClean, oErr))
				continue
			}
			readStream = f
		}

		if singleLimit > 0 && fileSize > singleLimit {
			readStream.Close()
			skippedFiles = append(skippedFiles, fmt.Sprintf("%s (%d bytes > %d single limit)", reqFileClean, fileSize, singleLimit))
			continue
		}
		if totalLimit > 0 && totalBytes+fileSize > totalLimit {
			readStream.Close()
			skippedFiles = append(skippedFiles, fmt.Sprintf("%s (%d bytes exceeds total budget)", reqFileClean, fileSize))
			continue
		}

		matID := diagnosis.ID("mat-")
		baseName := filepath.Base(reqFileClean)
		if baseName == "" || baseName == "." {
			baseName = "content.log"
		}
		entryPath := fmt.Sprintf("inputs/%s/%s", matID, baseName)

		contentBytes, rErr := io.ReadAll(io.LimitReader(readStream, fileSize+1))
		readStream.Close()
		if rErr != nil {
			skippedFiles = append(skippedFiles, fmt.Sprintf("%s (read error: %v)", reqFileClean, rErr))
			continue
		}
		actualSize := int64(len(contentBytes))
		h := sha256.Sum256(contentBytes)
		contentHash := hex.EncodeToString(h[:])

		hdr := &tar.Header{
			Name:     entryPath,
			Mode:     0400,
			Size:     actualSize,
			ModTime:  time.Now().UTC(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			break
		}
		if _, err := tw.Write(contentBytes); err != nil {
			break
		}

		manifest := model.MaterializationManifest{
			SchemaVersion:      2,
			Owner:              j.Owner,
			MaterializationID:  matID,
			JobID:              j.ID,
			IssueID:            targetRun.IssueID,
			PolicyRevision:     j.Revision,
			ArchiveID:          j.ArchiveID,
			FileID:             reqFileClean,
			SourceRelativePath: reqFileClean,
			SourceVersion:      sourceVer,
			SourceSHA256:       contentHash,
			ContentSHA256:      contentHash,
			ContentSize:        actualSize,
			Selection:          model.MaterializationSelection{Kind: "full"},
			LocalRelativePath:  entryPath,
			LineMapID:          "map-" + matID,
			Complete:           true,
			Encoding:           "utf-8",
		}
		entries = append(entries, manifest)
		totalBytes += actualSize

		diskPath := s.materializationDataPath(matID)
		_ = os.WriteFile(diskPath, contentBytes, 0600)
		newRecords[matID] = &model.MaterializationRecord{
			Manifest:  manifest,
			Status:    "available",
			CreatedAt: time.Now().UTC(),
			ExpiresAt: time.Now().UTC().Add(12 * time.Hour),
			RuntimeID: rt.ID,
			RunID:     req.RunID,
		}
	}

	if len(newRecords) > 0 {
		_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if job.Materializations == nil {
				job.Materializations = make(map[string]*model.MaterializationRecord, len(newRecords))
			}
			for matID, matRecord := range newRecords {
				job.Materializations[matID] = matRecord
			}
			return nil
		})
		for matID := range newRecords {
			s.matJobIndex.Store(matID, j.ID)
		}
	}

	bundleManifest := model.MaterializationBundleManifest{
		SchemaVersion: 1,
		JobID:         req.JobID,
		RunID:         req.RunID,
		Component:     req.Component,
		TotalFiles:    len(entries),
		TotalBytes:    totalBytes,
		Entries:       entries,
		SkippedFiles:  skippedFiles,
	}

	manifestBytes, _ := json.MarshalIndent(bundleManifest, "", "  ")
	hdr := &tar.Header{
		Name:     "bundle-manifest.json",
		Mode:     0600,
		Size:     int64(len(manifestBytes)),
		ModTime:  time.Now().UTC(),
		Typeflag: tar.TypeReg,
	}
	_ = tw.WriteHeader(hdr)
	_, _ = tw.Write(manifestBytes)

	_ = tw.Close()
	_ = gw.Close()
}

func (s *Server) findJobForMaterialization(r *http.Request, matID string) (*model.DiagnosisJob, error) {
	if jobID := r.Header.Get("X-Job-ID"); jobID != "" {
		return s.store.GetDiagnosis(jobID)
	}
	if v, ok := s.matJobIndex.Load(matID); ok {
		if jobID, ok := v.(string); ok && jobID != "" {
			j, err := s.store.GetDiagnosis(jobID)
			if err == nil && j != nil && j.Materializations != nil {
				if _, exists := j.Materializations[matID]; exists {
					return j, nil
				}
			}
			s.matJobIndex.Delete(matID)
		}
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		if jobs[i].Materializations != nil {
			if _, ok := jobs[i].Materializations[matID]; ok {
				s.matJobIndex.Store(matID, jobs[i].ID)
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
	if v, ok := s.artifactJobIndex.Load(artID); ok {
		if jobID, ok := v.(string); ok && jobID != "" {
			j, err := s.store.GetDiagnosis(jobID)
			if err == nil && j != nil {
				for _, a := range j.Artifacts {
					if a.ID == artID {
						return j, nil
					}
				}
			}
			s.artifactJobIndex.Delete(artID)
		}
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		for _, a := range jobs[i].Artifacts {
			if a.ID == artID {
				s.artifactJobIndex.Store(artID, jobs[i].ID)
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
	if _, e := s.diagnosisOwner(j); e != nil {
		s.diagnosisMu.Unlock()
		http.Error(w, e.Error(), 403)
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

	s.diagnosisMu.Unlock()
	diskPath, openErr := s.ensureMaterializationSnapshot(r.Context(), j, rec)
	if openErr != nil {
		diagnosisError(w, openErr)
		return
	}
	f, openErr := os.Open(diskPath)
	if openErr != nil {
		diagnosisError(w, openErr)
		return
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		diagnosisError(w, e)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%s\"", rec.Manifest.ContentSHA256))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, rec.Manifest.FileID, info.ModTime(), f)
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

	j, err := s.store.GetDiagnosis(req.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	if _, e := s.diagnosisOwner(j); e != nil {
		http.Error(w, e.Error(), 403)
		return
	}
	targetRun, err := s.validateActiveRun(j, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	// Renew lease for active run while preparing materialization
	_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == req.RunID && job.Runs[idx].Status == "running" {
				job.Runs[idx].LeaseUntil = time.Now().UTC().Add(3 * time.Minute)
				break
			}
		}
		return nil
	})

	ev, err := s.registerLocalEvidenceCore(r.Context(), j, targetRun, rt, req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	deduplicated := false
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		if _, e := s.validateActiveRun(job, req.RunID, rt); e != nil {
			return e
		}
		if dup := findDuplicateEvidence(job.Evidence, *ev); dup != nil {
			evCopy := *dup
			ev = &evCopy
			deduplicated = true
			return nil
		}
		if len(job.Evidence) >= job.Config.GetMaxEvidencePerJob() {
			return evidenceQuotaExhaustedErr(len(job.Evidence), job.Config.GetMaxEvidencePerJob())
		}
		job.Evidence = append(job.Evidence, *ev)
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"evidence_id":  ev.ID,
		"evidence":     *ev,
		"verified":     true,
		"deduplicated": deduplicated,
	})
}

func findDuplicateEvidence(existing []model.DiagnosisEvidence, candidate model.DiagnosisEvidence) *model.DiagnosisEvidence {
	candFile := strings.TrimSpace(candidate.File)
	candHash := strings.TrimSpace(candidate.SHA256)
	for idx := range existing {
		cur := &existing[idx]
		if strings.TrimSpace(cur.File) != candFile {
			continue
		}
		if cur.LineStart != candidate.LineStart || cur.LineEnd != candidate.LineEnd {
			continue
		}
		if candHash != "" && strings.TrimSpace(cur.SHA256) != "" && strings.TrimSpace(cur.SHA256) != candHash {
			continue
		}
		if candHash == "" && strings.TrimSpace(cur.Content) != strings.TrimSpace(candidate.Content) {
			continue
		}
		return cur
	}
	return nil
}

func evidenceQuotaExhaustedErr(current, limit int) error {
	return fmt.Errorf("【证据登记校验未通过】[evidence_quota_exhausted]：小队证据配额已达上限（%d/%d），请停止登记新证据并直接复用已登记 evidence_ids 提交结果", current, limit)
}

// registerLocalEvidenceCore performs authoritative server-side evidence verification from local observations.
func (s *Server) registerLocalEvidenceCore(ctx context.Context, j *model.DiagnosisJob, targetRun *model.DiagnosisRun, rt model.DiagnosisRuntime, req model.LocalEvidenceRegisterRequest) (*model.DiagnosisEvidence, error) {
	matRec, ok := j.Materializations[req.MaterializationID]
	if !ok {
		// Try to resolve materialization by file path or suffix within this run
		cleanMatID := strings.TrimPrefix(req.MaterializationID, "../")
		cleanMatID = strings.TrimPrefix(cleanMatID, "inputs/")
		for _, rec := range j.Materializations {
			if rec.RunID == targetRun.ID && (rec.Manifest.MaterializationID == cleanMatID || rec.Manifest.SourceRelativePath == cleanMatID || strings.HasSuffix(rec.Manifest.SourceRelativePath, cleanMatID) || rec.Manifest.LocalRelativePath == cleanMatID || strings.HasSuffix(rec.Manifest.LocalRelativePath, cleanMatID)) {
				matRec = rec
				ok = true
				if rec.Manifest.Selection.Kind == "full" {
					break
				}
			}
		}
	}
	if !ok && j.ArchiveID != "" {
		// Fallback: If not explicitly materialized in j.Materializations, resolve against authorized archive extract
		cleanFile := strings.TrimPrefix(req.MaterializationID, "../")
		cleanFile = strings.TrimPrefix(cleanFile, "inputs/")
		cleanFile = strings.TrimPrefix(cleanFile, "/")
		issue := diagnosis.Issue(j, targetRun.IssueID)
		if issue != nil && cleanFile != "" && diagnosis.IsFileAllowedForIssue(j, issue, cleanFile) {
			if archive, aErr := s.store.GetArchive(j.ArchiveID); aErr == nil {
				extractDirs := []string{archive.ExtractPath}
				if s.store != nil && archive.Username != "" {
					extractDirs = append(extractDirs, s.store.GetUserExtractDir(archive.Username, archive.ID))
				}
				for _, ed := range extractDirs {
					if ed == "" {
						continue
					}
					if base, bErr := filepath.EvalSymlinks(ed); bErr == nil {
						if full, fErr := filepath.EvalSymlinks(filepath.Join(base, cleanFile)); fErr == nil {
							if model.IsSafeSubpath(base, full) {
								if fi, sErr := os.Stat(full); sErr == nil && !fi.IsDir() {
									matRec = &model.MaterializationRecord{
										RunID:     targetRun.ID,
										RuntimeID: rt.ID,
										Manifest: model.MaterializationManifest{
											MaterializationID:  "auto-" + filepath.Base(cleanFile),
											SourceRelativePath: cleanFile,
											LocalRelativePath:  "inputs/" + cleanFile,
											Selection:          model.MaterializationSelection{Kind: "full"},
										},
									}
									ok = true
									break
								}
							}
						}
					}
				}
			}
		}
	}
	if !ok {
		return nil, fmt.Errorf("materialization_not_found: 未找到与 %q 对应的物化记录或授权日志文件", req.MaterializationID)
	}

	if matRec.RunID != targetRun.ID || matRec.RuntimeID != rt.ID {
		return nil, errors.New("scope_denied: materialization does not belong to this run")
	}

	issue := diagnosis.Issue(j, targetRun.IssueID)
	if issue == nil || !diagnosis.IsFileAllowedForIssue(j, issue, matRec.Manifest.SourceRelativePath) {
		return nil, errors.New("scope_denied: materialization source is not in authorized component scope")
	}

	if req.LocalStartLine <= 0 {
		req.LocalStartLine = 1
	}
	if req.LocalEndLine <= 0 {
		req.LocalEndLine = req.LocalStartLine
	}
	if req.LocalEndLine < req.LocalStartLine {
		req.LocalEndLine = req.LocalStartLine
	}
	// Automatically clamp evidence window to 100 lines max instead of hard-rejecting with HTTP 400
	if req.LocalEndLine-req.LocalStartLine >= 100 {
		req.LocalEndLine = req.LocalStartLine + 99
	}
	diskPath, err := s.ensureMaterializationSnapshot(ctx, j, matRec)
	if err != nil {
		return nil, err
	}

	// 3-Tier server evidence resolution:
	// Tier 1: Try reading as slice-relative lines from diskPath
	// Tier 2: Try interpreting as 1-based source physical lines
	// Tier 3: Excerpt auto-snap (search in slice, full file, or sibling materialization)
	var serverContent string
	var origStart, origEnd int64
	resolved := false

	// Tier 1A: If materialization is a line_window and caller passed physical 1-based lines within the window,
	// automatically project to slice-relative lines.
	if matRec.Manifest.Selection.Kind == "line_window" &&
		req.LocalStartLine >= matRec.Manifest.Selection.StartLine &&
		req.LocalStartLine <= matRec.Manifest.Selection.EndLine {
		sliceStart := req.LocalStartLine - matRec.Manifest.Selection.StartLine + 1
		sliceEnd := req.LocalEndLine - matRec.Manifest.Selection.StartLine + 1
		if sliceEnd < sliceStart {
			sliceEnd = sliceStart
		}
		reqCount := int(sliceEnd - sliceStart + 1)
		sLines, _, _, sErr := worker.ReadFileLinesWithIndex(diskPath, int(sliceStart), reqCount)
		if sErr == nil && len(sLines) == reqCount {
			candidate := strings.Join(sLines, "\n")
			if matchesEvidenceExcerpt(candidate, req.Excerpt) {
				serverContent = candidate
				origStart = req.LocalStartLine
				origEnd = req.LocalEndLine
				resolved = true
			}
		}
	}

	// Tier 1B: Slice-relative reading
	var lines []string
	var readErr error
	if !resolved {
		lines, _, _, readErr = worker.ReadFileLinesWithIndex(diskPath, int(req.LocalStartLine), int(req.LocalEndLine-req.LocalStartLine+1))
		if readErr == nil && int64(len(lines)) == req.LocalEndLine-req.LocalStartLine+1 {
			candidateContent := strings.Join(lines, "\n")
			if matchesEvidenceExcerpt(candidateContent, req.Excerpt) {
				serverContent = candidateContent
				origStart = req.LocalStartLine
				origEnd = req.LocalEndLine
				if matRec.Manifest.Selection.Kind == "line_window" {
					origStart = matRec.Manifest.Selection.StartLine + req.LocalStartLine - 1
					origEnd = matRec.Manifest.Selection.StartLine + req.LocalEndLine - 1
				} else if matRec.Manifest.Selection.Kind == "time_window" {
					if f, e := os.Open(diskPath + ".map"); e == nil {
						defer f.Close()
						if _, e = f.Seek((req.LocalStartLine-1)*8, io.SeekStart); e == nil {
							var physical int64
							if e = binary.Read(f, binary.LittleEndian, &physical); e == nil {
								origStart = physical
							}
						}
						if _, e = f.Seek((req.LocalEndLine-1)*8, io.SeekStart); e == nil {
							var physical int64
							if e = binary.Read(f, binary.LittleEndian, &physical); e == nil {
								origEnd = physical
							}
						}
					}
				}
				resolved = true
			}
		}
	}

	// Resolve physical full source path for Tier 2 and Tier 3 fallback
	var sourceFullPath string
	if archive, aErr := s.store.GetArchive(j.ArchiveID); aErr == nil {
		extractDirs := []string{archive.ExtractPath}
		if s.store != nil && archive.Username != "" {
			extractDirs = append(extractDirs, s.store.GetUserExtractDir(archive.Username, archive.ID))
		}
		for _, ed := range extractDirs {
			if ed == "" {
				continue
			}
			if base, bErr := filepath.EvalSymlinks(ed); bErr == nil {
				if full, fErr := filepath.EvalSymlinks(filepath.Join(base, matRec.Manifest.SourceRelativePath)); fErr == nil {
					if model.IsSafeSubpath(base, full) {
						if _, sErr := os.Stat(full); sErr == nil {
							sourceFullPath = full
							break
						}
					}
				}
			}
		}
	}

	// Tier 2: Physical line interpretation
	var physReadSuccess bool
	if !resolved && sourceFullPath != "" {
		reqCount := int(req.LocalEndLine - req.LocalStartLine + 1)
		physLines, _, _, pErr := worker.ReadFileLinesWithIndex(sourceFullPath, int(req.LocalStartLine), reqCount)
		if pErr == nil && len(physLines) > 0 {
			if int64(len(physLines)) == int64(reqCount) {
				physReadSuccess = true
			}
			candidateContent := strings.Join(physLines, "\n")
			if matchesEvidenceExcerpt(candidateContent, req.Excerpt) {
				serverContent = candidateContent
				origStart = req.LocalStartLine
				origEnd = req.LocalStartLine + int64(len(physLines)) - 1
				resolved = true
			}
		}
	}

	// Tier 3: Excerpt auto-snap (if excerpt provided and resolution failed)
	if !resolved && req.Excerpt != "" {
		cleanEx := normalizeEvidenceExcerpt(req.Excerpt)
		if len(cleanEx) >= 8 {
			trySnapInFile := func(targetPath string, isSlice bool) bool {
				info, sErr := os.Stat(targetPath)
				if sErr != nil || info.Size() > 16<<20 {
					return false
				}
				contentBytes, rErr := os.ReadFile(targetPath)
				if rErr != nil {
					return false
				}
				normStr := strings.ReplaceAll(string(contentBytes), "\r\n", "\n")
				idx := strings.Index(normStr, cleanEx)
				if idx < 0 {
					return false
				}
				lineNum := int64(strings.Count(normStr[:idx], "\n")) + 1
				matchLines := strings.Split(cleanEx, "\n")
				snapLines, _, _, _ := worker.ReadFileLinesWithIndex(targetPath, int(lineNum), len(matchLines))
				if len(snapLines) == len(matchLines) {
					serverContent = strings.Join(snapLines, "\n")
					origStart = lineNum
					origEnd = lineNum + int64(len(matchLines)) - 1
					if isSlice && matRec.Manifest.Selection.Kind == "line_window" {
						origStart = matRec.Manifest.Selection.StartLine + lineNum - 1
						origEnd = origStart + int64(len(matchLines)) - 1
					}
					return true
				}
				return false
			}

			// Try finding in slice diskPath first
			if trySnapInFile(diskPath, true) {
				resolved = true
			} else if sourceFullPath != "" && trySnapInFile(sourceFullPath, false) {
				resolved = true
			}
		}
	}

	if !resolved {
		// If slice-reading or physical source reading was within bounds but excerpt comparison strictly failed
		if (readErr == nil && int64(len(lines)) == req.LocalEndLine-req.LocalStartLine+1) || physReadSuccess {
			return nil, fmt.Errorf("evidence_unverifiable: local excerpt does not match server content (start=%d, end=%d)", req.LocalStartLine, req.LocalEndLine)
		}
		return nil, fmt.Errorf("local line range exceeds materialized content (start=%d, end=%d)", req.LocalStartLine, req.LocalEndLine)
	}

	if len(serverContent) > 64000 {
		return nil, errors.New("evidence exceeds 64KB; narrow line range")
	}
	ev := newDiagnosisEvidence(targetRun.IssueID, matRec.Manifest.SourceRelativePath, origStart, origEnd, serverContent)
	ev.FileVersion = matRec.Manifest.SourceVersion
	ev.Verified = true
	return &ev, nil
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

		if _, e := s.diagnosisOwner(j); e != nil {
			http.Error(w, e.Error(), 403)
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

		cleanName, nErr := sanitizeArtifactFilename(req.Filename)
		if nErr != nil {
			http.Error(w, nErr.Error(), http.StatusBadRequest)
			return
		}
		if qErr := checkArtifactJobQuota(j, req.SizeBytes); qErr != nil {
			http.Error(w, qErr.Error(), http.StatusBadRequest)
			return
		}

		artID := diagnosis.ID("art-")
		artifact := model.AnalysisArtifact{
			ID:                    artID,
			JobID:                 req.JobID,
			IssueID:               targetRun.IssueID,
			RunID:                 req.RunID,
			RuntimeID:             rt.ID,
			Filename:              cleanName,
			FileType:              inferArtifactFileType(cleanName, req.FileType),
			Description:           truncateArtifactDescription(req.Description),
			ContentType:           strings.TrimSpace(req.ContentType),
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
		s.artifactJobIndex.Store(artID, j.ID)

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

		j, err := s.findJobForArtifact(r, artID)
		if err != nil {
			s.diagnosisMu.Unlock()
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
			s.diagnosisMu.Unlock()
			http.NotFound(w, r)
			return
		}

		_, err = s.validateActiveRun(j, targetArt.RunID, rt)
		if err != nil {
			s.diagnosisMu.Unlock()
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		if targetArt.Status == "finalized" {
			s.diagnosisMu.Unlock()
			http.Error(w, "cannot upload to finalized artifact", http.StatusBadRequest)
			return
		}

		if targetArt.ExpectedSizeBytes > 0 && int64(len(data)) > targetArt.ExpectedSizeBytes {
			expected := targetArt.ExpectedSizeBytes
			s.diagnosisMu.Unlock()
			http.Error(w, fmt.Sprintf("size exceeds reserved quota: expected max %d bytes, got %d bytes", expected, len(data)), http.StatusBadRequest)
			return
		}
		if targetArt.ExpectedSHA256 != "" && actualHash != targetArt.ExpectedSHA256 {
			expected := targetArt.ExpectedSHA256
			s.diagnosisMu.Unlock()
			http.Error(w, fmt.Sprintf("sha256 mismatch: expected %s, got %s", expected, actualHash), http.StatusBadRequest)
			return
		}

		jobID := j.ID
		runID := targetArt.RunID
		diskPath := s.artifactDataPath(artID)
		s.diagnosisMu.Unlock()

		tmpPath := diskPath + ".tmp"
		if writeErr := os.WriteFile(tmpPath, data, 0600); writeErr != nil {
			_ = os.Remove(tmpPath)
			diagnosisError(w, fmt.Errorf("persisting artifact data: %w", writeErr))
			return
		}
		if renameErr := os.Rename(tmpPath, diskPath); renameErr != nil {
			_ = os.Remove(tmpPath)
			diagnosisError(w, fmt.Errorf("finalizing artifact data: %w", renameErr))
			return
		}

		s.diagnosisMu.Lock()
		err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			for idx := range job.Artifacts {
				if job.Artifacts[idx].ID == artID {
					if job.Artifacts[idx].Status == "finalized" {
						return errors.New("cannot upload to finalized artifact")
					}
					if job.Artifacts[idx].RunID != runID {
						return errors.New("artifact run mismatch")
					}
					job.Artifacts[idx].SizeBytes = int64(len(data))
					job.Artifacts[idx].SHA256 = actualHash
					job.Artifacts[idx].Status = "uploaded"
					job.Artifacts[idx].StoragePath = diskPath
					return nil
				}
			}
			return errors.New("artifact not found")
		})
		s.diagnosisMu.Unlock()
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

		dlURL := s.artifactRelativeDownloadURL(j.ID, artID)
		shareURL := s.ensureArtifactShareDownloadURL(j.ID, j.ArchiveID, artID, j.Owner)
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"artifact_id":        artID,
			"status":             "finalized",
			"download_url":       dlURL,
			"share_download_url": shareURL,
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
