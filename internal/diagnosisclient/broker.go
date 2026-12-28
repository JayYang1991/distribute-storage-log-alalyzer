package diagnosisclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

var materializationProgressInterval = 15 * time.Second

// TaskBroker connects native CLI tools and scripts to platform data, evidence, and artifact APIs.
type TaskBroker struct {
	client     *Client
	ws         *TaskWorkspace
	downloader *Downloader
}

// NewTaskBroker creates a new task-level broker bound to the execution instance.
func NewTaskBroker(client *Client, ws *TaskWorkspace) *TaskBroker {
	return &TaskBroker{
		client:     client,
		ws:         ws,
		downloader: NewDownloader(client),
	}
}

// ListLocalInputs lists all materializations currently downloaded and verified for this task.
func (b *TaskBroker) ListLocalInputs() ([]model.MaterializationManifest, error) {
	if b.ws == nil {
		return nil, errors.New("workspace is nil")
	}
	entries, err := os.ReadDir(b.ws.ManifestsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	manifests := make([]model.MaterializationManifest, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(b.ws.ManifestsDir, entry.Name()))
		if err != nil {
			continue
		}
		var m model.MaterializationManifest
		if err := json.Unmarshal(data, &m); err == nil {
			manifests = append(manifests, m)
		}
	}
	return manifests, nil
}

// RequestMaterialization requests an authorized log file or slice from the platform and downloads it atomically.
func (b *TaskBroker) RequestMaterialization(ctx context.Context, fileID string, sel model.MaterializationSelection, logFn ...func(string)) (*model.MaterializationManifest, string, error) {
	return b.requestMaterialization(ctx, fileID, sel, -1, logFn...)
}

// RequestMaterializationBundle requests a compressed bundle of files for a component or file list,
// streaming and extracting them into the workspace in a single round-trip.
func (b *TaskBroker) RequestMaterializationBundle(ctx context.Context, req model.MaterializationBundleRequest, logFn ...func(string)) (*model.MaterializationBundleManifest, error) {
	if b.downloader == nil {
		return nil, errors.New("downloader is nil")
	}
	return b.downloader.DownloadBundle(ctx, b.ws, req, logFn...)
}

// Preflight enforces the remaining budget against the actual manifest too, so a
// file growing after catalog planning cannot bypass the automatic download cap.
func (b *TaskBroker) requestMaterialization(ctx context.Context, fileID string, sel model.MaterializationSelection, maxBytes int64, logFn ...func(string)) (*model.MaterializationManifest, string, error) {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	reqPayload := map[string]interface{}{
		"job_id":    b.ws.JobID,
		"run_id":    b.ws.RunID,
		"file_id":   fileID,
		"selection": sel,
	}

	modeStr := sel.Kind
	if modeStr == "" {
		modeStr = "full"
	}
	emit(fmt.Sprintf("  • 向管理端请求日志物化切片: %s (模式: %s)...\n", fileID, modeStr))
	var manifest model.MaterializationManifest
	interval := materializationProgressInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	callDone := make(chan struct{})
	tickerDone := make(chan struct{})
	go func() {
		defer close(tickerDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		elapsed := 0
		stepSec := int(interval / time.Second)
		if stepSec <= 0 {
			stepSec = 1
		}
		for {
			select {
			case <-callDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				elapsed += stepSec
				emit(fmt.Sprintf("  ⏳ 管理端正在执行日志物化与时间窗口扫描，已耗时 %ds，运行租约正常保活中...\n", elapsed))
			}
		}
	}()
	err := b.client.call(ctx, "materializations", reqPayload, &manifest)
	close(callDone)
	<-tickerDone
	if err != nil {
		emit(fmt.Sprintf("  • [FAIL] 物化切片请求失败: %v\n", err))
		return nil, "", fmt.Errorf("materialization request failed: %w", err)
	}
	if maxBytes >= 0 && (manifest.ContentSize < 0 || manifest.ContentSize > maxBytes) {
		return &manifest, "", fmt.Errorf("materialization exceeds remaining prefetch budget: %d > %d bytes", manifest.ContentSize, maxBytes)
	}
	shaPrefix := manifest.ContentSHA256
	if len(shaPrefix) > 12 {
		shaPrefix = shaPrefix[:12]
	}
	emit(fmt.Sprintf("  • [OK] 管理端物化切片就绪: ID=%s, SHA256=%s..., 规划大小=%d 字节\n", manifest.MaterializationID, shaPrefix, manifest.ContentSize))

	localPath, err := b.downloader.Download(ctx, b.ws, manifest, logFn...)
	if err != nil {
		emit(fmt.Sprintf("  • [FAIL] 物化文件落盘失败: %v\n", err))
		return &manifest, "", fmt.Errorf("materialization download failed: %w", err)
	}

	return &manifest, localPath, nil
}

// RegisterLocalEvidence submits local log observations to the Manager for server-authoritative verification.
func (b *TaskBroker) RegisterLocalEvidence(ctx context.Context, matID string, startLine, endLine int64, excerpt, statement string) (*model.DiagnosisEvidence, error) {
	reqPayload := model.LocalEvidenceRegisterRequest{
		JobID:             b.ws.JobID,
		RunID:             b.ws.RunID,
		MaterializationID: matID,
		LocalStartLine:    startLine,
		LocalEndLine:      endLine,
		Excerpt:           excerpt,
		Statement:         statement,
	}

	var resp struct {
		EvidenceID string                  `json:"evidence_id"`
		Verified   bool                    `json:"verified"`
		Evidence   model.DiagnosisEvidence `json:"evidence"`
	}

	err := b.client.call(ctx, "evidence/register-local", reqPayload, &resp)
	if err != nil {
		return nil, fmt.Errorf("evidence verification failed: %w", err)
	}
	if !resp.Verified {
		return nil, errors.New("evidence was not verified by platform")
	}

	return &resp.Evidence, nil
}

// SubmitAnalysisArtifactOptions configures an artifact upload from workspace files or inline content.
type SubmitAnalysisArtifactOptions struct {
	Filename              string
	FileType              string
	Description           string
	Content               string
	ContentEncoding       string // utf-8 (default) or base64
	SourcePath            string // optional relative path under outputs/ or workspace/
	SourceMaterialization []string
	Script                string
}

func inferClientArtifactFileType(filename, explicit string) string {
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

func resolveSafeRelativeArtifactPath(baseDir, rel string) (string, error) {
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	rel = strings.TrimPrefix(rel, "./")
	if rel == "" || strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", errors.New("artifact source path must be relative")
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", errors.New("artifact source path traversal is not permitted")
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(absBase, cleaned)
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if absFull != absBase && !strings.HasPrefix(absFull, absBase+string(filepath.Separator)) {
		return "", errors.New("artifact source path escapes allowed directory")
	}
	return absFull, nil
}

func readRegularArtifactFile(filePath, label string) ([]byte, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("safety check failed: artifact %q is a symbolic link", label)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("safety check failed: artifact %q is not a regular file", label)
	}
	if info.Size() > 32<<20 {
		return nil, fmt.Errorf("artifact %q size (%d bytes) exceeds 32 MiB budget", label, info.Size())
	}

	f, err := os.OpenFile(filePath, os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("opening artifact file: %w", err)
	}
	defer f.Close()

	// Guard against TOCTOU race
	postInfo, err := f.Stat()
	if err != nil || !postInfo.Mode().IsRegular() || postInfo.Size() > 32<<20 {
		return nil, errors.New("file modified or invalid during read")
	}
	data, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("reading artifact file: %w", err)
	}
	if int64(len(data)) > 32<<20 {
		return nil, errors.New("artifact size exceeds 32 MiB budget")
	}
	return data, nil
}

func (b *TaskBroker) SubmitAnalysisArtifact(ctx context.Context, filename, fileType string, sourceMats []string, script string) (*model.AnalysisArtifact, error) {
	return b.SubmitAnalysisArtifactWithOptions(ctx, SubmitAnalysisArtifactOptions{
		Filename:              filename,
		FileType:              fileType,
		SourceMaterialization: sourceMats,
		Script:                script,
	})
}

func (b *TaskBroker) SubmitAnalysisArtifactWithOptions(ctx context.Context, opts SubmitAnalysisArtifactOptions) (*model.AnalysisArtifact, error) {
	if b.ws == nil {
		return nil, errors.New("workspace is required")
	}
	cleanName := filepath.Base(strings.TrimSpace(strings.ReplaceAll(opts.Filename, "\\", "/")))
	if cleanName == "." || cleanName == ".." || cleanName == "" || cleanName == "/" {
		return nil, errors.New("invalid artifact filename")
	}

	var data []byte
	var err error
	hasInlineContent := opts.Content != ""
	if hasInlineContent {
		enc := strings.ToLower(strings.TrimSpace(opts.ContentEncoding))
		if enc == "base64" {
			data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(opts.Content))
			if err != nil {
				return nil, fmt.Errorf("invalid base64 artifact content: %w", err)
			}
		} else {
			data = []byte(opts.Content)
		}
		if int64(len(data)) > 32<<20 {
			return nil, errors.New("artifact size exceeds 32 MiB budget")
		}
	} else {
		relCandidate := strings.TrimSpace(opts.SourcePath)
		if relCandidate == "" {
			relCandidate = cleanName
		}
		var triedErr error
		searchDirs := []string{b.ws.OutputsDir, b.ws.WorkspaceDir}
		found := false
		for _, dir := range searchDirs {
			if dir == "" {
				continue
			}
			resolved, rErr := resolveSafeRelativeArtifactPath(dir, relCandidate)
			if rErr != nil {
				return nil, rErr
			}
			fileData, fErr := readRegularArtifactFile(resolved, relCandidate)
			if fErr == nil {
				data = fileData
				found = true
				break
			}
			if os.IsNotExist(fErr) {
				triedErr = fErr
				continue
			}
			return nil, fErr
		}
		if !found {
			if opts.Script != "" {
				data = []byte(opts.Script)
				if int64(len(data)) > 32<<20 {
					return nil, errors.New("artifact size exceeds 32 MiB budget")
				}
			} else {
				return nil, fmt.Errorf("artifact file %q not found in outputs/ or workspace/: %w", relCandidate, triedErr)
			}
		}
	}

	fileType := inferClientArtifactFileType(cleanName, opts.FileType)
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(cleanName)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	h := sha256.Sum256(data)
	contentHash := hex.EncodeToString(h[:])

	prepReq := model.AnalysisArtifactPrepareRequest{
		JobID:                 b.ws.JobID,
		RunID:                 b.ws.RunID,
		Filename:              cleanName,
		FileType:              fileType,
		Description:           strings.TrimSpace(opts.Description),
		ContentType:           contentType,
		SizeBytes:             int64(len(data)),
		SHA256:                contentHash,
		SourceMaterialization: opts.SourceMaterialization,
		ReproducibleScript:    opts.Script,
	}

	var prepResp struct {
		ArtifactID string                 `json:"artifact_id"`
		Artifact   model.AnalysisArtifact `json:"artifact"`
	}
	if err := b.client.call(ctx, "artifacts/prepare", prepReq, &prepResp); err != nil {
		return nil, fmt.Errorf("preparing artifact failed: %w", err)
	}

	// Upload content
	putURL := fmt.Sprintf("%s/api/diagnosis/client/artifacts/%s/content",
		strings.TrimRight(b.client.ManagerURL, "/"), prepResp.ArtifactID)
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	putReq.Header.Set("Authorization", "Bearer "+b.client.Token)
	putReq.Header.Set("X-Job-ID", b.ws.JobID)

	httpClient := b.client.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	putResp, err := httpClient.Do(putReq)
	if err != nil {
		return nil, fmt.Errorf("uploading artifact content failed: %w", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("artifact upload returned HTTP %d", putResp.StatusCode)
	}

	// Finalize artifact
	finReq := map[string]string{
		"job_id": b.ws.JobID,
		"run_id": b.ws.RunID,
	}
	var finResp struct {
		ArtifactID       string `json:"artifact_id"`
		Status           string `json:"status"`
		DownloadURL      string `json:"download_url"`
		ShareDownloadURL string `json:"share_download_url"`
	}
	if err := b.client.call(ctx, fmt.Sprintf("artifacts/%s/finalize", prepResp.ArtifactID), finReq, &finResp); err != nil {
		return nil, fmt.Errorf("finalizing artifact failed: %w", err)
	}

	prepResp.Artifact.Status = "finalized"
	prepResp.Artifact.SizeBytes = int64(len(data))
	prepResp.Artifact.SHA256 = contentHash
	prepResp.Artifact.DownloadURL = finResp.DownloadURL
	prepResp.Artifact.ShareDownloadURL = finResp.ShareDownloadURL
	return &prepResp.Artifact, nil
}
