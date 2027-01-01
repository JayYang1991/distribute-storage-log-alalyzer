package worker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diskutil"
	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/sandbox"
)

// Agent Worker 计算节点守护服务
type Agent struct {
	cfg                *config.Config
	server             *http.Server
	nodeID             string
	activeTask         int
	mu                 sync.Mutex
	alarmCooldown      map[string]time.Time
	alarmMu            sync.Mutex
	isDecommissioned   bool
	diskReady          bool
	diskMu             sync.RWMutex
	lastDiskCheck      time.Time
	searchTasksTotal   uint64
	searchLatencySumMs uint64
	processingArchives sync.Map // archiveID/extractDir -> bool 防并发解压覆盖
	teiMgr             *embeddingruntime.Manager
	sandboxMgr         *sandbox.Manager
	sandboxStatusMu    sync.Mutex
	sandboxStatusCache *model.SandboxStatus
}

func NewAgent(cfg *config.Config) *Agent {
	nodeID := fmt.Sprintf("worker_%s_%d", cfg.NodeName, cfg.Port)
	diskReady := true
	if cfg.DiskDev != "" || cfg.MountPoint != "" {
		diskReady = diskutil.IsMountPointMounted(cfg.MountPoint)
	}
	return &Agent{
		cfg:           cfg,
		nodeID:        nodeID,
		alarmCooldown: make(map[string]time.Time),
		diskReady:     diskReady,
		teiMgr:        embeddingruntime.NewManager(nil),
	}
}

func (a *Agent) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/worker/health", a.handleHealth)
	mux.HandleFunc("/healthz", a.handleHealthz)
	mux.HandleFunc("/readyz", a.handleReadyz)
	mux.HandleFunc("/metrics", a.handleMetrics)
	mux.HandleFunc("/api/worker/tasks/analyze", a.handleAnalyzeTask)
	mux.HandleFunc("/api/worker/version/identify", a.handleVersionIdentify)
	mux.HandleFunc("/api/worker/tasks/diagnose", a.handleDiagnoseTask)
	mux.HandleFunc("/api/worker/tasks/search", a.handleSearchTask)
	mux.HandleFunc("/api/worker/tasks/log-analysis", a.handleLogAnalysis)

	// 新增：定向存储与日志查看专用接口
	mux.HandleFunc("/api/worker/storage/upload", a.handleStorageUpload)
	mux.HandleFunc("/api/worker/storage/append", a.handleStorageAppend)
	mux.HandleFunc("/api/worker/storage/chat-media", a.handleStorageChatMedia)
	mux.HandleFunc("/api/worker/storage/file-content", a.handleStorageFileContent)
	mux.HandleFunc("/api/worker/storage/download-file", a.handleStorageDownloadFile)
	mux.HandleFunc("/api/worker/storage/scan-file", a.handleStorageScanFile)
	mux.HandleFunc("/api/worker/storage/download-archive", a.handleStorageDownloadArchive)
	mux.HandleFunc("/api/worker/storage/clean-archive", a.handleStorageCleanArchive)
	mux.HandleFunc("/api/worker/storage/extract-logs", a.handleStorageExtractLogs)
	mux.HandleFunc("/api/worker/storage/files", a.handleStorageFiles)
	mux.HandleFunc("/api/worker/storage/tree-nodes", a.handleStorageTreeNodes)
	mux.HandleFunc("/api/worker/storage/structured-query", a.handleStorageStructuredQuery)
	mux.HandleFunc("/api/worker/chart/execute", a.handleChartExecute)
	mux.HandleFunc("/api/worker/decommission", a.handleDecommission)
	mux.HandleFunc("/api/worker/upgrade", a.handleUpgrade)
	mux.HandleFunc("/api/worker/logs", a.handleLogs)
	mux.HandleFunc("/api/worker/tools/sync", a.handleWorkerToolSync)
	mux.HandleFunc("/api/worker/tools/", a.handleWorkerToolItem)
	mux.HandleFunc("/api/worker/tools", a.handleWorkerTools)
	a.registerEmbeddingRoutes(mux)
	a.registerSandboxRoutes(mux)

	addr := fmt.Sprintf("%s:%d", a.cfg.ListenHost, a.cfg.Port)
	a.server = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	log.Printf("[Worker Agent] 启动监听: %s (NodeID: %s, 磁盘存储目录: %s)", addr, a.nodeID, a.cfg.DataDir)

	// 启动物理磁盘监控与动态就绪挂载协程
	model.SafeGo("worker_disk_watcher", func() {
		a.startDiskWatcher(ctx)
	})

	// 定时回收空闲 Docker 沙箱容器
	model.SafeGo("worker_sandbox_reaper", func() {
		a.startSandboxReaper(ctx)
	})

	// 后台定期向 Manager 注册并发送心跳
	model.SafeGo("worker_heartbeat_loop", func() {
		a.heartbeatLoop(ctx)
	})

	model.SafeGo("worker_server_shutdown", func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = a.server.Shutdown(shutdownCtx)
	})

	if err := a.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (a *Agent) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":   "ok",
		"node_id":  a.nodeID,
		"role":     "worker",
		"data_dir": a.cfg.DataDir,
		"time":     time.Now(),
	})
}

// RecordSearchMetrics 记录检索指标
func (a *Agent) RecordSearchMetrics(duration time.Duration) {
	atomic.AddUint64(&a.searchTasksTotal, 1)
	atomic.AddUint64(&a.searchLatencySumMs, uint64(duration.Milliseconds()))
}

// handleHealthz 存活探针 (Liveness Probe)
func (a *Agent) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"role":    "worker",
		"node_id": a.nodeID,
		"time":    time.Now().Format(time.RFC3339),
	})
}

// handleReadyz 就绪探针 (Readiness Probe)
func (a *Agent) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")

	// 1. 检查物理磁盘是否处于就绪状态
	if !a.isDiskReady() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "waiting_disk",
			"error":  fmt.Sprintf("storage disk (%s) is not ready or mounting", a.cfg.DiskDev),
		})
		return
	}

	// 2. 检查存储目录是否存在且可写
	testFile := filepath.Join(a.cfg.DataDir, ".probe_readyz")
	if err := os.WriteFile(testFile, []byte("ok"), 0644); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "not_ready",
			"error":  fmt.Sprintf("data_dir write check failed: %v", err),
		})
		return
	}
	_ = os.Remove(testFile)

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ready",
		"role":    "worker",
		"node_id": a.nodeID,
		"storage": "ok",
	})
}

func (a *Agent) getDiskCapacity() (totalBytes, usedBytes, freeBytes int64) {
	// 防穿透防护：若 Worker 绑定了专用存储盘/挂载点，但磁盘尚未就绪（未实际挂载），严禁读取系统根分区容量伪装为正常空间
	if (a.cfg.DiskDev != "" || a.cfg.MountPoint != "") && !a.isDiskReady() {
		return 0, 0, 0
	}

	totalBytes, usedBytes, freeBytes, _ = getDiskCapacity(a.cfg.DataDir)
	return
}

// handleMetrics 导出 Worker 的标准 Prometheus Text 0.0.4 格式指标
func (a *Agent) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

	capTotal, capUsed, capFree := a.getDiskCapacity()
	var usageRatio float64
	if capTotal > 0 {
		usageRatio = float64(capUsed) / float64(capTotal)
	}

	// 统计本机归档数量
	entries, _ := os.ReadDir(a.cfg.DataDir)
	var archiveCount int
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			archiveCount++
		}
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	reqTotal := atomic.LoadUint64(&a.searchTasksTotal)
	latencyMs := atomic.LoadUint64(&a.searchLatencySumMs)
	latencySec := float64(latencyMs) / 1000.0

	fmt.Fprintf(w, "# HELP dist_log_info Build and version info\n")
	fmt.Fprintf(w, "# TYPE dist_log_info gauge\n")
	fmt.Fprintf(w, "dist_log_info{role=\"worker\",node_id=\"%s\"} 1\n", a.nodeID)

	fmt.Fprintf(w, "# HELP dist_log_worker_disk_total_bytes Worker node storage total capacity in bytes\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_disk_total_bytes gauge\n")
	fmt.Fprintf(w, "dist_log_worker_disk_total_bytes %d\n", capTotal)

	fmt.Fprintf(w, "# HELP dist_log_worker_disk_used_bytes Worker node storage used capacity in bytes\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_disk_used_bytes gauge\n")
	fmt.Fprintf(w, "dist_log_worker_disk_used_bytes %d\n", capUsed)

	fmt.Fprintf(w, "# HELP dist_log_worker_disk_free_bytes Worker node storage available capacity in bytes\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_disk_free_bytes gauge\n")
	fmt.Fprintf(w, "dist_log_worker_disk_free_bytes %d\n", capFree)

	fmt.Fprintf(w, "# HELP dist_log_worker_disk_usage_ratio Worker node storage usage ratio\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_disk_usage_ratio gauge\n")
	fmt.Fprintf(w, "dist_log_worker_disk_usage_ratio %.4f\n", usageRatio)

	fmt.Fprintf(w, "# HELP dist_log_worker_archives_count Worker node local log archives count\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_archives_count gauge\n")
	fmt.Fprintf(w, "dist_log_worker_archives_count %d\n", archiveCount)

	fmt.Fprintf(w, "# HELP dist_log_worker_search_tasks_total Total log search tasks processed by worker\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_search_tasks_total counter\n")
	fmt.Fprintf(w, "dist_log_worker_search_tasks_total %d\n", reqTotal)

	fmt.Fprintf(w, "# HELP dist_log_worker_search_duration_seconds_total Total log search tasks duration in seconds\n")
	fmt.Fprintf(w, "# TYPE dist_log_worker_search_duration_seconds_total counter\n")
	fmt.Fprintf(w, "dist_log_worker_search_duration_seconds_total %.4f\n", latencySec)

	// Runtime 指标
	fmt.Fprintf(w, "# HELP go_goroutines Number of goroutines that currently exist\n")
	fmt.Fprintf(w, "# TYPE go_goroutines gauge\n")
	fmt.Fprintf(w, "go_goroutines %d\n", runtime.NumGoroutine())

	fmt.Fprintf(w, "# HELP go_memstats_alloc_bytes Number of bytes allocated and still in use\n")
	fmt.Fprintf(w, "# TYPE go_memstats_alloc_bytes gauge\n")
	fmt.Fprintf(w, "go_memstats_alloc_bytes %d\n", m.Alloc)

	fmt.Fprintf(w, "# HELP go_memstats_sys_bytes Number of bytes obtained from system\n")
	fmt.Fprintf(w, "# TYPE go_memstats_sys_bytes gauge\n")
	fmt.Fprintf(w, "go_memstats_sys_bytes %d\n", m.Sys)
}

// VerifyClusterToken 常数时间比对集群通信凭据，防时序侧信道攻击
func (a *Agent) VerifyClusterToken(token string) bool {
	if a.cfg == nil || a.cfg.ClusterToken == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.cfg.ClusterToken)) == 1
}

// checkClusterAuth 校验内部集群通信 Token
func (a *Agent) checkClusterAuth(w http.ResponseWriter, r *http.Request) bool {
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "集群通信凭证无效或未授权", http.StatusUnauthorized)
		return false
	}
	return true
}

// isSafeStoragePath 校验解压路径与目标文件路径是否严格受限在 Worker 配置的数据存储目录下
func (a *Agent) isSafeStoragePath(extractPath, relPath string) (string, error) {
	if extractPath == "" {
		return "", errors.New("extract_path is required")
	}
	dataDir := a.cfg.DataDir
	if dataDir == "" {
		dataDir = "./data"
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		absData = filepath.Clean(dataDir)
	}
	if realData, err := filepath.EvalSymlinks(absData); err == nil {
		absData = realData
	}

	absExtract, err := filepath.Abs(extractPath)
	if err != nil {
		absExtract = filepath.Clean(extractPath)
	}
	if realExtract, err := filepath.EvalSymlinks(absExtract); err == nil {
		absExtract = realExtract
	}

	if !model.IsSafeSubpath(absData, absExtract) {
		return "", fmt.Errorf("extract_path (%s) must reside within worker data dir (%s)", extractPath, dataDir)
	}

	fullPath := filepath.Join(absExtract, relPath)
	absFull, err := filepath.Abs(fullPath)
	if err != nil {
		absFull = filepath.Clean(fullPath)
	}
	if realFull, err := filepath.EvalSymlinks(absFull); err == nil {
		absFull = realFull
	}

	if !model.IsSafeSubpath(absExtract, absFull) {
		return "", fmt.Errorf("illegal subpath traversal (%s)", relPath)
	}
	return absFull, nil
}
