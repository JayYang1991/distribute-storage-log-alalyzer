package diagnosisclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"dist-log-analyzer/internal/model"
)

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
func (b *TaskBroker) RequestMaterialization(ctx context.Context, fileID string, sel model.MaterializationSelection) (*model.MaterializationManifest, string, error) {
	reqPayload := map[string]interface{}{
		"job_id":    b.ws.JobID,
		"run_id":    b.ws.RunID,
		"file_id":   fileID,
		"selection": sel,
	}

	var manifest model.MaterializationManifest
	err := b.client.call(ctx, "materializations", reqPayload, &manifest)
	if err != nil {
		return nil, "", fmt.Errorf("materialization request failed: %w", err)
	}

	localPath, err := b.downloader.Download(ctx, b.ws, manifest)
	if err != nil {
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
		EvidenceID string                 `json:"evidence_id"`
		Verified   bool                   `json:"verified"`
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

// SubmitAnalysisArtifact reads an output file from workspace outputs, computes checksum, and uploads it.
func (b *TaskBroker) SubmitAnalysisArtifact(ctx context.Context, filename, fileType string, sourceMats []string, script string) (*model.AnalysisArtifact, error) {
	cleanName := filepath.Base(filename)
	filePath := filepath.Join(b.ws.OutputsDir, cleanName)
	if _, err := os.Stat(filePath); err != nil {
		// Also check workspace directory
		altPath := filepath.Join(b.ws.WorkspaceDir, cleanName)
		if _, altErr := os.Stat(altPath); altErr == nil {
			filePath = altPath
		} else {
			return nil, fmt.Errorf("artifact file %q not found in outputs/ or workspace/: %w", cleanName, err)
		}
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading artifact file: %w", err)
	}

	h := sha256.Sum256(data)
	contentHash := hex.EncodeToString(h[:])

	prepReq := model.AnalysisArtifactPrepareRequest{
		JobID:                 b.ws.JobID,
		RunID:                 b.ws.RunID,
		Filename:              cleanName,
		FileType:              fileType,
		SizeBytes:             int64(len(data)),
		SHA256:                contentHash,
		SourceMaterialization: sourceMats,
		ReproducibleScript:    script,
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
		ArtifactID string `json:"artifact_id"`
		Status     string `json:"status"`
	}
	if err := b.client.call(ctx, fmt.Sprintf("artifacts/%s/finalize", prepResp.ArtifactID), finReq, &finResp); err != nil {
		return nil, fmt.Errorf("finalizing artifact failed: %w", err)
	}

	prepResp.Artifact.Status = "finalized"
	return &prepResp.Artifact, nil
}
