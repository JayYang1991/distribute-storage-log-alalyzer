package worker

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
)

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
		relSlash := filepath.ToSlash(rel)
		if model.IsChatContextMedia(relSlash) {
			return nil
		}
		files = append(files, &model.LogFileItem{
			RelativePath: relSlash,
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
