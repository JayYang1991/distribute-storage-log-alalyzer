package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"
)

func (s *Store) initAdmin(username, password string) error {
	existing, err := s.GetUserByUsername(username)
	if err == nil && existing != nil {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	admin := &model.User{
		ID:               "usr_admin_001",
		Username:         username,
		PasswordHash:     string(hash),
		Role:             model.RoleAdmin,
		SpaceQuotaBytes:  0, // 不受限制
		UsedStorageBytes: 0,
		Status:           "active",
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}
	if err := s.SaveUser(admin); err != nil {
		return err
	}
	// 创建物理目录
	return s.EnsureUserDirectories(username)
}

func (s *Store) initDefaultUser(username, password string) error {
	existing, err := s.GetUserByUsername(username)
	if err == nil && existing != nil {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u := &model.User{
		ID:               "usr_default_002",
		Username:         username,
		PasswordHash:     string(hash),
		Role:             model.RoleUser,
		SpaceQuotaBytes:  10 * 1024 * 1024 * 1024, // 默认 10GB 配额
		UsedStorageBytes: 0,
		Status:           "active",
		Permissions:      model.DefaultUserPermissions,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}
	if err := s.SaveUser(u); err != nil {
		return err
	}
	return s.EnsureUserDirectories(username)
}

// ================= 用户物理存储空间隔离 =================

func (s *Store) GetUserBaseDir(username string) string {
	return filepath.Join(s.dataDir, "users", username)
}

func (s *Store) GetUserArchiveDir(username string) string {
	return filepath.Join(s.GetUserBaseDir(username), "archives")
}

func (s *Store) GetUserExtractDir(username, archiveID string) string {
	return filepath.Join(s.GetUserBaseDir(username), "extracted", archiveID)
}

func (s *Store) EnsureUserDirectories(username string) error {
	if err := os.MkdirAll(s.GetUserArchiveDir(username), 0755); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(s.GetUserBaseDir(username), "extracted"), 0755)
}

// CalculateUserStorageUsage 实时遍历用户物理目录统计使用空间
func (s *Store) CalculateUserStorageUsage(username string) (int64, error) {
	baseDir := s.GetUserBaseDir(username)
	if _, err := os.Stat(baseDir); os.IsNotExist(err) {
		return 0, nil
	}
	var totalSize int64
	err := filepath.WalkDir(baseDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			info, err := d.Info()
			if err == nil {
				totalSize += info.Size()
			}
		}
		return nil
	})
	return totalSize, err
}

// CheckUserQuota 校验用户或独立 Token 存储配额 (优先利用缓存字段，避免无谓磁盘遍历)
func (s *Store) CheckUserQuota(username string, incomingSize int64) error {
	user, err := s.GetUserByUsername(username)
	if err != nil {
		// 若用户不存在，检查是否为独立 API Token 身份
		tok, tokErr := s.GetAPITokenByName(username)
		if tokErr == nil && tok != nil {
			if tok.SpaceQuotaBytes <= 0 {
				return nil // 无限制
			}
			usage := tok.UsedStorageBytes
			if usage == 0 {
				if actual, err := s.CalculateUserStorageUsage(username); err == nil && actual > 0 {
					usage = actual
					tok.UsedStorageBytes = actual
					_ = s.SaveAPIToken(tok)
				}
			}
			if usage+incomingSize > tok.SpaceQuotaBytes {
				return fmt.Errorf("存储空间配额不足: 当前使用 %.2f MB, 尝试增加 %.2f MB, 配额上限 %.2f MB",
					float64(usage)/(1024*1024), float64(incomingSize)/(1024*1024), float64(tok.SpaceQuotaBytes)/(1024*1024))
			}
			return nil
		}
		return err
	}
	if user.SpaceQuotaBytes <= 0 {
		return nil // 无限制
	}
	usage := user.UsedStorageBytes
	if usage == 0 {
		// 初始懒加载：若缓存为 0 且存在物理目录则同步一次
		if actual, err := s.CalculateUserStorageUsage(username); err == nil && actual > 0 {
			usage = actual
			user.UsedStorageBytes = actual
			_ = s.SaveUser(user)
		}
	}
	if usage+incomingSize > user.SpaceQuotaBytes {
		return fmt.Errorf("存储空间配额不足: 当前使用 %.2f MB, 尝试增加 %.2f MB, 配额上限 %.2f MB",
			float64(usage)/(1024*1024), float64(incomingSize)/(1024*1024), float64(user.SpaceQuotaBytes)/(1024*1024))
	}
	return nil
}

// AdjustUserStorageUsage 增量更新用户或独立 Token 的已用存储空间 (O(1) 操作，零磁盘 I/O)
func (s *Store) AdjustUserStorageUsage(username string, deltaBytes int64) error {
	u, err := s.GetUserByUsername(username)
	if err == nil && u != nil {
		u.UsedStorageBytes += deltaBytes
		if u.UsedStorageBytes < 0 {
			u.UsedStorageBytes = 0
		}
		return s.SaveUser(u)
	}
	// 尝试作为独立 API Token 处理
	tok, err := s.GetAPITokenByName(username)
	if err == nil && tok != nil {
		tok.UsedStorageBytes += deltaBytes
		if tok.UsedStorageBytes < 0 {
			tok.UsedStorageBytes = 0
		}
		return s.SaveAPIToken(tok)
	}
	return err
}

// ================= 用户数据存取 =================

func (s *Store) SaveUser(u *model.User) error {
	u.UpdatedAt = time.Now()
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	err = s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		return b.Put([]byte(u.Username), data)
	})
	if err == nil {
		s.userCacheEpoch.Add(1)
	}
	return err
}

func (s *Store) GetUserByUsername(username string) (*model.User, error) {
	var u *model.User
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		data := b.Get([]byte(username))
		if data == nil {
			return errors.New("user not found")
		}
		return json.Unmarshal(data, &u)
	})
	return u, err
}

func (s *Store) ListUsers() ([]*model.User, error) {
	var list []*model.User
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		return b.ForEach(func(k, v []byte) error {
			var u model.User
			if err := json.Unmarshal(v, &u); err == nil {
				list = append(list, &u)
			}
			return nil
		})
	})
	// 懒初始化：仅对存储使用量为 0 的用户做一次冷启动校准，后续完全依赖增量维护
	for _, u := range list {
		if u.UsedStorageBytes == 0 {
			if usage, err := s.CalculateUserStorageUsage(u.Username); err == nil && usage > 0 {
				u.UsedStorageBytes = usage
				_ = s.SaveUser(u)
			}
		}
	}
	return list, err
}

func (s *Store) DeleteUser(username string) error {
	if username == "admin" {
		return errors.New("cannot delete default admin")
	}
	err := s.update(func(tx *bolt.Tx) error {
		bUsers := tx.Bucket(bucketUsers)
		bArchives := tx.Bucket(bucketArchives)
		bReports := tx.Bucket(bucketReports)
		bShares := tx.Bucket(bucketShares)
		bStats := tx.Bucket(bucketMetaStats)

		// 1. 扫描并收集该用户所有归档包
		var userArchiveIDs []string
		var deletedBytes int64
		var deletedCount int64
		if bArchives != nil {
			c := bArchives.Cursor()
			for k, v := c.First(); k != nil; k, v = c.Next() {
				var arc model.LogArchive
				if err := json.Unmarshal(v, &arc); err == nil && arc.Username == username {
					userArchiveIDs = append(userArchiveIDs, arc.ID)
					deletedBytes += arc.Size
					deletedCount++
					_ = bArchives.Delete(k)
				}
			}
		}

		// 2. 清理对应诊断报告与分享链接
		if bReports != nil {
			for _, arcID := range userArchiveIDs {
				_ = bReports.Delete([]byte(arcID))
				_ = os.Remove(s.reportFilePath(arcID))
			}
		}
		if bShares != nil {
			sCursor := bShares.Cursor()
			for k, v := sCursor.First(); k != nil; k, v = sCursor.Next() {
				var sh model.ShareLink
				if err := json.Unmarshal(v, &sh); err == nil {
					for _, arcID := range userArchiveIDs {
						if sh.ArchiveID == arcID {
							_ = bShares.Delete(k)
							break
						}
					}
				}
			}
		}

		// 3. 校准全局 meta_stats 统计
		if bStats != nil && deletedCount > 0 {
			if data := bStats.Get(keyArchiveStats); data != nil {
				var stats ClusterArchiveStats
				if err := json.Unmarshal(data, &stats); err == nil {
					stats.TotalArchives -= deletedCount
					stats.TotalBytes -= deletedBytes
					if stats.TotalArchives < 0 {
						stats.TotalArchives = 0
					}
					if stats.TotalBytes < 0 {
						stats.TotalBytes = 0
					}
					newData, err := json.Marshal(stats)
					if err != nil {
						return err
					}
					if err := bStats.Put(keyArchiveStats, newData); err != nil {
						return err
					}
				}
			}
		}

		// 4. 清理用户物理目录
		_ = os.RemoveAll(s.GetUserBaseDir(username))

		// 5. 删除用户数据
		if bUsers != nil {
			return bUsers.Delete([]byte(username))
		}
		return nil
	})
	if err == nil {
		s.userCacheEpoch.Add(1)
	}
	return err
}
