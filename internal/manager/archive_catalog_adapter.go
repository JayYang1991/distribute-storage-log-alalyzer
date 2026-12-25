package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"dist-log-analyzer/internal/model"
)

type serverArchiveCatalog struct{ srv *Server }

func (c *serverArchiveCatalog) archive(user *model.User, id string) (*model.LogArchive, error) {
	if user == nil || user.Role == "guest" || !c.srv.canUserAccessArchive(user, id) {
		return nil, fmt.Errorf("无权查看此归档目录")
	}
	archive, err := c.srv.store.GetArchive(id)
	if err != nil {
		return nil, err
	}
	if archive.Status != "ready" || archive.ExtractPath == "" {
		return nil, fmt.Errorf("归档尚未就绪")
	}
	return archive, nil
}

func (c *serverArchiveCatalog) ListArchiveFiles(ctx context.Context, user *model.User, id string) ([]*model.LogFileItem, error) {
	archive, err := c.archive(user, id)
	if err != nil {
		return nil, err
	}
	var files []*model.LogFileItem
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/files?archive_id=%s&extract_path=%s", archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(id), url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Cluster-Token", c.srv.cfg.ClusterToken)
		client := c.srv.controlClient
		if client == nil {
			client = &http.Client{Timeout: 15 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Worker 归档目录请求失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Worker 归档目录读取失败 (HTTP %d)", resp.StatusCode)
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&files); err != nil {
			return nil, fmt.Errorf("Worker 归档目录响应无效: %w", err)
		}
	} else {
		err = filepath.Walk(archive.ExtractPath, func(path string, info os.FileInfo, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(archive.ExtractPath, path)
			if err != nil {
				return err
			}
			if rel != "." {
				files = append(files, &model.LogFileItem{ArchiveID: id, RelativePath: rel, Size: info.Size(), ModTime: info.ModTime(), IsDirectory: info.IsDir()})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("归档目录读取失败: %w", err)
		}
	}
	clean := make([]*model.LogFileItem, 0, len(files))
	for _, file := range files {
		if file == nil {
			continue
		}
		rel := filepath.Clean(file.RelativePath)
		if filepath.IsAbs(rel) || !model.IsSafeSubpath(archive.ExtractPath, filepath.Join(archive.ExtractPath, rel)) || model.IsInternalIndexFile(rel) {
			continue
		}
		clean = append(clean, file)
	}
	return clean, nil
}

func (c *serverArchiveCatalog) ListArchiveCharts(ctx context.Context, user *model.User, id string) (*model.AvailableChartsResponse, error) {
	archive, err := c.archive(user, id)
	if err != nil {
		return nil, err
	}
	files, err := c.ListArchiveFiles(ctx, user, id)
	if err != nil {
		return nil, err
	}
	return c.srv.detectArchiveChartsFromFiles(archive, files)
}
