package store

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"
)

var (
	bucketUsers               = []byte("users")
	bucketNodes               = []byte("nodes")
	bucketArchives            = []byte("archives")
	bucketRules               = []byte("rules")
	bucketReports             = []byte("reports")
	bucketSettings            = []byte("settings")
	bucketAlarms              = []byte("alarms")
	bucketDecommissionedNodes = []byte("decommissioned_nodes")
	bucketPreprocessRules     = []byte("preprocess_rules")
	bucketChartScripts        = []byte("chart_script_rules")
	bucketExtractScripts      = []byte("extract_script_rules")
	bucketTools               = []byte("tool_programs")
	bucketShares              = []byte("shares")
	bucketCategories          = []byte("categories")
	bucketMetaStats           = []byte("meta_stats")
	bucketConfigProfiles      = []byte("config_profiles")
	bucketAuditLogs           = []byte("audit_logs")
	bucketUpgradeLogs         = []byte("upgrade_logs")
)

type ClusterArchiveStats struct {
	TotalArchives int64 `json:"total_archives"`
	TotalBytes    int64 `json:"total_bytes"`
}

var keyArchiveStats = []byte("archive_stats")

type Store struct {
	db      *bolt.DB
	dataDir string
	mu      sync.RWMutex
}

func NewStore(cfg *config.Config) (*Store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create data dir: %w", err)
	}

	dbPath := filepath.Join(cfg.DataDir, "analyzer.db")
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("failed to open bbolt db: %w", err)
	}

	s := &Store{
		db:      db,
		dataDir: cfg.DataDir,
	}

	// 初始化各 bucket
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketUsers, bucketNodes, bucketArchives, bucketRules, bucketReports, bucketSettings, bucketAlarms, bucketDecommissionedNodes, bucketPreprocessRules, bucketChartScripts, bucketExtractScripts, bucketTools, bucketShares, bucketCategories, bucketMetaStats, bucketConfigProfiles, bucketAuditLogs, bucketUpgradeLogs} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to init buckets: %w", err)
	}

	// 初始化管理员账号
	if err := s.initAdmin(cfg.InitialAdmin.Username, cfg.InitialAdmin.Password); err != nil {
		db.Close()
		return nil, err
	}
	// 初始化默认普通业务用户(用于多视图与权限分离体验)
	_ = s.initDefaultUser("user", "user123")

	// 初始化默认系统组件分类 (Generic)
	_ = s.initDefaultCategories()

	// 初始化默认文本预处理扩展规则
	_ = s.initDefaultPreprocessRules()

	// 初始化默认时序图表解析脚本
	_ = s.initDefaultChartScripts()

	// 初始化默认定制解压脚本规则
	_ = s.initDefaultExtractScripts()

	// 初始化全局归档聚合元数据读模型
	_ = s.initArchiveStats()

	return s, nil
}

func (s *Store) initArchiveStats() error {
	return s.update(func(tx *bolt.Tx) error {
		bStats := tx.Bucket(bucketMetaStats)
		if bStats == nil {
			return nil
		}
		if bStats.Get(keyArchiveStats) != nil {
			return nil // 已存在聚合元数据，无需重复构建
		}

		// 首次初始化：从存量 bucketArchives 中汇总初始值
		bArc := tx.Bucket(bucketArchives)
		if bArc == nil {
			return nil
		}
		var count int64
		var totalBytes int64
		c := bArc.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			count++
			var mini struct {
				Size int64 `json:"size"`
			}
			if err := json.Unmarshal(v, &mini); err == nil {
				totalBytes += mini.Size
			}
		}

		stats := ClusterArchiveStats{
			TotalArchives: count,
			TotalBytes:    totalBytes,
		}
		data, _ := json.Marshal(stats)
		return bStats.Put(keyArchiveStats, data)
	})
}

// GetArchiveStats 极速获取全局归档增量聚合统计值 (时间复杂度 O(1)，免去全库反序列化与遍历)
func (s *Store) GetArchiveStats() (totalArchives int64, totalBytes int64, err error) {
	err = s.view(func(tx *bolt.Tx) error {
		bStats := tx.Bucket(bucketMetaStats)
		if bStats == nil {
			return errors.New("meta stats bucket not found")
		}
		val := bStats.Get(keyArchiveStats)
		if val == nil {
			return nil
		}
		var stats ClusterArchiveStats
		if err := json.Unmarshal(val, &stats); err != nil {
			return err
		}
		totalArchives = stats.TotalArchives
		totalBytes = stats.TotalBytes
		return nil
	})
	return totalArchives, totalBytes, err
}

func (s *Store) initDefaultPreprocessRules() error {
	rules, err := s.ListPreprocessRules()
	if err == nil && len(rules) > 0 {
		return nil // 已存在规则无需重复初始化
	}

	defaultRules := []*model.PreprocessRule{
		{
			ID:          "prep_rule_auth_token",
			Name:        "鉴权 Token / Session 变量通配",
			Type:        model.PreprocessTypeMask,
			Pattern:     `(?i)\b(?:token|auth_token|session_id|sess_id)=[a-zA-Z0-9_\-\.]+`,
			Replacement: "<*>",
			TargetValue: "<*>",
			Description: "自动将日志中的认证凭据/会话ID动态变量泛化为 <*>，防止相似日志模式分散",
			Enabled:     true,
			Order:       10,
			Priority:    10,
			CreatedAt:   time.Now(),
		},
		{
			ID:          "prep_rule_tenant_prefix",
			Name:        "业务租户前缀 ID 通配示例",
			Type:        model.PreprocessTypeMask,
			Pattern:     `\btenant[-_][0-9a-zA-Z_\-]+\b`,
			Replacement: "<*>",
			TargetValue: "<*>",
			Description: "自动将包含 tenant-xxx 或 tenant_xxx 格式的业务多租户隔离标识通配为 <*>",
			Enabled:     true,
			Order:       20,
			Priority:    20,
			CreatedAt:   time.Now(),
		},
	}

	for _, r := range defaultRules {
		_ = s.SavePreprocessRule(r)
	}
	return nil
}

// view 提供受读锁保护的只读事务，确保在快照热重载期间安全挂起并发读操作
func (s *Store) view(fn func(tx *bolt.Tx) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	return s.db.View(fn)
}

// update 提供受读锁保护的写事务（写排他由 bbolt 自身事务机制保证，此锁仅保护 db 实例在热重载时不被替换）
func (s *Store) update(fn func(tx *bolt.Tx) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	return s.db.Update(fn)
}

// BackupSnapshot 将 bbolt 数据库以只读事务流式导出到 writer (零阻塞一致性热快照)
func (s *Store) BackupSnapshot(w io.Writer) error {
	return s.view(func(tx *bolt.Tx) error {
		_, err := tx.WriteTo(w)
		return err
	})
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// CurrentTxID 获取 bbolt 当前最新事务版本号 (只读视图并发安全)
func (s *Store) CurrentTxID() (int, error) {
	var txID int
	err := s.view(func(tx *bolt.Tx) error {
		txID = tx.ID()
		return nil
	})
	return txID, err
}

// ExportSnapshot 导出 bbolt 当前数据快照流 (并发安全)
func (s *Store) ExportSnapshot(w io.Writer) (int64, error) {
	var written int64
	err := s.view(func(tx *bolt.Tx) error {
		n, err := tx.WriteTo(w)
		written = n
		return err
	})
	return written, err
}

// Compact 将当前数据库在线压缩整理至目标文件，回收已被删除数据的碎片空间
func (s *Store) Compact(targetPath string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	dst, err := bolt.Open(targetPath, 0600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return fmt.Errorf("failed to open compact target db: %w", err)
	}
	defer dst.Close()
	return bolt.Compact(dst, s.db, 65536)
}

// ReloadFromSnapshot 从快照流原子重载数据库 (备节点数据同步专用)
func (s *Store) ReloadFromSnapshot(r io.Reader) (int64, error) {
	tmpPath := filepath.Join(s.dataDir, "analyzer.db.sync_tmp")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return 0, fmt.Errorf("创建同步临时文件失败: %w", err)
	}

	written, err := io.Copy(f, r)
	_ = f.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("写入同步数据流失败: %w", err)
	}

	// 验证临时数据库文件是否完好
	testDB, err := bolt.Open(tmpPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("验证同步数据快照损坏: %w", err)
	}
	_ = testDB.Close()

	// 加全局排他写锁，执行原子切换
	s.mu.Lock()
	defer s.mu.Unlock()

	dbPath := filepath.Join(s.dataDir, "analyzer.db")
	if s.db != nil {
		_ = s.db.Close()
	}

	if err := os.Rename(tmpPath, dbPath); err != nil {
		// rename 失败尝试重新打开原 db
		s.db, _ = bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
		return 0, fmt.Errorf("原子替换数据库文件失败: %w", err)
	}

	newDB, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return 0, fmt.Errorf("重新加载数据库失败: %w", err)
	}
	s.db = newDB

	return written, nil
}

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

// CheckUserQuota 校验用户存储配额 (优先利用缓存字段，避免无谓磁盘遍历)
func (s *Store) CheckUserQuota(username string, incomingSize int64) error {
	user, err := s.GetUserByUsername(username)
	if err != nil {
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

// AdjustUserStorageUsage 增量更新用户的已用存储空间 (O(1) 操作，零磁盘 I/O)
func (s *Store) AdjustUserStorageUsage(username string, deltaBytes int64) error {
	u, err := s.GetUserByUsername(username)
	if err != nil || u == nil {
		return err
	}
	u.UsedStorageBytes += deltaBytes
	if u.UsedStorageBytes < 0 {
		u.UsedStorageBytes = 0
	}
	return s.SaveUser(u)
}

// ================= 用户数据存取 =================

func (s *Store) SaveUser(u *model.User) error {
	u.UpdatedAt = time.Now()
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		return b.Put([]byte(u.Username), data)
	})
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
	return s.update(func(tx *bolt.Tx) error {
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
					newData, _ := json.Marshal(stats)
					_ = bStats.Put(keyArchiveStats, newData)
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
}

// ================= 节点管理 =================

func (s *Store) SaveNode(n *model.Node) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Put([]byte(n.ID), data)
	})
}

func (s *Store) GetNode(id string) (*model.Node, error) {
	var n *model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("node not found")
		}
		return json.Unmarshal(data, &n)
	})
	return n, err
}

// GetNodeByAddr 根据 IP 和 Port 查询业务组件节点 (以 IP+端口 作为唯一标识)
func (s *Store) GetNodeByAddr(ip string, port int) (*model.Node, error) {
	var matched *model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		if b == nil {
			return errors.New("bucket not found")
		}
		return b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				if n.Role == "worker" && n.IP == ip && n.Port == port {
					matched = &n
					return errors.New("found")
				}
			}
			return nil
		})
	})
	if matched != nil {
		if usage, err := s.CalculateNodeStorageUsage(matched.ID); err == nil {
			matched.StorageUsedBytes = usage
		}
		return matched, nil
	}
	if err != nil && err.Error() != "found" {
		return nil, err
	}
	return nil, errors.New("node not found")
}

// CalculateNodeStorageUsage 统计指定业务节点上保存的日志归档总字节数
func (s *Store) CalculateNodeStorageUsage(nodeID string) (int64, error) {
	var totalBytes int64
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if a.StorageNodeID == nodeID {
					totalBytes += a.Size
				}
			}
			return nil
		})
	})
	return totalBytes, err
}

// ListArchivesByNode 查询属于指定节点的所有日志归档包
func (s *Store) ListArchivesByNode(nodeID string) ([]*model.LogArchive, error) {
	var list []*model.LogArchive
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if a.StorageNodeID == nodeID {
					normalizeArchive(&a)
					list = append(list, &a)
				}
			}
			return nil
		})
	})
	return list, err
}

func (s *Store) ListNodes() ([]*model.Node, error) {
	var list []*model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				list = append(list, &n)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 动态填充各节点的存储日志大小
	for _, n := range list {
		if usage, err := s.CalculateNodeStorageUsage(n.ID); err == nil {
			n.StorageUsedBytes = usage
		}
	}
	return list, nil
}

func (s *Store) DeleteNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Delete([]byte(id))
	})
}

// DeleteNodeByAddr 根据 IP 和 Port 删除节点
func (s *Store) DeleteNodeByAddr(ip string, port int) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		if b == nil {
			return nil
		}
		var toDelete [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				if n.Role == "worker" && n.IP == ip && (port <= 0 || n.Port == port) {
					toDelete = append(toDelete, k)
				}
			}
			return nil
		})
		for _, k := range toDelete {
			_ = b.Delete(k)
		}
		return nil
	})
}

// DecommissionNode 将节点从活跃列表删除并写入注销/下线黑名单，防止其心跳自动复活
func (s *Store) DecommissionNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		bNodes := tx.Bucket(bucketNodes)
		var nodeMeta string
		if bNodes != nil {
			data := bNodes.Get([]byte(id))
			if data != nil {
				var n model.Node
				if err := json.Unmarshal(data, &n); err == nil {
					nodeMeta = fmt.Sprintf("%s:%d", n.IP, n.Port)
				}
			}
			_ = bNodes.Delete([]byte(id))
		}
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil {
			val := time.Now().Format(time.RFC3339)
			if nodeMeta != "" {
				val = val + "|" + nodeMeta
			}
			return b.Put([]byte(id), []byte(val))
		}
		return nil
	})
}

// IsNodeDecommissioned 检查节点是否属于已注销节点
func (s *Store) IsNodeDecommissioned(id string) bool {
	var decommissioned bool
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil && b.Get([]byte(id)) != nil {
			decommissioned = true
		}
		return nil
	})
	return decommissioned
}

// ClearDecommissionedNode 清理节点的注销标记（当用户显式重新部署/添加该节点时调用）
func (s *Store) ClearDecommissionedNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil {
			return b.Delete([]byte(id))
		}
		return nil
	})
}

// ClearDecommissionedByAddr 根据 IP 地址与可选端口清理历史注销记录（支持多盘端口与多种 ID 命名格式）
func (s *Store) ClearDecommissionedByAddr(host string, ports ...int) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil
	}
	hostUnderscore := strings.ReplaceAll(host, ".", "_")
	hostHyphen := strings.ReplaceAll(host, ".", "-")

	portMap := make(map[int]bool)
	for _, p := range ports {
		if p > 0 {
			portMap[p] = true
		}
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b == nil {
			return nil
		}

		var toDelete [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			kStr := string(k)
			vStr := string(v)

			matchesHost := strings.Contains(kStr, host) ||
				strings.Contains(kStr, hostUnderscore) ||
				strings.Contains(kStr, hostHyphen) ||
				strings.Contains(vStr, host)

			if !matchesHost {
				return nil
			}

			if len(portMap) == 0 {
				toDelete = append(toDelete, k)
				return nil
			}

			matchedPort := strings.HasPrefix(kStr, "node_")
			if !matchedPort {
				for p := range portMap {
					pSuffix1 := fmt.Sprintf("_%d", p)
					pSuffix2 := fmt.Sprintf(":%d", p)
					pSuffix3 := fmt.Sprintf("-%d", p)
					if strings.Contains(kStr, pSuffix1) || strings.Contains(kStr, pSuffix3) ||
						strings.Contains(vStr, pSuffix1) || strings.Contains(vStr, pSuffix2) {
						matchedPort = true
						break
					}
				}
			}

			if matchedPort {
				toDelete = append(toDelete, k)
			}
			return nil
		})

		for _, k := range toDelete {
			_ = b.Delete(k)
		}
		return nil
	})
}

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
			statsData, _ := json.Marshal(stats)
			_ = bStats.Put(keyArchiveStats, statsData)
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
			statsData, _ := json.Marshal(stats)
			_ = bStats.Put(keyArchiveStats, statsData)
		}
		return nil
	})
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

// ================= 规则管理 =================

func (s *Store) SaveRule(r *model.Rule) error {
	r.UpdatedAt = time.Now()
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetRule(id string) (*model.Rule, error) {
	var r *model.Rule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListRules() ([]*model.Rule, error) {
	var list []*model.Rule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		return b.ForEach(func(k, v []byte) error {
			var r model.Rule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	return list, err
}

func (s *Store) DeleteRule(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		return b.Delete([]byte(id))
	})
}

// ================= 文本预处理与变量掩码定制规则 =================

func (s *Store) SavePreprocessRule(r *model.PreprocessRule) error {
	r.UpdatedAt = time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetPreprocessRule(id string) (*model.PreprocessRule, error) {
	var r *model.PreprocessRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("preprocess rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListPreprocessRules() ([]*model.PreprocessRule, error) {
	var list []*model.PreprocessRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		return b.ForEach(func(k, v []byte) error {
			var r model.PreprocessRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按 Order 与创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		if list[i].Order != list[j].Order {
			return list[i].Order < list[j].Order
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeletePreprocessRule(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		return b.Delete([]byte(id))
	})
}

// ================= 分布式系统配置差分规则管理 (ConfigDiffProfile) =================

func (s *Store) SaveConfigProfile(p *model.ConfigDiffProfile) error {
	if p.ID == "" {
		p.ID = fmt.Sprintf("profile_%d", time.Now().UnixNano())
	}
	p.UpdatedAt = time.Now()
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.Put([]byte(p.ID), data)
	})
}

func (s *Store) GetConfigProfile(id string) (*model.ConfigDiffProfile, error) {
	var p *model.ConfigDiffProfile
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("config diff profile not found")
		}
		return json.Unmarshal(data, &p)
	})
	return p, err
}

func (s *Store) ListConfigProfiles() ([]*model.ConfigDiffProfile, error) {
	var list []*model.ConfigDiffProfile
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.ForEach(func(k, v []byte) error {
			var p model.ConfigDiffProfile
			if err := json.Unmarshal(v, &p); err == nil {
				list = append(list, &p)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按更新时间降序排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	return list, nil
}

func (s *Store) DeleteConfigProfile(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.Delete([]byte(id))
	})
}

// ================= 时序图表解析脚本管理 =================

func (s *Store) SaveChartScript(rule *model.ChartScriptRule) error {
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("chart_script_%d", time.Now().UnixNano())
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now()
	}
	rule.UpdatedAt = time.Now()

	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetChartScript(id string) (*model.ChartScriptRule, error) {
	var r *model.ChartScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("chart script rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListChartScripts() ([]*model.ChartScriptRule, error) {
	var list []*model.ChartScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.ForEach(func(k, v []byte) error {
			var r model.ChartScriptRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteChartScript(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Delete([]byte(id))
	})
}

func (s *Store) initDefaultChartScripts() error {
	nativeIostatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 100M+ 巨型 iostat 具备流式零拷贝秒级解析能力，无需维护 Python 脚本。
# 如需针对特殊格式编写客户自定义 Python/Shell 规则，请新建规则并将解释器选择为 /usr/bin/python3 或 /bin/bash。
`
	nativeSarDevNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 sar -n DEV 周期性网卡吞吐/报文数(PPS)/利用率日志具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与Average汇总统计)，按 6 大核心网络性能维度聚合展示。
`
	nativeBuddyInfoNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 while true; do echo "[ date: $(date) ]"; cat /proc/buddyinfo; sleep 300; done 等周期性输出具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关杂质日志)，支持全部 Order 0~10 各阶内存块、总空闲容量与碎片化比率分析。
`
	nativeVmstatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; vmstat -t 1 15 等周期性输出具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持 CPU利用率、进程队列、系统中断/上下文切换、内存分布、块设备IO与Swap 6 核心维度分析。
`
	nativeMeminfoNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "timestamp $(awk '{print $1}' /proc/meminfo | tr -d ':' | xargs)" 等周期性平铺或多行输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持物理内存核心水位、脏页刷盘、Slab开销、匿名页、Swap及巨页 6 核心维度分析。
`
	nativeIpcsNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; ipcs 等周期性输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持全局总量概览、共享内存(段数/容量/连接)、信号量集与消息队列 4 核心维度分析。
`
	nativeMpstatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 mpstat -P ALL 5 等周期性多核 CPU 输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显、Average汇总统计与各类无关文本)，支持 CPU 综合利用率、用户态、内核系统态及 I/O等待 4 核心维度分析。
`
	nativeInterruptsNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; cat /proc/interrupts 等周期性输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，自动计算中断速率(IRQs/s)，支持存储网卡硬件外设、CPU核间IPI、系统架构时钟中断及各核负载分布 4 核心维度分析。
`
	nativePerfNote := `# 内置 Go 原生高性能火焰图解析引擎 (微内核插件架构)
# 支持解析 Linux perf record 抓取并通过 perf script 转储的多行调用栈文本、折叠栈(folded stacks)以及二进制 perf.data。
# 自动聚合调用链路、逆序构建前缀树(Trie)，计算总耗时占比与自身耗时(Self Time)，一键生成交互式火焰图(Flame Graph)与热点函数排行榜。
`

	defaultIostatRule := &model.ChartScriptRule{
		ID:                   "chart_script_iostat_default",
		Name:                 "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		FilePattern:          `(?i).*iostat.*\.log$`,
		Interpreter:          "native:iostat",
		ScriptContent:        nativeIostatNote,
		ScriptName:           "builtin:iostat",
		Description:          "Go 原生流式高性能解析 iostat -xz 多磁盘全指标数据，100M+ 秒级响应；兼容新老内核，按读写IOPS/时延/大小、磁盘利用率与队列深度等 9 核心性能维度展示",
		DeviceExcludePattern: `^(loop|dm-|ram|sr).*$`,
		Enabled:              true,
		CreatedAt:            time.Now(),
		UpdatedAt:            time.Now(),
	}

	defaultSarDevRule := &model.ChartScriptRule{
		ID:                   "chart_script_sar_dev_default",
		Name:                 "Linux sar -n DEV 网卡流量多维时序分析 (Go 原生)",
		FilePattern:          `(?i).*(?:sar.*dev|network|nic|net).*\.log$`,
		Interpreter:          "native:sar_dev",
		ScriptContent:        nativeSarDevNote,
		ScriptName:           "builtin:sar_dev",
		Description:          "Go 原生高性能解析 sar -n DEV 周期性网卡日志，自动过滤各类无关杂质日志，按吞吐/报文数/丢包/错包等 6 核心网络性能维度聚合展示",
		DeviceExcludePattern: `^(lo|docker|veth|cali|br-).*$`,
		Enabled:              true,
		CreatedAt:            time.Now(),
		UpdatedAt:            time.Now(),
	}

	defaultBuddyInfoRule := &model.ChartScriptRule{
		ID:            "chart_script_buddyinfo_default",
		Name:          "Linux /proc/buddyinfo 内存碎片化多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:buddyinfo|buddy_info|buddy).*\.log$`,
		Interpreter:   "native:buddyinfo",
		ScriptContent: nativeBuddyInfoNote,
		ScriptName:    "builtin:buddyinfo",
		Description:   "Go 原生高性能解析 /proc/buddyinfo 周期性内存分页日志，自动过滤各类无关杂质日志，按各区空闲容量/高阶大块/中阶/低阶/碎片化比率 5 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultVmstatRule := &model.ChartScriptRule{
		ID:            "chart_script_vmstat_default",
		Name:          "Linux vmstat 系统核心指标多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:vmstat|vm_stat).*\.log$`,
		Interpreter:   "native:vmstat",
		ScriptContent: nativeVmstatNote,
		ScriptName:    "builtin:vmstat",
		Description:   "Go 原生高性能解析 vmstat 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按 CPU利用率、进程队列、中断与上下文切换、内存分布、块设备IO与Swap 6 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultMeminfoRule := &model.ChartScriptRule{
		ID:            "chart_script_meminfo_default",
		Name:          "Linux /proc/meminfo 内存全景多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:meminfo|mem_info|memory).*\.log$`,
		Interpreter:   "native:meminfo",
		ScriptContent: nativeMeminfoNote,
		ScriptName:    "builtin:meminfo",
		Description:   "Go 原生高性能解析 /proc/meminfo 周期性平铺或多行时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按核心水位、脏页刷盘、Slab开销、进程匿名页、Swap及大页 6 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultIpcsRule := &model.ChartScriptRule{
		ID:            "chart_script_ipcs_default",
		Name:          "Linux ipcs 进程间通信多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:ipcs|ipc_info|ipc).*\.log$`,
		Interpreter:   "native:ipcs",
		ScriptContent: nativeIpcsNote,
		ScriptName:    "builtin:ipcs",
		Description:   "Go 原生高性能解析 ipcs 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按全局总量、共享内存、信号量集与消息队列 4 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultMpstatRule := &model.ChartScriptRule{
		ID:            "chart_script_mpstat_default",
		Name:          "Linux mpstat CPU 多核多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:mpstat|cpu_stat|cpu).*\.log$`,
		Interpreter:   "native:mpstat",
		ScriptContent: nativeMpstatNote,
		ScriptName:    "builtin:mpstat",
		Description:   "Go 原生高性能解析 mpstat 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按 CPU综合利用率、用户态应用负载、内核态与中断及 I/O等待 4 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultInterruptsRule := &model.ChartScriptRule{
		ID:            "chart_script_interrupts_default",
		Name:          "Linux /proc/interrupts 中断性能多维时序分析 (Go 原生)",
		FilePattern:   `(?i).*(?:interrupt|irq).*\.log$`,
		Interpreter:   "native:interrupts",
		ScriptContent: nativeInterruptsNote,
		ScriptName:    "builtin:interrupts",
		Description:   "Go 原生高性能解析 /proc/interrupts 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，自动计算每秒中断速率(IRQs/s)，按硬件外设、CPU核间IPI、系统时钟中断及各核负载分布 4 核心维度聚合展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultPerfRule := &model.ChartScriptRule{
		ID:            "chart_script_perf_default",
		Name:          "Linux perf 采样与调用栈火焰图 (Go 原生)",
		FilePattern:   `(?i).*(?:perf.*\.script|perf.*\.out|perf.*\.txt|\.perf|perf.*\.data|stackcollapse.*)$`,
		Interpreter:   "native:perf",
		ScriptContent: nativePerfNote,
		ScriptName:    "builtin:perf",
		Description:   "Go 原生高性能流式解析 Linux perf 采样文件 (支持 perf script 导出的调用栈文本、折叠栈及 perf.data)，自动聚合折叠调用链，生成全交互式 CPU/调用栈性能火焰图 (Flame Graph)",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	defaultRules := []*model.ChartScriptRule{defaultIostatRule, defaultSarDevRule, defaultBuddyInfoRule, defaultVmstatRule, defaultMeminfoRule, defaultIpcsRule, defaultMpstatRule, defaultInterruptsRule, defaultPerfRule}

	rules, err := s.ListChartScripts()
	if err == nil && len(rules) > 0 {
		ruleMap := make(map[string]*model.ChartScriptRule)
		for _, r := range rules {
			ruleMap[r.ID] = r
		}
		for _, def := range defaultRules {
			existing, exists := ruleMap[def.ID]
			if !exists {
				_ = s.SaveChartScript(def)
				continue
			}

			// 通用内置规则声明式同步升级：当解释器、脚本说明、核心描述或设备排除规则更新时自动平滑同步
			needUpgrade := existing.Interpreter != def.Interpreter ||
				existing.ScriptName != def.ScriptName ||
				existing.ScriptContent != def.ScriptContent ||
				existing.Description != def.Description ||
				(existing.DeviceExcludePattern == "" && def.DeviceExcludePattern != "")

			if needUpgrade {
				existing.Interpreter = def.Interpreter
				existing.ScriptName = def.ScriptName
				existing.ScriptContent = def.ScriptContent
				existing.Name = def.Name
				existing.Description = def.Description
				if existing.DeviceExcludePattern == "" && def.DeviceExcludePattern != "" {
					existing.DeviceExcludePattern = def.DeviceExcludePattern
				}
				existing.UpdatedAt = time.Now()
				_ = s.SaveChartScript(existing)
			}
		}
		return nil
	}

	for _, def := range defaultRules {
		_ = s.SaveChartScript(def)
	}
	return nil
}

// ================= 定制解压脚本管理 (仅管理员配置) =================

func (s *Store) SaveExtractScript(rule *model.ExtractScriptRule) error {
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("extract_script_%d", time.Now().UnixNano())
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now()
	}
	if rule.Priority == 0 {
		rule.Priority = 10
	}
	if rule.TimeoutSec <= 0 {
		rule.TimeoutSec = 300
	}
	rule.UpdatedAt = time.Now()

	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetExtractScript(id string) (*model.ExtractScriptRule, error) {
	var r *model.ExtractScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("extract script rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListExtractScripts() ([]*model.ExtractScriptRule, error) {
	var list []*model.ExtractScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.ForEach(func(k, v []byte) error {
			var r model.ExtractScriptRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按优先级降序，次按创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteExtractScript(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.Delete([]byte(id))
	})
}

func (s *Store) FindMatchingExtractScript(filename string) (*model.ExtractScriptRule, error) {
	rules, err := s.ListExtractScripts()
	if err != nil {
		return nil, err
	}

	for _, r := range rules {
		if !r.Enabled || strings.TrimSpace(r.ArchivePattern) == "" {
			continue
		}
		pattern := strings.TrimSpace(r.ArchivePattern)
		re, err := regexp.Compile(pattern)
		if err != nil {
			// 若非有效正则，尝试通配或大小写不敏感后缀匹配
			if strings.EqualFold(pattern, filename) || strings.HasSuffix(strings.ToLower(filename), strings.ToLower(pattern)) {
				return r, nil
			}
			continue
		}
		if re.MatchString(filename) {
			return r, nil
		}
	}
	return nil, nil
}

func (s *Store) initDefaultExtractScripts() error {
	zstdScript := `#!/bin/bash
set -e
# $1: 压缩包路径, $2: 目标解压目录
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

mkdir -p "$EXTRACT_DIR"
if command -v zstd &>/dev/null; then
    tar --zstd -xf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
elif command -v unzstd &>/dev/null; then
    unzstd -c "$ARCHIVE_PATH" | tar -xf - -C "$EXTRACT_DIR"
else
    tar -xf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
fi
`
	tarXzScript := `#!/bin/bash
set -e
# $1: 压缩包路径, $2: 目标解压目录
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

mkdir -p "$EXTRACT_DIR"
tar -Jxf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
`

	defaultZstd := &model.ExtractScriptRule{
		ID:                "extract_script_zstd_default",
		Name:              "Zstandard 高速解包 (.tar.zst)",
		ArchivePattern:    `(?i).*\.(tar\.zst|tzst)$`,
		Priority:          10,
		Interpreter:       "/bin/bash",
		ScriptContent:     zstdScript,
		ScriptName:        "unpack_zstd.sh",
		TimeoutSec:        300,
		Description:       "针对分布式存储 (如 Ceph/RocksDB) 常用 Zstandard 高性能压缩日志包的定制解包脚本",
		AutoUnpackNested:  true,
		AutoMergePrefixes: true,
		Enabled:           true,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}

	defaultTarXz := &model.ExtractScriptRule{
		ID:                "extract_script_tar_xz_default",
		Name:              "XZ 压缩包通用解压 (.tar.xz)",
		ArchivePattern:    `(?i).*\.(tar\.xz|txz)$`,
		Priority:          10,
		Interpreter:       "/bin/bash",
		ScriptContent:     tarXzScript,
		ScriptName:        "unpack_tar_xz.sh",
		TimeoutSec:        300,
		Description:       "针对高压缩比 .tar.xz / .txz 日志归档包的标准解包脚本",
		AutoUnpackNested:  true,
		AutoMergePrefixes: true,
		Enabled:           true,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}

	defaults := []*model.ExtractScriptRule{defaultZstd, defaultTarXz}

	existingRules, err := s.ListExtractScripts()
	if err == nil && len(existingRules) > 0 {
		return nil
	}

	for _, def := range defaults {
		_ = s.SaveExtractScript(def)
	}
	return nil
}

// ================= 工具程序管理 (仅管理员配置) =================

func (s *Store) SaveTool(tool *model.ToolProgram) error {
	if tool.ID == "" {
		tool.ID = fmt.Sprintf("tool_%d", time.Now().UnixNano())
	}
	if tool.CreatedAt.IsZero() {
		tool.CreatedAt = time.Now()
	}
	tool.UpdatedAt = time.Now()

	data, err := json.Marshal(tool)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		return b.Put([]byte(tool.ID), data)
	})
}

func (s *Store) GetTool(id string) (*model.ToolProgram, error) {
	var tool *model.ToolProgram
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		v := b.Get([]byte(id))
		if v == nil {
			return nil
		}
		var t model.ToolProgram
		if err := json.Unmarshal(v, &t); err != nil {
			return err
		}
		tool = &t
		return nil
	})
	return tool, err
}

func (s *Store) ListTools() ([]*model.ToolProgram, error) {
	var list []*model.ToolProgram
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var t model.ToolProgram
			if err := json.Unmarshal(v, &t); err == nil {
				list = append(list, &t)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteTool(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		return b.Delete([]byte(id))
	})
}

func (s *Store) UpdateToolSyncStatus(id string, nodeID string, status model.ToolSyncNodeStatus) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		v := b.Get([]byte(id))
		if v == nil {
			return fmt.Errorf("tool %s not found", id)
		}
		var t model.ToolProgram
		if err := json.Unmarshal(v, &t); err != nil {
			return err
		}
		if t.SyncStatus == nil {
			t.SyncStatus = make(map[string]model.ToolSyncNodeStatus)
		}
		t.SyncStatus[nodeID] = status
		t.UpdatedAt = time.Now()
		data, err := json.Marshal(&t)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), data)
	})
}

// ================= 诊断报告 (冷热分离) =================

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


// ================= 系统设置与高可用网络配置 =================

var keyHAConfig = []byte("ha_config")
var keyRetentionConfig = []byte("retention_config")

// SaveHAConfig 持久化保存高可用与网络配置
func (s *Store) SaveHAConfig(cfg *config.HAConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyHAConfig, data)
	})
}

// GetHAConfig 读取持久化的高可用与网络配置
func (s *Store) GetHAConfig() (*config.HAConfig, error) {
	var cfg *config.HAConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyHAConfig)
		if data == nil {
			return errors.New("ha_config not set")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

// SaveRetentionConfig 保存日志生命周期与磁盘水位配置
func (s *Store) SaveRetentionConfig(cfg *model.RetentionConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyRetentionConfig, data)
	})
}

// GetRetentionConfig 读取生命周期与磁盘水位配置 (带合理默认值: 默认 180 天 / 6 个月)
func (s *Store) GetRetentionConfig() (*model.RetentionConfig, error) {
	cfg := &model.RetentionConfig{
		RetentionDays:             180, // 默认保留 6 个月 (180 天)
		HighWatermarkPercent:      85,
		EmergencyWatermarkPercent: 92,
		TargetWatermarkPercent:    75,
		AutoCleanEnabled:          true,
		ExemptTags:                []string{"永久保留", "重要故障"},
	}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyRetentionConfig)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, cfg)
	})
	return cfg, err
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

// ================= 告警数据存取与生命周期管理 =================

// SaveAlarm 保存告警实体
func (s *Store) SaveAlarm(a *model.Alarm) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Put([]byte(a.ID), data)
	})
}

// GetAlarm 根据 ID 获取告警
func (s *Store) GetAlarm(id string) (*model.Alarm, error) {
	var a *model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("alarm not found")
		}
		return json.Unmarshal(data, &a)
	})
	return a, err
}

// FindActiveAlarm 查找指定节点上尚未解除的同类型活跃告警 (用于聚合去重)
func (s *Store) FindActiveAlarm(nodeID, alarmType string) (*model.Alarm, error) {
	var target *model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == nodeID && a.AlarmType == alarmType && a.Status != model.AlarmStatusResolved {
					target = &a
					return nil
				}
			}
			return nil
		})
	})
	if target == nil {
		return nil, errors.New("active alarm not found")
	}
	return target, err
}

// CreateOrAggregateAlarm 创建新告警，或对已存在的活跃告警执行频次累加与更新 (防止告警风暴)
func (s *Store) CreateOrAggregateAlarm(in *model.Alarm) (*model.Alarm, error) {
	var result *model.Alarm
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}

		var existing *model.Alarm
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == in.NodeID && a.AlarmType == in.AlarmType && a.Status == model.AlarmStatusActive {
					existing = &a
					break
				}
			}
		}

		now := time.Now()
		if existing != nil {
			existing.Count++
			existing.LastOccurAt = now
			existing.Message = in.Message
			if in.Severity != "" {
				existing.Severity = in.Severity
			}
			if in.Title != "" {
				existing.Title = in.Title
			}
			data, err := json.Marshal(existing)
			if err != nil {
				return err
			}
			if err := b.Put([]byte(existing.ID), data); err != nil {
				return err
			}
			result = existing
			return nil
		}

		if in.ID == "" {
			in.ID = fmt.Sprintf("alm_%d_%s", now.UnixNano()/1e6, in.AlarmType)
		}
		if in.Status == "" {
			in.Status = model.AlarmStatusActive
		}
		if in.Count <= 0 {
			in.Count = 1
		}
		if in.FirstOccurAt.IsZero() {
			in.FirstOccurAt = now
		}
		in.LastOccurAt = now

		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(in.ID), data); err != nil {
			return err
		}
		result = in
		return nil
	})
	return result, err
}

// ResolveAlarm 自动消警：将指定节点和类型的未恢复告警标记为 resolved
func (s *Store) ResolveAlarm(nodeID, alarmType string) (*model.Alarm, error) {
	var result *model.Alarm
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}

		var existing *model.Alarm
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == nodeID && a.AlarmType == alarmType && a.Status != model.AlarmStatusResolved {
					existing = &a
					break
				}
			}
		}

		if existing == nil {
			return nil
		}

		now := time.Now()
		existing.Status = model.AlarmStatusResolved
		existing.ResolvedAt = &now
		data, err := json.Marshal(existing)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(existing.ID), data); err != nil {
			return err
		}
		result = existing
		return nil
	})
	return result, err
}

// ListAlarms 查询告警列表 (按最后发生时间倒序)，支持 statusFilter (active / resolved / all)
func (s *Store) ListAlarms(statusFilter string) ([]*model.Alarm, error) {
	var list []*model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if statusFilter == "" || statusFilter == "all" || a.Status == statusFilter || (statusFilter == "active" && a.Status != model.AlarmStatusResolved) {
					list = append(list, &a)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	// 内存按 LastOccurAt 降序快速排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].LastOccurAt.After(list[j].LastOccurAt)
	})
	return list, nil
}

// AcknowledgeAlarm 管理员确认告警
func (s *Store) AcknowledgeAlarm(id string) error {
	a, err := s.GetAlarm(id)
	if err != nil {
		return err
	}
	if a.Status == model.AlarmStatusResolved {
		return errors.New("已恢复的告警无需确认")
	}
	a.Status = model.AlarmStatusAcknowledged
	return s.SaveAlarm(a)
}

// ManualResolveAlarm 管理员手动消警
func (s *Store) ManualResolveAlarm(id string) error {
	a, err := s.GetAlarm(id)
	if err != nil {
		return err
	}
	now := time.Now()
	a.Status = model.AlarmStatusResolved
	a.ResolvedAt = &now
	return s.SaveAlarm(a)
}

// DeleteAlarm 删除一条告警
func (s *Store) DeleteAlarm(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Delete([]byte(id))
	})
}

// ClearResolvedAlarms 清理全部已恢复的历史告警
func (s *Store) ClearResolvedAlarms() (int, error) {
	var count int
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}
		var toDelete [][]byte
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.Status == model.AlarmStatusResolved {
					toDelete = append(toDelete, k)
				}
			}
		}
		for _, k := range toDelete {
			_ = b.Delete(k)
			count++
		}
		return nil
	})
	return count, err
}

// GetAlarmSummary 统计活跃告警数据
func (s *Store) GetAlarmSummary() model.AlarmSummary {
	var sum model.AlarmSummary
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.Status != model.AlarmStatusResolved {
					sum.TotalActive++
					switch a.Severity {
					case model.SeverityCritical:
						sum.CriticalCount++
					case model.SeverityWarning:
						sum.WarningCount++
					default:
						sum.InfoCount++
					}
				}
			}
			return nil
		})
	})
	return sum
}

// ================= AI 大模型分析与知识库存储 =================

var (
	keyAIConfig     = []byte("ai_config")
	keyAIGlossary   = []byte("ai_glossary")
	keyAIWorkflows      = []byte("ai_workflows")
	keyAINoiseRules     = []byte("ai_noise_rules")
	keyAINoiseProposals = []byte("ai_noise_proposals")
)

// SaveAIConfig 保存系统全局 AI 配置
func (s *Store) SaveAIConfig(cfg *model.AIConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIConfig, data)
	})
}

// GetAIConfig 读取系统全局 AI 配置
func (s *Store) GetAIConfig() (*model.AIConfig, error) {
	var cfg *model.AIConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIConfig)
		if data == nil {
			return errors.New("ai_config not found")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

const keyUserAIConfigPrefix = "ai_config_user_"

func getUserAIConfigKey(username string) []byte {
	return []byte(keyUserAIConfigPrefix + username)
}

// SaveUserAIConfig 保存指定用户的个性化 AI 配置
func (s *Store) SaveUserAIConfig(username string, cfg *model.AIConfig) error {
	if strings.TrimSpace(username) == "" {
		return errors.New("username cannot be empty")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(getUserAIConfigKey(username), data)
	})
}

// GetUserAIConfig 获取指定用户的个性化 AI 配置
func (s *Store) GetUserAIConfig(username string) (*model.AIConfig, error) {
	if strings.TrimSpace(username) == "" {
		return nil, errors.New("username cannot be empty")
	}
	var cfg *model.AIConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(getUserAIConfigKey(username))
		if data == nil {
			return errors.New("user ai_config not found")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

// DeleteUserAIConfig 删除指定用户的个性化 AI 配置 (重置为继承系统默认)
func (s *Store) DeleteUserAIConfig(username string) error {
	if strings.TrimSpace(username) == "" {
		return errors.New("username cannot be empty")
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Delete(getUserAIConfigKey(username))
	})
}

// GetEffectiveAIConfig 获取指定用户的有效配置 (优先用户隔离配置，若未设置则自动回退至系统默认配置)
// 返回值: (生效配置, 是否为用户专属配置, 错误)
func (s *Store) GetEffectiveAIConfig(username string) (*model.AIConfig, bool, error) {
	if strings.TrimSpace(username) != "" {
		if userCfg, err := s.GetUserAIConfig(username); err == nil && userCfg != nil {
			return userCfg, true, nil
		}
	}
	sysCfg, err := s.GetAIConfig()
	return sysCfg, false, err
}

// SaveAIGlossary 保存企业专有术语表
func (s *Store) SaveAIGlossary(terms []model.AIGlossaryTerm) error {
	data, err := json.Marshal(terms)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIGlossary, data)
	})
}

// GetAIGlossary 读取企业专有术语表
func (s *Store) GetAIGlossary() ([]model.AIGlossaryTerm, error) {
	var terms []model.AIGlossaryTerm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIGlossary)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &terms)
	})
	if err == nil {
		for i := range terms {
			if strings.TrimSpace(terms[i].StorageType) == "" {
				terms[i].StorageType = "Generic"
			}
		}
	}
	return terms, err
}

// GetAIGlossaryByCategory 获取适用于特定组件分类的专有术语
func (s *Store) GetAIGlossaryByCategory(category string) ([]model.AIGlossaryTerm, error) {
	all, err := s.GetAIGlossary()
	if err != nil {
		return nil, err
	}
	var matched []model.AIGlossaryTerm
	for _, term := range all {
		if term.MatchesCategory(category) {
			matched = append(matched, term)
		}
	}
	return matched, nil
}

// ImportBatchAIGlossary 批量导入专有术语词典，支持基于 Term (不区分大小写) 的原子去重与更新
func (s *Store) ImportBatchAIGlossary(newTerms []model.AIGlossaryTerm) (added, updated, skipped int, err error) {
	if len(newTerms) == 0 {
		return 0, 0, 0, nil
	}

	err = s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		var existingTerms []model.AIGlossaryTerm
		if data := b.Get(keyAIGlossary); data != nil {
			_ = json.Unmarshal(data, &existingTerms)
		}

		termIndex := make(map[string]int, len(existingTerms))
		for idx, t := range existingTerms {
			key := strings.ToUpper(strings.TrimSpace(t.Term))
			if key != "" {
				termIndex[key] = idx
			}
		}

		for _, nt := range newTerms {
			cleanTerm := strings.TrimSpace(nt.Term)
			if cleanTerm == "" {
				continue
			}
			termKey := strings.ToUpper(cleanTerm)

			cleanFullName := strings.TrimSpace(nt.FullName)
			cleanStorageType := strings.TrimSpace(nt.StorageType)
			if cleanStorageType == "" {
				cleanStorageType = "Generic"
			}
			cleanModule := strings.TrimSpace(nt.Module)
			cleanDef := strings.TrimSpace(nt.Definition)
			cleanImpact := strings.TrimSpace(nt.FailureImpact)

			// 清洗并去重 CommonPatterns
			var cleanPatterns []string
			patSet := make(map[string]bool)
			for _, p := range nt.CommonPatterns {
				cp := strings.TrimSpace(p)
				if cp != "" && !patSet[cp] {
					patSet[cp] = true
					cleanPatterns = append(cleanPatterns, cp)
				}
			}

			normTerm := model.AIGlossaryTerm{
				Term:           cleanTerm,
				FullName:       cleanFullName,
				StorageType:    cleanStorageType,
				Module:         cleanModule,
				Definition:     cleanDef,
				FailureImpact:  cleanImpact,
				CommonPatterns: cleanPatterns,
			}

			if existingIdx, found := termIndex[termKey]; found {
				old := existingTerms[existingIdx]
				oldStorageType := strings.TrimSpace(old.StorageType)
				if oldStorageType == "" {
					oldStorageType = "Generic"
				}

				// 检查所有字段是否完全相同
				patternsEqual := func(a, b []string) bool {
					if len(a) != len(b) {
						return false
					}
					m := make(map[string]bool, len(a))
					for _, v := range a {
						m[v] = true
					}
					for _, v := range b {
						if !m[v] {
							return false
						}
					}
					return true
				}

				if strings.TrimSpace(old.FullName) == cleanFullName &&
					oldStorageType == cleanStorageType &&
					strings.TrimSpace(old.Module) == cleanModule &&
					strings.TrimSpace(old.Definition) == cleanDef &&
					strings.TrimSpace(old.FailureImpact) == cleanImpact &&
					patternsEqual(old.CommonPatterns, cleanPatterns) {
					skipped++
					continue
				}

				// 字段有变更，覆盖更新
				existingTerms[existingIdx] = normTerm
				updated++
			} else {
				// 新术语追加
				existingTerms = append(existingTerms, normTerm)
				termIndex[termKey] = len(existingTerms) - 1
				added++
			}
		}

		data, err := json.Marshal(existingTerms)
		if err != nil {
			return err
		}
		return b.Put(keyAIGlossary, data)
	})

	return added, updated, skipped, err
}

// SaveAIWorkflows 保存业务流程定义
func (s *Store) SaveAIWorkflows(wfs []model.AIWorkflowDefinition) error {
	data, err := json.Marshal(wfs)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIWorkflows, data)
	})
}

// GetAIWorkflows 读取业务流程定义
func (s *Store) GetAIWorkflows() ([]model.AIWorkflowDefinition, error) {
	var wfs []model.AIWorkflowDefinition
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIWorkflows)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &wfs)
	})
	if err == nil {
		for i := range wfs {
			if strings.TrimSpace(wfs[i].StorageType) == "" {
				wfs[i].StorageType = "Generic"
			}
		}
	}
	return wfs, err
}

// GetAIWorkflowsByCategory 获取适用于特定组件分类的业务流程模板 (根据日志自动匹配的组件名称生效)
func (s *Store) GetAIWorkflowsByCategory(category string) ([]model.AIWorkflowDefinition, error) {
	all, err := s.GetAIWorkflows()
	if err != nil {
		return nil, err
	}
	var matched []model.AIWorkflowDefinition
	for _, wf := range all {
		if wf.MatchesCategory(category) {
			matched = append(matched, wf)
		}
	}
	return matched, nil
}

// SaveAINoiseRules 保存误报过滤规则
func (s *Store) SaveAINoiseRules(rules []model.AINoiseRule) error {
	data, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAINoiseRules, data)
	})
}

// GetAINoiseRules 读取误报过滤规则
func (s *Store) GetAINoiseRules() ([]model.AINoiseRule, error) {
	var rules []model.AINoiseRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAINoiseRules)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &rules)
	})
	return rules, err
}

// AddAINoiseRule 追加单条误报过滤规则
func (s *Store) AddAINoiseRule(rule model.AINoiseRule) error {
	return s.SaveSingleAINoiseRule(rule)
}

// SaveSingleAINoiseRule 保存或更新单条误报过滤规则（全字段支持）
func (s *Store) SaveSingleAINoiseRule(rule model.AINoiseRule) error {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	now := time.Now()
	if rule.UpdatedAt.IsZero() {
		rule.UpdatedAt = now
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}

	found := false
	for i, r := range rules {
		if (rule.ID != "" && r.ID == rule.ID) || (rule.ID == "" && r.Pattern == rule.Pattern && r.FilePathPattern == rule.FilePathPattern) {
			if rule.ID == "" {
				rule.ID = r.ID
			}
			rule.CreatedAt = r.CreatedAt
			rules[i] = rule
			found = true
			break
		}
	}
	if !found {
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("noise_%d", time.Now().UnixNano())
		}
		rules = append(rules, rule)
	}
	return s.SaveAINoiseRules(rules)
}

// DeleteAINoiseRule 删除指定ID的误报过滤规则
func (s *Store) DeleteAINoiseRule(id string) error {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	filtered := make([]model.AINoiseRule, 0, len(rules))
	for _, r := range rules {
		if r.ID != id {
			filtered = append(filtered, r)
		}
	}
	return s.SaveAINoiseRules(filtered)
}

// ImportBatchAINoiseRules 批量导入误报过滤规则（返回：新增数, 更新数, 去重跳过数, 错误）
func (s *Store) ImportBatchAINoiseRules(newRules []model.AINoiseRule) (int, int, int, error) {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return 0, 0, 0, err
	}

	// 建立 ID 索引与 (Pattern + "###" + FilePathPattern + "###" + StorageType) 索引
	idIndex := make(map[string]int)
	pfIndex := make(map[string]int)
	for i, r := range rules {
		if r.ID != "" {
			idIndex[r.ID] = i
		}
		pfKey := strings.TrimSpace(r.Pattern) + "###" + strings.TrimSpace(r.FilePathPattern) + "###" + strings.ToUpper(strings.TrimSpace(r.StorageType))
		pfIndex[pfKey] = i
	}

	now := time.Now()
	added := 0
	updated := 0
	skipped := 0

	for _, nr := range newRules {
		nr.Pattern = strings.TrimSpace(nr.Pattern)
		if nr.Pattern == "" {
			continue
		}
		if nr.MatchType == "" {
			nr.MatchType = "exact"
		}
		nr.StorageType = strings.ToUpper(strings.TrimSpace(nr.StorageType))
		if nr.StorageType == "" {
			nr.StorageType = "ALL"
		}
		nr.FilePathPattern = strings.TrimSpace(nr.FilePathPattern)
		nr.Reason = strings.TrimSpace(nr.Reason)
		nr.UpdatedAt = now

		// 判断是更新、新增还是完全相同去重跳过
		existingIdx := -1
		if nr.ID != "" {
			if idx, ok := idIndex[nr.ID]; ok {
				existingIdx = idx
			}
		}
		if existingIdx == -1 {
			pfKey := nr.Pattern + "###" + nr.FilePathPattern + "###" + nr.StorageType
			if idx, ok := pfIndex[pfKey]; ok {
				existingIdx = idx
			}
		}

		if existingIdx >= 0 {
			old := rules[existingIdx]
			// 检查是否完全一致 (去重跳过)
			if old.Pattern == nr.Pattern &&
				old.MatchType == nr.MatchType &&
				strings.TrimSpace(old.FilePathPattern) == nr.FilePathPattern &&
				strings.ToUpper(strings.TrimSpace(old.StorageType)) == nr.StorageType &&
				strings.TrimSpace(old.Reason) == nr.Reason &&
				old.Enabled == nr.Enabled {
				skipped++
				continue
			}

			// 存在差异则更新已有规则
			if nr.ID == "" {
				nr.ID = old.ID
			}
			nr.CreatedAt = old.CreatedAt
			rules[existingIdx] = nr
			updated++
		} else {
			// 新增规则
			if nr.ID == "" {
				nr.ID = fmt.Sprintf("noise_%d_%d", now.UnixNano(), added)
			}
			nr.CreatedAt = now
			rules = append(rules, nr)
			// 更新当前批次内的索引防止同批次内重复
			newIdx := len(rules) - 1
			idIndex[nr.ID] = newIdx
			pfKey := nr.Pattern + "###" + nr.FilePathPattern + "###" + nr.StorageType
			pfIndex[pfKey] = newIdx
			added++
		}
	}

	if err := s.SaveAINoiseRules(rules); err != nil {
		return 0, 0, 0, err
	}
	return added, updated, skipped, nil
}

// SaveAINoiseProposals 全量保存误报工单列表
func (s *Store) SaveAINoiseProposals(proposals []model.AINoiseProposal) error {
	data, err := json.Marshal(proposals)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAINoiseProposals, data)
	})
}

// GetAINoiseProposals 读取误报审核工单列表
func (s *Store) GetAINoiseProposals() ([]model.AINoiseProposal, error) {
	var proposals []model.AINoiseProposal
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAINoiseProposals)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &proposals)
	})
	return proposals, err
}

// SaveSingleAINoiseProposal 保存或更新单条误报工单
func (s *Store) SaveSingleAINoiseProposal(proposal model.AINoiseProposal) error {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	now := time.Now()
	if proposal.CreatedAt.IsZero() {
		proposal.CreatedAt = now
	}
	proposal.UpdatedAt = now
	if proposal.Status == "" {
		proposal.Status = "pending"
	}

	found := false
	for i, p := range proposals {
		if proposal.ID != "" && p.ID == proposal.ID {
			proposal.CreatedAt = p.CreatedAt
			proposals[i] = proposal
			found = true
			break
		}
	}
	if !found {
		if proposal.ID == "" {
			proposal.ID = fmt.Sprintf("prop_%d", time.Now().UnixNano())
		}
		proposals = append([]model.AINoiseProposal{proposal}, proposals...)
	}
	return s.SaveAINoiseProposals(proposals)
}

// GetAINoiseProposal 获取指定 ID 的误报工单
func (s *Store) GetAINoiseProposal(id string) (*model.AINoiseProposal, error) {
	proposals, err := s.GetAINoiseProposals()
	if err != nil {
		return nil, err
	}
	for _, p := range proposals {
		if p.ID == id {
			return &p, nil
		}
	}
	return nil, fmt.Errorf("未找到 ID 为 %s 的误报工单", id)
}

// ReviewAINoiseProposal 审核误报提案并决定是否合流生效
func (s *Store) ReviewAINoiseProposal(id string, approve bool, reviewer string, comment string) (*model.AINoiseRule, error) {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return nil, err
	}
	var targetProp *model.AINoiseProposal
	targetIdx := -1
	for i, p := range proposals {
		if p.ID == id {
			targetProp = &proposals[i]
			targetIdx = i
			break
		}
	}
	if targetProp == nil {
		return nil, fmt.Errorf("未找到 ID 为 %s 的审核工单", id)
	}

	now := time.Now()
	targetProp.ReviewedBy = reviewer
	targetProp.ReviewedAt = now
	targetProp.ReviewComment = comment
	targetProp.UpdatedAt = now

	var approvedRule *model.AINoiseRule
	if approve {
		targetProp.Status = "approved"
		rule := targetProp.Rule
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("NOISE-CUSTOM-%d", now.UnixNano())
		}
		rule.Enabled = true
		rule.UpdatedAt = now
		if rule.CreatedAt.IsZero() {
			rule.CreatedAt = now
		}
		if rule.Reason == "" {
			rule.Reason = fmt.Sprintf("由工程师 %s 提交，经管理员 %s 审核通过生效", targetProp.SubmittedBy, reviewer)
		}
		if err := s.SaveSingleAINoiseRule(rule); err != nil {
			return nil, fmt.Errorf("规则合流入库失败: %w", err)
		}
		approvedRule = &rule
	} else {
		targetProp.Status = "rejected"
	}

	proposals[targetIdx] = *targetProp
	if err := s.SaveAINoiseProposals(proposals); err != nil {
		return nil, err
	}
	return approvedRule, nil
}

// DeleteAINoiseProposal 删除误报审核工单
func (s *Store) DeleteAINoiseProposal(id string) error {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	filtered := make([]model.AINoiseProposal, 0, len(proposals))
	for _, p := range proposals {
		if p.ID != id {
			filtered = append(filtered, p)
		}
	}
	return s.SaveAINoiseProposals(filtered)
}

// ================= 系统组件分类管理 =================

func (s *Store) initDefaultCategories() error {
	cat, err := s.GetCategory("cat_generic")
	if err == nil && cat != nil {
		return nil
	}
	now := time.Now()
	genericCat := &model.ComponentCategory{
		ID:            "cat_generic",
		Name:          "Generic",
		Remark:        "通用 Linux 操作系统与底层硬件",
		DetectPattern: "",
		IsBuiltin:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	return s.SaveCategory(genericCat)
}

func (s *Store) SaveCategory(c *model.ComponentCategory) error {
	c.UpdatedAt = time.Now()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	if c.ID == "" {
		c.ID = fmt.Sprintf("cat_%d", time.Now().UnixNano())
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		return b.Put([]byte(c.ID), data)
	})
}

func (s *Store) GetCategory(id string) (*model.ComponentCategory, error) {
	var c *model.ComponentCategory
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("category not found")
		}
		return json.Unmarshal(data, &c)
	})
	return c, err
}

func (s *Store) GetCategoryByName(name string) (*model.ComponentCategory, error) {
	var found *model.ComponentCategory
	trimmed := strings.ToLower(strings.TrimSpace(name))
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var c model.ComponentCategory
			if err := json.Unmarshal(v, &c); err == nil {
				if strings.ToLower(strings.TrimSpace(c.Name)) == trimmed {
					found = &c
					return nil
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, errors.New("category not found")
	}
	return found, nil
}

func (s *Store) ListCategories() ([]*model.ComponentCategory, error) {
	var list []*model.ComponentCategory
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var c model.ComponentCategory
			if err := json.Unmarshal(v, &c); err == nil {
				list = append(list, &c)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 确保 Generic 在首位，其余按创建时间升序排列
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsBuiltin != list[j].IsBuiltin {
			return list[i].IsBuiltin
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteCategory(id string) error {
	cat, err := s.GetCategory(id)
	if err != nil {
		return err
	}
	if cat.IsBuiltin || strings.EqualFold(cat.Name, "Generic") {
		return errors.New("系统内置 Generic 分类禁止删除")
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		return b.Delete([]byte(id))
	})
}

// ================= 运维操作审计日志与系统升级日志 =================

// SaveAuditLog 保存用户变更操作审计日志
func (s *Store) SaveAuditLog(log *model.AuditLog) error {
	if log == nil {
		return errors.New("audit log is nil")
	}
	now := time.Now()
	if log.Timestamp.IsZero() {
		log.Timestamp = now
	}
	if log.ID == "" {
		log.ID = fmt.Sprintf("audit_%d_%d", log.Timestamp.UnixNano(), now.Nanosecond()%10000)
	}

	data, err := json.Marshal(log)
	if err != nil {
		return err
	}

	key := []byte(fmt.Sprintf("%019d_%s", log.Timestamp.UnixNano(), log.ID))

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			var err error
			b, err = tx.CreateBucketIfNotExists(bucketAuditLogs)
			if err != nil {
				return err
			}
		}
		return b.Put(key, data)
	})
}

// GetAuditLogs 多维组合过滤与分页检索审计日志 (时间倒序)
func (s *Store) GetAuditLogs(filter model.AuditLogFilter) ([]model.AuditLog, int, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize < 1 {
		pageSize = 20
	} else if pageSize > 500 {
		pageSize = 500
	}
	offset := (page - 1) * pageSize

	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	reqModule := strings.TrimSpace(filter.Module)
	reqAction := strings.TrimSpace(filter.Action)
	reqUsername := strings.TrimSpace(filter.Username)
	reqStatus := strings.ToLower(strings.TrimSpace(filter.Status))

	var list []model.AuditLog
	var total int

	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err != nil {
				continue
			}

			// 时间过滤
			if filter.EndTime != nil && item.Timestamp.After(*filter.EndTime) {
				continue
			}
			if filter.StartTime != nil && item.Timestamp.Before(*filter.StartTime) {
				// 既然是倒序扫描，如果当前条目早于 StartTime，后续条目一定也更早，可提前终止
				break
			}

			// 字段精确过滤 (支持中英文别名兼容)
			if reqModule != "" && !MatchAuditModule(item.Module, reqModule) {
				continue
			}
			if reqAction != "" && !MatchAuditAction(item.Action, reqAction) {
				continue
			}
			if reqUsername != "" && !strings.EqualFold(item.Username, reqUsername) {
				continue
			}
			if reqStatus != "" && !strings.EqualFold(item.Status, reqStatus) {
				continue
			}

			// 关键字全局模糊匹配
			if kw != "" {
				matched := strings.Contains(strings.ToLower(item.Username), kw) ||
					strings.Contains(strings.ToLower(item.ClientIP), kw) ||
					strings.Contains(strings.ToLower(item.Module), kw) ||
					strings.Contains(strings.ToLower(item.Action), kw) ||
					strings.Contains(strings.ToLower(item.TargetID), kw) ||
					strings.Contains(strings.ToLower(item.TargetDesc), kw) ||
					strings.Contains(strings.ToLower(item.Detail), kw) ||
					strings.Contains(strings.ToLower(item.ErrorMsg), kw)
				if !matched {
					continue
				}
			}

			total++
			if total > offset && len(list) < pageSize {
				list = append(list, item)
			}
		}
		return nil
	})

	if err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// ExportAuditLogsCSV 导出审计日志为标准带 UTF-8 BOM 的 CSV 格式
func (s *Store) ExportAuditLogsCSV(filter model.AuditLogFilter) ([]byte, error) {
	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	reqModule := strings.TrimSpace(filter.Module)
	reqAction := strings.TrimSpace(filter.Action)
	reqUsername := strings.TrimSpace(filter.Username)
	reqStatus := strings.ToLower(strings.TrimSpace(filter.Status))

	var buf bytes.Buffer
	// 写入 UTF-8 BOM 防止 Excel 打开乱码
	buf.WriteString("\xef\xbb\xbf")
	w := csv.NewWriter(&buf)

	// CSV 头部
	header := []string{
		"操作流水号", "记录时间", "操作用户", "用户角色", "客户端IP",
		"功能模块", "操作动作", "目标资源ID", "变更说明摘要", "详细参数/报文",
		"执行状态", "错误信息", "耗时(ms)",
	}
	if err := w.Write(header); err != nil {
		return nil, err
	}

	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		count := 0
		maxExport := 10000 // 最大导出 10,000 条，保护内存

		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			if count >= maxExport {
				break
			}
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err != nil {
				continue
			}

			if filter.EndTime != nil && item.Timestamp.After(*filter.EndTime) {
				continue
			}
			if filter.StartTime != nil && item.Timestamp.Before(*filter.StartTime) {
				break
			}
			if reqModule != "" && !MatchAuditModule(item.Module, reqModule) {
				continue
			}
			if reqAction != "" && !MatchAuditAction(item.Action, reqAction) {
				continue
			}
			if reqUsername != "" && !strings.EqualFold(item.Username, reqUsername) {
				continue
			}
			if reqStatus != "" && !strings.EqualFold(item.Status, reqStatus) {
				continue
			}
			if kw != "" {
				matched := strings.Contains(strings.ToLower(item.Username), kw) ||
					strings.Contains(strings.ToLower(item.ClientIP), kw) ||
					strings.Contains(strings.ToLower(item.Module), kw) ||
					strings.Contains(strings.ToLower(item.Action), kw) ||
					strings.Contains(strings.ToLower(item.TargetID), kw) ||
					strings.Contains(strings.ToLower(item.TargetDesc), kw) ||
					strings.Contains(strings.ToLower(item.Detail), kw) ||
					strings.Contains(strings.ToLower(item.ErrorMsg), kw)
				if !matched {
					continue
				}
			}

			statusText := "成功"
			if strings.EqualFold(item.Status, "failed") {
				statusText = "失败"
			}

			row := []string{
				item.ID,
				item.Timestamp.Format("2006-01-02 15:04:05"),
				item.Username,
				item.UserRole,
				item.ClientIP,
				item.Module,
				item.Action,
				item.TargetID,
				item.TargetDesc,
				item.Detail,
				statusText,
				item.ErrorMsg,
				fmt.Sprintf("%d", item.DurationMs),
			}
			_ = w.Write(row)
			count++
		}
		return nil
	})

	if err != nil {
		return nil, err
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// ClearAuditLogs 清理指定截止时间之前的旧审计日志
func (s *Store) ClearAuditLogs(before time.Time) (int, error) {
	deleted := 0
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		var keysToDelete [][]byte
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if before.IsZero() {
				keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				continue
			}
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err == nil {
				if item.Timestamp.Before(before) {
					keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				} else {
					// 顺序遍历，一旦到达 >= before，后续无需继续扫描
					break
				}
			}
		}

		for _, k := range keysToDelete {
			if err := b.Delete(k); err == nil {
				deleted++
			}
		}
		return nil
	})
	return deleted, err
}

// MatchAuditModule 校验日志模块字段与检索条件是否匹配 (支持中英文双向别名自适应映射)
func MatchAuditModule(itemModule, filterModule string) bool {
	if filterModule == "" {
		return true
	}
	if strings.EqualFold(itemModule, filterModule) {
		return true
	}
	moduleAliases := map[string][]string{
		"ai":            {"ai", "ai知识库"},
		"ai知识库":         {"ai", "ai知识库"},
		"noise":         {"noise", "误报治理"},
		"误报治理":          {"noise", "误报治理"},
		"rule":          {"rule", "故障规则"},
		"故障规则":          {"rule", "故障规则"},
		"node":          {"node", "集群节点"},
		"集群节点":          {"node", "集群节点"},
		"archive":       {"archive", "日志归档"},
		"日志归档":          {"archive", "日志归档"},
		"category":      {"category", "服务分类"},
		"服务分类":          {"category", "服务分类"},
		"alarm":         {"alarm", "告警运维"},
		"告警运维":          {"alarm", "告警运维"},
		"preprocess":     {"preprocess", "预处理清洗"},
		"预处理清洗":        {"preprocess", "预处理清洗"},
		"user":          {"user", "用户管理"},
		"用户管理":          {"user", "用户管理"},
		"auth":          {"auth", "认证授权"},
		"认证授权":          {"auth", "认证授权"},
		"system":        {"system", "系统升级", "系统运维", "系统与安全审计"},
		"系统升级":          {"system", "系统升级"},
		"系统运维":          {"system", "系统运维"},
		"系统与安全审计":      {"system", "系统与安全审计"},
	}
	lowerFilter := strings.ToLower(strings.TrimSpace(filterModule))
	if aliases, ok := moduleAliases[lowerFilter]; ok {
		lowerItem := strings.ToLower(strings.TrimSpace(itemModule))
		for _, a := range aliases {
			if lowerItem == a {
				return true
			}
		}
	}
	return false
}

// MatchAuditAction 校验日志动作字段与检索条件是否匹配 (支持中英文双向别名与模糊匹配兼容)
func MatchAuditAction(itemAction, filterAction string) bool {
	if filterAction == "" {
		return true
	}
	lowerItem := strings.ToLower(strings.TrimSpace(itemAction))
	lowerFilter := strings.ToLower(strings.TrimSpace(filterAction))
	if lowerItem == "" {
		return false
	}
	if lowerItem == lowerFilter {
		return true
	}
	// 支持双向包含模糊匹配 (例如过滤 "新增" 或 "术语" 能自动匹配 "新增术语")
	if strings.Contains(lowerItem, lowerFilter) || strings.Contains(lowerFilter, lowerItem) {
		return true
	}

	actionAliases := map[string][]string{
		"更新ai知识库": {"更新ai知识库", "knowledge_update", "update_knowledge"},
		"更新模型配置":   {"更新模型配置", "config_update", "config_reset"},
		"批量导入术语":   {"批量导入术语", "glossary_import", "import_terms", "batch_import"},
		"新增术语":     {"新增术语", "add_term", "create_term", "term_add", "add", "create"},
		"修改术语":     {"修改术语", "update_term", "edit_term", "modify_term", "update", "edit", "modify"},
		"删除术语":     {"删除术语", "delete_term", "remove_term", "delete", "remove"},
		"新增业务流程":   {"新增业务流程", "add_workflow", "create_workflow", "workflow_add"},
		"修改业务流程":   {"修改业务流程", "update_workflow", "edit_workflow"},
		"删除业务流程":   {"删除业务流程", "delete_workflow", "remove_workflow"},
		"add":        {"新增术语", "新增规则", "创建用户", "新增业务流程", "新增误报规则", "新增分类", "新增预处理规则", "add"},
		"create":     {"新增术语", "新增规则", "创建用户", "新增业务流程", "新增误报规则", "新增分类", "新增预处理规则", "create"},
		"update":     {"修改术语", "修改规则", "修改用户", "修改业务流程", "修改分类", "修改预处理规则", "update"},
		"delete":     {"删除术语", "删除规则", "删除用户", "删除业务流程", "删除误报规则", "删除分类", "删除预处理规则", "delete"},
	}
	if aliases, ok := actionAliases[lowerFilter]; ok {
		for _, a := range aliases {
			if lowerItem == a || strings.Contains(lowerItem, a) || strings.Contains(a, lowerItem) {
				return true
			}
		}
	}
	if aliases, ok := actionAliases[lowerItem]; ok {
		for _, a := range aliases {
			if lowerFilter == a || strings.Contains(lowerFilter, a) || strings.Contains(a, lowerFilter) {
				return true
			}
		}
	}
	return false
}

// SaveUpgradeLog 保存系统平滑升级全链路审计日志
func (s *Store) SaveUpgradeLog(log *model.UpgradeLog) error {
	if log == nil {
		return errors.New("upgrade log is nil")
	}
	now := time.Now()
	if log.UpgradeTime.IsZero() {
		log.UpgradeTime = now
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = now
	}
	if log.ID == "" {
		log.ID = fmt.Sprintf("upg_%d", log.UpgradeTime.UnixNano())
	}

	data, err := json.Marshal(log)
	if err != nil {
		return err
	}

	key := []byte(fmt.Sprintf("%019d_%s", log.UpgradeTime.UnixNano(), log.ID))

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			var err error
			b, err = tx.CreateBucketIfNotExists(bucketUpgradeLogs)
			if err != nil {
				return err
			}
		}
		return b.Put(key, data)
	})
}

// GetUpgradeLogs 查询系统历次平滑升级日志 (时间倒序)
func (s *Store) GetUpgradeLogs() ([]model.UpgradeLog, error) {
	var list []model.UpgradeLog
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.UpgradeLog
			if err := json.Unmarshal(v, &item); err == nil {
				list = append(list, item)
			}
		}
		return nil
	})
	return list, err
}

// GetUpgradeLog 根据 ID 获取单次平滑升级详情
func (s *Store) GetUpgradeLog(id string) (*model.UpgradeLog, error) {
	var found *model.UpgradeLog
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			return errors.New("upgrade logs bucket not found")
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.UpgradeLog
			if err := json.Unmarshal(v, &item); err == nil {
				if item.ID == id {
					found = &item
					return nil
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, errors.New("upgrade log not found")
	}
	return found, nil
}





