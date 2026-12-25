package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

type serverArchiveSearch struct{ srv *Server }

func (adapter *serverArchiveSearch) SearchArchive(ctx context.Context, user *model.User, archiveID string, q model.SearchQuery) (*model.SearchResponse, error) {
	s := adapter.srv
	if user == nil || user.Role == "guest" || !user.HasPermission(model.PermArchiveView) || !s.canUserAccessArchive(user, archiveID) {
		return nil, fmt.Errorf("无权检索此日志归档")
	}
	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		return nil, err
	}
	if archive.Status != "ready" || archive.ExtractPath == "" {
		return nil, fmt.Errorf("日志归档尚未就绪")
	}
	q.ArchiveID = archiveID
	return s.searchArchiveOnStorage(ctx, archive, q)
}

// Shared by browser search and diagnostic tools: a Worker's absolute path is never opened on the Manager.
func (s *Server) searchArchiveOnStorage(ctx context.Context, archive *model.LogArchive, q model.SearchQuery) (*model.SearchResponse, error) {
	if archive.StorageNodeIP == "" || archive.StorageNodePort <= 0 || archive.StorageNodeID == "manager_primary" {
		return worker.SearchLogsContext(ctx, archive.ExtractPath, &q)
	}
	data, err := json.Marshal(map[string]interface{}{"extract_dir": archive.ExtractPath, "query": q})
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("http://%s:%d/api/worker/tasks/search", archive.StorageNodeIP, archive.StorageNodePort)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	client := s.controlClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Worker 日志检索请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Worker 日志检索失败 (HTTP %d)", resp.StatusCode)
	}
	var result model.SearchResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("Worker 日志检索结果无效: %w", err)
	}
	return &result, nil
}
