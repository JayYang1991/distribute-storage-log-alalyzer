package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"dist-log-analyzer/internal/model"
)

// Downloader manages streaming log materialization downloads with verification and atomic publication.
type Downloader struct {
	client *Client
}

// NewDownloader creates a Downloader instance.
func NewDownloader(client *Client) *Downloader {
	return &Downloader{client: client}
}

// Download downloads the materialized content, validates SHA256 and size, and atomically publishes to localPath.
func (d *Downloader) Download(ctx context.Context, ws *TaskWorkspace, manifest model.MaterializationManifest) (string, error) {
	if ws == nil {
		return "", errors.New("workspace is nil")
	}
	if manifest.MaterializationID == "" || manifest.ContentSHA256 == "" {
		return "", errors.New("invalid manifest: empty materialization id or hash")
	}

	cleanRel := filepath.Clean(manifest.LocalRelativePath)
	if strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", fmt.Errorf("unsafe local relative path: %s", manifest.LocalRelativePath)
	}

	targetPath := filepath.Join(ws.RootDir, cleanRel)
	if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
		return "", fmt.Errorf("creating directory for target file: %w", err)
	}

	partPath := targetPath + ".part"
	// Clean up any stale part file
	_ = os.Remove(partPath)

	url := fmt.Sprintf("%s/api/diagnosis/client/materializations/%s/content",
		strings.TrimRight(d.client.ManagerURL, "/"), manifest.MaterializationID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+d.client.Token)
	req.Header.Set("X-Job-ID", manifest.JobID)

	httpClient := d.client.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("manager download returned HTTP %d", resp.StatusCode)
	}

	partFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", fmt.Errorf("creating part file: %w", err)
	}

	hasher := sha256.New()
	writer := io.MultiWriter(partFile, hasher)

	copied, err := io.Copy(writer, resp.Body)
	_ = partFile.Close()
	if err != nil {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("streaming download failed: %w", err)
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHash, manifest.ContentSHA256) {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("checksum_mismatch: expected %s, got %s", manifest.ContentSHA256, actualHash)
	}

	if manifest.ContentSize > 0 && copied != manifest.ContentSize {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("size_mismatch: expected %d bytes, got %d", manifest.ContentSize, copied)
	}

	// Atomic publication
	if err := os.Rename(partPath, targetPath); err != nil {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("atomic publication failed: %w", err)
	}

	// Save manifest copy to manifests/ directory
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	_ = os.WriteFile(filepath.Join(ws.ManifestsDir, manifest.MaterializationID+".json"), manifestBytes, 0600)

	return targetPath, nil
}
