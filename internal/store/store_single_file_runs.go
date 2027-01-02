package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
)

const (
	maxSingleFileRunRecordLimitBytes = 10 * 1024 * 1024 // 单条 Run 序列化上限 10MB
	maxSingleFileRunTotalBytes       = 64 * 1024 * 1024 // Run Bucket 总字节软上限 64MB
	defaultSingleFileRunTTL          = 24 * time.Hour   // 默认 24h 留存周期
	defaultMaxRetainedRuns           = 1000             // 默认最多保留 1000 条历史作业
)

var (
	ErrRunRecordTooLarge     = errors.New("任务记录体积超过存储限制")
	ErrRunNotFound           = errors.New("未找到指定的分析任务")
	ErrStoreCapacityExceeded = errors.New("存储空间已满: 无法淘汰运行中的活跃任务以容纳新记录")
)

// SingleFileRunStoreLimits 存储层配置项
type SingleFileRunStoreLimits struct {
	MaxRetainedRuns int
	MaxTotalBytes   int64
	TTL             time.Duration
}

// SetSingleFileRunLimits 配置存储层历史任务保留配额与周期
func (s *Store) SetSingleFileRunLimits(limits SingleFileRunStoreLimits) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.singleFileRunLimits = limits
}

func (s *Store) getSingleFileRunLimits() (maxRuns int, maxBytes int64, ttl time.Duration) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	maxRuns = s.singleFileRunLimits.MaxRetainedRuns
	if maxRuns <= 0 {
		maxRuns = defaultMaxRetainedRuns
	}
	maxBytes = s.singleFileRunLimits.MaxTotalBytes
	if maxBytes <= 0 {
		maxBytes = maxSingleFileRunTotalBytes
	}
	ttl = s.singleFileRunLimits.TTL
	if ttl <= 0 {
		ttl = defaultSingleFileRunTTL
	}
	return
}

// SaveSingleFileRun 持久化单文件分析任务记录 (支持容量与 TTL 自动剪枝)
func (s *Store) SaveSingleFileRun(run *model.SingleFileAIRun) error {
	if run == nil || run.RunID == "" {
		return errors.New("run or run_id cannot be empty")
	}

	snap := run.Snapshot()
	if snap.UpdatedAt.IsZero() {
		snap.UpdatedAt = time.Now()
	}

	data, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("marshal single file run failed: %w", err)
	}

	incomingSize := int64(len(data))
	if incomingSize > maxSingleFileRunRecordLimitBytes {
		return ErrRunRecordTooLarge
	}

	maxRuns, maxBytes, ttl := s.getSingleFileRunLimits()

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			var bErr error
			b, bErr = tx.CreateBucketIfNotExists(bucketSingleAIRuns)
			if bErr != nil {
				return bErr
			}
		}

		type runEntryInfo struct {
			key       []byte
			size      int64
			createdAt time.Time
			isTerm    bool
		}

		var entries []runEntryInfo
		var expiredKeys [][]byte
		now := time.Now()

		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			vSize := int64(len(v))
			var item model.SingleFileAIRun
			t := time.Time{}
			isTerminal := false
			if jErr := json.Unmarshal(v, &item); jErr == nil {
				t = item.CreatedAt
				isTerminal = item.Status.IsTerminal()
				compTime := item.CompletedAt
				if compTime.IsZero() {
					compTime = item.CreatedAt
				}
				// 如果是终态记录且超过 TTL 则纳入过期清理 (绝不清理非终态任务)
				if isTerminal && now.Sub(compTime) > ttl {
					expiredKeys = append(expiredKeys, append([]byte(nil), k...))
				}
			}
			entries = append(entries, runEntryInfo{
				key:       append([]byte(nil), k...),
				size:      vSize,
				createdAt: t,
				isTerm:    isTerminal,
			})
		}

		// 1. 清理已超期记录 (仅针对已确认终态的记录)
		for _, k := range expiredKeys {
			_ = b.Delete(k)
		}

		// 2. 统计当前有效项 (排除将要被覆写的同 key 条目)
		var activeEntries []runEntryInfo
		var totalBytes int64 = 0
		for _, e := range entries {
			if bytes.Equal(e.key, []byte(snap.RunID)) {
				continue
			}
			if b.Get(e.key) != nil {
				activeEntries = append(activeEntries, e)
				totalBytes += e.size
			}
		}

		// 按 CreatedAt 从老到新排序 (终态记录排在前面，优先被淘汰)
		sort.Slice(activeEntries, func(i, j int) bool {
			if activeEntries[i].isTerm != activeEntries[j].isTerm {
				return activeEntries[i].isTerm
			}
			return activeEntries[i].createdAt.Before(activeEntries[j].createdAt)
		})

		count := len(activeEntries)
		for i := 0; i < len(activeEntries) && (count >= maxRuns || totalBytes+incomingSize > maxBytes); i++ {
			// 严格容量保护: 绝不删除运行中/非终态记录！
			if !activeEntries[i].isTerm {
				break
			}
			_ = b.Delete(activeEntries[i].key)
			count--
			totalBytes -= activeEntries[i].size
		}

		// 若清理所有历史终态记录后，存储容量依然超出软上限或数量超标，则报错拒绝写入，绝不误杀活跃任务
		if count >= maxRuns || totalBytes+incomingSize > maxBytes {
			return ErrStoreCapacityExceeded
		}

		return b.Put([]byte(snap.RunID), data)
	})
}

// GetSingleFileRun 获取指定 ID 的任务实体 (同时对超期记录执行读时过滤)
func (s *Store) GetSingleFileRun(runID string) (*model.SingleFileAIRun, error) {
	if runID == "" {
		return nil, ErrRunNotFound
	}

	var run model.SingleFileAIRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			return ErrRunNotFound
		}

		v := b.Get([]byte(runID))
		if v == nil {
			return ErrRunNotFound
		}

		return json.Unmarshal(v, &run)
	})

	if err != nil {
		return nil, err
	}

	_, _, ttl := s.getSingleFileRunLimits()
	compTime := run.CompletedAt
	if compTime.IsZero() {
		compTime = run.CreatedAt
	}
	if run.Status.IsTerminal() && time.Since(compTime) > ttl {
		return nil, ErrRunNotFound
	}

	return &run, nil
}

// ListSingleFileRuns 查询任务列表 (若指定 username 则仅返回该用户的任务，否则管理员返回全量，过滤超期记录)
func (s *Store) ListSingleFileRuns(username string, limit int) ([]*model.SingleFileAIRun, error) {
	if limit <= 0 {
		limit = 100
	}

	_, _, ttl := s.getSingleFileRunLimits()
	now := time.Now()

	var results []*model.SingleFileAIRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var r model.SingleFileAIRun
			if err := json.Unmarshal(v, &r); err == nil {
				compTime := r.CompletedAt
				if compTime.IsZero() {
					compTime = r.CreatedAt
				}
				if r.Status.IsTerminal() && now.Sub(compTime) > ttl {
					continue
				}
				if username == "" || r.Username == username {
					results = append(results, &r)
				}
			}
		}
		return nil
	})

	if err != nil {
		return nil, err
	}

	// 按创建时间倒序排序 (最新创建在最前)
	sort.Slice(results, func(i, j int) bool {
		return results[i].CreatedAt.After(results[j].CreatedAt)
	})

	if len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

// DeleteSingleFileRun 删除指定任务记录
func (s *Store) DeleteSingleFileRun(runID string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(runID))
	})
}

// RecoverInterruptedSingleFileRuns 服务重启时扫描所有未完成任务，将其客观标记为 interrupted
func (s *Store) RecoverInterruptedSingleFileRuns() (int, error) {
	recovered := 0
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			return nil
		}

		now := time.Now()
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var item model.SingleFileAIRun
			if err := json.Unmarshal(v, &item); err == nil {
				if item.Status == model.SingleFileRunStatusQueued || item.Status == model.SingleFileRunStatusRunning {
					item.Status = model.SingleFileRunStatusInterrupted
					item.Stage = model.SingleFileStageDone
					item.StatusMessage = "服务重启，未完成的任务已标记中断"
					item.Error = "服务重启，任务已中断"
					item.CompletedAt = now
					item.UpdatedAt = now

					newData, mErr := json.Marshal(&item)
					if mErr == nil {
						if err := b.Put(k, newData); err != nil {
							return err
						}
						recovered++
					}
				}
			}
		}
		return nil
	})
	return recovered, err
}

// PruneExpiredSingleFileRuns 手动触发过期与超出上限历史任务清理
func (s *Store) PruneExpiredSingleFileRuns(ttl time.Duration, maxCount int) (int, error) {
	dRuns, _, dTTL := s.getSingleFileRunLimits()
	if ttl <= 0 {
		ttl = dTTL
	}
	if maxCount <= 0 {
		maxCount = dRuns
	}

	pruned := 0
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAIRuns)
		if b == nil {
			return nil
		}

		type runInfo struct {
			key       []byte
			createdAt time.Time
			isTerm    bool
		}

		var entries []runInfo
		now := time.Now()

		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var item model.SingleFileAIRun
			if jErr := json.Unmarshal(v, &item); jErr == nil {
				isTerminal := item.Status.IsTerminal()
				compTime := item.CompletedAt
				if compTime.IsZero() {
					compTime = item.CreatedAt
				}
				if isTerminal && now.Sub(compTime) > ttl {
					_ = b.Delete(k)
					pruned++
					continue
				}
				entries = append(entries, runInfo{
					key:       append([]byte(nil), k...),
					createdAt: item.CreatedAt,
					isTerm:    isTerminal,
				})
			}
		}

		if len(entries) > maxCount {
			sort.Slice(entries, func(i, j int) bool {
				if entries[i].isTerm != entries[j].isTerm {
					return entries[i].isTerm
				}
				return entries[i].createdAt.Before(entries[j].createdAt)
			})

			excess := len(entries) - maxCount
			for i := 0; i < excess && i < len(entries); i++ {
				_ = b.Delete(entries[i].key)
				pruned++
			}
		}
		return nil
	})
	return pruned, err
}
