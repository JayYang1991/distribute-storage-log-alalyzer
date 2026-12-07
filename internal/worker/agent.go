package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/diskutil"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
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

// handleStorageUpload 接收定向上传的日志压缩包并在本机硬盘上落地、解包并完成故障匹配
func (a *Agent) handleStorageUpload(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if !a.isDiskReady() {
		http.Error(w, fmt.Sprintf("存储磁盘 (%s) 尚未就绪或正在等待挂载，暂不接受写入", a.cfg.DiskDev), http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 限制单次上传 2GB
	if err := r.ParseMultipartForm(2048 << 20); err != nil {
		http.Error(w, fmt.Sprintf("解析上传文件失败: %v", err), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "未找到上传文件", http.StatusBadRequest)
		return
	}
	defer file.Close()

	archiveID := r.FormValue("archive_id")
	username := r.FormValue("username")
	userID := r.FormValue("user_id")
	rulesJSON := r.FormValue("rules")
	noiseJSON := r.FormValue("noise_rules")
	categoriesJSON := r.FormValue("categories")

	if archiveID == "" || username == "" {
		http.Error(w, "缺少必要的 archive_id 或 username 参数", http.StatusBadRequest)
		return
	}

	var ruleList []*model.Rule
	if rulesJSON != "" {
		_ = json.Unmarshal([]byte(rulesJSON), &ruleList)
	}

	var noiseList []model.AINoiseRule
	if noiseJSON != "" {
		_ = json.Unmarshal([]byte(noiseJSON), &noiseList)
	}

	var categoryList []*model.ComponentCategory
	if categoriesJSON != "" {
		_ = json.Unmarshal([]byte(categoriesJSON), &categoryList)
	}

	extractRulesJSON := r.FormValue("extract_rules")
	var extractRules []*model.ExtractScriptRule
	if extractRulesJSON != "" {
		_ = json.Unmarshal([]byte(extractRulesJSON), &extractRules)
	}

	skipVersionDetect := strings.EqualFold(strings.TrimSpace(r.FormValue("skip_version_detect")), "true")
	versionRulesJSON := r.FormValue("version_rules")
	var versionRules []*model.SoftwareVersionRule
	if !skipVersionDetect && versionRulesJSON != "" {
		_ = json.Unmarshal([]byte(versionRulesJSON), &versionRules)
	}

	a.mu.Lock()
	a.activeTask++
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	// 1. 保存到本机已格式化/挂载的数据目录
	archiveDir := filepath.Join(a.cfg.DataDir, "users", username, "archives")
	extractDir := filepath.Join(a.cfg.DataDir, "users", username, "extracted", archiveID)
	_ = os.MkdirAll(archiveDir, 0755)

	destPath := filepath.Join(archiveDir, header.Filename)
	destFile, err := os.Create(destPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("创建本地目标存储文件失败: %v", err), http.StatusInternalServerError)
		return
	}

	bw := bufio.NewWriterSize(destFile, 2*1024*1024)
	bufPtr := extractBufPool.Get().(*[]byte)
	_, copyErr := io.CopyBuffer(bw, file, *bufPtr)
	extractBufPool.Put(bufPtr)
	_ = bw.Flush()
	destFile.Close()

	if copyErr != nil {
		a.ReportAlarm(model.AlarmTypeDiskReadOnly, model.SeverityCritical, "日志写入磁盘发生 I/O 异常", fmt.Sprintf("节点 %s 写入文件 %s 失败: %v", a.cfg.NodeName, destPath, copyErr))
		http.Error(w, fmt.Sprintf("写入文件失败: %v", copyErr), http.StatusInternalServerError)
		return
	}

	log.Printf("[Worker Storage] 日志包已持久化存放在本节点硬盘: %s，立即响应管理节点并后台启动异步解包与诊断", destPath)

	customPrefixesStr := r.FormValue("custom_prefixes")

	// 2. 后台异步执行大文件解包、行数统计与规则诊断
	model.SafeGo("worker_async_archive", func() {
		a.asyncProcessArchive(archiveID, userID, username, header.Filename, destPath, extractDir, ruleList, noiseList, categoryList, extractRules, versionRules, customPrefixesStr)
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":       "extracting",
		"archive_id":   archiveID,
		"extract_path": extractDir,
	})
}

// handleStorageAppend 接收 Manager 转发的追加压缩包，增量解压合并至现有归档目录并异步重打包原压缩包
func (a *Agent) handleStorageAppend(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, fmt.Sprintf("解析追加包请求失败: %v", err), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	archiveID := r.FormValue("archive_id")
	userID := r.FormValue("user_id")
	username := r.FormValue("username")
	existingFilename := model.NormalizeFilename(r.FormValue("existing_filename"))
	operator := r.FormValue("operator")
	if operator == "" {
		operator = username
	}
	if archiveID == "" || username == "" || existingFilename == "" {
		http.Error(w, "缺少必要参数 archive_id / username / existing_filename", http.StatusBadRequest)
		return
	}

	var headers []*multipart.FileHeader
	if r.MultipartForm != nil {
		if hs, ok := r.MultipartForm.File["files"]; ok && len(hs) > 0 {
			headers = hs
		} else if hs, ok := r.MultipartForm.File["file"]; ok && len(hs) > 0 {
			headers = hs
		}
	}
	if len(headers) == 0 {
		http.Error(w, "未提供待追加的压缩包文件", http.StatusBadRequest)
		return
	}

	archiveDir := filepath.Join(a.cfg.DataDir, "users", username, "archives")
	extractDir := filepath.Join(a.cfg.DataDir, "users", username, "extracted", archiveID)
	existingArchivePath := filepath.Join(archiveDir, existingFilename)
	if !model.IsSafeSubpath(a.cfg.DataDir, existingArchivePath) || !model.IsSafeSubpath(a.cfg.DataDir, extractDir) {
		http.Error(w, "非法存储路径", http.StatusForbidden)
		return
	}

	lockKey := extractDir
	if _, loaded := a.processingArchives.Load(lockKey); loaded {
		http.Error(w, "当前归档正在解压或合并中，请稍后再试", http.StatusConflict)
		return
	}

	tmpDir, err := os.MkdirTemp("", "worker-append-"+archiveID+"-*")
	if err != nil {
		http.Error(w, fmt.Sprintf("创建追加临时目录失败: %v", err), http.StatusInternalServerError)
		return
	}

	var appendPaths []string
	var appendNames []string
	var addedSize int64
	for idx, fh := range headers {
		normName := model.NormalizeFilename(fh.Filename)
		partPath := filepath.Join(tmpDir, fmt.Sprintf("part_%d_%s", idx, filepath.Base(normName)))
		src, oErr := fh.Open()
		if oErr != nil {
			_ = os.RemoveAll(tmpDir)
			http.Error(w, fmt.Sprintf("打开追加包 [%s] 失败: %v", fh.Filename, oErr), http.StatusInternalServerError)
			return
		}
		dst, cErr := os.Create(partPath)
		if cErr != nil {
			_ = src.Close()
			_ = os.RemoveAll(tmpDir)
			http.Error(w, fmt.Sprintf("落盘追加包 [%s] 失败: %v", fh.Filename, cErr), http.StatusInternalServerError)
			return
		}
		n, copyErr := io.Copy(dst, src)
		_ = src.Close()
		_ = dst.Close()
		if copyErr != nil {
			_ = os.RemoveAll(tmpDir)
			http.Error(w, fmt.Sprintf("保存追加包 [%s] 失败: %v", fh.Filename, copyErr), http.StatusInternalServerError)
			return
		}
		appendPaths = append(appendPaths, partPath)
		appendNames = append(appendNames, normName)
		addedSize += n
	}

	var ruleList []*model.Rule
	if rulesJSON := r.FormValue("rules"); rulesJSON != "" {
		_ = json.Unmarshal([]byte(rulesJSON), &ruleList)
	}
	var noiseList []model.AINoiseRule
	if noiseJSON := r.FormValue("noise_rules"); noiseJSON != "" {
		_ = json.Unmarshal([]byte(noiseJSON), &noiseList)
	}
	var categoryList []*model.ComponentCategory
	if catJSON := r.FormValue("categories"); catJSON != "" {
		_ = json.Unmarshal([]byte(catJSON), &categoryList)
	}
	var extractRules []*model.ExtractScriptRule
	if erJSON := r.FormValue("extract_rules"); erJSON != "" {
		_ = json.Unmarshal([]byte(erJSON), &extractRules)
	}
	var customPrefixes []string
	if cpStr := r.FormValue("custom_prefixes"); cpStr != "" {
		_ = json.Unmarshal([]byte(cpStr), &customPrefixes)
	}

	appendID := fmt.Sprintf("app_%d", time.Now().UnixNano())
	displayAppendName := strings.Join(appendNames, ", ")

	model.SafeGo("worker_async_append_archive", func() {
		defer func() {
			_ = os.RemoveAll(tmpDir)
		}()
		a.asyncAppendArchive(archiveID, userID, username, existingFilename, existingArchivePath, extractDir, appendID, displayAppendName, operator, addedSize, appendPaths, ruleList, noiseList, categoryList, extractRules, customPrefixes)
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":       "merging",
		"archive_id":   archiveID,
		"append_id":    appendID,
		"extract_path": extractDir,
	})
}

func (a *Agent) asyncAppendArchive(
	archiveID, userID, username, existingFilename, existingArchivePath, extractDir string,
	appendID, appendFilename, operator string,
	addedSize int64,
	appendPaths []string,
	ruleList []*model.Rule,
	noiseList []model.AINoiseRule,
	categoryList []*model.ComponentCategory,
	extractRules []*model.ExtractScriptRule,
	customPrefixes []string,
) {
	lockKey := extractDir
	if _, loaded := a.processingArchives.LoadOrStore(lockKey, true); loaded {
		log.Printf("[Worker Storage] 归档包 %s (%s) 正在处理中，跳过重复追加", existingFilename, lockKey)
		return
	}
	defer a.processingArchives.Delete(lockKey)

	a.mu.Lock()
	a.activeTask++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	logger := NewExtractProcessLogger(a.cfg.DataDir, username, archiveID)
	logger.StartSection(fmt.Sprintf("开始追加合并压缩包: %s", appendFilename))

	mergeRes, err := AppendArchivesToExtracted(extractDir, appendPaths, extractRules, logger, customPrefixes...)
	if err != nil {
		log.Printf("[Worker Storage] 追加合并失败 (%s): %v", archiveID, err)
		a.reportArchiveCallback(&model.ArchiveCallbackReq{
			ArchiveID:   archiveID,
			Status:      "failed",
			ErrorMsg:    fmt.Sprintf("追加合并失败: %v", err),
			ExtractPath: extractDir,
		})
		return
	}

	category := rules.IdentifyArchiveCategory(existingFilename, mergeRes.AllFiles, categoryList)
	appendRec := &model.ArchiveAppendRecord{
		AppendID:   appendID,
		Filename:   appendFilename,
		AddedSize:  addedSize,
		AddedFiles: mergeRes.AddedFiles,
		AddedLines: mergeRes.AddedLines,
		Operator:   operator,
		AppendTime: time.Now(),
	}

	// 阶段 1：解压目录合并完成，立即恢复 ready 可浏览状态，并标记原包后台重打包 running
	a.reportArchiveCallback(&model.ArchiveCallbackReq{
		ArchiveID:      archiveID,
		Category:       category,
		Status:         "ready",
		DiagnoseStatus: "running",
		Files:          mergeRes.AllFiles,
		FileCount:      len(mergeRes.AllFiles),
		TotalLines:     mergeRes.TotalLines,
		ExtractPath:    extractDir,
		RepackStatus:   "running",
		AppendRecord:   appendRec,
	})

	// 阶段 2：仅对新增或被轮转修改的文件预热稀疏索引/布隆索引，然后更新规则诊断报告 & 重打包原压缩包
	for _, fullPath := range mergeRes.ChangedPaths {
		_, _ = GetOrBuildLineIndex(fullPath)
		_, _ = GetOrBuildBloomIndex(fullPath)
	}

	var report *model.DiagnosisReport
	engine := rules.NewEngineWithNoise(ruleList, noiseList)
	if r, dErr := engine.DiagnoseDirectory(archiveID, userID, existingFilename, extractDir, category); dErr == nil && r != nil {
		r.Category = category
		report = r
	} else if dErr != nil {
		log.Printf("[Worker Storage] 追加合并后规则诊断异常: %v", dErr)
	}

	repackStatus := "completed"
	var newRawSize int64
	if sz, rErr := RepackRawArchive(existingArchivePath, appendPaths); rErr != nil {
		log.Printf("[Worker Storage] 原压缩包后台重打包失败 (%s): %v", existingArchivePath, rErr)
		repackStatus = "failed"
	} else {
		newRawSize = sz
	}

	a.reportArchiveCallback(&model.ArchiveCallbackReq{
		ArchiveID:      archiveID,
		Category:       category,
		Status:         "ready",
		DiagnoseStatus: "completed",
		Files:          mergeRes.AllFiles,
		FileCount:      len(mergeRes.AllFiles),
		TotalLines:     mergeRes.TotalLines,
		Size:           newRawSize,
		ExtractPath:    extractDir,
		Report:         report,
		RepackStatus:   repackStatus,
	})
}

// asyncProcessArchive 业务节点后台异步解包与规则匹配诊断
func (a *Agent) asyncProcessArchive(archiveID, userID, username, filename, destPath, extractDir string, ruleList []*model.Rule, noiseList []model.AINoiseRule, categoryList []*model.ComponentCategory, extractRules []*model.ExtractScriptRule, versionRules []*model.SoftwareVersionRule, customPrefixes ...string) {
	lockKey := extractDir
	if lockKey == "" {
		lockKey = archiveID
	}
	if _, loaded := a.processingArchives.LoadOrStore(lockKey, true); loaded {
		log.Printf("[Worker Storage] 归档包 %s (%s) 已在解包或分析中，跳过并发重复处理", filename, lockKey)
		return
	}
	defer a.processingArchives.Delete(lockKey)

	a.mu.Lock()
	a.activeTask++
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	logger := NewExtractProcessLogger(a.cfg.DataDir, username, archiveID)
	logger.ResetLogs() // 首次或覆盖解包时重置清空历史日志
	logger.StartSection("日志包上传成功，后台启动异步解包与规则诊断")

	log.Printf("[Worker Storage] 后台开始异步解包: %s -> %s", filename, extractDir)
	files, totalLines, appliedRule, err := ExtractArchiveWithCustomRulesAndLogger(destPath, extractDir, extractRules, logger, customPrefixes...)
	if err != nil {
		errMsg := err.Error()
		if strings.Contains(strings.ToLower(errMsg), "no space left on device") {
			errMsg = fmt.Sprintf("存储磁盘空间不足 (no space left on device): %v", err)
		}
		a.ReportAlarm(model.AlarmTypeTaskFailed, model.SeverityWarning, "日志归档解压缩失败", fmt.Sprintf("节点 %s 解压缩文件 %s 发生异常: %v", a.cfg.NodeName, filename, errMsg))
		a.reportArchiveCallback(&model.ArchiveCallbackReq{
			ArchiveID:   archiveID,
			Status:      "failed",
			ErrorMsg:    fmt.Sprintf("解包失败: %v", errMsg),
			ExtractPath: extractDir,
		})
		return
	}

	// 自动通过特征规则识别压缩包所属组件分类 (默认为 Generic)
	category := rules.IdentifyArchiveCategory(filename, files, categoryList)
	var detectedVer string
	var detectedVersions []model.DetectedSoftwareVersion
	if len(versionRules) > 0 {
		detectedVer, detectedVersions = IdentifyArchiveVersionsForService(context.Background(), extractDir, files, versionRules, category)
	} else {
		log.Printf("[Worker Storage] 归档 %s 已手动设置版本或未下发版本识别规则，跳过版本检测脚本", archiveID)
		logger.Info("已手动设置软件版本或无启用版本规则，跳过版本检测脚本")
	}

	log.Printf("[Worker Storage] 异步解包完成: %s (总行数: %d, 文件数: %d, 分类: %s, 版本: %s)，立即上报 Manager 就绪状态，启动后台异步诊断与索引预热...", filename, totalLines, len(files), category, detectedVer)

	var appliedScriptID, appliedScriptName string
	if appliedRule != nil {
		appliedScriptID = appliedRule.ID
		appliedScriptName = appliedRule.Name
	}

	// 第一阶段：解包完成，立刻向 Manager 回调就绪状态 (ready)，包含识别出的组件分类及定制解压脚本信息
	a.reportArchiveCallback(&model.ArchiveCallbackReq{
		ArchiveID:                archiveID,
		Category:                 category,
		Status:                   "ready",
		DiagnoseStatus:           "running",
		Files:                    files,
		FileCount:                len(files),
		TotalLines:               totalLines,
		ExtractPath:              extractDir,
		AppliedExtractScriptID:   appliedScriptID,
		AppliedExtractScriptName: appliedScriptName,
		SoftwareVersion:          detectedVer,
		DetectedVersions:         detectedVersions,
	})

	// 第二阶段：后台异步进行索引预热与规则匹配诊断，不阻塞用户日志浏览
	model.SafeGo("worker_warmup_and_diagnose", func() {
		// 预热构建稀疏行号索引与分块布隆索引
		for _, f := range files {
			if f.IsDirectory {
				continue
			}
			fullPath := filepath.Join(extractDir, f.RelativePath)
			_, _ = GetOrBuildLineIndex(fullPath)
			_, _ = GetOrBuildBloomIndex(fullPath)
		}

		engine := rules.NewEngineWithNoise(ruleList, noiseList)
		report, err := engine.DiagnoseDirectory(archiveID, userID, filename, extractDir, category)
		if err != nil {
			log.Printf("[Worker Storage] 规则诊断发生异常: %v", err)
			return
		}
		report.Category = category

		// 诊断完成，将诊断报告更新上报给 Manager
		a.reportArchiveCallback(&model.ArchiveCallbackReq{
			ArchiveID:      archiveID,
			Category:       category,
			Status:         "ready",
			DiagnoseStatus: "completed",
			Files:          files,
			FileCount:      len(files),
			TotalLines:     totalLines,
			ExtractPath:    extractDir,
			Report:         report,
		})
		log.Printf("[Worker Storage] 日志包 %s (分类: %s) 后台规则诊断全部完成并已更新诊断报告至 Manager", filename, category)
	})
}

// reportArchiveCallback 向管理节点上报异步解包与诊断完成状态。
// 采用指数退避重试（最多 8 次，退避上限 60s），彻底消除因 Manager
// 重启/短暂不可达导致回调丢失、归档状态永久卡在 extracting 的问题。
func (a *Agent) reportArchiveCallback(reqPayload *model.ArchiveCallbackReq) {
	data, err := json.Marshal(reqPayload)
	if err != nil {
		log.Printf("[Worker Callback] 序列化回调数据失败: %v", err)
		return
	}

	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")

	const maxRetries = 8
	const maxBackoff = 60 * time.Second

	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			// 指数退避: 2^attempt 秒，上限 60s，加入抖动避免惊群
			backoff := time.Duration(math.Min(float64(maxBackoff), float64(time.Second)*math.Pow(2, float64(attempt))))
			log.Printf("[Worker Callback] 第 %d 次重试上报归档包 %s 状态，等待 %v...", attempt, reqPayload.ArchiveID, backoff)
			time.Sleep(backoff)
		}

		// 每次重试创建独立 client，避免连接复用污染
		client := &http.Client{Timeout: 30 * time.Second}
		succeeded := false

		for _, rawURL := range mgrURLs {
			cleanURL := strings.TrimSpace(rawURL)
			if cleanURL == "" {
				continue
			}
			targetURL := fmt.Sprintf("%s/api/cluster/archive-callback", strings.TrimRight(cleanURL, "/"))
			req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
			if err != nil {
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

			resp, doErr := client.Do(req)
			if doErr != nil {
				log.Printf("[Worker Callback] 回调请求失败 (%s): %v", cleanURL, doErr)
				continue
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				log.Printf("[Worker Callback] 成功向管理节点 (%s) 上报归档包 %s 状态: %s (第 %d 次尝试)",
					cleanURL, reqPayload.ArchiveID, reqPayload.Status, attempt+1)
				succeeded = true
				break
			}
			log.Printf("[Worker Callback] 管理节点 (%s) 返回非 200 状态: %d", cleanURL, resp.StatusCode)
		}

		if succeeded {
			return
		}
	}

	log.Printf("[Worker Callback] 严重警告: 已重试 %d 次，仍未能向任何 Manager 成功上报归档包 %s 状态 (%s)，状态可能永久卡在 extracting！",
		maxRetries, reqPayload.ArchiveID, reqPayload.Status)
}

var contentBufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 1024*1024)
		return &b
	},
}

// handleStorageFileContent 读取保存在本节点硬盘上的文件内容
func (a *Agent) handleStorageFileContent(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	relPath := r.URL.Query().Get("path")
	extractPath := r.URL.Query().Get("extract_path")
	if relPath == "" || extractPath == "" {
		http.Error(w, "缺少必要参数 path 或 extract_path", http.StatusBadRequest)
		return
	}
	if model.IsInternalIndexFile(relPath) {
		http.Error(w, "系统内部索引文件禁止直接浏览", http.StatusForbidden)
		return
	}

	fullPath, err := a.isSafeStoragePath(extractPath, relPath)
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}

	startLine, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	lines, hasMore, actualStart, totalLines, err := ReadFileLinesWithIndexAndStart(fullPath, startLine, limit)
	if err != nil {
		http.Error(w, fmt.Sprintf("无法读取文件: %v", err), http.StatusInternalServerError)
		return
	}

	respMap := map[string]interface{}{
		"file_path":  relPath,
		"start_line": actualStart,
		"line_count": len(lines),
		"lines":      lines,
		"has_more":   hasMore,
	}
	if totalLines > 0 {
		respMap["total_lines"] = totalLines
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(respMap)
}

// handleStorageDownloadFile 直接下载业务节点硬盘上解压目录中的指定日志文件
func (a *Agent) handleStorageDownloadFile(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	relPath := r.URL.Query().Get("path")
	extractPath := r.URL.Query().Get("extract_path")
	if relPath == "" || extractPath == "" {
		http.Error(w, "缺少必要参数 path 或 extract_path", http.StatusBadRequest)
		return
	}
	if model.IsInternalIndexFile(relPath) {
		http.Error(w, "系统内部索引文件禁止下载", http.StatusForbidden)
		return
	}

	fullPath, err := a.isSafeStoragePath(extractPath, relPath)
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}

	f, err := os.Open(fullPath)
	if err != nil {
		http.Error(w, "无法读取指定文件: "+err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.Error(w, "目标不是有效的文件", http.StatusBadRequest)
		return
	}

	fileName := filepath.Base(fullPath)
	modNano := info.ModTime().UnixNano()
	version := fmt.Sprintf("%d-%d", info.Size(), modNano)

	w.Header().Set("X-File-Size", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("X-File-ModTime-Nano", strconv.FormatInt(modNano, 10))
	w.Header().Set("X-File-Version", version)

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		w.WriteHeader(http.StatusOK)
		return
	}

	w.Header().Set("Content-Disposition", model.FormatContentDisposition(fileName))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	http.ServeContent(w, r, fileName, info.ModTime(), f)
}

// handleStorageScanFile 处理 Manager 发起的就地结构化单日志扫描 RPC (Phase 3a)
// 1. 严格校验 X-Cluster-Token 集群通信凭证
// 2. 严格执行 isSafeStoragePath 目录穿越与安全子路径校验
// 3. 校验 MaxInputBytes，超限返回 413
// 4. 调用 ai.ScanAndFilterSingleFileWithOptions 就地完成消噪、故障规则匹配与 Drain 聚类
// 5. 返回 model.WorkerScanFileResponse，包含 bounded stats/events/fileVersion，绝不接收或传输模型 API Key 等敏感凭据
func (a *Agent) handleStorageScanFile(w http.ResponseWriter, r *http.Request) {
	// 无论成功还是各种业务报错，只要是该接口接管，显式注入 X-Worker-Scan-Supported 标识已支持 RPC
	w.Header().Set("X-Worker-Scan-Supported", "true")

	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 1. Worker 侧独立并发控制与槽位准入
	maxConcurrent := a.cfg.SingleFileAI.MaxActiveGlobal
	if maxConcurrent <= 0 {
		maxConcurrent = 3
	}
	a.mu.Lock()
	if a.activeTask >= maxConcurrent {
		a.mu.Unlock()
		http.Error(w, "Worker 节点扫描任务并发已达上限", http.StatusTooManyRequests)
		return
	}
	a.activeTask++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	// 2. 独立 Worker 执行超时控制
	workerTimeout := time.Duration(a.cfg.SingleFileAI.TotalAnalysisTimeoutSec) * time.Second
	if workerTimeout <= 0 {
		workerTimeout = 600 * time.Second
	}
	scanCtx, cancelScan := context.WithTimeout(r.Context(), workerTimeout)
	defer cancelScan()

	// 3. 请求体大小硬上限拦截 (10MB，具备超限检测)
	const maxReqBody = 10 << 20
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxReqBody+1))
	if err != nil {
		http.Error(w, fmt.Sprintf("读取扫描请求体失败: %v", err), http.StatusBadRequest)
		return
	}
	if len(bodyBytes) > maxReqBody {
		http.Error(w, "扫描请求体超出最大限制 (10MB)", http.StatusRequestEntityTooLarge)
		return
	}

	var req model.WorkerScanFileRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		http.Error(w, fmt.Sprintf("解析扫描请求参数失败: %v", err), http.StatusBadRequest)
		return
	}

	if req.ExtractPath == "" || req.FilePath == "" {
		http.Error(w, "缺少必要参数 extract_path 或 file_path", http.StatusBadRequest)
		return
	}
	if model.IsInternalIndexFile(req.FilePath) {
		http.Error(w, "系统内部索引文件禁止直接扫描", http.StatusForbidden)
		return
	}

	fullPath, err := a.isSafeStoragePath(req.ExtractPath, req.FilePath)
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}

	// 4. 扫描前源文件元数据与版本校验
	infoBefore, err := os.Stat(fullPath)
	if err != nil || infoBefore.IsDir() {
		http.Error(w, "日志文件不存在或为目录", http.StatusNotFound)
		return
	}

	maxInput := a.cfg.SingleFileAI.MaxInputBytes
	if maxInput <= 0 {
		maxInput = 1 * 1024 * 1024 * 1024 // 1GiB
	}
	if infoBefore.Size() > maxInput {
		http.Error(w, fmt.Sprintf("日志文件大小 (%d 字节) 超过最大输入限制 (%d 字节)", infoBefore.Size(), maxInput), http.StatusRequestEntityTooLarge)
		return
	}

	curVersion := fmt.Sprintf("%d_%d", infoBefore.Size(), infoBefore.ModTime().UnixNano())
	if req.ExpectedVersion != "" && req.ExpectedVersion != curVersion {
		http.Error(w, fmt.Sprintf("日志源文件版本冲突 (期望: %s, 实际: %s)", req.ExpectedVersion, curVersion), http.StatusConflict)
		return
	}
	if req.ExpectedSize > 0 && req.ExpectedSize != infoBefore.Size() {
		http.Error(w, fmt.Sprintf("日志源文件大小冲突 (期望: %d, 实际: %d)", req.ExpectedSize, infoBefore.Size()), http.StatusConflict)
		return
	}

	// 5. 严格约束与收敛 Manager 传入的 Options
	maxEvents := req.MaxEvents
	if maxEvents <= 0 || maxEvents > 300 {
		maxEvents = 150
	}
	gomax := runtime.GOMAXPROCS(0)
	workerCap := a.cfg.SingleFileAI.MaxScanCPU
	if workerCap <= 0 || workerCap > gomax || workerCap > 4 {
		workerCap = gomax
		if workerCap > 4 {
			workerCap = 4
		}
		if workerCap < 1 {
			workerCap = 1
		}
	}
	maxScanCPU := req.Options.MaxScanCPU
	if maxScanCPU <= 0 || maxScanCPU > workerCap {
		maxScanCPU = workerCap
	}
	actualRuleVersion := ai.CalculateRuleVersion(req.NoiseRules, req.FaultRules)
	if req.RuleVersion != "" && req.RuleVersion != actualRuleVersion {
		http.Error(w, fmt.Sprintf("规则指纹不匹配: 请求版本 (%s) 与实际负载指纹 (%s) 不一致", req.RuleVersion, actualRuleVersion), http.StatusConflict)
		return
	}

	req.Options.MaxScanCPU = maxScanCPU
	req.Options.ArchiveID = req.ArchiveID
	req.Options.FaultRules = req.FaultRules
	req.Options.FileVersion = curVersion
	req.Options.FileSize = infoBefore.Size()
	req.Options.RuleVersion = actualRuleVersion

	noiseIndex := ai.NewNoiseIndex(req.NoiseRules)

	stats, events, err := ai.ScanAndFilterSingleFileWithOptions(
		scanCtx,
		fullPath,
		req.FilePath,
		req.TargetLevels,
		noiseIndex,
		maxEvents,
		req.Options,
	)
	if err != nil {
		if errors.Is(err, context.Canceled) || scanCtx.Err() != nil {
			http.Error(w, "扫描任务已取消或超时", http.StatusRequestTimeout)
			return
		}
		http.Error(w, fmt.Sprintf("Worker 本地日志扫描分析失败: %v", err), http.StatusInternalServerError)
		return
	}

	if stats != nil {
		stats.RuleVersion = actualRuleVersion
	}

	// 6. 扫描后源文件一致性校验 (防读取期间日志发生轮转或被截断变异)
	infoAfter, err := os.Stat(fullPath)
	if err != nil || infoAfter.Size() != infoBefore.Size() || infoAfter.ModTime().UnixNano() != infoBefore.ModTime().UnixNano() {
		http.Error(w, "日志源文件在扫描期间发生变更或轮转", http.StatusConflict)
		return
	}

	resp := model.WorkerScanFileResponse{
		Stats:       stats,
		Events:      events,
		FileVersion: curVersion,
		FileSize:    infoAfter.Size(),
		RuleVersion: actualRuleVersion,
	}

	// 7. 响应序列化与 MaxResultBytes 严格防护 (先检测大小再写入网络)
	respBytes, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, fmt.Sprintf("序列化扫描响应失败: %v", err), http.StatusInternalServerError)
		return
	}
	maxResult := a.cfg.SingleFileAI.MaxResultSizeBytes
	if maxResult <= 0 {
		maxResult = 10 * 1024 * 1024
	}
	if int64(len(respBytes)) > maxResult {
		http.Error(w, fmt.Sprintf("扫描结构化响应体积 (%d 字节) 超过最大限制 (%d 字节)", len(respBytes), maxResult), http.StatusRequestEntityTooLarge)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-File-Version", curVersion)
	w.Header().Set("X-File-Size", strconv.FormatInt(infoAfter.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
}

type WorkerStructuredQueryRequest struct {
	ExtractPath string   `json:"extract_path"`
	Tool        string   `json:"tool"`
	Allowed     []string `json:"allowed"`
	File        string   `json:"file,omitempty"`
	Query       string   `json:"query,omitempty"`
	TraceID     string   `json:"trace_id,omitempty"`
	Entity      string   `json:"entity,omitempty"`
	MetricName  string   `json:"metric_name,omitempty"`
	Device      string   `json:"device,omitempty"`
	Aggregation string   `json:"aggregation,omitempty"`
	StepSec     int      `json:"step_sec,omitempty"`
	StartTime   string   `json:"start_time,omitempty"`
	EndTime     string   `json:"end_time,omitempty"`
	Level       string   `json:"level,omitempty"`
	Offset      int      `json:"offset,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Timestamp   string   `json:"timestamp,omitempty"`
	WindowSec   int      `json:"window_sec,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	GroupBy     string   `json:"group_by,omitempty"`
	MetricField string   `json:"metric_field,omitempty"`
	TopK        int      `json:"top_k,omitempty"`
	SortBy      string   `json:"sort_by,omitempty"`
	Process     string   `json:"process,omitempty"`
}

func (a *Agent) handleStorageStructuredQuery(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req WorkerStructuredQueryRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.ExtractPath == "" {
		http.Error(w, "extract_path is required", http.StatusBadRequest)
		return
	}

	baseDir, err := filepath.EvalSymlinks(req.ExtractPath)
	if err != nil {
		http.Error(w, "eval extract_path failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetFiles := req.Allowed
	if req.File != "" {
		targetFiles = []string{req.File}
	}

	var result any
	switch req.Tool {
	case "list_metrics":
		result, err = ListMetricsCatalog(baseDir, targetFiles)
	case "query_metrics":
		result, err = QueryMetricsStream(r.Context(), baseDir, req.File, req.MetricName, req.Device, req.StartTime, req.EndTime, req.Aggregation, req.StepSec, req.Limit)
	case "resolve_entity":
		result = ResolveEntity(baseDir, targetFiles, req.Entity)
	case "query_event_timeline":
		var cov TimelineCoverage
		events, total, hasMore, qErr := QueryEventTimelineWithCoverage(baseDir, targetFiles, req.Query, req.StartTime, req.EndTime, req.Level, req.Offset, req.Limit, &cov)
		err = qErr
		if err == nil {
			result = map[string]any{
				"total":             total,
				"offset":            req.Offset,
				"limit":             req.Limit,
				"has_more":          hasMore,
				"events":            events,
				"clock_sync_status": "unsynchronized_or_unknown",
				"coverage":          cov,
				"scan_complete":     true,
				"coverage_warning":  "Unparseable timestamps are excluded; missing timezone assumes UTC for sorting. Keyword-filtered coverage is not whole-archive health evidence.",
				"causality_warning": "without clock synchronization evidence, millisecond-level cross-node ordering must NOT be assumed as definitive causal sequence",
			}
		}
	case "trace_request":
		result, err = TraceRequestAggregator(baseDir, targetFiles, req.TraceID, req.Offset, req.Limit)
	case "query_perf_hotspots":
		result, err = QueryPerfHotspots(baseDir, targetFiles, req.File, req.TopK, req.SortBy, req.Process)
	case "read_log_by_time":
		result, err = ReadLogByTimeWorker(baseDir, req.File, req.Timestamp, req.WindowSec, req.Limit)
	case "aggregate_log_pattern":
		result, err = AggregateLogPatternWorker(baseDir, req.File, req.Pattern, req.GroupBy, req.MetricField, req.Aggregation, req.Limit)
	default:
		http.Error(w, "unsupported structured tool: "+req.Tool, http.StatusBadRequest)
		return
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

// handleStorageDownloadArchive 下载业务节点硬盘上暂存的原日志归档压缩包
func (a *Agent) handleStorageDownloadArchive(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	username := r.URL.Query().Get("username")
	filename := r.URL.Query().Get("filename")
	if username == "" || filename == "" {
		http.Error(w, "缺少必要参数 username 或 filename", http.StatusBadRequest)
		return
	}

	archiveDir := filepath.Join(a.cfg.DataDir, "users", username, "archives")
	fullPath := filepath.Join(archiveDir, filename)
	if !model.IsSafeSubpath(a.cfg.DataDir, fullPath) || !model.IsSafeSubpath(archiveDir, fullPath) {
		http.Error(w, "非法访问路径", http.StatusForbidden)
		return
	}

	f, err := os.Open(fullPath)
	if err != nil {
		http.Error(w, "原始归档文件不存在: "+err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.Error(w, "目标不是有效的文件", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Disposition", model.FormatContentDisposition(filename))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	http.ServeContent(w, r, filename, info.ModTime(), f)
}

// handleStorageCleanArchive 清理业务节点硬盘上的日志归档文件及解压目录 (用于节点移除时的彻底清理或迁移后的空间释放)
func (a *Agent) handleStorageCleanArchive(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	username := r.URL.Query().Get("username")
	archiveID := r.URL.Query().Get("archive_id")
	filename := r.URL.Query().Get("filename")
	all := r.URL.Query().Get("all") == "true"

	if all {
		// 清理整个数据目录下的 users
		usersDir := filepath.Join(a.cfg.DataDir, "users")
		_ = os.RemoveAll(usersDir)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "all user data cleared"})
		return
	}

	if username != "" {
		if filename != "" {
			archivePath := filepath.Join(a.cfg.DataDir, "users", username, "archives", filename)
			if model.IsSafeSubpath(a.cfg.DataDir, archivePath) {
				_ = os.Remove(archivePath)
			}
		}
		if archiveID != "" {
			extractDir := filepath.Join(a.cfg.DataDir, "users", username, "extracted", archiveID)
			if model.IsSafeSubpath(a.cfg.DataDir, extractDir) {
				_ = os.RemoveAll(extractDir)
			}
			_ = RemoveExtractLogs(a.cfg.DataDir, username, archiveID)
		}
	}

	// 支持直接指定 extract_path 清理
	extractPath := r.URL.Query().Get("extract_path")
	if extractPath != "" {
		safeExtract, err := a.isSafeStoragePath(extractPath, ".")
		if err == nil {
			_ = os.RemoveAll(safeExtract)
			if filename != "" {
				siblingArchive := filepath.Join(filepath.Dir(filepath.Dir(safeExtract)), "archives", filename)
				if model.IsSafeSubpath(a.cfg.DataDir, siblingArchive) {
					_ = os.Remove(siblingArchive)
				}
			}
		}
	}

	log.Printf("[Worker Storage] 磁盘清理执行完毕: archive_id=%s, filename=%s, username=%s", archiveID, filename, username)

	// 异步立即触发一次心跳上报，更新 Manager 侧该节点的最新磁盘用量统计
	model.SafeGo("worker_post_clean_heartbeat", func() {
		a.sendHeartbeat()
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "磁盘空间已释放"})
}

// handleStorageExtractLogs 读取归档包解压流水线日志与自定义解压脚本执行审计记录
func (a *Agent) handleStorageExtractLogs(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username := r.URL.Query().Get("username")
	archiveID := r.URL.Query().Get("archive_id")
	if username == "" || archiveID == "" {
		http.Error(w, "缺少必要参数 username 或 archive_id", http.StatusBadRequest)
		return
	}

	processLog, scriptRecords, _ := ReadExtractLogs(a.cfg.DataDir, username, archiveID)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(model.ArchiveExtractLogResponse{
		ArchiveID:     archiveID,
		ExtractLog:    processLog,
		ScriptRecords: scriptRecords,
	})
}

// handleStorageFiles 读取指定解压目录的文件树
func (a *Agent) handleStorageFiles(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	archiveID := r.URL.Query().Get("archive_id")
	extractPath := r.URL.Query().Get("extract_path")
	if extractPath == "" {
		http.Error(w, "缺少 extract_path", http.StatusBadRequest)
		return
	}
	safeExtract, err := a.isSafeStoragePath(extractPath, ".")
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}
	extractPath = safeExtract

	var files []*model.LogFileItem
	_ = filepath.Walk(extractPath, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(extractPath, p)
		cleanRel := filepath.ToSlash(rel)
		if cleanRel == "." || model.IsInternalIndexFile(cleanRel) {
			return nil
		}
		files = append(files, &model.LogFileItem{
			ArchiveID:    archiveID,
			RelativePath: cleanRel,
			Size:         info.Size(),
			ModTime:      info.ModTime(),
			IsDirectory:  info.IsDir(),
		})
		return nil
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(files)
}

// handleStorageTreeNodes 按需读取指定目录下的直接子节点
func (a *Agent) handleStorageTreeNodes(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	archiveID := r.URL.Query().Get("archive_id")
	extractPath := r.URL.Query().Get("extract_path")
	subDir := r.URL.Query().Get("dir")
	if extractPath == "" {
		http.Error(w, "缺少 extract_path", http.StatusBadRequest)
		return
	}

	targetRel := "."
	if subDir != "" {
		targetRel = subDir
	}
	safeTarget, err := a.isSafeStoragePath(extractPath, targetRel)
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}

	cleanTarget := safeTarget
	entries, err := os.ReadDir(cleanTarget)
	if err != nil {
		if os.IsNotExist(err) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]*model.TreeNodeItem{})
			return
		}
		http.Error(w, fmt.Sprintf("无法读取目录: %v", err), http.StatusInternalServerError)
		return
	}

	nodes := make([]*model.TreeNodeItem, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullChildPath := filepath.Join(cleanTarget, name)
		rel, rErr := filepath.Rel(extractPath, fullChildPath)
		cleanRel := filepath.ToSlash(rel)
		if rErr != nil || model.IsInternalIndexFile(cleanRel) {
			continue
		}

		info, iErr := entry.Info()
		if iErr != nil {
			continue
		}

		isDir := entry.IsDir()
		childCount := 0
		if isDir {
			if subEntries, err := os.ReadDir(fullChildPath); err == nil {
				for _, se := range subEntries {
					if !strings.HasPrefix(se.Name(), ".") && !model.IsInternalIndexFile(se.Name()) {
						childCount++
					}
				}
			}
		}

		nodes = append(nodes, &model.TreeNodeItem{
			ArchiveID:    archiveID,
			Name:         name,
			RelativePath: cleanRel,
			Size:         info.Size(),
			ModTime:      info.ModTime(),
			IsDirectory:  isDir,
			ChildCount:   childCount,
		})
	}

	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].IsDirectory != nodes[j].IsDirectory {
			return nodes[i].IsDirectory
		}
		return nodes[i].Name < nodes[j].Name
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(nodes)
}

// AnalyzeTaskRequest 分布式诊断分析请求
type AnalyzeTaskRequest struct {
	ArchiveID           string                       `json:"archive_id"`
	UserID              string                       `json:"user_id"`
	Username            string                       `json:"username,omitempty"`
	Filename            string                       `json:"filename,omitempty"`
	ArchivePath         string                       `json:"archive_path"`
	ExtractDir          string                       `json:"extract_dir"`
	Rules               []*model.Rule                `json:"rules"`
	CustomMergePrefixes []string                     `json:"custom_merge_prefixes,omitempty"`
	ExtractRules        []*model.ExtractScriptRule   `json:"extract_rules,omitempty"`
	VersionRules        []*model.SoftwareVersionRule `json:"version_rules,omitempty"`
	SkipVersionDetect   bool                         `json:"skip_version_detect,omitempty"`
	Categories          []*model.ComponentCategory   `json:"categories,omitempty"`
	NoiseRules          []model.AINoiseRule          `json:"noise_rules,omitempty"`
}

func (a *Agent) handleAnalyzeTask(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req AnalyzeTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// 1. 规范化与自适应解析归档包文件路径与解压目录 (兼容分布式 Worker 本地存储与 Manager 传参)
	filename := req.Filename
	if filename == "" && req.ArchivePath != "" {
		filename = filepath.Base(req.ArchivePath)
	}
	username := req.Username
	if username == "" && req.ArchivePath != "" {
		if idx := strings.Index(req.ArchivePath, "/users/"); idx != -1 {
			rest := req.ArchivePath[idx+len("/users/"):]
			parts := strings.Split(rest, "/")
			if len(parts) > 0 && parts[0] != "" {
				username = parts[0]
			}
		}
	}
	if username == "" && req.ExtractDir != "" {
		if idx := strings.Index(req.ExtractDir, "/users/"); idx != -1 {
			rest := req.ExtractDir[idx+len("/users/"):]
			parts := strings.Split(rest, "/")
			if len(parts) > 0 && parts[0] != "" {
				username = parts[0]
			}
		}
	}

	archivePath := req.ArchivePath
	// 若传入的 archivePath 为相对路径、在本地不存在、或包含非本机 Manager 目录前缀，自动推导 Worker 本地存储路径
	if archivePath == "" || !filepath.IsAbs(archivePath) {
		if username != "" && filename != "" {
			archivePath = filepath.Join(a.cfg.DataDir, "users", username, "archives", filename)
		}
	} else if _, err := os.Stat(archivePath); err != nil {
		if username != "" && filename != "" {
			candidate := filepath.Join(a.cfg.DataDir, "users", username, "archives", filename)
			if _, candErr := os.Stat(candidate); candErr == nil {
				archivePath = candidate
			}
		}
	}

	extractDir := req.ExtractDir
	// 若传入的 extractDir 为空、非绝对路径、或包含远程 Manager 目录前缀，自动推导 Worker 本地解压目录
	if extractDir == "" || !filepath.IsAbs(extractDir) || (!strings.HasPrefix(extractDir, a.cfg.DataDir) && strings.Contains(extractDir, "dist-log-manager")) {
		if username != "" && req.ArchiveID != "" {
			extractDir = filepath.Join(a.cfg.DataDir, "users", username, "extracted", req.ArchiveID)
		}
	}

	lockKey := extractDir
	if lockKey == "" {
		lockKey = archivePath
	}
	if _, loaded := a.processingArchives.LoadOrStore(lockKey, true); loaded {
		http.Error(w, "归档包已在解压或分析中，拒绝并发重复处理", http.StatusConflict)
		return
	}
	defer a.processingArchives.Delete(lockKey)

	a.mu.Lock()
	a.activeTask++
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	log.Printf("[Worker] 开始解压并分析归档包: %s -> %s (自定义合并规则: %v)", archivePath, extractDir, req.CustomMergePrefixes)
	var extractLogger *ExtractProcessLogger
	if req.ArchiveID != "" && a.cfg.DataDir != "" {
		logUser := username
		if logUser == "" {
			logUser = req.UserID
		}
		if logUser == "" {
			logUser = "default"
		}
		extractLogger = NewExtractProcessLogger(a.cfg.DataDir, logUser, req.ArchiveID)
		extractLogger.ResetLogs() // 重新解压或重新分析时重置清空历史日志，避免持续追加膨胀
		extractLogger.StartSection("调度重新解包分析流水线")
		extractLogger.Info("开始执行解包分析任务: archiveID=%s, filename=%s", req.ArchiveID, filename)
	}

	// 重新解包前清空历史解包工作区，彻底消除历史未合并碎片遗留
	if extractDir != "" {
		_ = os.RemoveAll(extractDir)
	}

	files, totalLines, appliedRule, err := ExtractArchiveWithCustomRulesAndLogger(archivePath, extractDir, req.ExtractRules, extractLogger, req.CustomMergePrefixes...)
	if err != nil {
		if extractLogger != nil {
			extractLogger.Error("解压缩执行失败: %v", err)
		}
		http.Error(w, fmt.Sprintf("解压失败: %v", err), http.StatusInternalServerError)
		return
	}
	if extractLogger != nil {
		extractLogger.Success("解压流程完成，进入规则诊断阶段 (提取文件数: %d, 总有效行数: %d)", len(files), totalLines)
	}

	// 异步预热构建稀疏行号索引与分块布隆索引
	model.SafeGo("worker_analyze_warmup", func() {
		for _, f := range files {
			if f.IsDirectory {
				continue
			}
			fullPath := filepath.Join(extractDir, f.RelativePath)
			_, _ = GetOrBuildLineIndex(fullPath)
			_, _ = GetOrBuildBloomIndex(fullPath)
		}
	})

	// 自动识别组件分类与软件版本
	category := rules.IdentifyArchiveCategory(filepath.Base(archivePath), files, req.Categories)
	var detectedVer string
	var detectedVersions []model.DetectedSoftwareVersion
	if !req.SkipVersionDetect && len(req.VersionRules) > 0 {
		detectedVer, detectedVersions = IdentifyArchiveVersionsForService(r.Context(), extractDir, files, req.VersionRules, category)
	} else if req.SkipVersionDetect {
		log.Printf("[Worker Analyze] 归档 %s 已手动设置软件版本，跳过版本检测脚本", req.ArchiveID)
		if extractLogger != nil {
			extractLogger.Info("已手动设置软件版本，跳过版本识别规则与检测脚本")
		}
	}

	// 规则诊断：按分类隔离执行
	engine := rules.NewEngineWithNoise(req.Rules, req.NoiseRules)
	report, err := engine.DiagnoseDirectory(req.ArchiveID, req.UserID, archivePath, extractDir, category)
	if err != nil {
		http.Error(w, fmt.Sprintf("规则分析失败: %v", err), http.StatusInternalServerError)
		return
	}
	report.Category = category

	var appliedScriptID, appliedScriptName string
	if appliedRule != nil {
		appliedScriptID = appliedRule.ID
		appliedScriptName = appliedRule.Name
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"files":                       files,
		"total_lines":                 totalLines,
		"report":                      report,
		"category":                    category,
		"extract_path":                extractDir,
		"applied_extract_script_id":   appliedScriptID,
		"applied_extract_script_name": appliedScriptName,
		"software_version":            detectedVer,
		"detected_versions":           detectedVersions,
	})
}

// DiagnoseTaskRequest 重新诊断任务请求体
type DiagnoseTaskRequest struct {
	ArchiveID   string              `json:"archive_id"`
	UserID      string              `json:"user_id"`
	ArchivePath string              `json:"archive_path"`
	ExtractDir  string              `json:"extract_dir"`
	Category    string              `json:"category"`
	Rules       []*model.Rule       `json:"rules"`
	NoiseRules  []model.AINoiseRule `json:"noise_rules"`
}

func (a *Agent) handleDiagnoseTask(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req DiagnoseTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	a.mu.Lock()
	a.activeTask++
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.activeTask--
		a.mu.Unlock()
	}()

	log.Printf("[Worker] 收到日志包重新诊断请求: archiveID=%s, dir=%s, category=%s", req.ArchiveID, req.ExtractDir, req.Category)
	extractDir := req.ExtractDir
	if extractDir == "" {
		http.Error(w, "extract_dir is required", http.StatusBadRequest)
		return
	}
	if _, err := os.Stat(extractDir); err != nil {
		if idx := strings.Index(extractDir, "/users/"); idx != -1 {
			rest := extractDir[idx+len("/users/"):]
			candDir := filepath.Join(a.cfg.DataDir, "users", rest)
			if _, candErr := os.Stat(candDir); candErr == nil {
				extractDir = candDir
			}
		}
	}
	if _, err := os.Stat(extractDir); err != nil {
		http.Error(w, fmt.Sprintf("解压目录不存在: %v", err), http.StatusNotFound)
		return
	}

	category := req.Category
	if category == "" {
		category = "Generic"
	}

	engine := rules.NewEngineWithNoise(req.Rules, req.NoiseRules)
	archiveName := filepath.Base(req.ArchivePath)
	if archiveName == "" || archiveName == "." {
		archiveName = req.ArchiveID
	}
	report, err := engine.DiagnoseDirectory(req.ArchiveID, req.UserID, archiveName, extractDir, category)
	if err != nil {
		http.Error(w, fmt.Sprintf("规则分析失败: %v", err), http.StatusInternalServerError)
		return
	}
	report.Category = category

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":       "ok",
		"report":       report,
		"extract_path": extractDir,
	})
}

func (a *Agent) handleSearchTask(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	startTime := time.Now()
	defer func() {
		a.RecordSearchMetrics(time.Since(startTime))
	}()

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ExtractDir string            `json:"extract_dir"`
		Query      model.SearchQuery `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	resp, err := SearchLogsContext(r.Context(), req.ExtractDir, &req.Query)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (a *Agent) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	// 启动先立即注册一次
	a.sendHeartbeat()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.mu.Lock()
			decom := a.isDecommissioned
			a.mu.Unlock()
			if decom {
				return
			}
			a.sendHeartbeat()
		}
	}
}

func (a *Agent) sendHeartbeat() {
	a.mu.Lock()
	if a.isDecommissioned {
		a.mu.Unlock()
		return
	}
	tasks := a.activeTask
	a.mu.Unlock()

	res := a.collectSystemResource()

	// 业务组件健康自检与主动上报告警 (磁盘满、只读挂载、内存超高)
	status := "online"
	if !a.isDiskReady() {
		status = "disk_waiting"
	}

	node := &model.Node{
		ID:            a.nodeID,
		Name:          a.cfg.NodeName,
		IP:            a.cfg.AdvertiseIP,
		Port:          a.cfg.Port,
		Role:          "worker",
		Status:        status,
		Version:       config.DisplayVersion(),
		Resource:      res,
		MountPoint:    a.cfg.DataDir,
		ActiveTasks:   tasks,
		LastHeartbeat: time.Now(),
	}

	data, _ := json.Marshal(node)

	// 支持多个以逗号分隔的 Manager URL (主备高可用架构)
	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/cluster/heartbeat", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusGone {
				log.Printf("[Worker] 收到管理节点 410 Gone (该节点已从集群移除注销)，执行自动下线停止...")
				model.SafeGo("worker_auto_decommission", func() {
					a.executeDecommission()
				})
				return
			}
			if resp.StatusCode == http.StatusOK {
				// 心跳成功送达当前活跃的管理节点
				return
			}
		}
	}
	log.Printf("[Worker] 向管理节点 (%s) 发送心跳均未能成功响应", a.cfg.ManagerURL)
}

func (a *Agent) handleDecommission(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": "Worker 已收到下线注销指令，正在执行清理并停止服务",
	})

	model.SafeGo("worker_manual_decommission", func() {
		a.executeDecommission()
	})
}

func (a *Agent) executeDecommission() {
	a.mu.Lock()
	if a.isDecommissioned {
		a.mu.Unlock()
		return
	}
	a.isDecommissioned = true
	a.mu.Unlock()

	log.Printf("[Worker Agent] 收到集群注销指令，正在停用服务与注销守护进程...")

	// 1. 如果存在由 Manager 一键部署注册的 Systemd 服务，主动停止并禁用服务文件，防止 Systemd 自动拉起
	stopServiceCmd := fmt.Sprintf(`
		for svc in /etc/systemd/system/dist-log-worker-*.service /etc/systemd/system/dist-log-worker.service; do
			if [ -f "$svc" ]; then
				sname=$(basename "$svc")
				if grep -q "port=%d" "$svc" 2>/dev/null || grep -q "%s" "$svc" 2>/dev/null; then
					sudo -n systemctl stop "$sname" 2>/dev/null || systemctl stop "$sname" 2>/dev/null || true
					sudo -n systemctl disable "$sname" 2>/dev/null || systemctl disable "$sname" 2>/dev/null || true
					sudo -n rm -f "$svc" 2>/dev/null || rm -f "$svc" 2>/dev/null || true
					sudo -n systemctl daemon-reload 2>/dev/null || systemctl daemon-reload 2>/dev/null || true
				fi
			fi
		done
	`, a.cfg.Port, a.cfg.DataDir)
	_ = exec.Command("sh", "-c", stopServiceCmd).Run()

	// 2. 异步优雅停止 HTTP 服务并退出
	model.SafeGo("worker_shutdown_exit", func() {
		time.Sleep(500 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if a.server != nil {
			_ = a.server.Shutdown(ctx)
		}
		os.Exit(0)
	})
}

// ReportAlarm 业务组件向管理节点主动上报告警事件 (支持多 Manager 故障自动转移与防风暴消抖)
func (a *Agent) ReportAlarm(alarmType, severity, title, message string) {
	a.alarmMu.Lock()
	lastTime, exists := a.alarmCooldown[alarmType]
	if exists && time.Since(lastTime) < 30*time.Second {
		a.alarmMu.Unlock()
		return // 30秒内同类告警限频消抖
	}
	a.alarmCooldown[alarmType] = time.Now()
	a.alarmMu.Unlock()

	reqPayload := model.AlarmReportReq{
		NodeID:    a.nodeID,
		AlarmType: alarmType,
		Severity:  severity,
		Title:     title,
		Message:   message,
	}
	data, _ := json.Marshal(reqPayload)

	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/alarms/report", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				log.Printf("[Worker Alarm] 成功上报告警 [%s] 到管理节点 (%s): %s", alarmType, cleanURL, title)
				return
			}
		}
	}
	log.Printf("[Worker Alarm] 上报告警 [%s] 到管理节点失败: %s", alarmType, title)
}

// ResolveAlarm 向管理节点上报故障自愈，自动将 active 状态的告警标记为 resolved
func (a *Agent) ResolveAlarm(alarmType string) {
	reqPayload := model.AlarmReportReq{
		NodeID:    a.nodeID,
		AlarmType: alarmType,
		Action:    "resolve",
	}
	data, _ := json.Marshal(reqPayload)

	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/alarms/report", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
	}
}

// checkSelfHealth 检查业务组件健康状态，发现异常及时上报告警；恢复后自动触发自愈消警
func (a *Agent) checkSelfHealth(res model.SystemResource) {
	// 0. 专用物理存储盘挂载就绪状态检查与告警
	if a.cfg.DiskDev != "" || a.cfg.MountPoint != "" {
		if !a.isDiskReady() {
			a.ReportAlarm(
				model.AlarmTypeDiskReadOnly,
				model.SeverityCritical,
				fmt.Sprintf("专用存储磁盘 (%s) 尚未就绪或挂载失败", a.cfg.DiskDev),
				fmt.Sprintf("计算节点 %s 绑定物理磁盘 %s (挂载点: %s) 当前未挂载成功，容量上报置0并已暂停写入以保护系统盘", a.cfg.NodeName, a.cfg.DiskDev, a.cfg.MountPoint),
			)
		} else {
			// 磁盘恢复正常就绪挂载：触发自愈消警
			a.ResolveAlarm(model.AlarmTypeDiskReadOnly)
		}
	}

	// 1. 磁盘空间严重不足检测与自愈
	if res.DiskFreeMB > 0 {
		if res.DiskFreeMB < 1024 {
			a.ReportAlarm(
				model.AlarmTypeDiskFull,
				model.SeverityCritical,
				fmt.Sprintf("业务存储磁盘空间严重不足 (剩余 %d MB)", res.DiskFreeMB),
				fmt.Sprintf("计算节点 %s 存储目录 %s 可用空间仅剩 %d MB (< 1GB)，可能导致日志写入及解压失败，请尽快扩容或清理", a.cfg.NodeName, a.cfg.DataDir, res.DiskFreeMB),
			)
		} else if res.DiskFreeMB > 2048 {
			// 磁盘可用空间恢复至 2GB 以上，自动解除磁盘空间告急告警
			a.ResolveAlarm(model.AlarmTypeDiskFull)
		}
	}

	// 2. 存储挂载目录只读与 I/O 异常检测 (降频至 60s 且复用固定 marker 文件，避免频繁 create/unlink 冲击底层元数据服务 MDS)
	now := time.Now()
	if now.Sub(a.lastDiskCheck) >= 60*time.Second {
		a.lastDiskCheck = now
		markerFile := filepath.Join(a.cfg.DataDir, ".write_health.marker")
		f, err := os.OpenFile(markerFile, os.O_WRONLY|os.O_CREATE, 0644)
		if err != nil {
			a.ReportAlarm(
				model.AlarmTypeDiskReadOnly,
				model.SeverityCritical,
				"业务存储文件系统发生只读或 I/O 写入故障",
				fmt.Sprintf("计算节点 %s 存储目录 %s 无法打开/创建测试标记: %v，可能硬盘损坏或被内核置为只读模式", a.cfg.NodeName, a.cfg.DataDir, err),
			)
		} else {
			if _, wErr := f.WriteAt([]byte("ok\n"), 0); wErr != nil {
				a.ReportAlarm(
					model.AlarmTypeDiskReadOnly,
					model.SeverityCritical,
					"业务存储文件系统发生只读或 I/O 写入故障",
					fmt.Sprintf("计算节点 %s 存储目录 %s 无法写入测试标记: %v", a.cfg.NodeName, a.cfg.DataDir, wErr),
				)
			} else {
				// 磁盘写入正常：触发自愈消警，自动消除可能残留的 DISK_READONLY 故障告警
				a.ResolveAlarm(model.AlarmTypeDiskReadOnly)
			}
			_ = f.Close()
		}
	}

	// 3. 内存超高使用率检测与自愈
	if res.MemTotalMB > 0 {
		usageRatio := float64(res.MemUsedMB) / float64(res.MemTotalMB)
		if usageRatio > 0.92 {
			a.ReportAlarm(
				model.AlarmTypeHighMemory,
				model.SeverityWarning,
				fmt.Sprintf("业务节点内存占用过高 (%.1f%%)", usageRatio*100),
				fmt.Sprintf("计算节点 %s 当前内存已使用 %d MB / %d MB (%.1f%%)，面临 OOM 风险", a.cfg.NodeName, res.MemUsedMB, res.MemTotalMB, usageRatio*100),
			)
		} else if usageRatio < 0.80 {
			// 内存使用率回落至 80% 以下，自动解除高内存告警
			a.ResolveAlarm(model.AlarmTypeHighMemory)
		}
	}
}

// collectSystemResource 纯 Go 读取 Linux /proc 系统硬件及状态指标
func (a *Agent) collectSystemResource() model.SystemResource {
	res := model.SystemResource{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	// 磁盘空间 (采集总容量、已用容量、可用容量与使用率)
	// 防穿透防护：若配置了专用物理存储盘但当前未处于就绪挂载状态，容量置 0，严禁穿透采集宿主机系统根分区
	if (a.cfg.DiskDev != "" || a.cfg.MountPoint != "") && !a.isDiskReady() {
		res.DiskTotalMB = 0
		res.DiskUsedMB = 0
		res.DiskFreeMB = 0
		res.DiskUsedPercent = 0
	} else {
		totalBytes, usedBytes, freeBytes, err := getDiskCapacity(a.cfg.DataDir)
		if err == nil {
			totalMB := totalBytes / (1024 * 1024)
			freeMB := freeBytes / (1024 * 1024)
			usedMB := usedBytes / (1024 * 1024)
			res.DiskTotalMB = totalMB
			res.DiskUsedMB = usedMB
			res.DiskFreeMB = freeMB
			if totalMB > 0 {
				res.DiskUsedPercent = float64(usedMB) / float64(totalMB) * 100
			}
		}
	}

	// 内存读取 /proc/meminfo
	if memData, err := os.ReadFile("/proc/meminfo"); err == nil {
		lines := strings.Split(string(memData), "\n")
		var totalKB, freeKB, buffersKB, cachedKB int64
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				val, _ := strconv.ParseInt(fields[1], 10, 64)
				switch fields[0] {
				case "MemTotal:":
					totalKB = val
				case "MemFree:":
					freeKB = val
				case "Buffers:":
					buffersKB = val
				case "Cached:":
					cachedKB = val
				}
			}
		}
		res.MemTotalMB = totalKB / 1024
		usedKB := totalKB - freeKB - buffersKB - cachedKB
		if usedKB < 0 {
			usedKB = 0
		}
		res.MemUsedMB = usedKB / 1024
	}

	// CPU 利用率估算 (读取 /proc/loadavg 1分钟负载折算百分比)
	res.CPUPercent = readCPULoadPercent()
	return res
}

// readCPULoadPercent 读取 Linux /proc/loadavg 计算真实的活跃 CPU 百分比
func readCPULoadPercent() float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0.0
	}
	fields := strings.Fields(string(data))
	if len(fields) > 0 {
		if load1, err := strconv.ParseFloat(fields[0], 64); err == nil {
			numCPU := float64(runtime.NumCPU())
			if numCPU <= 0 {
				numCPU = 1.0
			}
			pct := (load1 / numCPU) * 100.0
			if pct > 100.0 {
				pct = 100.0
			}
			if pct < 0.0 {
				pct = 0.0
			}
			return pct
		}
	}
	return 0.0
}

// ChartExecReq Worker 接收来自 Manager 的图表解析调度请求
type ChartExecReq struct {
	ExtractPath          string                 `json:"extract_path"`
	FilePath             string                 `json:"file_path"`
	Rule                 *model.ChartScriptRule `json:"rule"`
	TargetGroup          string                 `json:"target_group,omitempty"`
	StartTime            string                 `json:"start_time,omitempty"`
	EndTime              string                 `json:"end_time,omitempty"`
	MaxPoints            int                    `json:"max_points,omitempty"`
	BucketCount          int                    `json:"bucket_count,omitempty"`
	CoreDrilldown        string                 `json:"core_drilldown,omitempty"`
	ViewMode             string                 `json:"view_mode,omitempty"`
	MetricDimension      string                 `json:"metric_dimension,omitempty"`
	DeviceExcludePattern string                 `json:"device_exclude_pattern,omitempty"`
	DeviceIncludePattern string                 `json:"device_include_pattern,omitempty"`
}

// handleChartExecute 执行客户自定义图表解析脚本并进行降采样与突变识别
func (a *Agent) handleChartExecute(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 方法", http.StatusMethodNotAllowed)
		return
	}

	var req ChartExecReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.ExtractPath == "" || req.FilePath == "" || req.Rule == nil {
		http.Error(w, "缺少必要参数: extract_path, file_path 或 rule", http.StatusBadRequest)
		return
	}

	fullPath, err := a.isSafeStoragePath(req.ExtractPath, req.FilePath)
	if err != nil {
		http.Error(w, "非法访问路径: "+err.Error(), http.StatusForbidden)
		return
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScriptWithOptions(r.Context(), req.Rule, fullPath, ChartEngineOptions{
		TargetGroup:          req.TargetGroup,
		StartTime:            req.StartTime,
		EndTime:              req.EndTime,
		MaxPoints:            req.MaxPoints,
		BucketCount:          req.BucketCount,
		CoreDrilldown:        req.CoreDrilldown,
		ViewMode:             req.ViewMode,
		MetricDimension:      req.MetricDimension,
		DeviceExcludePattern: req.DeviceExcludePattern,
		DeviceIncludePattern: req.DeviceIncludePattern,
	})
	if err != nil {
		http.Error(w, "图表解析执行失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (a *Agent) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	// 限制二进制上传大小，最大 300MB
	r.Body = http.MaxBytesReader(w, r.Body, 300<<20)

	// 获取 Worker 本地安装二进制路径
	currentBin := getWorkerInstallBinPath()
	binDir := filepath.Dir(currentBin)
	_ = os.MkdirAll(binDir, 0755)

	tmpBin := filepath.Join(binDir, fmt.Sprintf(".dist-log-analyzer.worker_upgrade.%d", time.Now().UnixNano()))
	outFile, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		http.Error(w, fmt.Sprintf("创建临时升级文件失败: %v", err), http.StatusInternalServerError)
		return
	}

	_, err = io.Copy(outFile, r.Body)
	_ = outFile.Close()
	if err != nil {
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("写入升级程序失败: %v", err), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(tmpBin, 0755)

	// 探针自检新二进制合法性
	testCmd := exec.Command(tmpBin, "--help")
	if out, testErr := testCmd.CombinedOutput(); testErr != nil {
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("新版本程序架构兼容性预检失败: %v, 输出: %s", testErr, string(out)), http.StatusBadRequest)
		return
	}

	// 备份旧版本
	binBak := currentBin + ".bak"
	if _, err := os.Stat(currentBin); err == nil {
		_ = os.Rename(currentBin, binBak)
	}

	// 原子替换为新版本
	if err := os.Rename(tmpBin, currentBin); err != nil {
		if _, statErr := os.Stat(binBak); statErr == nil {
			_ = os.Rename(binBak, currentBin)
		}
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("原子覆盖新版本程序失败: %v", err), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(currentBin, 0755)

	log.Printf("[Worker Agent] 节点 %s 成功接收并升级了主程序二进制 (目标: %s)，准备平滑重启", a.nodeID, currentBin)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":      "ok",
		"message":     fmt.Sprintf("Worker 节点 %s 主程序替换成功，即将平滑热重启", a.nodeID),
		"backup_file": binBak,
	})

	// 异步延迟 500ms 触发平滑重启，让 HTTP 响应顺利完成交付
	model.SafeGo("worker_restart_service", func() {
		time.Sleep(500 * time.Millisecond)
		a.restartWorkerService()
	})
}

func (a *Agent) restartWorkerService() {
	// 若当前处于测试环境 (go test)，禁止触发实际服务重启或进程退出
	if strings.Contains(os.Args[0], ".test") || flag.Lookup("test.v") != nil {
		log.Printf("[Worker Agent] 当前处于单元测试环境，跳过真实服务重启")
		return
	}

	// 1. 先探测是否处于真实活跃且运行中的 systemd 环境
	systemdActive := false
	if _, err := exec.LookPath("systemctl"); err == nil {
		if checkOut, checkErr := exec.Command("systemctl", "is-system-running").CombinedOutput(); checkErr == nil {
			systemdActive = true
		} else {
			str := string(checkOut)
			if strings.Contains(str, "running") || strings.Contains(str, "degraded") {
				systemdActive = true
			}
		}
	}

	if systemdActive {
		// 收集所有匹配的 Worker 服务清单，优先重启当前专属磁盘服务
		var targetServices []string
		diskName := ""
		if a.cfg.DiskDev != "" {
			diskName = filepath.Base(a.cfg.DiskDev)
		}
		if diskName != "" {
			targetServices = append(targetServices, fmt.Sprintf("dist-log-worker-%s.service", diskName))
		}

		out, _ := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--no-pager").Output()
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "dist-log-worker") {
				fields := strings.Fields(line)
				for _, f := range fields {
					if strings.HasSuffix(f, ".service") && strings.Contains(f, "dist-log-worker") {
						targetServices = append(targetServices, f)
						break
					}
				}
			}
		}
		targetServices = append(targetServices, "dist-log-worker.service")

		restarted := false
		for _, svc := range targetServices {
			if err := exec.Command("systemctl", "restart", svc).Run(); err == nil {
				log.Printf("[Worker Agent] 成功通过 systemctl 重启服务: %s", svc)
				restarted = true
			}
		}
		if restarted {
			return
		}
	}

	// 2. 兜底平滑自重启保障 (非 systemd / 容器 / 脚本直接启动场景)
	log.Printf("[Worker Agent] 未检测到活跃 systemd 守护服务或 systemctl 重启未生效，执行原地自重启...")

	currentBin := getWorkerInstallBinPath()
	cmdArgs := os.Args
	if cmdlineBytes, err := os.ReadFile("/proc/self/cmdline"); err == nil {
		parts := strings.Split(string(cmdlineBytes), "\x00")
		var cleanArgs []string
		for _, p := range parts {
			if p != "" {
				cleanArgs = append(cleanArgs, p)
			}
		}
		if len(cleanArgs) > 0 {
			cmdArgs = cleanArgs
		}
	}

	// 优雅关闭当前老 HTTP 服务器释放端口
	if a.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = a.server.Shutdown(ctx)
		cancel()
	}

	// 在独立进程组中拉起新版本二进制
	newCmd := exec.Command(currentBin, cmdArgs[1:]...)
	newCmd.Env = os.Environ()
	newCmd.Stdout = os.Stdout
	newCmd.Stderr = os.Stderr
	setDetachedProcGroup(newCmd)
	if err := newCmd.Start(); err == nil {
		log.Printf("[Worker Agent] 成功平滑拉起新版本 Worker 进程 (PID: %d)，旧进程退出", newCmd.Process.Pid)
		os.Exit(0)
	} else {
		log.Printf("[Worker Agent] 原地拉起新进程失败: %v，尝试退出当前进程由守护程序拉起", err)
		os.Exit(0)
	}
}

func getWorkerInstallBinPath() string {
	candidates := []string{
		"/opt/dist-log-analyzer/bin/dist-log-analyzer",
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dist-log-analyzer", "bin", "dist-log-analyzer"))
	}
	if currentExec, err := os.Executable(); err == nil {
		candidates = append([]string{currentExec}, candidates...)
	}

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "/opt/dist-log-analyzer/bin/dist-log-analyzer"
}

// handleLogs 获取 Worker 实例的实时运行日志（支持 systemd journal 与本地日志文件）
func (a *Agent) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}

	linesStr := r.URL.Query().Get("lines")
	lines := 200
	if n, err := strconv.Atoi(linesStr); err == nil && n > 0 {
		if n > 2000 {
			n = 2000
		}
		lines = n
	}

	diskName := ""
	if a.cfg.DiskDev != "" {
		diskName = filepath.Base(a.cfg.DiskDev)
	}

	var logs strings.Builder

	// 1. 优先尝试从 systemd journal 获取精准专属服务日志
	svcCandidates := []string{}
	if diskName != "" {
		svcCandidates = append(svcCandidates, fmt.Sprintf("dist-log-worker-%s.service", diskName))
	}
	svcCandidates = append(svcCandidates, "dist-log-worker.service")

	journalFound := false
	for _, svc := range svcCandidates {
		out, err := exec.Command("journalctl", "-u", svc, "-n", strconv.Itoa(lines), "--no-pager").Output()
		if err == nil && len(bytes.TrimSpace(out)) > 0 {
			logs.WriteString(fmt.Sprintf("# [Systemd Service: %s] 最近 %d 行运行日志:\n", svc, lines))
			logs.Write(out)
			journalFound = true
			break
		}
	}

	// 2. 若未从 journalctl 采集到，则从本地日志目录回退读取
	if !journalFound {
		logDirs := []string{
			filepath.Join(filepath.Dir(a.cfg.DataDir), "logs"),
			"/opt/dist-log-worker/logs",
			"/opt/dist-log-analyzer/logs",
			"./logs",
		}

		fileCandidates := []string{}
		if diskName != "" {
			fileCandidates = append(fileCandidates, fmt.Sprintf("worker-%s.log", diskName))
		}
		fileCandidates = append(fileCandidates, "worker.log", "install.log")

		var targetLogFile string
		for _, dir := range logDirs {
			for _, fn := range fileCandidates {
				fp := filepath.Join(dir, fn)
				if fi, err := os.Stat(fp); err == nil && !fi.IsDir() {
					targetLogFile = fp
					break
				}
			}
			if targetLogFile != "" {
				break
			}
		}

		if targetLogFile != "" {
			out, err := exec.Command("tail", "-n", strconv.Itoa(lines), targetLogFile).Output()
			if err == nil {
				logs.WriteString(fmt.Sprintf("# [Log File: %s] 最近 %d 行日志:\n", targetLogFile, lines))
				logs.Write(out)
			} else {
				logs.WriteString(fmt.Sprintf("读取日志文件失败: %v\n", err))
			}
		} else {
			logs.WriteString(fmt.Sprintf("当前节点未检测到 systemd 守护日志或专属日志文件 (Node: %s, 端口: %d, 磁盘: %s)\n",
				a.cfg.NodeName, a.cfg.Port, a.cfg.DiskDev))
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(logs.String()))
}

// handleWorkerToolSync 接收管理节点推送分发的集群工具程序
func (a *Agent) handleWorkerToolSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	// 限制单个工具文件上传最大 300MB
	r.Body = http.MaxBytesReader(w, r.Body, 300<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, "解析上传数据失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	fileName := strings.TrimSpace(r.FormValue("filename"))
	expectedHash := strings.TrimSpace(r.FormValue("file_hash"))
	if expectedHash == "" {
		expectedHash = strings.TrimSpace(r.FormValue("sha256"))
	}
	file, header, err := r.FormFile("tool_file")
	if err != nil {
		file, header, err = r.FormFile("file")
	}
	if err != nil {
		http.Error(w, "未获取到工具二进制文件: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	if fileName == "" && header != nil {
		fileName = header.Filename
	}
	fileName = strings.TrimSpace(fileName)

	// 安全校验文件名
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, fmt.Sprintf("非法或系统保留工具文件名: %s", fileName), http.StatusBadRequest)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		http.Error(w, "创建工具目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetPath := filepath.Join(toolsDir, fileName)
	if !model.IsSafeSubpath(toolsDir, targetPath) {
		http.Error(w, "非法目标存储路径", http.StatusBadRequest)
		return
	}

	tmpPath := targetPath + fmt.Sprintf(".sync_tmp_%d", time.Now().UnixNano())
	outFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		http.Error(w, "创建临时写入文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	hasher := sha256.New()
	writer := io.MultiWriter(outFile, hasher)
	written, err := io.Copy(writer, file)
	_ = outFile.Close()

	if err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "写入文件内容失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if expectedHash != "" && !strings.EqualFold(expectedHash, actualHash) {
		_ = os.Remove(tmpPath)
		http.Error(w, fmt.Sprintf("SHA256 哈希校验不匹配 (预期: %s, 实际: %s)", expectedHash, actualHash), http.StatusBadRequest)
		return
	}

	_ = os.Chmod(tmpPath, 0755)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "原子更新工具程序失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[Worker Tool] 成功同步工具程序: %s (大小: %d 字节, SHA256: %s, 路径: %s)", fileName, written, actualHash, targetPath)

	// 异步级联同步至同机兄弟磁盘实例的 tools/bin (如 /data/dist-log-storage/disk-*/data/tools/bin)
	model.SafeGo("worker_tool_sibling_sync", func() {
		syncToolToSiblingDisks(a.cfg.DataDir, fileName, targetPath)
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "ok",
		"filename":  fileName,
		"file_size": written,
		"file_hash": actualHash,
		"path":      targetPath,
	})
}

// syncToolToSiblingDisks 在多磁盘实例物理机部署场景下，将工具程序自动复制/硬链接至同机其他兄弟磁盘实例的 tools/bin
func syncToolToSiblingDisks(currentDataDir, fileName, srcPath string) {
	if currentDataDir == "" || fileName == "" || srcPath == "" {
		return
	}
	curr := currentDataDir
	for i := 0; i < 4; i++ {
		parent := filepath.Dir(curr)
		if parent == curr || parent == "/" || parent == "." {
			break
		}
		if entries, err := os.ReadDir(parent); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				name := entry.Name()
				for _, sub := range []string{
					filepath.Join(parent, name, "data", "tools", "bin"),
					filepath.Join(parent, name, "tools", "bin"),
				} {
					if sub == filepath.Dir(srcPath) {
						continue
					}
					if strings.HasPrefix(name, "disk-") || strings.HasPrefix(name, "worker-") {
						_ = os.MkdirAll(sub, 0755)
						destPath := filepath.Join(sub, fileName)
						if lErr := os.Link(srcPath, destPath); lErr != nil {
							if data, rErr := os.ReadFile(srcPath); rErr == nil {
								_ = os.WriteFile(destPath, data, 0755)
							}
						}
					}
				}
			}
		}
		curr = parent
	}
}

// cleanToolFromSiblingDisks 从同机兄弟磁盘中级联移除工具文件
func cleanToolFromSiblingDisks(currentDataDir, fileName string) {
	if currentDataDir == "" || fileName == "" {
		return
	}
	curr := currentDataDir
	for i := 0; i < 4; i++ {
		parent := filepath.Dir(curr)
		if parent == curr || parent == "/" || parent == "." {
			break
		}
		if entries, err := os.ReadDir(parent); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				name := entry.Name()
				if strings.HasPrefix(name, "disk-") || strings.HasPrefix(name, "worker-") {
					_ = os.Remove(filepath.Join(parent, name, "data", "tools", "bin", fileName))
					_ = os.Remove(filepath.Join(parent, name, "tools", "bin", fileName))
				}
			}
		}
		curr = parent
	}
}

// handleWorkerToolItem 处理单个工具程序的操作 (DELETE/GET)
func (a *Agent) handleWorkerToolItem(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	fileName := strings.TrimPrefix(r.URL.Path, "/api/worker/tools/")
	fileName = strings.TrimSpace(fileName)
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, "非法工具文件名", http.StatusBadRequest)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	targetPath := filepath.Join(toolsDir, fileName)
	if !model.IsSafeSubpath(toolsDir, targetPath) {
		http.Error(w, "非法路径", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		_ = os.Remove(targetPath)
		cleanToolFromSiblingDisks(a.cfg.DataDir, fileName)
		log.Printf("[Worker Tool] 成功移除工具程序: %s", fileName)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "deleted"})
	case http.MethodGet:
		fi, err := os.Stat(targetPath)
		if err != nil {
			http.Error(w, "工具程序未找到", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"filename":  fileName,
			"file_size": fi.Size(),
			"mod_time":  fi.ModTime(),
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleWorkerTools 列出 Worker 节点本地已有工具清单
func (a *Agent) handleWorkerTools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	var list []map[string]interface{}
	entries, err := os.ReadDir(toolsDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			list = append(list, map[string]interface{}{
				"filename":  e.Name(),
				"file_size": info.Size(),
				"mod_time":  info.ModTime(),
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

func (a *Agent) handleVersionIdentify(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ExtractDir   string                       `json:"extract_dir"`
		VersionRules []*model.SoftwareVersionRule `json:"version_rules"`
		Category     string                       `json:"category"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.ExtractDir) == "" {
		http.Error(w, "extract_dir is required", http.StatusBadRequest)
		return
	}
	var files []*model.LogFileItem
	err := filepath.WalkDir(req.ExtractDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		rel, rErr := filepath.Rel(req.ExtractDir, p)
		if rErr != nil || rel == "." {
			return nil
		}
		files = append(files, &model.LogFileItem{
			RelativePath: filepath.ToSlash(rel),
			IsDirectory:  d.IsDir(),
		})
		return nil
	})
	if err != nil {
		http.Error(w, fmt.Sprintf("扫描解压目录失败: %v", err), http.StatusInternalServerError)
		return
	}
	var primary string
	var detected []model.DetectedSoftwareVersion
	if strings.TrimSpace(req.Category) != "" {
		primary, detected = IdentifyArchiveVersionsForService(r.Context(), req.ExtractDir, files, req.VersionRules, req.Category)
	} else {
		primary, detected = IdentifyArchiveVersions(r.Context(), req.ExtractDir, files, req.VersionRules)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"software_version":  primary,
		"detected_versions": detected,
	})
}
