package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// l1CacheEntry 内存 L1 缓存条目
type l1CacheEntry struct {
	record    *model.SingleFileAICachedRecord
	expiresAt time.Time
}

// SingleFileAICacheManager 单文件 AI 推演二级缓存管理器 (L1 Memory + L2 BoltDB)
type SingleFileAICacheManager struct {
	mu       sync.RWMutex
	l1       map[string]*l1CacheEntry
	store    *store.Store
	l1TTL    time.Duration
	maxItems int
}

// NewSingleFileAICacheManager 构建二级缓存管理器
func NewSingleFileAICacheManager(st *store.Store) *SingleFileAICacheManager {
	return &SingleFileAICacheManager{
		l1:       make(map[string]*l1CacheEntry),
		store:    st,
		l1TTL:    30 * time.Minute,
		maxItems: 100,
	}
}

// GenerateCacheKey 生成基于归档、文件指纹、时序选项与模型配置的唯一确定性缓存 Key
func GenerateCacheKey(
	archiveID string,
	relPath string,
	fileSize int64,
	modTimeNano int64,
	levels []string,
	opts model.SingleFileAIScanOptions,
	modelName string,
) string {
	sortedLevels := make([]string, len(levels))
	copy(sortedLevels, levels)
	sort.Strings(sortedLevels)

	h := sha256.New()
	h.Write([]byte(archiveID))
	h.Write([]byte("|"))
	h.Write([]byte(relPath))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.FormatInt(fileSize, 10)))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.FormatInt(modTimeNano, 10)))
	h.Write([]byte("|"))
	h.Write([]byte(strings.Join(sortedLevels, ",")))
	h.Write([]byte("|"))
	h.Write([]byte(opts.StartTime))
	h.Write([]byte("|"))
	h.Write([]byte(opts.EndTime))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.Itoa(opts.TailLines)))
	h.Write([]byte("|"))
	h.Write([]byte(modelName))

	return hex.EncodeToString(h.Sum(nil))
}

// CalculateRuleVersion 计算当前生效规则库的指纹哈希 (用于版本过期弱提示)
func CalculateRuleVersion(noiseRules []model.AINoiseRule, faultRules []*model.Rule) string {
	h := sha256.New()

	// 1. 纳入启用的白名单消噪规则
	var noiseList []string
	for _, nr := range noiseRules {
		if nr.Enabled {
			noiseList = append(noiseList, fmt.Sprintf("%s:%s:%s:%s", nr.ID, nr.Pattern, nr.MatchType, nr.FilePathPattern))
		}
	}
	sort.Strings(noiseList)
	for _, s := range noiseList {
		h.Write([]byte(s))
		h.Write([]byte(";"))
	}

	h.Write([]byte("||"))

	// 2. 纳入启用的系统故障诊断规则
	var faultList []string
	for _, fr := range faultRules {
		if fr != nil && fr.Enabled {
			faultList = append(faultList, fmt.Sprintf("%s:%s:%t:%s:%s", fr.ID, fr.Pattern, fr.IsRegex, fr.FilePathPattern, fr.Name))
		}
	}
	sort.Strings(faultList)
	for _, s := range faultList {
		h.Write([]byte(s))
		h.Write([]byte(";"))
	}

	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Get 读取缓存 (先查 L1 内存，未命中查 L2 BoltDB，若 L2 命中则回填 L1)
func (cm *SingleFileAICacheManager) Get(cacheKey string) (*model.SingleFileAICachedRecord, bool) {
	if cacheKey == "" {
		return nil, false
	}

	// 1. 检索 L1 内存
	cm.mu.RLock()
	entry, ok := cm.l1[cacheKey]
	if ok && time.Now().Before(entry.expiresAt) {
		record := entry.record
		cm.mu.RUnlock()
		return record, true
	}
	cm.mu.RUnlock()

	// 2. 检索 L2 BoltDB
	if cm.store != nil {
		record, err := cm.store.GetSingleFileAICache(cacheKey)
		if err == nil && record != nil {
			// 回填 L1
			cm.mu.Lock()
			cm.l1[cacheKey] = &l1CacheEntry{
				record:    record,
				expiresAt: time.Now().Add(cm.l1TTL),
			}
			cm.mu.Unlock()
			return record, true
		}
	}

	return nil, false
}

// Put 写入缓存 (同时写入 L1 内存与 L2 BoltDB)
func (cm *SingleFileAICacheManager) Put(record *model.SingleFileAICachedRecord) error {
	if record == nil || record.CacheKey == "" {
		return nil
	}

	// 1. 写入 L1
	cm.mu.Lock()
	if len(cm.l1) >= cm.maxItems {
		// 简单淘汰过期或任意条目
		now := time.Now()
		for k, v := range cm.l1 {
			if now.After(v.expiresAt) {
				delete(cm.l1, k)
			}
		}
		if len(cm.l1) >= cm.maxItems {
			// 仍超出则清空一半
			count := 0
			for k := range cm.l1 {
				delete(cm.l1, k)
				count++
				if count >= cm.maxItems/2 {
					break
				}
			}
		}
	}
	cm.l1[record.CacheKey] = &l1CacheEntry{
		record:    record,
		expiresAt: time.Now().Add(cm.l1TTL),
	}
	cm.mu.Unlock()

	// 2. 写入 L2 BoltDB
	if cm.store != nil {
		return cm.store.SaveSingleFileAICache(record)
	}

	return nil
}

// Invalidate 失效指定缓存
func (cm *SingleFileAICacheManager) Invalidate(cacheKey string) {
	if cacheKey == "" {
		return
	}
	cm.mu.Lock()
	delete(cm.l1, cacheKey)
	cm.mu.Unlock()

	if cm.store != nil {
		_ = cm.store.DeleteSingleFileAICache(cacheKey)
	}
}

// ClearArchive 清理指定归档包下的所有缓存
func (cm *SingleFileAICacheManager) ClearArchive(archiveID string) {
	cm.mu.Lock()
	for k, v := range cm.l1 {
		if v.record != nil && (archiveID == "" || v.record.ArchiveID == archiveID) {
			delete(cm.l1, k)
		}
	}
	cm.mu.Unlock()

	if cm.store != nil {
		_ = cm.store.ClearSingleFileAICache(archiveID)
	}
}
