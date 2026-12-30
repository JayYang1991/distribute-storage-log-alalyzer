package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

type workerUploadResult struct {
	Status                   string                          `json:"status"`
	ArchiveID                string                          `json:"archive_id"`
	Category                 string                          `json:"category,omitempty"`
	Files                    []*model.LogFileItem            `json:"files,omitempty"`
	TotalLines               int64                           `json:"total_lines,omitempty"`
	ExtractPath              string                          `json:"extract_path"`
	Report                   *model.DiagnosisReport          `json:"report,omitempty"`
	AppliedExtractScriptID   string                          `json:"applied_extract_script_id,omitempty"`
	AppliedExtractScriptName string                          `json:"applied_extract_script_name,omitempty"`
	SoftwareVersion          string                          `json:"software_version,omitempty"`
	DetectedVersions         []model.DetectedSoftwareVersion `json:"detected_versions,omitempty"`
}

func hasManualSoftwareVersion(archive *model.LogArchive) bool {
	return archive != nil && archive.SoftwareVersionSource == "manual" && strings.TrimSpace(archive.SoftwareVersion) != ""
}

func (s *Server) forwardUploadToWorker(node *model.Node, file io.Reader, filename string, archiveID, username, userID string, rulesList []*model.Rule, noiseRules []model.AINoiseRule, customPrefixes []string, skipVersionDetect bool) (*workerUploadResult, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	rulesData, _ := json.Marshal(rulesList)
	noiseData, _ := json.Marshal(noiseRules)
	categories, _ := s.store.ListCategories()
	categoriesData, _ := json.Marshal(categories)
	extractRules, _ := s.store.ListExtractScripts()
	extractRulesData, _ := json.Marshal(extractRules)
	var versionRules []*model.SoftwareVersionRule
	var versionRulesData []byte
	if !skipVersionDetect {
		versionRules, _ = s.store.ListVersionRules()
		versionRulesData, _ = json.Marshal(versionRules)
	}

	go func() {
		var copyErr error
		defer func() {
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
			} else {
				_ = pw.Close()
			}
		}()

		if err := mw.WriteField("archive_id", archiveID); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("username", username); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("user_id", userID); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("rules", string(rulesData)); err != nil {
			copyErr = err
			return
		}
		if len(noiseRules) > 0 {
			if err := mw.WriteField("noise_rules", string(noiseData)); err != nil {
				copyErr = err
				return
			}
		}
		if len(categories) > 0 {
			if err := mw.WriteField("categories", string(categoriesData)); err != nil {
				copyErr = err
				return
			}
		}
		if len(extractRules) > 0 {
			if err := mw.WriteField("extract_rules", string(extractRulesData)); err != nil {
				copyErr = err
				return
			}
		}
		if skipVersionDetect {
			if err := mw.WriteField("skip_version_detect", "true"); err != nil {
				copyErr = err
				return
			}
		} else if len(versionRules) > 0 {
			if err := mw.WriteField("version_rules", string(versionRulesData)); err != nil {
				copyErr = err
				return
			}
		}
		if len(customPrefixes) > 0 {
			if err := mw.WriteField("custom_prefixes", strings.Join(customPrefixes, ",")); err != nil {
				copyErr = err
				return
			}
		}

		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			copyErr = err
			return
		}

		// 64KB 流式传输缓冲区，避免大文件占用堆内存
		buf := make([]byte, 64*1024)
		if _, copyErr = io.CopyBuffer(part, file, buf); copyErr != nil {
			return
		}
		copyErr = mw.Close()
	}()

	url := fmt.Sprintf("http://%s:%d/api/worker/storage/upload", node.IP, node.Port)
	req, err := http.NewRequest(http.MethodPost, url, pr)
	if err != nil {
		_ = pr.Close()
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("worker 存储失败 (%d): %s", resp.StatusCode, string(body))
	}

	var res workerUploadResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Server) forwardAppendToWorker(node *model.Node, headers []*multipart.FileHeader, archive *model.LogArchive, operator string, rulesList []*model.Rule, noiseRules []model.AINoiseRule) error {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	rulesData, _ := json.Marshal(rulesList)
	noiseData, _ := json.Marshal(noiseRules)
	categories, _ := s.store.ListCategories()
	categoriesData, _ := json.Marshal(categories)
	extractRules, _ := s.store.ListExtractScripts()
	extractRulesData, _ := json.Marshal(extractRules)
	customPrefixesData, _ := json.Marshal(archive.CustomMergePrefixes)

	go func() {
		var copyErr error
		defer func() {
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
			} else {
				_ = pw.Close()
			}
		}()

		fields := map[string]string{
			"archive_id":        archive.ID,
			"username":          archive.Username,
			"user_id":           archive.UserID,
			"existing_filename": archive.Filename,
			"operator":          operator,
			"rules":             string(rulesData),
		}
		if len(noiseRules) > 0 {
			fields["noise_rules"] = string(noiseData)
		}
		if len(categories) > 0 {
			fields["categories"] = string(categoriesData)
		}
		if len(extractRules) > 0 {
			fields["extract_rules"] = string(extractRulesData)
		}
		if len(archive.CustomMergePrefixes) > 0 {
			fields["custom_prefixes"] = string(customPrefixesData)
		}
		for k, v := range fields {
			if err := mw.WriteField(k, v); err != nil {
				copyErr = err
				return
			}
		}

		buf := make([]byte, 64*1024)
		for _, fh := range headers {
			f, oErr := fh.Open()
			if oErr != nil {
				copyErr = oErr
				return
			}
			part, pErr := mw.CreateFormFile("files", model.NormalizeFilename(fh.Filename))
			if pErr != nil {
				_ = f.Close()
				copyErr = pErr
				return
			}
			_, cErr := io.CopyBuffer(part, f, buf)
			_ = f.Close()
			if cErr != nil {
				copyErr = cErr
				return
			}
		}
		copyErr = mw.Close()
	}()

	targetURL := fmt.Sprintf("http://%s:%d/api/worker/storage/append", node.IP, node.Port)
	req, err := http.NewRequest(http.MethodPost, targetURL, pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("worker 追加合并失败 (%d): %s", resp.StatusCode, string(body))
	}
	return nil
}

func (s *Server) handleAppendArchive(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive) {
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式无权追加日志包", http.StatusForbidden)
		return
	}
	if !currentUser.HasPermission(model.PermArchiveUpload) {
		http.Error(w, "缺少上传日志权限 (archive:upload)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if archive.Status == "extracting" || archive.Status == "merging" || archive.RepackStatus == "running" {
		http.Error(w, "当前归档正在解压或合并中，请稍后再试", http.StatusConflict)
		return
	}

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, fmt.Sprintf("追加文件解析失败: %v", err), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	var uploadedHeaders []*multipart.FileHeader
	if r.MultipartForm != nil {
		if headers, ok := r.MultipartForm.File["files"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		} else if headers, ok := r.MultipartForm.File["file"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		}
	}
	if len(uploadedHeaders) == 0 {
		http.Error(w, "请选择需要追加的日志文件压缩包", http.StatusBadRequest)
		return
	}

	var totalAddedSize int64
	for _, fh := range uploadedHeaders {
		totalAddedSize += fh.Size
	}
	if err := s.store.CheckUserQuota(currentUser.Username, totalAddedSize); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}

	var targetNode *model.Node
	if archive.StorageNodeID != "" && archive.StorageNodeID != "manager_primary" {
		if n, nErr := s.store.GetNode(archive.StorageNodeID); nErr == nil && n != nil && n.Status == "online" {
			targetNode = n
		} else if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 {
			targetNode = &model.Node{
				ID:   archive.StorageNodeID,
				Name: archive.StorageNodeName,
				IP:   archive.StorageNodeIP,
				Port: archive.StorageNodePort,
			}
		}
	}
	if targetNode == nil {
		s.recordSystemLog("WARN", "archive", "manager", fmt.Sprintf("归档追加失败（节点离线）: archive=%s node=%s", archive.ID, archive.StorageNodeID), "")
		http.Error(w, "原归档所在业务节点当前离线或不可达，无法追加合并", http.StatusServiceUnavailable)
		return
	}

	prevStatus := archive.Status
	archive.Status = "merging"
	archive.ErrorMsg = ""
	archive.ExtractStartTime = time.Now()
	if err := s.store.SaveArchive(archive); err != nil {
		s.recordSystemLog("ERROR", "store", "manager", fmt.Sprintf("归档追加更新状态失败: archive=%s err=%v", archive.ID, err), "")
		http.Error(w, fmt.Sprintf("更新归档状态失败: %v", err), http.StatusInternalServerError)
		return
	}

	rulesList, _ := s.store.ListRules()
	noiseRules, _ := s.store.GetAINoiseRules()
	if err := s.forwardAppendToWorker(targetNode, uploadedHeaders, archive, currentUser.Username, rulesList, noiseRules); err != nil {
		s.recordSystemLog("ERROR", "archive", "worker:"+targetNode.ID, fmt.Sprintf("向 Worker 追加归档失败: archive=%s err=%v", archive.ID, err), "")
		archive.Status = prevStatus
		archive.ErrorMsg = err.Error()
		if saveErr := s.store.SaveArchive(archive); saveErr != nil {
			s.recordSystemLog("ERROR", "store", "manager", fmt.Sprintf("回滚归档状态失败: archive=%s err=%v", archive.ID, saveErr), "")
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	s.RecordAuditLog(r, currentUser, "archive", "append", archive.ID, archive.Filename,
		fmt.Sprintf("向归档包 %s 追加合并 %d 个压缩包", archive.Filename, len(uploadedHeaders)),
		"success", "", 0)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

func (s *Server) handleClusterArchiveCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		s.recordSystemLog("WARN", "cluster", "manager", fmt.Sprintf("归档回调集群 Token 校验失败 ip=%s", getClientIP(r)), "")
		http.Error(w, "集群通信 Token 验证失败", http.StatusUnauthorized)
		return
	}

	var req model.ArchiveCallbackReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.recordSystemLog("ERROR", "archive", "manager", fmt.Sprintf("归档回调请求解析失败: %v", err), "")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		s.recordSystemLog("WARN", "archive", "manager", fmt.Sprintf("归档回调未找到归档记录: archive=%s", req.ArchiveID), "")
		http.Error(w, "归档包记录未找到", http.StatusNotFound)
		return
	}

	archive.Status = req.Status
	archive.ErrorMsg = req.ErrorMsg
	if req.Status == "error" || req.Status == "failed" {
		s.recordSystemLog("ERROR", "archive", "worker:"+archive.StorageNodeID, fmt.Sprintf("归档处理失败: archive=%s name=%s err=%s", archive.ID, archive.Filename, req.ErrorMsg), "")
	}
	if req.Category != "" {
		archive.Category = req.Category
	} else if req.Report != nil && req.Report.Category != "" {
		archive.Category = req.Report.Category
	}
	if req.DiagnoseStatus != "" {
		archive.DiagnoseStatus = req.DiagnoseStatus
	}
	if req.Size > 0 {
		archive.Size = req.Size
	}
	if req.RepackStatus != "" {
		archive.RepackStatus = req.RepackStatus
	}
	if req.AppendRecord != nil {
		dup := false
		for _, rec := range archive.MergeHistory {
			if rec.AppendID == req.AppendRecord.AppendID {
				dup = true
				break
			}
		}
		if !dup {
			if archive.Revision <= 0 {
				archive.Revision = 2
			} else {
				archive.Revision++
			}
			archive.MergeHistory = append(archive.MergeHistory, *req.AppendRecord)
		}
	}
	if req.Status == "ready" {
		if req.FileCount > 0 {
			archive.FileCount = req.FileCount
		}
		if req.TotalLines > 0 {
			archive.TotalLines = req.TotalLines
		}
		archive.FinishTime = time.Now()
		if req.ExtractPath != "" {
			archive.ExtractPath = req.ExtractPath
		}
		if req.AppliedExtractScriptID != "" {
			archive.AppliedExtractScriptID = req.AppliedExtractScriptID
			archive.AppliedExtractScriptName = req.AppliedExtractScriptName
		}
		if len(req.DetectedVersions) > 0 {
			archive.DetectedVersions = req.DetectedVersions
		}
		if archive.SoftwareVersionSource != "manual" && req.SoftwareVersion != "" {
			archive.SoftwareVersion = req.SoftwareVersion
			archive.SoftwareVersionSource = "auto"
		}
	}

	if req.Report != nil {
		archive.HasReport = true
		archive.DiagnoseStatus = "completed"
		if err := s.store.SaveReport(req.Report); err != nil {
			s.recordSystemLog("ERROR", "store", "manager", fmt.Sprintf("保存归档诊断报告失败: archive=%s err=%v", archive.ID, err), "")
		}
	} else if archive.DiagnoseStatus == "" {
		archive.DiagnoseStatus = "running"
	}

	if err := s.store.SaveArchive(archive); err != nil {
		s.recordSystemLog("ERROR", "store", "manager", fmt.Sprintf("归档回调保存归档状态失败: archive=%s err=%v", archive.ID, err), "")
		http.Error(w, fmt.Sprintf("保存归档状态失败: %v", err), http.StatusInternalServerError)
		return
	}
	s.notifyArchiveReady(archive.ID)
	if archive.Status == "ready" || archive.Status == "failed" || archive.Status == "error" {
		s.onChatPipelineArchiveReady(archive)
	}
	if req.Report != nil {
		s.maybePublishChatArchivePrecheckAlert(archive, req.Report)
	}

	log.Printf("[Manager Callback] 归档包 %s 状态已成功更新为 %s (总行数: %d, 文件数: %d)",
		archive.ID, archive.Status, archive.TotalLines, archive.FileCount)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok"})
}

func (s *Server) handleUploadArchive(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	s.handleUploadArchiveForUser(w, r, currentUser, false, false)
}

func (s *Server) handleUploadArchiveForUser(w http.ResponseWriter, r *http.Request, currentUser *model.User, autoGenerateTag bool, jsonErrors bool) {
	writeErr := func(status int, code, msg string) {
		if jsonErrors {
			writeAgentJSON(w, status, map[string]string{"code": code, "error": msg})
			return
		}
		http.Error(w, msg, status)
	}
	if currentUser == nil || currentUser.Status != "active" {
		writeErr(http.StatusUnauthorized, "unauthorized", "无效的用户凭据")
		return
	}
	if currentUser.Role == "guest" {
		writeErr(http.StatusForbidden, "forbidden", "访客模式无权上传日志包")
		return
	}
	if !currentUser.HasPermission(model.PermArchiveUpload) {
		writeErr(http.StatusForbidden, "forbidden", "缺少上传日志权限 (archive:upload)")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	// 限制内存缓冲上限为 32MB，超出部分自动流式落入安全临时文件，杜绝大文件并发上传导致 OOM 崩溃
	err := r.ParseMultipartForm(32 << 20)
	if err != nil {
		writeErr(http.StatusBadRequest, "invalid_multipart", fmt.Sprintf("上传文件解析失败: %v", err))
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	var uploadedHeaders []*multipart.FileHeader
	if r.MultipartForm != nil {
		if headers, ok := r.MultipartForm.File["file"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		} else if headers, ok := r.MultipartForm.File["files"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		}
	}
	if len(uploadedHeaders) == 0 {
		writeErr(http.StatusBadRequest, "missing_file", "请选择需要上传的日志文件压缩包")
		return
	}

	var totalUploadSize int64
	for _, fh := range uploadedHeaders {
		totalUploadSize += fh.Size
	}

	// 存储配额校验
	if err := s.store.CheckUserQuota(currentUser.Username, totalUploadSize); err != nil {
		writeErr(http.StatusRequestEntityTooLarge, "quota_exceeded", err.Error())
		return
	}

	var (
		uploadStream   io.Reader
		uploadFilename string
		uploadSize     int64
	)

	overrideName := strings.TrimSpace(r.FormValue("archive_name"))
	if overrideName != "" {
		overrideName = model.NormalizeFilename(overrideName)
	}

	if len(uploadedHeaders) == 1 {
		f, err := uploadedHeaders[0].Open()
		if err != nil {
			writeErr(http.StatusInternalServerError, "open_failed", fmt.Sprintf("打开上传文件失败: %v", err))
			return
		}
		defer f.Close()
		uploadStream = f
		origName := model.NormalizeFilename(uploadedHeaders[0].Filename)
		if overrideName != "" {
			uploadFilename = preserveSingleArchiveExtension(overrideName, origName)
		} else {
			uploadFilename = origName
		}
		uploadSize = uploadedHeaders[0].Size
	} else {
		// 多压缩包合并处理：解压各包 1 层提取内部文件后，合并并按最终目标文件名格式重新打包
		// 注意：必须在调用 worker.MergeArchives 之前应用 archive_name，否则当首包为 .zip/.tar
		// 而 archive_name 为 .tar.gz（如群聊合并归档）时，会把 ZIP/TAR 内容误命名为 .tar.gz 导致 gzip: invalid header。
		targetMergeName := model.NormalizeFilename(uploadedHeaders[0].Filename)
		if overrideName != "" {
			targetMergeName = overrideName
		}
		mergeDir, err := os.MkdirTemp("", "manager-archive-merge-*")
		if err != nil {
			writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("创建临时合并空间失败: %v", err))
			return
		}
		defer func() {
			_ = os.RemoveAll(mergeDir)
		}()

		var partPaths []string
		for idx, fh := range uploadedHeaders {
			partPath := filepath.Join(mergeDir, fmt.Sprintf("upload_%d_%s", idx, filepath.Base(fh.Filename)))
			srcF, err := fh.Open()
			if err != nil {
				writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("读取上传分卷 [%s] 失败: %v", fh.Filename, err))
				return
			}
			dstF, err := os.Create(partPath)
			if err != nil {
				_ = srcF.Close()
				writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("写入临时分卷失败: %v", err))
				return
			}
			_, copyErr := io.Copy(dstF, srcF)
			_ = srcF.Close()
			_ = dstF.Close()
			if copyErr != nil {
				writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("保存临时分卷失败: %v", copyErr))
				return
			}
			partPaths = append(partPaths, partPath)
		}

		mergedPath := filepath.Join(mergeDir, targetMergeName)
		if err := worker.MergeArchives(partPaths, mergedPath); err != nil {
			writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("多压缩包解压合并打包失败: %v", err))
			return
		}

		mergedFile, err := os.Open(mergedPath)
		if err != nil {
			writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("读取合并后归档包失败: %v", err))
			return
		}
		defer mergedFile.Close()

		fi, err := mergedFile.Stat()
		if err != nil {
			writeErr(http.StatusInternalServerError, "merge_failed", fmt.Sprintf("获取合并后归档包信息失败: %v", err))
			return
		}

		uploadStream = mergedFile
		uploadFilename = targetMergeName
		uploadSize = fi.Size()
		log.Printf("[Manager] 用户 %s 成功将 %d 个上传压缩包合并为单个归档 [%s] (合并后大小: %d 字节)",
			currentUser.Username, len(uploadedHeaders), uploadFilename, uploadSize)
	}

	targetNodeID := r.FormValue("target_node_id")
	tagsStr := r.FormValue("tags")
	remark := r.FormValue("remark")
	softwareVersion := strings.TrimSpace(r.FormValue("software_version"))
	tags := parseTags(tagsStr)
	// 仅由管理员在系统全局设置中统一配置，上传日志压缩包页面不提供配置，自动应用管理员全局配置
	var customPrefixes []string
	if retCfg, _ := s.store.GetRetentionConfig(); retCfg != nil && len(retCfg.DefaultMergePrefixes) > 0 {
		customPrefixes = retCfg.DefaultMergePrefixes
	}

	// 1. 标签必填且不可为空 (标签为唯一标识)；外部 Agent/Chat 上传允许自动生成唯一标签
	if len(tags) == 0 {
		if autoGenerateTag {
			tags = []string{fmt.Sprintf("chat-%d", time.Now().UnixNano()%100000000)}
		} else {
			writeErr(http.StatusBadRequest, "missing_tag", "必须输入日志归档标签，标签为归档唯一标识")
			return
		}
	}

	// 2. 标签唯一性检查：不可与系统中任何已有归档标签重复
	if dupTag, matchedArc := s.findDuplicateTag(tags, ""); dupTag != "" {
		writeErr(http.StatusBadRequest, "duplicate_tag", fmt.Sprintf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matchedArc.Filename))
		return
	}

	archiveID := fmt.Sprintf("arc_%d", time.Now().UnixNano())

	// 检查目标存储节点：日志只能保存在业务存储上，严禁写入管理节点系统盘
	if targetNodeID == "manager_primary" || targetNodeID == "local" {
		writeErr(http.StatusBadRequest, "invalid_target_node", "禁止选择管理节点存储日志！日志包只能保存在业务存储节点上，避免管理节点系统盘被占满。")
		return
	}

	var targetWorker *model.Node
	if targetNodeID == "auto" || targetNodeID == "" {
		// 自动智能调度：优先使用已使用容量最低的业务节点存放
		targetWorker = s.scheduler.PickLowestUsageWorker(uploadSize)
		if targetWorker != nil {
			log.Printf("[Manager] 智能容量调度生效：选定已用容量最低的业务节点 %s (已用: %d MB, 剩余: %d MB) 存放日志包 %s",
				targetWorker.Name, targetWorker.Resource.DiskUsedMB, targetWorker.Resource.DiskFreeMB, uploadFilename)
		}
	} else {
		targetWorker, _ = s.store.GetNode(targetNodeID)
		// 如果用户指定的节点不在线，自动重新回退到容量最低的在线节点
		if targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
			log.Printf("[Manager] 用户指定的业务节点不可用，自动重定向至已用容量最低的在线业务节点")
			targetWorker = s.scheduler.PickLowestUsageWorker(uploadSize)
		}
	}

	// 若无可用的在线业务节点，直接拒绝并报错，避免占用管理节点系统盘
	if targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
		writeErr(http.StatusBadRequest, "no_worker_available", "当前无可用业务存储节点（无在线业务节点或业务节点剩余磁盘容量不足），日志只能保存在业务存储节点上，禁止存入管理节点系统盘以防占满系统盘。请先接入或启动业务存储节点。")
		return
	}

	// 直接存储并分发至选定的业务节点存储硬盘
	ruleList, _ := s.store.ListRules()
	log.Printf("[Manager] 用户 %s 选定将日志包 %s 存放在业务节点 %s (%s:%d)",
		currentUser.Username, uploadFilename, targetWorker.Name, targetWorker.IP, targetWorker.Port)

	noiseRules, _ := s.store.GetAINoiseRules()
	skipVersionDetect := softwareVersion != ""
	wRes, err := s.forwardUploadToWorker(targetWorker, uploadStream, uploadFilename, archiveID, currentUser.Username, currentUser.ID, ruleList, noiseRules, customPrefixes, skipVersionDetect)
	if err != nil {
		writeErr(http.StatusInternalServerError, "worker_upload_failed", fmt.Sprintf("上传至目标业务节点存储失败: %v", err))
		return
	}

	status := "ready"
	if wRes.Status != "" {
		status = wRes.Status
	}

	category := "Generic"
	if wRes.Category != "" {
		category = wRes.Category
	} else if wRes.Report != nil && wRes.Report.Category != "" {
		category = wRes.Report.Category
	}

	appliedScriptID := wRes.AppliedExtractScriptID
	appliedScriptName := wRes.AppliedExtractScriptName
	if appliedScriptID == "" {
		if matchedRule, _ := s.store.FindMatchingExtractScript(uploadFilename); matchedRule != nil {
			appliedScriptID = matchedRule.ID
			appliedScriptName = matchedRule.Name
		}
	}

	var resolvedVersion, resolvedVersionSource string
	var detectedVersions []model.DetectedSoftwareVersion
	if softwareVersion != "" {
		resolvedVersion = softwareVersion
		resolvedVersionSource = "manual"
	} else {
		detectedVersions = wRes.DetectedVersions
		if wRes.SoftwareVersion != "" {
			resolvedVersion = wRes.SoftwareVersion
			resolvedVersionSource = "auto"
		}
	}

	archive := &model.LogArchive{
		ID:                       archiveID,
		UserID:                   currentUser.ID,
		Username:                 currentUser.Username,
		Filename:                 uploadFilename,
		Category:                 category,
		Size:                     uploadSize,
		Format:                   detectArchiveFormat(uploadFilename),
		Status:                   status,
		DiagnoseStatus:           "running",
		HasReport:                wRes.Report != nil,
		FileCount:                len(wRes.Files),
		TotalLines:               wRes.TotalLines,
		ExtractPath:              wRes.ExtractPath,
		StorageNodeID:            targetWorker.ID,
		StorageNodeName:          targetWorker.Name,
		StorageNodeIP:            targetWorker.IP,
		StorageNodePort:          targetWorker.Port,
		AssignedWorker:           targetWorker.Name,
		Tags:                     tags,
		Remark:                   strings.TrimSpace(remark),
		CustomMergePrefixes:      customPrefixes,
		AppliedExtractScriptID:   appliedScriptID,
		AppliedExtractScriptName: appliedScriptName,
		SoftwareVersion:          resolvedVersion,
		SoftwareVersionSource:    resolvedVersionSource,
		DetectedVersions:         detectedVersions,
		UploadTime:               time.Now(),
		ExtractStartTime:         time.Now(),
		FinishTime:               time.Now(),
	}

	if wRes.Report != nil {
		archive.DiagnoseStatus = "completed"
		_ = s.store.SaveReport(wRes.Report)
	}
	_ = s.store.SaveArchive(archive)

	s.RecordAuditLog(r, currentUser, "archive", "upload", archiveID, uploadFilename,
		fmt.Sprintf("大小: %d 字节, 分配节点: %s, 标签: %s", uploadSize, targetWorker.Name, strings.Join(tags, ",")),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

func archiveCompoundExt(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst", ".tgz", ".tbz2", ".txz", ".zip", ".tar", ".gz", ".bz2", ".xz", ".7z", ".rar"} {
		if strings.HasSuffix(lower, ext) {
			return name[len(name)-len(ext):]
		}
	}
	return ""
}

// preserveSingleArchiveExtension prevents a caller-supplied archive_name override (e.g. ".tar.gz")
// from mislabeling a single uploaded archive of a different binary format (e.g. ".zip" or ".7z").
func preserveSingleArchiveExtension(overrideName, origName string) string {
	overrideName = strings.TrimSpace(overrideName)
	origExt := archiveCompoundExt(origName)
	if overrideName == "" || origExt == "" {
		return overrideName
	}
	overrideExt := archiveCompoundExt(overrideName)
	if strings.EqualFold(overrideExt, origExt) {
		return overrideName
	}
	if overrideExt == "" {
		return overrideName + origExt
	}
	base := strings.TrimSuffix(overrideName, overrideExt)
	if strings.TrimSpace(base) == "" {
		return origName
	}
	return base + origExt
}
