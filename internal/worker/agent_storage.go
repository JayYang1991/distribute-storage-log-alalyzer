package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
)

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
	if !a.isDiskReady() {
		http.Error(w, fmt.Sprintf("存储磁盘 (%s) 尚未就绪，暂不接受写入", a.cfg.DiskDev), http.StatusServiceUnavailable)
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
	if model.IsInternalIndexFile(req.FilePath) || model.IsChatContextMedia(req.FilePath) {
		http.Error(w, "系统内部索引或群聊图片文件禁止直接扫描", http.StatusForbidden)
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
