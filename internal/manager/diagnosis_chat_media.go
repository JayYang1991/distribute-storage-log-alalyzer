package manager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const maxReadChatImageBytes = 2 << 20 // 2 MiB inline tool response cap

func (s *Server) isRemoteWorkerArchive(archive *model.LogArchive) bool {
	return archive != nil &&
		archive.StorageNodeID != "" &&
		archive.StorageNodeID != "manager_primary" &&
		archive.StorageNodeIP != "" &&
		archive.StorageNodePort > 0
}

func (s *Server) loadArchiveRelativeBytes(ctx context.Context, archive *model.LogArchive, relPath string, maxBytes int64) ([]byte, error) {
	if archive == nil {
		return nil, errors.New("archive is nil")
	}
	relPath = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "./")
	if relPath == "" || strings.Contains(relPath, "..") || strings.HasPrefix(relPath, "/") {
		return nil, fmt.Errorf("invalid relative path %q", relPath)
	}
	if maxBytes <= 0 {
		maxBytes = model.MaxChatMediaBytes
	}
	if !s.isRemoteWorkerArchive(archive) {
		extractDir := strings.TrimSpace(archive.ExtractPath)
		if extractDir == "" && s.cfg != nil && archive.Username != "" {
			extractDir = filepath.Join(s.cfg.DataDir, "users", archive.Username, "extracted", archive.ID)
		}
		if extractDir == "" {
			return nil, errors.New("archive extract path unavailable")
		}
		fullPath := filepath.Join(extractDir, filepath.FromSlash(relPath))
		if !model.IsSafeSubpath(extractDir, fullPath) {
			return nil, errors.New("unsafe archive path")
		}
		f, err := os.Open(fullPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("file exceeds max size (%d bytes)", maxBytes)
		}
		return data, nil
	}

	u := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
		archive.StorageNodeIP, archive.StorageNodePort,
		url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if s.cfg != nil && s.cfg.ClusterToken != "" {
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, os.ErrNotExist
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("worker download-file returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds max size (%d bytes)", maxBytes)
	}
	return data, nil
}

func (s *Server) loadArchiveChatMediaManifest(ctx context.Context, archive *model.LogArchive) (*model.ChatMediaManifest, error) {
	if archive == nil {
		return &model.ChatMediaManifest{Version: model.ChatMediaSchemaVersion, Items: []model.ChatMediaItem{}}, nil
	}
	raw, err := s.loadArchiveRelativeBytes(ctx, archive, model.ChatMediaManifestRelPath, 2<<20)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &model.ChatMediaManifest{
				Version:   model.ChatMediaSchemaVersion,
				ArchiveID: archive.ID,
				Items:     []model.ChatMediaItem{},
			}, nil
		}
		return nil, err
	}
	var m model.ChatMediaManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("invalid media_manifest.json: %w", err)
	}
	if m.Items == nil {
		m.Items = []model.ChatMediaItem{}
	}
	if m.ArchiveID == "" {
		m.ArchiveID = archive.ID
	}
	return &m, nil
}

func (s *Server) diagnosisToolListChatMedia(ctx context.Context, archive *model.LogArchive, budgetWarning string) ([]byte, error) {
	manifest, err := s.loadArchiveChatMediaManifest(ctx, archive)
	if err != nil {
		return nil, err
	}
	res := map[string]interface{}{
		"archive_id": archive.ID,
		"count":      len(manifest.Items),
		"items":      manifest.Items,
		"manifest":   model.ChatMediaManifestRelPath,
		"hint":       "如需查看原图内容可调用 read_chat_image(image_id)；撰写报告时可用占位符 {{image:<image_id>}} 内嵌原图。",
	}
	if budgetWarning != "" {
		res["budget_warning"] = budgetWarning
	}
	return json.Marshal(res)
}

func (s *Server) diagnosisToolReadChatImage(ctx context.Context, archive *model.LogArchive, imageID, budgetWarning string) ([]byte, error) {
	imageID = strings.TrimSpace(imageID)
	if imageID == "" {
		return nil, errors.New("image_id is required")
	}
	manifest, err := s.loadArchiveChatMediaManifest(ctx, archive)
	if err != nil {
		return nil, err
	}
	var target *model.ChatMediaItem
	for idx := range manifest.Items {
		if manifest.Items[idx].ImageID == imageID {
			target = &manifest.Items[idx]
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("unknown image_id %q; call list_chat_media first", imageID)
	}
	if !model.IsChatContextMedia(target.RelPath) {
		return nil, fmt.Errorf("invalid chat media rel_path %q", target.RelPath)
	}
	data, err := s.loadArchiveRelativeBytes(ctx, archive, target.RelPath, maxReadChatImageBytes)
	if err != nil {
		return nil, err
	}
	res := map[string]interface{}{
		"image_id":       target.ImageID,
		"rel_path":       target.RelPath,
		"mime_type":      target.MimeType,
		"size_bytes":     len(data),
		"width":          target.Width,
		"height":         target.Height,
		"context_text":   target.ContextText,
		"vision_summary": target.VisionSummary,
		"sender_name":    target.SenderName,
		"sent_at":        target.SentAt,
		"base64_data":    base64.StdEncoding.EncodeToString(data),
	}
	if budgetWarning != "" {
		res["budget_warning"] = budgetWarning
	}
	return json.Marshal(res)
}
