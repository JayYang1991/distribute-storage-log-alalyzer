package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
	bucketShares              = []byte("shares")
)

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
		for _, b := range [][]byte{bucketUsers, bucketNodes, bucketArchives, bucketRules, bucketReports, bucketSettings, bucketAlarms, bucketDecommissionedNodes, bucketPreprocessRules, bucketChartScripts, bucketShares} {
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

	// 初始化默认文本预处理扩展规则
	_ = s.initDefaultPreprocessRules()

	// 初始化默认时序图表解析脚本
	_ = s.initDefaultChartScripts()

	return s, nil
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
			Description: "自动将日志中的认证凭据/会话ID动态变量泛化为 <*>，防止相似日志模式分散",
			Enabled:     true,
			Order:       10,
			CreatedAt:   time.Now(),
		},
		{
			ID:          "prep_rule_tenant_prefix",
			Name:        "业务租户前缀 ID 通配示例",
			Type:        model.PreprocessTypeMask,
			Pattern:     `\btenant_[0-9a-zA-Z_\-]+\b`,
			Replacement: "<*>",
			Description: "自动将包含 tenant_xxx 格式的业务多租户隔离标识通配为 <*>",
			Enabled:     true,
			Order:       20,
			CreatedAt:   time.Now(),
		},
	}

	for _, r := range defaultRules {
		_ = s.SavePreprocessRule(r)
	}
	return nil
}

// BackupSnapshot 将 bbolt 数据库以只读事务流式导出到 writer (零阻塞一致性热快照)
func (s *Store) BackupSnapshot(w io.Writer) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	return s.db.View(func(tx *bolt.Tx) error {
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
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.db == nil {
		return 0, errors.New("database is not open")
	}

	var txID int
	err := s.db.View(func(tx *bolt.Tx) error {
		txID = tx.ID()
		return nil
	})
	return txID, err
}

// ExportSnapshot 导出 bbolt 当前数据快照流 (并发安全)
func (s *Store) ExportSnapshot(w io.Writer) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.db == nil {
		return 0, errors.New("database is not open")
	}

	var written int64
	err := s.db.View(func(tx *bolt.Tx) error {
		n, err := tx.WriteTo(w)
		written = n
		return err
	})
	return written, err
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		return b.Put([]byte(u.Username), data)
	})
}

func (s *Store) GetUserByUsername(username string) (*model.User, error) {
	var u *model.User
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	// 清理物理目录
	_ = os.RemoveAll(s.GetUserBaseDir(username))
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUsers)
		return b.Delete([]byte(username))
	})
}

// ================= 节点管理 =================

func (s *Store) SaveNode(n *model.Node) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Put([]byte(n.ID), data)
	})
}

func (s *Store) GetNode(id string) (*model.Node, error) {
	var n *model.Node
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if a.StorageNodeID == nodeID {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Delete([]byte(id))
	})
}

// DeleteNodeByAddr 根据 IP 和 Port 删除节点
func (s *Store) DeleteNodeByAddr(ip string, port int) error {
	return s.db.Update(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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
	_ = s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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

	return s.db.Update(func(tx *bolt.Tx) error {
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
	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		return b.Put([]byte(a.ID), data)
	})
	if err == nil && oldArchive == nil && a.Size > 0 && a.Username != "" {
		_ = s.AdjustUserStorageUsage(a.Username, a.Size)
	}
	return err
}

func (s *Store) GetArchive(id string) (*model.LogArchive, error) {
	var a *model.LogArchive
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("archive not found")
		}
		return json.Unmarshal(data, &a)
	})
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

	err = s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if isAdmin || a.Username == username {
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

	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		return b.Delete([]byte(id))
	})
}

// ================= 分享链接管理 =================

func (s *Store) SaveShareLink(share *model.ShareLink) error {
	data, err := json.Marshal(share)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketShares)
		return b.Put([]byte(share.ID), data)
	})
}

func (s *Store) GetShareLink(id string) (*model.ShareLink, error) {
	var share model.ShareLink
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetRule(id string) (*model.Rule, error) {
	var r *model.Rule
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetPreprocessRule(id string) (*model.PreprocessRule, error) {
	var r *model.PreprocessRule
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		return b.Delete([]byte(id))
	})
}

// ================= 时序图表解析脚本管理 =================

func (s *Store) SaveChartScript(rule *model.ChartScriptRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()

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

	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetChartScript(id string) (*model.ChartScriptRule, error) {
	var r *model.ChartScriptRule
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Delete([]byte(id))
	})
}

func (s *Store) initDefaultChartScripts() error {
	iostatScript := `#!/usr/bin/env python3
import os, sys, re, json, time
from datetime import datetime, timedelta
from collections import defaultdict

log_file = sys.argv[1] if len(sys.argv) > 1 else ""
if not log_file:
    print(json.dumps({"title": "iostat", "x_axis": {"data": []}, "series": [], "groups": []}))
    sys.exit(0)

# 计算下推：从环境变量获取目标下采样点位与时间区间
try:
    max_target_pts = int(os.environ.get("CHART_MAX_POINTS", "1500"))
except Exception:
    max_target_pts = 1500
if max_target_pts <= 0:
    max_target_pts = 1500

filter_start = os.environ.get("CHART_START_TIME", "").strip()
filter_end = os.environ.get("CHART_END_TIME", "").strip()

GROUPS = [
    {"key": "latency", "name": "时延指标 (ms)", "unit": "ms", "description": "读写/丢弃/刷盘响应耗时与服务时延 (r_await, w_await, d_await, f_await, await, svctm)"},
    {"key": "queue_size", "name": "IO 大小与队列", "unit": "KB", "description": "请求平均尺寸与队列深度积压 (rareq-sz, wareq-sz, dareq-sz, avgrq-sz, aqu-sz, avgqu-sz)"},
    {"key": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s", "description": "每秒读写/丢弃/刷盘操作数与带宽 (r/s, w/s, d/s, f/s, rkB/s, wkB/s, dkB/s)"},
    {"key": "saturation", "name": "利用率与饱和度 (%)", "unit": "%", "description": "磁盘设备时间占用比与饱和度 (%util)"}
]

METRIC_MAP = {
    # 时延指标 (兼容新内核 d_await/f_await 与老内核 await/svctm)
    "r_await":  ("时延指标 (ms)", "读时延 (r_await)", "ms"),
    "w_await":  ("时延指标 (ms)", "写时延 (w_await)", "ms"),
    "d_await":  ("时延指标 (ms)", "丢弃时延 (d_await)", "ms"),
    "f_await":  ("时延指标 (ms)", "刷盘时延 (f_await)", "ms"),
    "await":    ("时延指标 (ms)", "平均响应时延 (await)", "ms"),
    "svctm":    ("时延指标 (ms)", "服务耗时 (svctm)", "ms"),
    # IO 大小与队列 (兼容新内核 dareq-sz 与老内核 avgrq-sz/avgqu-sz)
    "rareq-sz": ("IO 大小与队列", "读请求大小 (rareq-sz)", "KB"),
    "wareq-sz": ("IO 大小与队列", "写请求大小 (wareq-sz)", "KB"),
    "dareq-sz": ("IO 大小与队列", "丢弃请求大小 (dareq-sz)", "KB"),
    "avgrq-sz": ("IO 大小与队列", "平均扇区大小 (avgrq-sz)", "sectors"),
    "aqu-sz":   ("IO 大小与队列", "队列深度 (aqu-sz)", "ops"),
    "avgqu-sz": ("IO 大小与队列", "平均队列深度 (avgqu-sz)", "ops"),
    # 吞吐量与 IOPS (兼容新内核 d/s, f/s, dkB/s 及老内核 rsec/s, wsec/s)
    "r/s":      ("吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"),
    "w/s":      ("吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"),
    "d/s":      ("吞吐量与 IOPS", "丢弃 IOPS (d/s)", "IOPS"),
    "f/s":      ("吞吐量与 IOPS", "刷盘 IOPS (f/s)", "IOPS"),
    "rkB/s":    ("吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"),
    "wkB/s":    ("吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"),
    "dkB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dkB/s)", "KB/s"),
    "rMB/s":    ("吞吐量与 IOPS", "读吞吐 (rMB/s)", "MB/s"),
    "wMB/s":    ("吞吐量与 IOPS", "写吞吐 (wMB/s)", "MB/s"),
    "dMB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dMB/s)", "MB/s"),
    "rsec/s":   ("吞吐量与 IOPS", "读扇区率 (rsec/s)", "sec/s"),
    "wsec/s":   ("吞吐量与 IOPS", "写扇区率 (wsec/s)", "sec/s"),
    # 利用率与饱和度
    "%util":    ("利用率与饱和度 (%)", "磁盘利用率 (%util)", "%")
}

def format_num(val):
    try:
        f = float(val)
        r = round(f, 2)
        if r == 0:
            return 0
        if r.is_integer():
            return int(r)
        return r
    except Exception:
        return 0

# 基准日期提取与维护 (详细年月日时分秒完整跟踪)
curr_date_str = ""
try:
    if os.path.exists(log_file):
        mtime = os.path.getmtime(log_file)
        curr_date_str = time.strftime("%Y-%m-%d", time.localtime(mtime))
except Exception:
    pass
if not curr_date_str:
    curr_date_str = time.strftime("%Y-%m-%d")

last_hour = -1
re_linux_date = re.compile(r"Linux\s+.*?(\d{1,2}/\d{1,2}/\d{2,4}|\d{4}-\d{2}-\d{2})")

def format_full_datetime(raw_ts):
    global curr_date_str, last_hour
    if not raw_ts:
        return ""
    s = raw_ts.strip()
    m = re.search(r"(.*?)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)?", s, re.IGNORECASE)
    if not m:
        return s
    
    prefix = m.group(1).strip()
    hh = int(m.group(2))
    mm = m.group(3)
    ss = m.group(4)
    ampm = (m.group(5) or "").upper()
    
    if ampm == "PM" and hh < 12:
        hh += 12
    elif ampm == "AM" and hh == 12:
        hh = 0
        
    # 跨天检测：若前一采样时刻是晚上(>=22点)而当前时刻是清晨(<=3点)，日期自动滚动递增 1 天
    if last_hour >= 22 and hh <= 3:
        try:
            d = datetime.strptime(curr_date_str, "%Y-%m-%d") + timedelta(days=1)
            curr_date_str = d.strftime("%Y-%m-%d")
        except Exception:
            pass
    last_hour = hh
    
    date_part = curr_date_str
    if prefix:
        dm = re.match(r"^(\d{1,2})/(\d{1,2})/(\d{2,4})$", prefix)
        if dm:
            mo = int(dm.group(1))
            da = int(dm.group(2))
            yr = int(dm.group(3))
            if yr < 100: yr += 2000
            date_part = f"{yr:04d}-{mo:02d}-{da:02d}"
            curr_date_str = date_part
        elif re.match(r"^\d{4}-\d{2}-\d{2}$", prefix):
            date_part = prefix
            curr_date_str = date_part

    return f"{date_part} {hh:02d}:{mm}:{ss}"

timestamps = []
anomalies = []
dev_metrics = defaultdict(lambda: defaultdict(list))
seen_timestamps = set()
in_window = True

# 感知文件大小并计算动态跳步步长 (In-flight Stride Downsampling)
file_size = 0
try:
    file_size = os.path.getsize(log_file)
except Exception:
    file_size = 0

est_blocks = max(1, file_size // 2500)
stride = max(1, est_blocks // max_target_pts) if est_blocks > max_target_pts else 1

re_time = re.compile(r"^(?:Time:\s+)?(\d{1,2}/\d{1,2}/\d{2,4}\s+\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{4}-\d{2}-\d{2}[ T]\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?)", re.IGNORECASE)

block_time = ""
block_anom = False
block_metrics = defaultdict(dict)
block_line_idx = 0
time_block_counter = 0

def flush_block():
    global block_time, block_anom, block_metrics, block_line_idx, time_block_counter
    if not block_time or block_time in seen_timestamps:
        block_metrics = defaultdict(dict)
        block_anom = False
        return
    time_block_counter += 1
    # 核心原则：存在异常突变毛刺时 100% 绝对强制记录；其余平稳期按步长均匀抽样
    if block_anom or (time_block_counter % stride == 0):
        timestamps.append(block_time)
        seen_timestamps.add(block_time)
        cur_idx = len(timestamps) - 1
        for dev, m_map in block_metrics.items():
            for m_key, val in m_map.items():
                dev_metrics[dev][m_key].append(val)
                # 记录突变事件对应于降采样后的真实 index
                if m_key == "%util" and val >= 85.0:
                    anomalies.append({
                        "time": block_time,
                        "index": cur_idx,
                        "metric": f"{dev} 磁盘利用率 (%util)",
                        "value": val,
                        "severity": "CRITICAL" if val >= 95.0 else "WARNING",
                        "reason": f"设备 {dev} 磁盘利用率高达 {val}%",
                        "line_number": block_line_idx
                    })
                elif m_key in ("w_await", "r_await", "d_await", "f_await", "await") and val >= 200.0:
                    anomalies.append({
                        "time": block_time,
                        "index": cur_idx,
                        "metric": f"{dev} {m_key}",
                        "value": val,
                        "severity": "CRITICAL" if val >= 500.0 else "WARNING",
                        "reason": f"设备 {dev} I/O {m_key} 响应时延突增至 {val}ms",
                        "line_number": block_line_idx
                    })
    block_metrics = defaultdict(dict)
    block_anom = False

current_headers = []

try:
    with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
        line_idx = 0
        for raw_line in f:
            line_idx += 1
            line = raw_line.strip()
            if not line:
                continue
            
            first_c = line[0]
            # 极速前缀跳过：95% 的数据行以字母开头，跳过耗时的正则引擎匹配
            if first_c.isdigit() or line.startswith("Time:"):
                tm = re_time.match(line)
                if tm:
                    flush_block()
                    raw_t = tm.group(1)
                    current_time = format_full_datetime(raw_t)
                    # 时间窗口短路剪枝 (Time-Window Fast Pruning)
                    if filter_end and current_time > filter_end:
                        break
                    in_window = True
                    if filter_start and current_time < filter_start:
                        in_window = False
                    if in_window:
                        block_time = current_time
                        block_line_idx = line_idx
                    continue
            
            if not in_window:
                continue
            
            if first_c == "L" and line.startswith("Linux "):
                lm = re_linux_date.search(line)
                if lm:
                    ds = lm.group(1)
                    if "/" in ds:
                        parts = ds.split("/")
                        mo, da, yr = int(parts[0]), int(parts[1]), int(parts[2])
                        if yr < 100: yr += 2000
                        curr_date_str = f"{yr:04d}-{mo:02d}-{da:02d}"
                    elif "-" in ds:
                        curr_date_str = ds
                continue
            
            if first_c in ("a", "L"):
                if line.startswith("avg-cpu:") or line.startswith("Linux "):
                    continue
            
            parts = line.split()
            if not parts:
                continue
            
            if parts[0].rstrip(":").lower() == "device":
                current_headers = [p.rstrip(":").lower() for p in parts]
                continue
            
            if len(parts) >= 2 and (not parts[0].isdigit()) and not parts[0].startswith("avg-cpu"):
                dev = parts[0]
                # 过滤无实际物理 IO 的回环设备与内存虚拟盘
                if dev.startswith("loop") or dev.startswith("ram"):
                    continue
                vals = parts[1:]
                
                if current_headers and len(current_headers) >= len(parts):
                    for i, val_str in enumerate(vals):
                        col_idx = i + 1
                        if col_idx < len(current_headers):
                            col_name = current_headers[col_idx]
                            if col_name in METRIC_MAP:
                                num_val = format_num(val_str)
                                block_metrics[dev][col_name] = num_val
                                if col_name == "%util" and num_val >= 85.0:
                                    block_anom = True
                                elif col_name in ("w_await", "r_await", "d_await", "f_await", "await") and num_val >= 200.0:
                                    block_anom = True
                else:
                    u_val = format_num(parts[-1])
                    block_metrics[dev]["%util"] = u_val
                    if u_val >= 85.0:
                        block_anom = True
        flush_block()
except Exception:
    pass

series = []
for dev in sorted(dev_metrics.keys()):
    for metric_key, values in dev_metrics[dev].items():
        if metric_key in METRIC_MAP:
            grp, metric_desc, unit = METRIC_MAP[metric_key]
            series.append({
                "name": f"{dev} {metric_desc}",
                "group": grp,
                "target": dev,
                "metric": metric_desc,
                "unit": unit,
                "chart_type": "line",
                "tags": {"device": dev, "metric": metric_key},
                "data": values
            })

# 补齐 X 轴时间戳与 Series 长度严格对齐
total_pts = len(timestamps)
max_pts = max([len(s["data"]) for s in series], default=0)
if total_pts == 0 and max_pts > 0:
    timestamps = [str(i) for i in range(1, max_pts + 1)]
    total_pts = max_pts
elif total_pts < max_pts:
    timestamps.extend([str(i) for i in range(total_pts + 1, max_pts + 1)])
    total_pts = max_pts

for s in series:
    cur_len = len(s["data"])
    if cur_len < total_pts:
        s["data"].extend([0] * (total_pts - cur_len))
    elif cur_len > total_pts:
        s["data"] = s["data"][:total_pts]

# 原地流式时间分桶抽样 (In-situ Time-Bucket Downsampling)
if total_pts > max_target_pts and max_target_pts > 0:
    anomaly_indices = set([a.get("index", 0) for a in anomalies])
    step = total_pts / float(max_target_pts)
    keep_set = set(anomaly_indices)
    for i in range(max_target_pts):
        keep_set.add(min(int(i * step), total_pts - 1))
    keep_set.add(total_pts - 1)
    keep_indices = sorted(list(keep_set))

    timestamps = [timestamps[idx] for idx in keep_indices]
    for s in series:
        orig_data = s["data"]
        s["data"] = [orig_data[idx] for idx in keep_indices]

    idx_map = {old_idx: new_idx for new_idx, old_idx in enumerate(keep_indices)}
    for a in anomalies:
        if a.get("index") in idx_map:
            a["index"] = idx_map[a["index"]]

result = {
    "title": "iostat 磁盘多维性能时序分析 (IOPS/时延/吞吐/利用率)",
    "description": "全面解析 iostat 输出，支持全部磁盘在时延、队列、吞吐量与饱和度四维分组隔离下监控",
    "x_axis": {
        "label": "采样时间",
        "type": "time",
        "data": timestamps
    },
    "groups": GROUPS,
    "series": series,
    "anomalies": anomalies
}
print(json.dumps(result))
`

	defaultRule := &model.ChartScriptRule{
		ID:            "chart_script_iostat_default",
		Name:          "Linux iostat 全盘多维度性能时序分析",
		FilePattern:   `(?i).*iostat.*\.log$`,
		Interpreter:   "/usr/bin/python3",
		ScriptContent: iostatScript,
		ScriptName:    "parse_iostat.py",
		Description:   "自动解析 iostat -xz 多磁盘全指标数据，兼容新老内核(如 d/s, f/s, d_await)，按时延、吞吐量/IOPS、IO大小与利用率多组隔离展示",
		Enabled:       true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	rules, err := s.ListChartScripts()
	if err == nil && len(rules) > 0 {
		for _, r := range rules {
			if r.ID == defaultRule.ID && (!strings.Contains(r.ScriptContent, "format_full_datetime") || !strings.Contains(r.ScriptContent, "re_linux_date")) {
				r.ScriptContent = iostatScript
				r.Name = defaultRule.Name
				r.Description = defaultRule.Description
				r.UpdatedAt = time.Now()
				_ = s.SaveChartScript(r)
				break
			}
		}
		return nil
	}

	_ = s.SaveChartScript(defaultRule)
	return nil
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

	return s.db.Update(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyHAConfig, data)
	})
}

// GetHAConfig 读取持久化的高可用与网络配置
func (s *Store) GetHAConfig() (*config.HAConfig, error) {
	var cfg *config.HAConfig
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.Update(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Put([]byte(a.ID), data)
	})
}

// GetAlarm 根据 ID 获取告警
func (s *Store) GetAlarm(id string) (*model.Alarm, error) {
	var a *model.Alarm
	err := s.db.View(func(tx *bolt.Tx) error {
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
	err := s.db.View(func(tx *bolt.Tx) error {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, _ := s.FindActiveAlarm(in.NodeID, in.AlarmType)
	if existing != nil {
		// 已存在活跃告警，累加频次并更新最新时间与说明
		existing.Count++
		existing.LastOccurAt = time.Now()
		existing.Message = in.Message
		if in.Severity != "" {
			existing.Severity = in.Severity
		}
		if in.Title != "" {
			existing.Title = in.Title
		}
		if err := s.SaveAlarm(existing); err != nil {
			return nil, err
		}
		return existing, nil
	}

	// 首次发生，生成新 ID
	if in.ID == "" {
		in.ID = fmt.Sprintf("alm_%d_%s", time.Now().UnixNano()/1e6, in.AlarmType)
	}
	if in.Status == "" {
		in.Status = model.AlarmStatusActive
	}
	if in.Count <= 0 {
		in.Count = 1
	}
	now := time.Now()
	if in.FirstOccurAt.IsZero() {
		in.FirstOccurAt = now
	}
	in.LastOccurAt = now

	if err := s.SaveAlarm(in); err != nil {
		return nil, err
	}
	return in, nil
}

// ResolveAlarm 自动消警：将指定节点和类型的未恢复告警标记为 resolved
func (s *Store) ResolveAlarm(nodeID, alarmType string) (*model.Alarm, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.FindActiveAlarm(nodeID, alarmType)
	if err != nil || existing == nil {
		return nil, nil // 无活跃告警，无需消警
	}

	now := time.Now()
	existing.Status = model.AlarmStatusResolved
	existing.ResolvedAt = &now
	if err := s.SaveAlarm(existing); err != nil {
		return nil, err
	}
	return existing, nil
}

// ListAlarms 查询告警列表 (按最后发生时间倒序)，支持 statusFilter (active / resolved / all)
func (s *Store) ListAlarms(statusFilter string) ([]*model.Alarm, error) {
	var list []*model.Alarm
	err := s.db.View(func(tx *bolt.Tx) error {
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
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Delete([]byte(id))
	})
}

// ClearResolvedAlarms 清理全部已恢复的历史告警
func (s *Store) ClearResolvedAlarms() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var toDelete [][]byte
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.Status == model.AlarmStatusResolved {
					toDelete = append(toDelete, k)
				}
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
	}

	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		for _, k := range toDelete {
			_ = b.Delete(k)
		}
		return nil
	})
	return len(toDelete), err
}

// GetAlarmSummary 统计活跃告警数据
func (s *Store) GetAlarmSummary() model.AlarmSummary {
	var sum model.AlarmSummary
	_ = s.db.View(func(tx *bolt.Tx) error {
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
	keyAIWorkflows  = []byte("ai_workflows")
	keyAINoiseRules = []byte("ai_noise_rules")
)

// SaveAIConfig 保存 AI 配置
func (s *Store) SaveAIConfig(cfg *model.AIConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIConfig, data)
	})
}

// GetAIConfig 读取 AI 配置
func (s *Store) GetAIConfig() (*model.AIConfig, error) {
	var cfg *model.AIConfig
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIConfig)
		if data == nil {
			return errors.New("ai_config not found")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

// SaveAIGlossary 保存企业专有术语表
func (s *Store) SaveAIGlossary(terms []model.AIGlossaryTerm) error {
	data, err := json.Marshal(terms)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIGlossary, data)
	})
}

// GetAIGlossary 读取企业专有术语表
func (s *Store) GetAIGlossary() ([]model.AIGlossaryTerm, error) {
	var terms []model.AIGlossaryTerm
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIGlossary)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &terms)
	})
	return terms, err
}

// SaveAIWorkflows 保存业务流程定义
func (s *Store) SaveAIWorkflows(wfs []model.AIWorkflowDefinition) error {
	data, err := json.Marshal(wfs)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIWorkflows, data)
	})
}

// GetAIWorkflows 读取业务流程定义
func (s *Store) GetAIWorkflows() ([]model.AIWorkflowDefinition, error) {
	var wfs []model.AIWorkflowDefinition
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIWorkflows)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &wfs)
	})
	return wfs, err
}

// SaveAINoiseRules 保存误报过滤规则
func (s *Store) SaveAINoiseRules(rules []model.AINoiseRule) error {
	data, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAINoiseRules, data)
	})
}

// GetAINoiseRules 读取误报过滤规则
func (s *Store) GetAINoiseRules() ([]model.AINoiseRule, error) {
	var rules []model.AINoiseRule
	err := s.db.View(func(tx *bolt.Tx) error {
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

// ImportBatchAINoiseRules 批量导入误报过滤规则（返回：新增数, 更新数, 错误）
func (s *Store) ImportBatchAINoiseRules(newRules []model.AINoiseRule) (int, int, error) {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return 0, 0, err
	}

	// 建立 ID 索引与 (Pattern + "###" + FilePathPattern) 索引
	idIndex := make(map[string]int)
	pfIndex := make(map[string]int)
	for i, r := range rules {
		if r.ID != "" {
			idIndex[r.ID] = i
		}
		pfKey := r.Pattern + "###" + r.FilePathPattern
		pfIndex[pfKey] = i
	}

	now := time.Now()
	added := 0
	updated := 0

	for _, nr := range newRules {
		if nr.Pattern == "" {
			continue
		}
		if nr.MatchType == "" {
			nr.MatchType = "exact"
		}
		if nr.StorageType == "" {
			nr.StorageType = "ALL"
		}
		nr.UpdatedAt = now

		// 判断是更新还是新增
		existingIdx := -1
		if nr.ID != "" {
			if idx, ok := idIndex[nr.ID]; ok {
				existingIdx = idx
			}
		}
		if existingIdx == -1 {
			pfKey := nr.Pattern + "###" + nr.FilePathPattern
			if idx, ok := pfIndex[pfKey]; ok {
				existingIdx = idx
			}
		}

		if existingIdx >= 0 {
			// 更新已有规则
			if nr.ID == "" {
				nr.ID = rules[existingIdx].ID
			}
			nr.CreatedAt = rules[existingIdx].CreatedAt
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
			pfKey := nr.Pattern + "###" + nr.FilePathPattern
			pfIndex[pfKey] = newIdx
			added++
		}
	}

	if err := s.SaveAINoiseRules(rules); err != nil {
		return 0, 0, err
	}
	return added, updated, nil
}



