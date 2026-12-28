package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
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
	bucketVersionRules        = []byte("software_version_rules")
	bucketTools               = []byte("tool_programs")
	bucketShares              = []byte("shares")
	bucketCategories          = []byte("categories")
	bucketMetaStats           = []byte("meta_stats")
	bucketConfigProfiles      = []byte("config_profiles")
	bucketAuditLogs           = []byte("audit_logs")
	bucketUpgradeLogs         = []byte("upgrade_logs")
	bucketSingleAICache       = []byte("single_file_ai_cache")
	bucketSingleAIRuns        = []byte("single_ai_runs")
	bucketAPITokens           = []byte("api_tokens")
	bucketLogKBBundles        = []byte("logkb_bundles")
	bucketSandboxImages       = []byte("sandbox_images")
)

type ClusterArchiveStats struct {
	TotalArchives int64 `json:"total_archives"`
	TotalBytes    int64 `json:"total_bytes"`
}

var keyArchiveStats = []byte("archive_stats")

type Store struct {
	db                  *bolt.DB
	dataDir             string
	mu                  sync.RWMutex
	singleFileRunLimits SingleFileRunStoreLimits
	userCacheEpoch      atomic.Uint64
	runtimeCacheEpoch   atomic.Uint64
}

func (s *Store) UserCacheEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.userCacheEpoch.Load()
}

func (s *Store) RuntimeCacheEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.runtimeCacheEpoch.Load()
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
		for _, b := range [][]byte{bucketUsers, bucketNodes, bucketArchives, bucketRules, bucketReports, bucketSettings, bucketAlarms, bucketDecommissionedNodes, bucketPreprocessRules, bucketChartScripts, bucketExtractScripts, bucketVersionRules, bucketTools, bucketShares, bucketCategories, bucketMetaStats, bucketConfigProfiles, bucketAuditLogs, bucketUpgradeLogs, bucketSingleAICache, bucketSingleAIRuns, bucketAPITokens, bucketLogKBBundles, bucketSandboxImages} {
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

func (s *Store) GetDataDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dataDir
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

// batch 使用 bbolt.Batch 合并高并发写事务的 fsync，适合心跳/租约/日志分片等高频写入。
func (s *Store) batch(fn func(tx *bolt.Tx) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	return s.db.Batch(fn)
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

// ExportSnapshot 导出 bbolt 当前数据快照流 (并发安全)。
// 先在短只读事务内将快照拷贝到本地临时文件并立即释放读事务，防止慢网络流传输
// 长时间阻塞 bbolt 空闲页回收引发文件膨胀。
func (s *Store) ExportSnapshot(w io.Writer) (int64, error) {
	tmp, err := os.CreateTemp("", "analyzer-ha-snap-*.db")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()

	err = s.view(func(tx *bolt.Tx) error {
		_, e := tx.WriteTo(tmp)
		return e
	})
	if err != nil {
		return 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	return io.Copy(w, tmp)
}

// BackupTo 将当前数据库安全热备份至目标文件 (事务级只读一致性快照)
func (s *Store) BackupTo(targetPath string) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建备份目录失败: %w", err)
	}
	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("创建备份文件失败: %w", err)
	}
	defer f.Close()

	if _, err := s.ExportSnapshot(f); err != nil {
		_ = os.Remove(targetPath)
		return fmt.Errorf("导出热备份快照失败: %w", err)
	}
	return nil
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
	tmpPath := filepath.Join(s.dataDir, fmt.Sprintf("analyzer.db.sync_tmp_%d_%d", time.Now().UnixNano(), os.Getpid()))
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
	s.userCacheEpoch.Add(1)
	s.runtimeCacheEpoch.Add(1)

	return written, nil
}
