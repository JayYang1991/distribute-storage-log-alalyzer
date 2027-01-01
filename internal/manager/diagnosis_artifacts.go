package manager

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

const (
	maxArtifactSizeBytes        int64 = 32 << 20  // 32 MiB per file
	maxArtifactsPerJob          int   = 50        // 50 files per job
	maxTotalArtifactBytesPerJob int64 = 128 << 20 // 128 MiB per job
	maxOutputFilesPerFinding    int   = 20
	maxArtifactDescRunes        int   = 500
)

func sanitizeArtifactFilename(raw string) (string, error) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	raw = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, raw)
	name := filepath.Base(raw)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", errors.New("invalid artifact filename")
	}
	if utf8.RuneCountInString(name) > 180 {
		ext := filepath.Ext(name)
		baseRunes := []rune(strings.TrimSuffix(name, ext))
		if len(baseRunes) > 160 {
			baseRunes = baseRunes[:160]
		}
		name = string(baseRunes) + ext
	}
	return name, nil
}

func inferArtifactFileType(filename, explicit string) string {
	ft := strings.ToLower(strings.TrimSpace(explicit))
	if ft != "" {
		return ft
	}
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".py", ".sh", ".bash", ".go", ".js", ".ts", ".ps1", ".bat", ".pl", ".rb", ".sql":
		return "script"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".pdf":
		return "chart"
	case ".md", ".txt", ".html", ".htm", ".docx":
		return "report"
	case ".csv", ".tsv", ".xlsx":
		return "table"
	case ".json", ".jsonl", ".yaml", ".yml", ".xml":
		return "json"
	case ".log":
		return "log"
	case ".zip", ".tar", ".gz", ".tgz":
		return "archive"
	default:
		return "data"
	}
}

func safeArtifactDownloadContentType(filename, declared string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".html", ".htm", ".svg", ".js", ".mjs", ".xml", ".xhtml":
		return "application/octet-stream"
	}
	ct := strings.TrimSpace(declared)
	if ct != "" {
		lower := strings.ToLower(ct)
		if strings.Contains(lower, "html") || strings.Contains(lower, "svg") || strings.Contains(lower, "javascript") || strings.Contains(lower, "xml") {
			return "application/octet-stream"
		}
		return ct
	}
	guessed := mime.TypeByExtension(ext)
	if guessed != "" {
		lower := strings.ToLower(guessed)
		if !strings.Contains(lower, "html") && !strings.Contains(lower, "svg") && !strings.Contains(lower, "javascript") && !strings.Contains(lower, "xml") {
			return guessed
		}
	}
	return "application/octet-stream"
}

func decodeArtifactPayload(content, encoding string) ([]byte, error) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "base64" {
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(content))
		if err != nil {
			return nil, fmt.Errorf("invalid base64 content: %w", err)
		}
		return data, nil
	}
	return []byte(content), nil
}

func formatArtifactSizeHuman(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	kb := float64(bytes) / 1024.0
	if kb < 1024 {
		return fmt.Sprintf("%.1f KB", kb)
	}
	mb := kb / 1024.0
	return fmt.Sprintf("%.1f MB", mb)
}

func asciiFallbackFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' && r != ';' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := strings.TrimSpace(b.String())
	if res == "" {
		return "artifact.bin"
	}
	return res
}

func truncateArtifactDescription(desc string) string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return ""
	}
	if utf8.RuneCountInString(desc) <= maxArtifactDescRunes {
		return desc
	}
	return string([]rune(desc)[:maxArtifactDescRunes])
}

func checkArtifactJobQuota(j *model.DiagnosisJob, addBytes int64) error {
	if j == nil {
		return errors.New("job is required")
	}
	if len(j.Artifacts) >= maxArtifactsPerJob {
		return fmt.Errorf("artifact count exceeds job limit (%d)", maxArtifactsPerJob)
	}
	var total int64
	for _, a := range j.Artifacts {
		if a.SizeBytes > 0 {
			total += a.SizeBytes
		} else if a.ExpectedSizeBytes > 0 {
			total += a.ExpectedSizeBytes
		}
	}
	if total+addBytes > maxTotalArtifactBytesPerJob {
		return fmt.Errorf("total artifact size exceeds job budget (128 MiB)")
	}
	return nil
}

func (s *Server) ensureJobShareToken(jobID, archiveID, createdBy string) (string, string) {
	jobID = strings.TrimSpace(jobID)
	archiveID = strings.TrimSpace(archiveID)
	if jobID == "" || s.store == nil {
		return "", archiveID
	}
	if archiveID == "" {
		if job, err := s.store.GetDiagnosis(jobID); err == nil && job != nil {
			archiveID = strings.TrimSpace(job.ArchiveID)
		}
	}
	if existing := s.store.FindJobShareLink(jobID); existing != nil && existing.ID != "" {
		return existing.ID, strings.TrimSpace(existing.ArchiveID)
	}
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", archiveID
	}
	shareID := "sh_" + hex.EncodeToString(tokenBytes)
	if strings.TrimSpace(createdBy) == "" {
		createdBy = "im-bot"
	}
	share := &model.ShareLink{
		ID:        shareID,
		ArchiveID: archiveID,
		JobID:     jobID,
		CreatedBy: createdBy,
		CreatedAt: time.Now(),
	}
	if err := s.store.SaveShareLink(share); err != nil {
		return "", archiveID
	}
	return shareID, archiveID
}

func (s *Server) artifactRelativeDownloadURL(jobID, artID string) string {
	return fmt.Sprintf("/api/diagnosis/jobs/%s/artifacts/%s/download", url.PathEscape(jobID), url.PathEscape(artID))
}

func (s *Server) ensureArtifactShareDownloadURL(jobID, archiveID, artID, createdBy string) string {
	base := strings.TrimRight(strings.TrimSpace(s.effectiveChatGatewayConfig().PublicWebURL), "/")
	if base == "" || jobID == "" || artID == "" {
		return ""
	}
	shareID, _ := s.ensureJobShareToken(jobID, archiveID, createdBy)
	if shareID == "" {
		return ""
	}
	return fmt.Sprintf("%s%s?share=%s", base, s.artifactRelativeDownloadURL(jobID, artID), url.QueryEscape(shareID))
}

func (s *Server) populateJobArtifactLinks(j *model.DiagnosisJob, createdBy string) {
	if j == nil || len(j.Artifacts) == 0 {
		return
	}
	base := strings.TrimRight(strings.TrimSpace(s.effectiveChatGatewayConfig().PublicWebURL), "/")
	var shareID string
	shareResolved := false
	for i := range j.Artifacts {
		art := &j.Artifacts[i]
		if art.Status != "finalized" && art.Status != "verified" {
			continue
		}
		art.DownloadURL = s.artifactRelativeDownloadURL(j.ID, art.ID)
		if base != "" {
			if !shareResolved {
				shareID, _ = s.ensureJobShareToken(j.ID, j.ArchiveID, createdBy)
				shareResolved = true
			}
			if shareID != "" {
				art.ShareDownloadURL = fmt.Sprintf("%s%s?share=%s", base, art.DownloadURL, url.QueryEscape(shareID))
			}
		}
	}
}

func (s *Server) createDirectTaskArtifact(j *model.DiagnosisJob, runID, issueID, runtimeID string, spec model.TaskOutputFileSpec, sourceMats []string, reproducibleScript string) (*model.AnalysisArtifact, error) {
	if j == nil {
		return nil, errors.New("job is required")
	}
	cleanName, err := sanitizeArtifactFilename(spec.Filename)
	if err != nil {
		return nil, err
	}
	data, err := decodeArtifactPayload(spec.Content, spec.ContentEncoding)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxArtifactSizeBytes {
		return nil, fmt.Errorf("artifact size (%d bytes) exceeds 32 MiB budget", len(data))
	}

	s.diagnosisMu.Lock()
	latest, err := s.store.GetDiagnosis(j.ID)
	if err != nil {
		s.diagnosisMu.Unlock()
		return nil, err
	}
	if err := checkArtifactJobQuota(latest, int64(len(data))); err != nil {
		s.diagnosisMu.Unlock()
		return nil, err
	}
	s.diagnosisMu.Unlock()

	artID := diagnosis.ID("art-")
	diskPath := s.artifactDataPath(artID)
	if err := os.MkdirAll(filepath.Dir(diskPath), 0700); err != nil {
		return nil, fmt.Errorf("preparing artifact directory: %w", err)
	}
	tmpPath := diskPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("persisting artifact data: %w", err)
	}
	if err := os.Rename(tmpPath, diskPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalizing artifact data: %w", err)
	}

	sum := sha256.Sum256(data)
	actualHash := hex.EncodeToString(sum[:])
	fileType := inferArtifactFileType(cleanName, spec.FileType)
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(cleanName)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	artifact := model.AnalysisArtifact{
		ID:                    artID,
		JobID:                 j.ID,
		IssueID:               issueID,
		RunID:                 runID,
		RuntimeID:             runtimeID,
		Filename:              cleanName,
		FileType:              fileType,
		Description:           truncateArtifactDescription(spec.Description),
		ContentType:           contentType,
		SizeBytes:             int64(len(data)),
		SHA256:                actualHash,
		ExpectedSizeBytes:     int64(len(data)),
		ExpectedSHA256:        actualHash,
		SourceMaterialization: sourceMats,
		ReproducibleScript:    reproducibleScript,
		Status:                "finalized",
		StoragePath:           diskPath,
		CreatedAt:             time.Now().UTC(),
	}

	s.diagnosisMu.Lock()
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		if qErr := checkArtifactJobQuota(job, int64(len(data))); qErr != nil {
			return qErr
		}
		job.Artifacts = append(job.Artifacts, artifact)
		return nil
	})
	s.diagnosisMu.Unlock()
	if err != nil {
		_ = os.Remove(diskPath)
		return nil, err
	}
	s.artifactJobIndex.Store(artID, j.ID)

	artifact.DownloadURL = s.artifactRelativeDownloadURL(j.ID, artID)
	artifact.ShareDownloadURL = s.ensureArtifactShareDownloadURL(j.ID, latest.ArchiveID, artID, latest.Owner)
	return &artifact, nil
}

func (s *Server) materializeFindingOutputFiles(j *model.DiagnosisJob, runID, issueID, runtimeID string, result *model.DiagnosisFinding) {
	if j == nil || result == nil || len(result.OutputFiles) == 0 {
		return
	}
	if _, err := diagnosis.ActiveRun(j, runID, runtimeID, time.Now()); err != nil {
		log.Printf("[Artifact] skip output_files materialization for inactive run job=%s run=%s runtime=%s: %v", j.ID, runID, runtimeID, err)
		return
	}
	limit := len(result.OutputFiles)
	if limit > maxOutputFilesPerFinding {
		limit = maxOutputFilesPerFinding
	}
	for i := 0; i < limit; i++ {
		spec := &result.OutputFiles[i]
		if strings.TrimSpace(spec.ArtifactID) != "" || strings.TrimSpace(spec.Filename) == "" || spec.Content == "" {
			continue
		}
		art, err := s.createDirectTaskArtifact(j, runID, issueID, runtimeID, *spec, nil, "")
		if err != nil {
			log.Printf("[Artifact] materialize output_file %q failed for job=%s run=%s: %v", spec.Filename, j.ID, runID, err)
			continue
		}
		spec.ArtifactID = art.ID
		spec.Content = ""
	}
}

func (s *Server) handleListDiagnosisArtifacts(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, u *model.User) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.populateJobArtifactLinks(j, u.Username)
	out := make([]model.AnalysisArtifact, 0, len(j.Artifacts))
	for _, a := range j.Artifacts {
		if a.Status == "finalized" || a.Status == "verified" {
			out = append(out, a)
		}
	}
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"job_id":    j.ID,
		"artifacts": out,
	})
}

func (s *Server) handleDownloadDiagnosisArtifact(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, artID string, _ *model.User) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	artID = strings.TrimSpace(artID)
	if artID == "" {
		http.NotFound(w, r)
		return
	}
	var target *model.AnalysisArtifact
	for i := range j.Artifacts {
		if j.Artifacts[i].ID == artID {
			target = &j.Artifacts[i]
			break
		}
	}
	if target == nil || (target.Status != "finalized" && target.Status != "verified") {
		http.NotFound(w, r)
		return
	}

	diskPath := s.artifactDataPath(artID)
	absExpected, err := filepath.Abs(diskPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	baseDir, err := filepath.Abs(filepath.Dir(diskPath))
	if err != nil || !strings.HasPrefix(absExpected, baseDir+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(absExpected)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	safeCT := safeArtifactDownloadContentType(target.Filename, target.ContentType)
	asciiName := asciiFallbackFilename(target.Filename)
	encodedName := url.PathEscape(target.Filename)
	w.Header().Set("Content-Type", safeCT)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", asciiName, encodedName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, asciiName, info.ModTime(), f)
}

func (s *Server) cleanupDiagnosisArtifactFiles(j *model.DiagnosisJob) {
	if j == nil || len(j.Artifacts) == 0 {
		return
	}
	for _, art := range j.Artifacts {
		if art.ID == "" {
			continue
		}
		s.artifactJobIndex.Delete(art.ID)
		_ = os.Remove(s.artifactDataPath(art.ID))
	}
}

func reportFormatPreferenceRank(filename string) int {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filename))) {
	case ".docx":
		return 1
	case ".html", ".htm":
		return 2
	case ".md":
		return 3
	default:
		return 99
	}
}

func (s *Server) buildChatArtifactLinks(job *model.DiagnosisJob) []model.ChatArtifactLink {
	if job == nil || len(job.Artifacts) == 0 {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(s.effectiveChatGatewayConfig().PublicWebURL), "/")
	var shareID string
	shareResolved := false
	out := make([]model.ChatArtifactLink, 0, len(job.Artifacts))
	for _, art := range job.Artifacts {
		if art.Status != "finalized" && art.Status != "verified" {
			continue
		}
		dlURL := s.artifactRelativeDownloadURL(job.ID, art.ID)
		if base != "" {
			if !shareResolved {
				shareID, _ = s.ensureJobShareToken(job.ID, job.ArchiveID, job.Owner)
				shareResolved = true
			}
			if shareID != "" {
				dlURL = fmt.Sprintf("%s%s?share=%s", base, dlURL, url.QueryEscape(shareID))
			} else {
				dlURL = base + dlURL
			}
		}
		out = append(out, model.ChatArtifactLink{
			ArtifactID:  art.ID,
			Filename:    art.Filename,
			FileType:    art.FileType,
			Description: strings.TrimSpace(art.Description),
			SizeBytes:   art.SizeBytes,
			DownloadURL: dlURL,
			GatewayPath: fmt.Sprintf("/api/chat/v1/jobs/%s/artifacts/%s", url.PathEscape(job.ID), url.PathEscape(art.ID)),
			SHA256:      art.SHA256,
		})
	}
	if len(out) == 0 {
		return nil
	}
	if policy := job.Config.ResolvedReportDelivery; policy != nil {
		mode := policy.EffectiveIMDeliveryMode()
		if mode == "file_attachment" || mode == "summary_images_file" {
			maxBytes := int64(policy.EffectiveMaxIMFileSizeMB()) * 1024 * 1024
			bestIdx := -1
			bestRank := 100
			for i := range out {
				if !strings.EqualFold(out[i].FileType, "report") {
					continue
				}
				if maxBytes > 0 && out[i].SizeBytes > maxBytes {
					continue
				}
				rank := reportFormatPreferenceRank(out[i].Filename)
				if rank < bestRank {
					bestRank = rank
					bestIdx = i
				}
			}
			if bestIdx >= 0 {
				out[bestIdx].DeliverToIM = true
				out[bestIdx].MediaKind = "file"
			}
		}
	}
	return out
}

func formatChatArtifactSection(links []model.ChatArtifactLink) string {
	if len(links) == 0 {
		return ""
	}
	lines := []string{fmt.Sprintf("📎 生成文件（共 %d 个）：", len(links))}
	const maxItems = 10
	for i, item := range links {
		if i >= maxItems {
			lines = append(lines, fmt.Sprintf("... 其余 %d 个文件请在任务详情中查看下载", len(links)-maxItems))
			break
		}
		sizeStr := formatArtifactSizeHuman(item.SizeBytes)
		desc := strings.TrimSpace(item.Description)
		if desc != "" {
			desc = truncateChatText(desc, 120)
			lines = append(lines, fmt.Sprintf("%d. %s（%s）— 作用：%s\n   下载：%s", i+1, item.Filename, sizeStr, desc, item.DownloadURL))
		} else {
			lines = append(lines, fmt.Sprintf("%d. %s（%s）\n   下载：%s", i+1, item.Filename, sizeStr, item.DownloadURL))
		}
	}
	return strings.Join(lines, "\n")
}
