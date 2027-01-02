package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 日志压缩包存取 =================

func (s *Store) SaveArchive(a *model.LogArchive) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	oldArchive, _ := s.GetArchive(a.ID)
	err = s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if err := b.Put([]byte(a.ID), data); err != nil {
			return err
		}

		// 增量更新元数据聚合读模型
		bStats := tx.Bucket(bucketMetaStats)
		if bStats != nil {
			var stats ClusterArchiveStats
			if val := bStats.Get(keyArchiveStats); val != nil {
				_ = json.Unmarshal(val, &stats)
			}
			if oldArchive == nil {
				stats.TotalArchives++
				stats.TotalBytes += a.Size
			} else {
				stats.TotalBytes += (a.Size - oldArchive.Size)
			}
			if stats.TotalArchives < 0 {
				stats.TotalArchives = 0
			}
			if stats.TotalBytes < 0 {
				stats.TotalBytes = 0
			}
			statsData, err := json.Marshal(stats)
			if err != nil {
				return err
			}
			if err := bStats.Put(keyArchiveStats, statsData); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && oldArchive == nil && a.Size > 0 && a.Username != "" {
		_ = s.AdjustUserStorageUsage(a.Username, a.Size)
	}
	return err
}

func normalizeArchive(a *model.LogArchive) {
	if a == nil {
		return
	}
	if a.Status == "ready" {
		if a.DiagnoseStatus == "" {
			a.DiagnoseStatus = "completed"
			a.HasReport = true
		} else if a.DiagnoseStatus == "completed" && !a.HasReport {
			a.HasReport = true
		}
	}
	if a.Category == "" {
		a.Category = "Generic"
	}
}

func (s *Store) GetArchive(id string) (*model.LogArchive, error) {
	var a *model.LogArchive
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("archive not found")
		}
		return json.Unmarshal(data, &a)
	})
	if err == nil && a != nil {
		normalizeArchive(a)
	}
	return a, err
}

// CheckArchiveTagConflict 极轻量流式检查候选标签是否冲突 (零全量对象实例化，带命中立即短路跳出)
func (s *Store) CheckArchiveTagConflict(candidateTags []string, excludeArchiveID string) (duplicateTag string, matchedArchive *model.LogArchive, err error) {
	if len(candidateTags) == 0 {
		return "", nil, nil
	}

	targetTags := make(map[string]string, len(candidateTags))
	for _, t := range candidateTags {
		clean := strings.ToLower(strings.TrimSpace(t))
		if clean != "" {
			targetTags[clean] = t
		}
	}
	if len(targetTags) == 0 {
		return "", nil, nil
	}

	type tagMiniArchive struct {
		ID       string   `json:"id"`
		Filename string   `json:"filename"`
		Tags     []string `json:"tags"`
	}

	var matchedFull *model.LogArchive
	var foundDup string

	err = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if excludeArchiveID != "" && string(k) == excludeArchiveID {
				continue
			}
			var mini tagMiniArchive
			if err := json.Unmarshal(v, &mini); err == nil {
				for _, exTag := range mini.Tags {
					cleanEx := strings.ToLower(strings.TrimSpace(exTag))
					if origCandidate, exists := targetTags[cleanEx]; exists {
						foundDup = origCandidate
						_ = json.Unmarshal(v, &matchedFull)
						return nil // 命中立即停止后续扫描，短路跳出
					}
				}
			}
		}
		return nil
	})

	return foundDup, matchedFull, err
}

func (s *Store) ListArchives(username string, isAdmin bool) ([]*model.LogArchive, error) {
	var list []*model.LogArchive
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if isAdmin || a.Username == username {
					normalizeArchive(&a)
					list = append(list, &a)
				}
			}
			return nil
		})
	})
	if err == nil {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].UploadTime.Equal(list[j].UploadTime) {
				return list[i].UploadTime.After(list[j].UploadTime)
			}
			return list[i].ID > list[j].ID
		})
	}
	return list, err
}

func (s *Store) DeleteArchive(id, username string, isAdmin bool) error {
	a, err := s.GetArchive(id)
	if err != nil {
		return err
	}
	if !isAdmin && a.Username != username {
		return errors.New("permission denied")
	}
	// 1. 删除物理文件及解包目录
	if a.ExtractPath != "" {
		_ = os.RemoveAll(a.ExtractPath)
		if a.Filename != "" {
			workerArchive := filepath.Join(filepath.Dir(filepath.Dir(a.ExtractPath)), "archives", a.Filename)
			_ = os.Remove(workerArchive)
		}
	}
	if a.Filename != "" {
		archiveFile := filepath.Join(s.GetUserArchiveDir(a.Username), a.Filename)
		_ = os.Remove(archiveFile)
	}

	// 清理归档解压流水线与脚本审计日志
	if a.Username != "" && id != "" {
		_ = os.RemoveAll(filepath.Join(s.dataDir, "users", a.Username, "logs", id))
	}

	// 2. 删除关联的诊断报告
	_ = s.DeleteReport(id)

	if a.Size > 0 && a.Username != "" {
		_ = s.AdjustUserStorageUsage(a.Username, -a.Size)
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if err := b.Delete([]byte(id)); err != nil {
			return err
		}

		// 增量扣减元数据聚合读模型
		bStats := tx.Bucket(bucketMetaStats)
		if bStats != nil {
			var stats ClusterArchiveStats
			if val := bStats.Get(keyArchiveStats); val != nil {
				_ = json.Unmarshal(val, &stats)
			}
			stats.TotalArchives--
			stats.TotalBytes -= a.Size
			if stats.TotalArchives < 0 {
				stats.TotalArchives = 0
			}
			if stats.TotalBytes < 0 {
				stats.TotalBytes = 0
			}
			statsData, err := json.Marshal(stats)
			if err != nil {
				return err
			}
			if err := bStats.Put(keyArchiveStats, statsData); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetArchivePinned 设置归档包锁定保护状态
func (s *Store) SetArchivePinned(archiveID string, pinned bool) (*model.LogArchive, error) {
	var arc *model.LogArchive
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		data := b.Get([]byte(archiveID))
		if data == nil {
			return fmt.Errorf("archive not found: %s", archiveID)
		}
		if err := json.Unmarshal(data, &arc); err != nil {
			return err
		}
		arc.Pinned = pinned
		newData, err := json.Marshal(arc)
		if err != nil {
			return err
		}
		return b.Put([]byte(archiveID), newData)
	})
	return arc, err
}

// ================= 分享链接管理 =================

func (s *Store) SaveShareLink(share *model.ShareLink) error {
	data, err := json.Marshal(share)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		return b.Put([]byte(share.ID), data)
	})
}

func (s *Store) GetShareLink(id string) (*model.ShareLink, error) {
	var share model.ShareLink
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("share link not found")
		}
		return json.Unmarshal(data, &share)
	})
	if err != nil {
		return nil, err
	}
	if !share.ExpiresAt.IsZero() && time.Now().After(share.ExpiresAt) {
		return nil, errors.New("share link has expired")
	}
	return &share, nil
}

func (s *Store) DeleteShareLink(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		return b.Delete([]byte(id))
	})
}

// FindArchiveShareLink returns an existing unexpired archive-level share link (empty FilePath and JobID), if any.
func (s *Store) FindArchiveShareLink(archiveID string) *model.ShareLink {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil
	}
	var found *model.ShareLink
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		if b == nil {
			return nil
		}
		now := time.Now()
		return b.ForEach(func(_, v []byte) error {
			var sh model.ShareLink
			if err := json.Unmarshal(v, &sh); err != nil {
				return nil
			}
			if sh.ArchiveID == archiveID && sh.FilePath == "" && sh.JobID == "" {
				if sh.ExpiresAt.IsZero() || now.Before(sh.ExpiresAt) {
					cp := sh
					found = &cp
				}
			}
			return nil
		})
	})
	return found
}

// FindJobShareLink returns an existing unexpired job-level share link, if any.
func (s *Store) FindJobShareLink(jobID string) *model.ShareLink {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil
	}
	var found *model.ShareLink
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		if b == nil {
			return nil
		}
		now := time.Now()
		return b.ForEach(func(_, v []byte) error {
			var sh model.ShareLink
			if err := json.Unmarshal(v, &sh); err != nil {
				return nil
			}
			if sh.JobID == jobID {
				if sh.ExpiresAt.IsZero() || now.Before(sh.ExpiresAt) {
					cp := sh
					found = &cp
				}
			}
			return nil
		})
	})
	return found
}

// ================= 诊断报告存取 =================

func (s *Store) reportFilePath(archiveID string) string {
	return filepath.Join(s.dataDir, "reports", archiveID+".json")
}

func (s *Store) SaveReport(rep *model.DiagnosisReport) error {
	// 1. 冷数据：将完整报告（包含海量 Events）写入独立文件，先写临时文件再原子重命名
	reportsDir := filepath.Join(s.dataDir, "reports")
	if err := os.MkdirAll(reportsDir, 0755); err != nil {
		return fmt.Errorf("failed to create reports dir: %w", err)
	}

	fullData, err := json.Marshal(rep)
	if err != nil {
		return fmt.Errorf("failed to marshal full report: %w", err)
	}

	tmpPath := filepath.Join(reportsDir, fmt.Sprintf("%s.tmp.%d", rep.ArchiveID, time.Now().UnixNano()))
	if err := os.WriteFile(tmpPath, fullData, 0644); err != nil {
		return fmt.Errorf("failed to write full report file: %w", err)
	}
	targetPath := s.reportFilePath(rep.ArchiveID)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to rename report file: %w", err)
	}

	// 2. 热数据：剥离 Events，仅保留摘要元数据存入 BoltDB，降低 B+ 树写放大和锁持有时间
	meta := *rep
	meta.Events = nil
	metaData, err := json.Marshal(&meta)
	if err != nil {
		return fmt.Errorf("failed to marshal report meta: %w", err)
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketReports)
		return b.Put([]byte(rep.ArchiveID), metaData)
	})
}

func (s *Store) GetReport(archiveID string) (*model.DiagnosisReport, error) {
	// 1. 优先尝试从独立报告文件读取完整报告
	filePath := s.reportFilePath(archiveID)
	if fileData, err := os.ReadFile(filePath); err == nil {
		var rep model.DiagnosisReport
		if err := json.Unmarshal(fileData, &rep); err == nil {
			return &rep, nil
		}
	}

	// 2. 降级兜底（兼容历史全量存储在 BoltDB 中的旧报告）
	var rep *model.DiagnosisReport
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketReports)
		data := b.Get([]byte(archiveID))
		if data == nil {
			return errors.New("report not found")
		}
		return json.Unmarshal(data, &rep)
	})
	return rep, err
}

func (s *Store) DeleteReport(archiveID string) error {
	// 1. 删除磁盘文件
	_ = os.Remove(s.reportFilePath(archiveID))

	// 2. 删除 BoltDB 元数据
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketReports)
		return b.Delete([]byte(archiveID))
	})
}
