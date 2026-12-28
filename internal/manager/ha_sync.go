package manager

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// HASyncEngine 负责主备节点间数据库快照与元数据的在线同步
type HASyncEngine struct {
	ha         *HAManager
	store      *store.Store
	httpClient *http.Client

	syncMu sync.Mutex // 保证同一时刻仅有一个同步任务在执行

	stateMu       sync.RWMutex
	lastTxID      int
	lastSyncTime  time.Time
	lastSyncBytes int64
	syncStatus    string // synced | syncing | error | none
	syncErr       error
}

func NewHASyncEngine(ha *HAManager, st *store.Store) *HASyncEngine {
	return &HASyncEngine{
		ha:    ha,
		store: st,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		syncStatus: "none",
	}
}

// GetStatus 并发安全获取当前同步状态指标
func (e *HASyncEngine) GetStatus() (status string, lastTime time.Time, lastBytes int64) {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.syncStatus, e.lastSyncTime, e.lastSyncBytes
}

// Start 启动后台定时同步任务（仅在备节点 Standby 下周期性从对端 Active 拉取）
func (e *HASyncEngine) Start(ctx context.Context) {
	interval := time.Duration(e.ha.cfg.SyncIntervalSec) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// 启动后先尝试首次同步
	if !e.ha.IsActive() && e.ha.peerURL != "" {
		e.TriggerSyncNow()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.ha.IsActive() && e.ha.peerURL != "" {
				e.syncOnce()
			}
		}
	}
}

// TriggerSyncNow 异步触发一次立即同步
func (e *HASyncEngine) TriggerSyncNow() {
	model.SafeGo("ha_sync_trigger", func() {
		e.syncOnce()
	})
}

// setStatus 更新同步状态与错误 (并发安全)
func (e *HASyncEngine) setStatus(status string, err error) {
	e.stateMu.Lock()
	e.syncStatus = status
	e.syncErr = err
	e.stateMu.Unlock()
}

// syncOnce 执行单次快照拉取与原子热重载
func (e *HASyncEngine) syncOnce() {
	if e.ha.IsActive() || e.ha.peerURL == "" {
		return
	}

	// 互斥控制：若已有同步任务正在进行，直接跳过本次触发，防止并发重载破坏
	if !e.syncMu.TryLock() {
		return
	}
	defer e.syncMu.Unlock()

	e.setStatus("syncing", nil)

	snapshotURL := fmt.Sprintf("%s/api/ha/snapshot", e.ha.peerURL)
	req, err := http.NewRequest("GET", snapshotURL, nil)
	if err != nil {
		e.setStatus("error", err)
		return
	}
	req.Header.Set("X-Cluster-Token", e.ha.cfg.ClusterToken)

	e.stateMu.RLock()
	curTxID := e.lastTxID
	e.stateMu.RUnlock()

	if curTxID > 0 {
		req.Header.Set("If-None-Match", fmt.Sprintf(`W/"tx-%d"`, curTxID))
		req.Header.Set("X-Last-TxID", strconv.Itoa(curTxID))
	}

	client := e.httpClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
		e.httpClient = client
	}
	resp, err := client.Do(req)
	if err != nil {
		e.setStatus("error", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		// 主节点数据事务版本无更新，跳过全量文件下载与数据库热重载
		e.stateMu.Lock()
		e.syncStatus = "synced"
		e.syncErr = nil
		e.lastSyncTime = time.Now()
		e.stateMu.Unlock()
		return
	}

	if resp.StatusCode != http.StatusOK {
		e.setStatus("error", fmt.Errorf("主节点响应异常状态码: %d", resp.StatusCode))
		return
	}

	// 原子重载快照
	bytesWritten, err := e.store.ReloadFromSnapshot(resp.Body)
	if err != nil {
		e.setStatus("error", fmt.Errorf("快照重载失败: %w", err))
		log.Printf("[HA Sync Error] 备节点同步失败: %v", err)
		return
	}

	// 更新同步后的最新 TxID
	newTxID := curTxID
	if headerTxID := resp.Header.Get("X-DB-TxID"); headerTxID != "" {
		if id, pErr := strconv.Atoi(headerTxID); pErr == nil {
			newTxID = id
		}
	} else if currentTxID, cErr := e.store.CurrentTxID(); cErr == nil {
		newTxID = currentTxID
	}

	e.stateMu.Lock()
	e.lastTxID = newTxID
	e.syncStatus = "synced"
	e.syncErr = nil
	e.lastSyncTime = time.Now()
	e.lastSyncBytes = bytesWritten
	e.stateMu.Unlock()

	log.Printf("[HA Sync] 备机成功从主节点同步最新数据快照 (重载大小: %d 字节, TxID: %d)", bytesWritten, newTxID)
}
