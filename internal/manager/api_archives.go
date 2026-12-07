package manager

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
	"dist-log-analyzer/internal/worker"
)

func parseTags(tagsStr string) []string {
	tagsStr = strings.TrimSpace(tagsStr)
	if tagsStr == "" {
		return nil
	}
	var jsonTags []string
	if err := json.Unmarshal([]byte(tagsStr), &jsonTags); err == nil {
		var res []string
		for _, t := range jsonTags {
			t = strings.TrimSpace(t)
			if t != "" {
				res = append(res, t)
			}
		}
		return res
	}

	cleaned := strings.ReplaceAll(tagsStr, "，", ",")
	cleaned = strings.ReplaceAll(cleaned, "；", ",")
	cleaned = strings.ReplaceAll(cleaned, ";", ",")
	var res []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(cleaned, ",") {
		part = strings.TrimSpace(part)
		if part != "" && !seen[part] {
			seen[part] = true
			res = append(res, part)
		}
	}
	return res
}

// findDuplicateTag 检查给定的标签列表中是否有任何一个与现有归档冲突（不区分大小写，可排除指定的归档自身，极速短路查询）
func (s *Server) findDuplicateTag(tags []string, excludeArchiveID string) (duplicateTag string, matchedArchive *model.LogArchive) {
	if len(tags) == 0 {
		return "", nil
	}
	dup, matched, err := s.store.CheckArchiveTagConflict(tags, excludeArchiveID)
	if err != nil {
		return "", nil
	}
	return dup, matched
}

func (s *Server) handleCheckArchiveTag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	excludeID := strings.TrimSpace(r.URL.Query().Get("exclude_id"))

	w.Header().Set("Content-Type", "application/json")
	if tag == "" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"exists": false,
			"tag":    "",
		})
		return
	}

	tags := parseTags(tag)
	if len(tags) == 0 {
		tags = []string{tag}
	}

	dupTag, matchedArc := s.findDuplicateTag(tags, excludeID)
	if dupTag != "" && matchedArc != nil {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"exists":             true,
			"tag":                dupTag,
			"matched_archive_id": matchedArc.ID,
			"matched_filename":   matchedArc.Filename,
		})
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"exists": false,
		"tag":    tag,
	})
}

func (s *Server) handleArchives(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermArchiveView) {
		http.Error(w, "缺少日志查看权限 (archive:view)", http.StatusForbidden)
		return
	}

	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	filterUser := ""
	if scope == "mine" {
		filterUser = currentUser.Username
	}

	// 全员共享模式：默认列出所有成员上传的日志包；当指定 scope=mine 时筛选当前用户
	archives, err := s.store.ListArchives(filterUser, filterUser == "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	tagFilter := strings.TrimSpace(r.URL.Query().Get("tag"))
	keyword := strings.TrimSpace(r.URL.Query().Get("keyword"))

	if tagFilter != "" || keyword != "" {
		tagLower := strings.ToLower(tagFilter)
		kwLower := strings.ToLower(keyword)
		var filtered []*model.LogArchive
		for _, a := range archives {
			matchTag := true
			if tagLower != "" {
				matchTag = false
				for _, t := range a.Tags {
					if strings.ToLower(t) == tagLower || strings.Contains(strings.ToLower(t), tagLower) {
						matchTag = true
						break
					}
				}
			}

			matchKw := true
			if kwLower != "" {
				matchKw = strings.Contains(strings.ToLower(a.Filename), kwLower) ||
					strings.Contains(strings.ToLower(a.Remark), kwLower)
				if !matchKw {
					for _, t := range a.Tags {
						if strings.Contains(strings.ToLower(t), kwLower) {
							matchKw = true
							break
						}
					}
				}
			}

			if matchTag && matchKw {
				filtered = append(filtered, a)
			}
		}
		archives = filtered
	}

	if archives == nil {
		archives = make([]*model.LogArchive, 0)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archives)
}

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
		http.Error(w, "原归档所在业务节点当前离线或不可达，无法追加合并", http.StatusServiceUnavailable)
		return
	}

	prevStatus := archive.Status
	archive.Status = "merging"
	archive.ErrorMsg = ""
	archive.ExtractStartTime = time.Now()
	if err := s.store.SaveArchive(archive); err != nil {
		http.Error(w, fmt.Sprintf("更新归档状态失败: %v", err), http.StatusInternalServerError)
		return
	}

	rulesList, _ := s.store.ListRules()
	noiseRules, _ := s.store.GetAINoiseRules()
	if err := s.forwardAppendToWorker(targetNode, uploadedHeaders, archive, currentUser.Username, rulesList, noiseRules); err != nil {
		archive.Status = prevStatus
		archive.ErrorMsg = err.Error()
		_ = s.store.SaveArchive(archive)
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
		http.Error(w, "集群通信 Token 验证失败", http.StatusUnauthorized)
		return
	}

	var req model.ArchiveCallbackReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档包记录未找到", http.StatusNotFound)
		return
	}

	archive.Status = req.Status
	archive.ErrorMsg = req.ErrorMsg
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
		_ = s.store.SaveReport(req.Report)
	} else if archive.DiagnoseStatus == "" {
		archive.DiagnoseStatus = "running"
	}

	if err := s.store.SaveArchive(archive); err != nil {
		http.Error(w, fmt.Sprintf("保存归档状态失败: %v", err), http.StatusInternalServerError)
		return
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
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式无权上传日志包", http.StatusForbidden)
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

	// 限制内存缓冲上限为 32MB，超出部分自动流式落入安全临时文件，杜绝大文件并发上传导致 OOM 崩溃
	err = r.ParseMultipartForm(32 << 20)
	if err != nil {
		http.Error(w, fmt.Sprintf("上传文件解析失败: %v", err), http.StatusBadRequest)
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
		http.Error(w, "请选择需要上传的日志文件压缩包", http.StatusBadRequest)
		return
	}

	var totalUploadSize int64
	for _, fh := range uploadedHeaders {
		totalUploadSize += fh.Size
	}

	// 存储配额校验
	if err := s.store.CheckUserQuota(currentUser.Username, totalUploadSize); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}

	var (
		uploadStream   io.Reader
		uploadFilename string
		uploadSize     int64
	)

	if len(uploadedHeaders) == 1 {
		f, err := uploadedHeaders[0].Open()
		if err != nil {
			http.Error(w, fmt.Sprintf("打开上传文件失败: %v", err), http.StatusInternalServerError)
			return
		}
		defer f.Close()
		uploadStream = f
		uploadFilename = model.NormalizeFilename(uploadedHeaders[0].Filename)
		uploadSize = uploadedHeaders[0].Size
	} else {
		// 多压缩包合并处理：解压各包 1 层提取内部文件后，合并并重新打包，以首包格式与名称命名
		firstFilename := model.NormalizeFilename(uploadedHeaders[0].Filename)
		mergeDir, err := os.MkdirTemp("", "manager-archive-merge-*")
		if err != nil {
			http.Error(w, fmt.Sprintf("创建临时合并空间失败: %v", err), http.StatusInternalServerError)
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
				http.Error(w, fmt.Sprintf("读取上传分卷 [%s] 失败: %v", fh.Filename, err), http.StatusInternalServerError)
				return
			}
			dstF, err := os.Create(partPath)
			if err != nil {
				_ = srcF.Close()
				http.Error(w, fmt.Sprintf("写入临时分卷失败: %v", err), http.StatusInternalServerError)
				return
			}
			_, copyErr := io.Copy(dstF, srcF)
			_ = srcF.Close()
			_ = dstF.Close()
			if copyErr != nil {
				http.Error(w, fmt.Sprintf("保存临时分卷失败: %v", copyErr), http.StatusInternalServerError)
				return
			}
			partPaths = append(partPaths, partPath)
		}

		mergedPath := filepath.Join(mergeDir, firstFilename)
		if err := worker.MergeArchives(partPaths, mergedPath); err != nil {
			http.Error(w, fmt.Sprintf("多压缩包解压合并打包失败: %v", err), http.StatusInternalServerError)
			return
		}

		mergedFile, err := os.Open(mergedPath)
		if err != nil {
			http.Error(w, fmt.Sprintf("读取合并后归档包失败: %v", err), http.StatusInternalServerError)
			return
		}
		defer mergedFile.Close()

		fi, err := mergedFile.Stat()
		if err != nil {
			http.Error(w, fmt.Sprintf("获取合并后归档包信息失败: %v", err), http.StatusInternalServerError)
			return
		}

		uploadStream = mergedFile
		uploadFilename = firstFilename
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

	// 1. 标签必填且不可为空 (标签为唯一标识)
	if len(tags) == 0 {
		http.Error(w, "必须输入日志归档标签，标签为归档唯一标识", http.StatusBadRequest)
		return
	}

	// 2. 标签唯一性检查：不可与系统中任何已有归档标签重复
	if dupTag, matchedArc := s.findDuplicateTag(tags, ""); dupTag != "" {
		http.Error(w, fmt.Sprintf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matchedArc.Filename), http.StatusBadRequest)
		return
	}

	archiveID := fmt.Sprintf("arc_%d", time.Now().UnixNano())

	// 检查目标存储节点：日志只能保存在业务存储上，严禁写入管理节点系统盘
	if targetNodeID == "manager_primary" || targetNodeID == "local" {
		http.Error(w, "禁止选择管理节点存储日志！日志包只能保存在业务存储节点上，避免管理节点系统盘被占满。", http.StatusBadRequest)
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
		http.Error(w, "当前无可用业务存储节点（无在线业务节点或业务节点剩余磁盘容量不足），日志只能保存在业务存储节点上，禁止存入管理节点系统盘以防占满系统盘。请先接入或启动业务存储节点。", http.StatusBadRequest)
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
		http.Error(w, fmt.Sprintf("上传至目标业务节点存储失败: %v", err), http.StatusInternalServerError)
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

func (s *Server) handleArchiveItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/archives/")
	parts := strings.Split(path, "/")
	archiveID := parts[0]

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}

	isAdmin := currentUser.Role == model.RoleAdmin
	isOwner := archive.Username == currentUser.Username

	// 访客（基于分享链接访问）安全校验：必须匹配该分享凭证所授权的 archive_id
	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != archiveID {
			http.Error(w, "分享凭证无效或无权访问此日志包", http.StatusForbidden)
			return
		}
	} else if r.Method != http.MethodDelete {
		if !currentUser.HasPermission(model.PermArchiveView) {
			http.Error(w, "缺少日志查看权限 (archive:view)", http.StatusForbidden)
			return
		}
	}

	// 获取内部子压缩包/独立子节点列表 (用于同包内基准差分比对，支持 ?dir= 逐层下钻，或 ?all=true 全量快速搜索)
	if len(parts) == 2 && parts[1] == "sub-archives" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志包解包尚未完成，请稍后重试", http.StatusBadRequest)
			return
		}
		subDir := r.URL.Query().Get("dir")
		fetchAll := r.URL.Query().Get("all") == "true" || r.URL.Query().Get("recursive") == "true"

		// 若日志存放在远程业务节点，代理从该业务节点获取目录列表
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			if fetchAll {
				// 远程节点全量探测：拉取全量文件并聚合各层级子目录信息
				files := s.getArchiveFiles(archive)
				dirMap := make(map[string]*model.SubArchiveItem)
				for _, f := range files {
					if f.IsDirectory || model.IsInternalIndexFile(f.RelativePath) {
						continue
					}
					// 遍历该文件的所有祖先目录
					cleanRel := filepath.ToSlash(filepath.Clean(f.RelativePath))
					parts := strings.Split(cleanRel, "/")
					if len(parts) <= 1 {
						continue
					}
					// 累加所有父级路径
					var curDir string
					for i := 0; i < len(parts)-1; i++ {
						if curDir == "" {
							curDir = parts[i]
						} else {
							curDir = curDir + "/" + parts[i]
						}
						item, exists := dirMap[curDir]
						if !exists {
							dirName := parts[i]
							item = &model.SubArchiveItem{
								Name:       dirName,
								Path:       curDir,
								TotalFiles: 0,
								TotalSize:  0,
								HasNested:  false,
							}
							dirMap[curDir] = item
						}
						item.TotalFiles++
						item.TotalSize += f.Size
					}
				}

				// 计算 HasNested
				for dPath, item := range dirMap {
					prefix := dPath + "/"
					for otherPath := range dirMap {
						if strings.HasPrefix(otherPath, prefix) {
							item.HasNested = true
							break
						}
					}
				}

				remoteSubs := make([]model.SubArchiveItem, 0, len(dirMap))
				for _, item := range dirMap {
					remoteSubs = append(remoteSubs, *item)
				}
				sort.Slice(remoteSubs, func(i, j int) bool {
					return remoteSubs[i].Path < remoteSubs[j].Path
				})

				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(remoteSubs)
				return
			}

			reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/tree-nodes?archive_id=%s&extract_path=%s&dir=%s",
				archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath), url.QueryEscape(subDir))
			req, err := http.NewRequest(http.MethodGet, reqURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.controlClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						var remoteNodes []*model.TreeNodeItem
						if err := json.NewDecoder(resp.Body).Decode(&remoteNodes); err == nil {
							resp.Body.Close()
							remoteSubs := make([]model.SubArchiveItem, 0)
							for _, rn := range remoteNodes {
								if rn.IsDirectory {
									remoteSubs = append(remoteSubs, model.SubArchiveItem{
										Name:       rn.Name,
										Path:       rn.RelativePath,
										TotalFiles: rn.ChildCount,
										TotalSize:  rn.Size,
										HasNested:  rn.ChildCount > 0,
									})
								}
							}
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(remoteSubs)
							return
						}
					}
					resp.Body.Close()
				}
			}
		}

		if fetchAll {
			subs, err := DetectAllSubArchives(archive.ExtractPath)
			if err != nil {
				subs = []model.SubArchiveItem{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(subs)
			return
		}

		subs, err := DetectSubArchives(archive.ExtractPath, subDir)
		if err != nil {
			subs = []model.SubArchiveItem{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(subs)
		return
	}

	// 获取文件树
	if len(parts) == 2 && parts[1] == "files" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志仍在解包分析中，请稍后刷新", http.StatusBadRequest)
			return
		}

		files := s.getArchiveFiles(archive)
		if files == nil {
			files = []*model.LogFileItem{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(files)
		return
	}

	// 快速探测目标日志文件或全量日志包的时间跨度 (起始时间与结束时间)
	if len(parts) == 2 && (parts[1] == "file-timerange" || parts[1] == "timerange") {
		targetFile := r.URL.Query().Get("file")
		if targetFile == "" {
			startTime, endTime, err := s.detectArchiveGlobalTimeRange(r.Context(), archive)
			if err != nil {
				http.Error(w, fmt.Sprintf("探测归档包时间跨度失败: %v", err), http.StatusInternalServerError)
				return
			}
			resp := map[string]string{
				"archive_id": archive.ID,
				"start_time": startTime,
				"end_time":   endTime,
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		localPath, cleanRelPath, cleanup, err := s.resolveSingleLogFile(r.Context(), archive, targetFile)
		if err != nil {
			http.Error(w, "无法获取或定位目标日志文件: "+err.Error(), http.StatusNotFound)
			return
		}
		if cleanup != nil {
			defer cleanup()
		}

		startTime, endTime, err := DetectFileTimeRange(localPath)
		if err != nil {
			http.Error(w, fmt.Sprintf("探测文件时间跨度失败: %v", err), http.StatusInternalServerError)
			return
		}
		resp := map[string]string{
			"file":       cleanRelPath,
			"start_time": startTime,
			"end_time":   endTime,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 按需懒加载目录节点 (单层直接子项读取，彻底避免一次性遍历海量文件导致网络和页面假死)
	if len(parts) == 2 && parts[1] == "tree-nodes" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志仍在解包分析中，请稍后刷新", http.StatusBadRequest)
			return
		}

		subDir := r.URL.Query().Get("dir")

		// 若日志存放在远程业务节点，代理从该业务节点获取
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/tree-nodes?archive_id=%s&extract_path=%s&dir=%s",
				archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath), url.QueryEscape(subDir))
			req, err := http.NewRequest(http.MethodGet, reqURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						var remoteNodes []*model.TreeNodeItem
						if err := json.NewDecoder(resp.Body).Decode(&remoteNodes); err == nil {
							resp.Body.Close()
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(remoteNodes)
							return
						}
					}
					resp.Body.Close()
				}
			}
		}

		targetDir := archive.ExtractPath
		if subDir != "" {
			targetDir = filepath.Join(archive.ExtractPath, subDir)
		}
		if !model.IsSafeSubpath(archive.ExtractPath, targetDir) {
			http.Error(w, "非法访问路径", http.StatusForbidden)
			return
		}

		cleanTarget := filepath.Clean(targetDir)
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
			rel, rErr := filepath.Rel(archive.ExtractPath, fullChildPath)
			if rErr != nil || model.IsInternalIndexFile(rel) {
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
				ArchiveID:    archive.ID,
				Name:         name,
				RelativePath: rel,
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
		return
	}

	// 嗅探当前文件是否匹配自定义图表脚本规则
	if len(parts) == 2 && parts[1] == "chart-match" {
		filePath := r.URL.Query().Get("file")
		if filePath == "" {
			http.Error(w, "缺少文件参数 file", http.StatusBadRequest)
			return
		}
		rules, err := s.store.ListChartScripts()
		if err != nil {
			rules = []*model.ChartScriptRule{}
		}
		fileName := filepath.Base(filePath)
		var matched []*model.ChartScriptRule
		for _, rule := range rules {
			if !rule.Enabled {
				continue
			}
			pat := strings.TrimSpace(rule.FilePattern)
			if pat == "" {
				continue
			}
			isMatched := false
			if re, err := regexp.Compile(pat); err == nil {
				if re.MatchString(filePath) || re.MatchString(fileName) {
					isMatched = true
				}
			}
			if !isMatched {
				if m, _ := filepath.Match(pat, fileName); m {
					isMatched = true
				}
			}
			if isMatched {
				matched = append(matched, rule)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(matched)
		return
	}

	// 获取该归档包所有可解析的图表清单与图表家族 (支持多节点分类与聚类)
	if len(parts) == 2 && parts[1] == "available-charts" {
		resp, err := s.detectArchiveAvailableCharts(archive)
		if err != nil {
			http.Error(w, "获取可用图表失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// SRE JIT 静默预热：当用户浏览图表大厅时，后台无感预热高频/PUMP打点等时序缓存
		if resp != nil && len(resp.Charts) > 0 {
			go s.asyncPrewarmAvailableCharts(archive, resp.Charts)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 多节点共图对比与基线偏斜分析
	if len(parts) == 2 && parts[1] == "chart-compare" {
		s.handleChartCompare(w, r, archive)
		return
	}

	// 执行自定义图表脚本解析与数据获取
	if len(parts) == 2 && parts[1] == "chart-execute" {
		if r.Method != http.MethodPost {
			http.Error(w, "仅支持 POST 方法", http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			FilePath             string `json:"file_path"`
			ScriptRuleID         string `json:"script_rule_id"`
			TargetGroup          string `json:"target_group,omitempty"`
			StartTime            string `json:"start_time,omitempty"`
			EndTime              string `json:"end_time,omitempty"`
			MaxPoints            int    `json:"max_points,omitempty"`
			BucketCount          int    `json:"bucket_count,omitempty"`
			CoreDrilldown        string `json:"core_drilldown,omitempty"`
			ViewMode             string `json:"view_mode,omitempty"`
			MetricDimension      string `json:"metric_dimension,omitempty"`
			DeviceExcludePattern string `json:"device_exclude_pattern,omitempty"`
			DeviceIncludePattern string `json:"device_include_pattern,omitempty"`
			TargetPoints         string `json:"target_points,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if req.FilePath == "" || req.ScriptRuleID == "" {
			http.Error(w, "缺少必要参数 file_path 或 script_rule_id", http.StatusBadRequest)
			return
		}

		rule, err := s.store.GetChartScript(req.ScriptRuleID)
		if err != nil || rule == nil {
			http.Error(w, "未找到指定的图表解析脚本规则", http.StatusNotFound)
			return
		}
		if !rule.Enabled {
			http.Error(w, "该图表解析脚本规则已被禁用", http.StatusBadRequest)
			return
		}

		dataResp, err := s.executeChartForFile(r.Context(), archive, rule, req.FilePath, worker.ChartEngineOptions{
			TargetGroup:          req.TargetGroup,
			TargetPoints:         req.TargetPoints,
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
		_ = json.NewEncoder(w).Encode(dataResp)
		return
	}

	// 查看具体文件内容 (带分页行支持)
	if len(parts) == 2 && parts[1] == "file-content" {
		relPath := r.URL.Query().Get("path")
		if relPath == "" {
			http.Error(w, "缺少文件相对路径参数 path", http.StatusBadRequest)
			return
		}
		if model.IsInternalIndexFile(relPath) {
			http.Error(w, "系统内部索引文件禁止直接浏览", http.StatusForbidden)
			return
		}

		// 若日志存放在远程业务节点，代理从该节点获取
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			url := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%s&limit=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath),
				r.URL.Query().Get("start_line"), r.URL.Query().Get("limit"))
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		fullPath := filepath.Join(archive.ExtractPath, relPath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			http.Error(w, "非法文件路径", http.StatusForbidden)
			return
		}

		startLine, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

		lines, hasMore, totalLines, err := worker.ReadFileLinesWithIndex(fullPath, startLine, limit)
		if err != nil {
			http.Error(w, fmt.Sprintf("无法读取文件: %v", err), http.StatusInternalServerError)
			return
		}

		respMap := map[string]interface{}{
			"file_path":  relPath,
			"start_line": startLine,
			"line_count": len(lines),
			"lines":      lines,
			"has_more":   hasMore,
		}
		if totalLines > 0 {
			respMap["total_lines"] = totalLines
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respMap)
		return
	}

	// 下载指定的日志文件
	if len(parts) == 2 && (parts[1] == "download-file" || parts[1] == "file-download") {
		relPath := r.URL.Query().Get("path")
		if relPath == "" {
			http.Error(w, "缺少文件相对路径参数 path", http.StatusBadRequest)
			return
		}
		if model.IsInternalIndexFile(relPath) {
			http.Error(w, "系统内部索引文件禁止下载", http.StatusForbidden)
			return
		}

		// 若日志存放在远程业务节点，代理从该业务节点下载
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath))
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, remoteURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						fileName := filepath.Base(relPath)
						if cd := resp.Header.Get("Content-Disposition"); cd != "" {
							w.Header().Set("Content-Disposition", cd)
						} else {
							w.Header().Set("Content-Disposition", model.FormatContentDisposition(fileName))
						}
						if ct := resp.Header.Get("Content-Type"); ct != "" {
							w.Header().Set("Content-Type", ct)
						} else {
							w.Header().Set("Content-Type", "application/octet-stream")
						}
						if cl := resp.Header.Get("Content-Length"); cl != "" {
							w.Header().Set("Content-Length", cl)
						}
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		// 本地读取解压目录下的指定日志文件
		fullPath := filepath.Join(archive.ExtractPath, relPath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			http.Error(w, "非法文件路径", http.StatusForbidden)
			return
		}

		f, err := os.Open(fullPath)
		if err != nil {
			http.Error(w, "无法读取文件: "+err.Error(), http.StatusNotFound)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "目标不是有效文件", http.StatusBadRequest)
			return
		}

		fileName := filepath.Base(fullPath)
		w.Header().Set("Content-Disposition", model.FormatContentDisposition(fileName))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		http.ServeContent(w, r, fileName, info.ModTime(), f)
		return
	}

	// 向已有归档包追加合并新压缩包
	if len(parts) == 2 && parts[1] == "append" {
		s.handleAppendArchive(w, r, currentUser, archive)
		return
	}

	// 下载原始日志归档压缩包
	if len(parts) == 2 && (parts[1] == "download" || parts[1] == "download-archive") {
		if archive.RepackStatus == "running" {
			http.Error(w, "原压缩包正在后台合并重打包中，请稍后再试", http.StatusConflict)
			return
		}
		// 若日志存放在远程业务节点，代理从该业务节点下载
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-archive?username=%s&filename=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(archive.Username), url.QueryEscape(archive.Filename))
			proxyReq, pErr := http.NewRequestWithContext(r.Context(), http.MethodGet, remoteURL, nil)
			if pErr == nil {
				proxyReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(proxyReq)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						if cd := resp.Header.Get("Content-Disposition"); cd != "" {
							w.Header().Set("Content-Disposition", cd)
						} else {
							w.Header().Set("Content-Disposition", model.FormatContentDisposition(archive.Filename))
						}
						if ct := resp.Header.Get("Content-Type"); ct != "" {
							w.Header().Set("Content-Type", ct)
						} else {
							w.Header().Set("Content-Type", "application/octet-stream")
						}
						if cl := resp.Header.Get("Content-Length"); cl != "" {
							w.Header().Set("Content-Length", cl)
						}
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		archiveDir := s.store.GetUserArchiveDir(archive.Username)
		fullPath := filepath.Join(archiveDir, archive.Filename)
		f, err := os.Open(fullPath)
		if err != nil {
			http.Error(w, "归档压缩包不存在或无法打开: "+err.Error(), http.StatusNotFound)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "无法读取归档文件", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Disposition", model.FormatContentDisposition(archive.Filename))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		http.ServeContent(w, r, archive.Filename, info.ModTime(), f)
		return
	}

	// 更新归档包标签、备注与软件版本信息（支持局部更新，例如仅修改软件版本）
	if len(parts) == 1 && (r.Method == http.MethodPut || r.Method == http.MethodPost) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权修改该日志包的标签与备注", http.StatusForbidden)
			return
		}
		var req struct {
			Tags            interface{} `json:"tags"`
			Remark          *string     `json:"remark"`
			SoftwareVersion *string     `json:"software_version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Tags != nil {
			switch t := req.Tags.(type) {
			case string:
				archive.Tags = parseTags(t)
			case []interface{}:
				var rawList []string
				for _, item := range t {
					if s, ok := item.(string); ok {
						rawList = append(rawList, s)
					}
				}
				data, _ := json.Marshal(rawList)
				archive.Tags = parseTags(string(data))
			}

			if len(archive.Tags) == 0 {
				http.Error(w, "日志归档标签不能为空，标签为归档唯一标识", http.StatusBadRequest)
				return
			}
			if dupTag, matchedArc := s.findDuplicateTag(archive.Tags, archive.ID); dupTag != "" {
				http.Error(w, fmt.Sprintf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matchedArc.Filename), http.StatusBadRequest)
				return
			}
		}

		if req.Remark != nil {
			archive.Remark = strings.TrimSpace(*req.Remark)
		}
		if req.SoftwareVersion != nil {
			ver := strings.TrimSpace(*req.SoftwareVersion)
			if ver != "" {
				if (req.Tags == nil && req.Remark == nil) || ver != archive.SoftwareVersion || archive.SoftwareVersionSource != "auto" {
					archive.SoftwareVersion = ver
					archive.SoftwareVersionSource = "manual"
				}
			} else {
				archive.SoftwareVersion = ""
				archive.SoftwareVersionSource = ""
			}
		}
		if err := s.store.SaveArchive(archive); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "archive", "update", archive.ID, archive.Filename,
			fmt.Sprintf("更新标签: %s, 备注: %s, 软件版本: %s", strings.Join(archive.Tags, ","), archive.Remark, archive.SoftwareVersion),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(archive)
		return
	}

	// 重新检测归档包分类
	if len(parts) == 2 && (parts[1] == "redetect-category" || parts[1] == "redetect") && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新检测该日志包的分类", http.StatusForbidden)
			return
		}
		oldCat := archive.Category
		newCat, err := s.RedetectArchiveCategory(archive, nil)
		if err != nil {
			http.Error(w, "重新检测分类失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "archive", "redetect_category", archive.ID, archive.Filename,
			fmt.Sprintf("原分类: %s -> 新分类: %s", oldCat, newCat),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":       "ok",
			"archive_id":   archive.ID,
			"filename":     archive.Filename,
			"old_category": oldCat,
			"category":     newCat,
			"changed":      oldCat != newCat,
			"message":      fmt.Sprintf("重新检测完成，分类为: %s", newCat),
		})
		return
	}

	// 重新识别软件版本
	if len(parts) == 2 && parts[1] == "reparse-version" && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新识别该日志包的软件版本", http.StatusForbidden)
			return
		}
		if hasManualSoftwareVersion(archive) {
			detected := archive.DetectedVersions
			if detected == nil {
				detected = []model.DetectedSoftwareVersion{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":                  "skipped",
				"skipped":                 true,
				"message":                 "已手动设置软件版本号，已跳过版本检测脚本；如需重新自动识别请先清空手动版本号",
				"archive_id":              archive.ID,
				"software_version":        archive.SoftwareVersion,
				"software_version_source": archive.SoftwareVersionSource,
				"detected_versions":       detected,
			})
			return
		}
		if archive.ExtractPath == "" {
			http.Error(w, "日志包解包尚未完成，请稍后重试", http.StatusBadRequest)
			return
		}
		versionRules, _ := s.store.ListVersionRules()
		var primary string
		var detected []model.DetectedSoftwareVersion
		serviceCat := strings.TrimSpace(archive.Category)
		if serviceCat == "" {
			serviceCat = "Generic"
		}
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			reqBody, _ := json.Marshal(map[string]interface{}{
				"extract_dir":   archive.ExtractPath,
				"version_rules": versionRules,
				"category":      serviceCat,
			})
			targetURL := fmt.Sprintf("http://%s:%d/api/worker/version/identify", archive.StorageNodeIP, archive.StorageNodePort)
			reqWorker, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(reqBody))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			reqWorker.Header.Set("Content-Type", "application/json")
			if s.cfg.ClusterToken != "" {
				reqWorker.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			}
			respWorker, err := (&http.Client{Timeout: 2 * time.Minute}).Do(reqWorker)
			if err != nil {
				http.Error(w, "请求业务节点识别版本失败: "+err.Error(), http.StatusBadGateway)
				return
			}
			defer respWorker.Body.Close()
			if respWorker.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(respWorker.Body)
				http.Error(w, fmt.Sprintf("业务节点识别版本失败 (%d): %s", respWorker.StatusCode, strings.TrimSpace(string(b))), http.StatusBadGateway)
				return
			}
			var wRes struct {
				SoftwareVersion  string                          `json:"software_version"`
				DetectedVersions []model.DetectedSoftwareVersion `json:"detected_versions"`
			}
			if err := json.NewDecoder(respWorker.Body).Decode(&wRes); err != nil {
				http.Error(w, "解析业务节点版本响应失败: "+err.Error(), http.StatusBadGateway)
				return
			}
			primary = wRes.SoftwareVersion
			detected = wRes.DetectedVersions
		} else {
			files := s.getArchiveFiles(archive)
			primary, detected = worker.IdentifyArchiveVersionsForService(r.Context(), archive.ExtractPath, files, versionRules, serviceCat)
		}

		archive.DetectedVersions = detected
		if primary != "" {
			archive.SoftwareVersion = primary
			archive.SoftwareVersionSource = "auto"
		} else if archive.SoftwareVersionSource == "auto" {
			archive.SoftwareVersion = ""
			archive.SoftwareVersionSource = ""
		}
		if err := s.store.SaveArchive(archive); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "archive", "reparse_version", archive.ID, archive.Filename,
			fmt.Sprintf("重新识别版本: %s (匹配 %d 条)", archive.SoftwareVersion, len(detected)),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":                  "ok",
			"archive_id":              archive.ID,
			"software_version":        archive.SoftwareVersion,
			"software_version_source": archive.SoftwareVersionSource,
			"detected_versions":       archive.DetectedVersions,
		})
		return
	}

	// 重新执行定制解包与全链路诊断 (仅管理员可触发)
	if len(parts) == 2 && (parts[1] == "re-extract" || parts[1] == "reextract") && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin {
			http.Error(w, "仅管理员可触发重新定制解压操作", http.StatusForbidden)
			return
		}
		archive.Status = "extracting"
		archive.ErrorMsg = ""
		archive.ExtractStartTime = time.Now()
		// 重新定制解压时，自动同步应用系统最新的“全局默认文件合并自定义前缀”
		if retCfg, _ := s.store.GetRetentionConfig(); retCfg != nil {
			archive.CustomMergePrefixes = retCfg.DefaultMergePrefixes
		}
		_ = s.store.SaveArchive(archive)

		// 提前清理 Manager 本地针对该归档包的历史解压日志，确保前端轮询立即看到干净的新一轮解压状态
		uname := archive.Username
		if uname == "" {
			uname = archive.UserID
		}
		if uname == "" {
			uname = "default"
		}
		_ = worker.RemoveExtractLogs(s.store.GetDataDir(), uname, archive.ID)

		go s.scheduler.DispatchAnalyzeTask(archive)

		s.RecordAuditLog(r, currentUser, "archive", "re-extract", archive.ID, archive.Filename,
			"管理员触发重新定制解压与全链路诊断", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "extracting",
			"archive_id": archive.ID,
			"message":    "已触发重新定制解包与全链路分析任务",
		})
		return
	}

	// 重新执行智能故障诊断
	if len(parts) == 2 && (parts[1] == "diagnose" || parts[1] == "rediagnose" || parts[1] == "re-diagnose") && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新诊断该日志归档包", http.StatusForbidden)
			return
		}
		report, err := s.ReDiagnoseArchive(archive)
		if err != nil {
			http.Error(w, "重新诊断失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "report", "rediagnose", archive.ID, archive.Filename,
			"重新触发规则匹配与诊断", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
		return
	}

	// 重新触发解包与分析调度
	if len(parts) == 2 && parts[1] == "retry" && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新调度该日志归档包", http.StatusForbidden)
			return
		}
		// 防并发重复重试：若任务已处于解包或分析中，拒绝重复触发
		if archive.Status == "extracting" || archive.Status == "analyzing" {
			http.Error(w, "该日志归档包正在解包或分析中，无需重复触发", http.StatusConflict)
			return
		}
		archive.Status = "extracting"
		archive.ErrorMsg = ""
		archive.ExtractStartTime = time.Now()
		// 重新调度时，自动同步应用系统最新的“全局默认文件合并自定义前缀”
		if retCfg, _ := s.store.GetRetentionConfig(); retCfg != nil && len(retCfg.DefaultMergePrefixes) > 0 {
			archive.CustomMergePrefixes = retCfg.DefaultMergePrefixes
		}
		_ = s.store.SaveArchive(archive)
		s.scheduler.DispatchAnalyzeTask(archive)
		s.RecordAuditLog(r, currentUser, "archive", "retry", archive.ID, archive.Filename,
			"重新触发解包与分析调度", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已重新触发解包与分析调度",
		})
		return
	}

	// 获取解包流水线日志与自定义脚本执行审计记录
	if len(parts) == 2 && (parts[1] == "extract-logs" || parts[1] == "extract-log") && r.Method == http.MethodGet {
		uname := archive.Username
		if uname == "" {
			uname = archive.UserID
		}
		if uname == "" {
			uname = "default"
		}

		// 1. 若日志存放在远程业务 Worker 节点，优先从远程 Worker 节点拉取
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/extract-logs?archive_id=%s&username=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(archive.ID), url.QueryEscape(uname))
			req, err := http.NewRequest(http.MethodGet, reqURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.controlClient.Do(req)
				if err == nil {
					defer resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						var workerResp model.ArchiveExtractLogResponse
						if err := json.NewDecoder(resp.Body).Decode(&workerResp); err == nil {
							workerResp.Filename = archive.Filename
							workerResp.Status = archive.Status
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(workerResp)
							return
						}
					}
				}
			}
		}

		// 2. 本地回退读取（Manager 本机解压或单机模式）
		processLog, scriptRecords, _ := worker.ReadExtractLogs(s.cfg.DataDir, uname, archive.ID)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.ArchiveExtractLogResponse{
			ArchiveID:     archive.ID,
			Filename:      archive.Filename,
			Status:        archive.Status,
			ExtractLog:    processLog,
			ScriptRecords: scriptRecords,
		})
		return
	}

	// 删除归档包
	if r.Method == http.MethodDelete {
		if !currentUser.CanDeleteArchive(archive.Username) {
			http.Error(w, "无权删除该日志归档包 (仅管理员或日志上传者本人可删除)", http.StatusForbidden)
			return
		}
		if archive.Pinned {
			http.Error(w, "该日志包处于保护锁定状态，请先解除锁定后再执行删除", http.StatusBadRequest)
			return
		}

		if err := s.DeleteArchiveStorageAndMeta(archive); err != nil {
			s.RecordAuditLog(r, currentUser, "archive", "delete", archive.ID, archive.Filename,
				"删除归档包及磁盘数据失败: "+err.Error(), "failed", err.Error(), 0)
			http.Error(w, fmt.Sprintf("清理失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "archive", "delete", archive.ID, archive.Filename,
			fmt.Sprintf("彻底清理归档包 (大小: %d 字节)", archive.Size), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "日志包及占用磁盘空间已彻底清理",
		})
		return
	}

	// 单包元数据
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

// getArchiveFiles 获取归档包内文件列表（支持远程 Worker 存储节点与本地存储）
func (s *Server) getArchiveFiles(archive *model.LogArchive) []*model.LogFileItem {
	return s.getArchiveFilesContext(context.Background(), archive)
}

// getArchiveFilesContext 获取归档包内文件列表（支持远程 Worker 存储节点与本地存储），支持传入 Context 实时取消
func (s *Server) getArchiveFilesContext(ctx context.Context, archive *model.LogArchive) []*model.LogFileItem {
	if archive == nil || archive.ExtractPath == "" || ctx.Err() != nil {
		return nil
	}

	// 若日志存放在远程业务节点，代理从该业务节点获取
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/files?archive_id=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err == nil {
			req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			client := s.controlClient
			if client == nil {
				client = &http.Client{Timeout: 15 * time.Second}
			}
			resp, err := client.Do(req)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					var remoteFiles []*model.LogFileItem
					if err := json.NewDecoder(resp.Body).Decode(&remoteFiles); err == nil {
						resp.Body.Close()
						filtered := make([]*model.LogFileItem, 0, len(remoteFiles))
						for _, f := range remoteFiles {
							if ctx.Err() != nil {
								return nil
							}
							if !model.IsInternalIndexFile(f.RelativePath) {
								filtered = append(filtered, f)
							}
						}
						return filtered
					}
				}
				resp.Body.Close()
			}
		}
		return nil
	}

	// 本地读取
	var files []*model.LogFileItem
	_ = filepath.Walk(archive.ExtractPath, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(archive.ExtractPath, p)
		cleanRel := filepath.ToSlash(rel)
		if cleanRel == "." || model.IsInternalIndexFile(cleanRel) {
			return nil
		}
		files = append(files, &model.LogFileItem{
			ArchiveID:    archive.ID,
			RelativePath: cleanRel,
			Size:         info.Size(),
			ModTime:      info.ModTime(),
			IsDirectory:  info.IsDir(),
		})
		return nil
	})
	return files
}

// RedetectArchiveCategory 重新检测指定日志归档包的组件分类并持久化更新
func (s *Server) RedetectArchiveCategory(archive *model.LogArchive, categories []*model.ComponentCategory) (string, error) {
	if archive == nil {
		return "", fmt.Errorf("archive cannot be nil")
	}
	if categories == nil {
		var err error
		categories, err = s.store.ListCategories()
		if err != nil {
			return "", err
		}
	}

	files := s.getArchiveFiles(archive)
	newCategory := rules.IdentifyArchiveCategory(archive.Filename, files, categories)
	archive.Category = newCategory
	if err := s.store.SaveArchive(archive); err != nil {
		return "", err
	}

	// 同步更新关联诊断报告中的分类（若存在）
	if rep, err := s.store.GetReport(archive.ID); err == nil && rep != nil {
		rep.Category = newCategory
		_ = s.store.SaveReport(rep)
	}

	return newCategory, nil
}

// ReDiagnoseArchive 重新执行指定归档包的故障规则诊断并持久化更新诊断报告
func (s *Server) ReDiagnoseArchive(archive *model.LogArchive) (*model.DiagnosisReport, error) {
	if archive == nil {
		return nil, fmt.Errorf("archive cannot be nil")
	}

	ruleList, err := s.store.ListRules()
	if err != nil {
		return nil, fmt.Errorf("获取规则库失败: %w", err)
	}
	noiseRules, _ := s.store.GetAINoiseRules()

	// 若分类为空，尝试重新识别分类
	if archive.Category == "" {
		categories, _ := s.store.ListCategories()
		files := s.getArchiveFiles(archive)
		archive.Category = rules.IdentifyArchiveCategory(archive.Filename, files, categories)
	}

	// 1. 若日志存放于远程 Worker 业务节点，优先分派给远程 Worker 执行高并发诊断
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		reqBody := map[string]interface{}{
			"archive_id":   archive.ID,
			"user_id":      archive.UserID,
			"archive_path": archive.Filename,
			"extract_dir":  archive.ExtractPath,
			"category":     archive.Category,
			"rules":        ruleList,
			"noise_rules":  noiseRules,
		}
		data, _ := json.Marshal(reqBody)
		url := fmt.Sprintf("http://%s:%d/api/worker/tasks/diagnose", archive.StorageNodeIP, archive.StorageNodePort)
		client := &http.Client{Timeout: 10 * time.Minute}
		req, rErr := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
		var resp *http.Response
		var err error
		if rErr == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			resp, err = client.Do(req)
		} else {
			err = rErr
		}
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var res struct {
					Status      string                 `json:"status"`
					Report      *model.DiagnosisReport `json:"report"`
					ExtractPath string                 `json:"extract_path,omitempty"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&res); err == nil && res.Report != nil {
					if res.Report.Category == "" {
						res.Report.Category = archive.Category
					}
					// 保留既有 AI 根因推演结果（若有）
					if existing, _ := s.store.GetReport(archive.ID); existing != nil && existing.AIAnalysis != nil && res.Report.AIAnalysis == nil {
						res.Report.AIAnalysis = existing.AIAnalysis
					}
					if res.ExtractPath != "" {
						archive.ExtractPath = res.ExtractPath
					}
					archive.HasReport = true
					archive.DiagnoseStatus = "completed"
					_ = s.store.SaveArchive(archive)
					_ = s.store.SaveReport(res.Report)
					return res.Report, nil
				}
			}
		}
		log.Printf("[ReDiagnose] 远程 Worker 执行诊断失败或不可达，降级本地执行: %v", err)
	}

	// 2. 本地执行诊断
	extractDir := archive.ExtractPath
	if extractDir == "" {
		extractDir = s.store.GetUserExtractDir(archive.Username, archive.ID)
	}

	info, err := os.Stat(extractDir)
	if err != nil || !info.IsDir() {
		// 严密检查：若日志包记录在远程业务存储节点上且非本地单机模式，严禁在 Manager 端盲目解压 (因原包不在本地)
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			return nil, fmt.Errorf("日志包位于远程存储节点 (%s:%d)，本地无解压目录且无法在管理节点本地解压", archive.StorageNodeIP, archive.StorageNodePort)
		}

		// 若解压目录不存在但压缩包在本地，使用带规则定制解压引擎进行恢复
		archivePath := filepath.Join(s.store.GetUserArchiveDir(archive.Username), archive.Filename)
		if aInfo, aErr := os.Stat(archivePath); aErr == nil && !aInfo.IsDir() {
			extractRules, _ := s.store.ListExtractScripts()
			files, totalLines, appliedRule, exErr := worker.ExtractArchiveWithCustomRules(archivePath, extractDir, extractRules, archive.CustomMergePrefixes...)
			if exErr != nil {
				return nil, fmt.Errorf("解压目录不存在且重新解压失败: %w", exErr)
			}
			archive.ExtractPath = extractDir
			archive.FileCount = len(files)
			archive.TotalLines = totalLines
			archive.Status = "ready"
			if appliedRule != nil {
				archive.AppliedExtractScriptID = appliedRule.ID
				archive.AppliedExtractScriptName = appliedRule.Name
			}
		} else {
			return nil, fmt.Errorf("未找到解压目录或归档文件: %s", extractDir)
		}
	}

	engine := rules.NewEngineWithNoise(ruleList, noiseRules)
	report, err := engine.DiagnoseDirectory(archive.ID, archive.UserID, archive.Filename, extractDir, archive.Category)
	if err != nil {
		return nil, fmt.Errorf("诊断执行失败: %w", err)
	}
	report.Category = archive.Category

	// 保留既有 AI 深度分析推演结果（若之前已生成）
	if existing, _ := s.store.GetReport(archive.ID); existing != nil && existing.AIAnalysis != nil && report.AIAnalysis == nil {
		report.AIAnalysis = existing.AIAnalysis
	}

	archive.HasReport = true
	archive.DiagnoseStatus = "completed"
	_ = s.store.SaveArchive(archive)
	if err := s.store.SaveReport(report); err != nil {
		return nil, fmt.Errorf("保存诊断报告失败: %w", err)
	}

	return report, nil
}

// handleRedetectArchiveCategories 批量或全量重新检测已上传日志包的组件分类
func (s *Server) handleRedetectArchiveCategories(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "仅支持 POST/PUT 方法", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	isAdmin := currentUser.Role == model.RoleAdmin

	var req struct {
		ArchiveIDs []string `json:"archive_ids,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	categories, err := s.store.ListCategories()
	if err != nil {
		http.Error(w, "获取组件分类列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var allArchives []*model.LogArchive
	if isAdmin {
		allArchives, err = s.store.ListArchives("", true)
	} else {
		allArchives, err = s.store.ListArchives(currentUser.Username, false)
	}
	if err != nil {
		http.Error(w, "获取日志归档列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetMap := make(map[string]bool)
	for _, id := range req.ArchiveIDs {
		targetMap[strings.TrimSpace(id)] = true
	}

	type RedetectItemResult struct {
		ID          string `json:"id"`
		Filename    string `json:"filename"`
		OldCategory string `json:"old_category"`
		NewCategory string `json:"new_category"`
		Changed     bool   `json:"changed"`
	}

	var results []RedetectItemResult
	total := 0
	updated := 0

	for _, a := range allArchives {
		if a == nil {
			continue
		}
		if len(targetMap) > 0 && !targetMap[a.ID] {
			continue
		}
		// 权限校验：非管理员只能操作自己上传的日志包
		if !isAdmin && a.Username != currentUser.Username {
			continue
		}

		total++
		oldCat := a.Category
		newCat, err := s.RedetectArchiveCategory(a, categories)
		if err != nil {
			continue
		}
		changed := (oldCat != newCat)
		if changed {
			updated++
		}
		results = append(results, RedetectItemResult{
			ID:          a.ID,
			Filename:    a.Filename,
			OldCategory: oldCat,
			NewCategory: newCat,
			Changed:     changed,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"total":   total,
		"updated": updated,
		"results": results,
		"message": fmt.Sprintf("已完成 %d 个日志包的分类重新检测，其中 %d 个分类已更新", total, updated),
	})
}

// ================= 日志检索中心 =================

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	defer func() {
		s.RecordSearchMetrics(time.Since(startTime))
	}()

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var q model.SearchQuery
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if q.ArchiveID == "" {
		http.Error(w, "请选择要检索的日志包", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(q.ArchiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}

	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != q.ArchiveID {
			http.Error(w, "分享凭证无效或无权检索此日志", http.StatusForbidden)
			return
		}
	}

	if archive.ExtractPath == "" || archive.Status != "ready" {
		http.Error(w, "该日志包尚未就绪，解包分析中", http.StatusBadRequest)
		return
	}

	resp, err := s.searchArchiveOnStorage(r.Context(), archive, q)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, fmt.Sprintf("检索失败: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// ================= 服务分类管理 =================

func (s *Server) handleReports(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	archiveID := strings.TrimPrefix(r.URL.Path, "/api/reports/")
	archiveID = strings.TrimSuffix(archiveID, "/rediagnose")
	archiveID = strings.TrimSuffix(archiveID, "/diagnose")
	archiveID = strings.TrimSuffix(archiveID, "/re-diagnose")
	archiveID = strings.Trim(archiveID, "/")

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档不存在", http.StatusNotFound)
		return
	}

	isAdmin := currentUser.Role == "admin"
	isOwner := archive.UserID == currentUser.ID

	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != archiveID {
			http.Error(w, "分享凭证无效或无权访问此报告", http.StatusForbidden)
			return
		}
	}

	// 支持通过 POST / PUT 请求触发重新诊断并直接返回更新后的报告
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if currentUser.Role == "guest" || (!isAdmin && !isOwner) {
			http.Error(w, "无权对该日志归档包执行重新诊断", http.StatusForbidden)
			return
		}
		report, err := s.ReDiagnoseArchive(archive)
		if err != nil {
			http.Error(w, "重新诊断失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "report", "rediagnose", archive.ID, archive.Filename,
			"重新触发故障诊断", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
		return
	}

	report, err := s.store.GetReport(archiveID)
	if err != nil {
		http.Error(w, "诊断报告生成中或不存在", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

func detectArchiveFormat(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return "tgz"
	case strings.HasSuffix(lower, ".zip"):
		return "zip"
	case strings.HasSuffix(lower, ".7z"):
		return "7z"
	case strings.HasSuffix(lower, ".rar"):
		return "rar"
	case strings.HasSuffix(lower, ".tar.xz"):
		return "tar.xz"
	case strings.HasSuffix(lower, ".txz"):
		return "txz"
	case strings.HasSuffix(lower, ".tar.zst"):
		return "tar.zst"
	case strings.HasSuffix(lower, ".tzst"):
		return "tzst"
	case strings.HasSuffix(lower, ".tar.lz4"):
		return "tar.lz4"
	case strings.HasSuffix(lower, ".tlz4"):
		return "tlz4"
	case strings.HasSuffix(lower, ".tar.bz2"):
		return "tar.bz2"
	case strings.HasSuffix(lower, ".tbz2"):
		return "tbz2"
	case strings.HasSuffix(lower, ".tar"):
		return "tar"
	case strings.HasSuffix(lower, ".gz"):
		return "gz"
	case strings.HasSuffix(lower, ".bz2"):
		return "bz2"
	case strings.HasSuffix(lower, ".xz"):
		return "xz"
	case strings.HasSuffix(lower, ".zst"):
		return "zst"
	case strings.HasSuffix(lower, ".lz4"):
		return "lz4"
	default:
		return "log"
	}
}

// ================= 日志快速分享 API =================

// handleShares POST /api/shares 创建分享凭证
func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式无法创建新的分享链接", http.StatusForbidden)
		return
	}

	var req struct {
		ArchiveID string `json:"archive_id"`
		FilePath  string `json:"file_path"`
		JobID     string `json:"job_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.ArchiveID == "" {
		http.Error(w, "archive_id 不能为空", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	tokenBytes := make([]byte, 16)
	_, _ = rand.Read(tokenBytes)
	shareID := fmt.Sprintf("sh_%s", hex.EncodeToString(tokenBytes))

	share := &model.ShareLink{
		ID:        shareID,
		ArchiveID: req.ArchiveID,
		FilePath:  req.FilePath,
		JobID:     req.JobID,
		CreatedBy: currentUser.Username,
		CreatedAt: time.Now(),
		ExpiresAt: time.Time{}, // 永久有效
	}

	if err := s.store.SaveShareLink(share); err != nil {
		http.Error(w, "保存分享记录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"share_id":     share.ID,
		"archive_id":   share.ArchiveID,
		"file_path":    share.FilePath,
		"job_id":       share.JobID,
		"created_by":   share.CreatedBy,
		"created_at":   share.CreatedAt,
		"archive_name": archive.Filename,
	})
}

// handleShareItem GET /api/shares/{id} 获取分享详情
func (s *Server) handleShareItem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	shareID := strings.TrimPrefix(r.URL.Path, "/api/shares/")
	share, err := s.store.GetShareLink(shareID)
	if err != nil {
		http.Error(w, "分享链接不存在或已过期", http.StatusNotFound)
		return
	}

	archive, err := s.store.GetArchive(share.ArchiveID)
	if err != nil {
		http.Error(w, "关联的归档日志已不存在或已删除", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"share_id":   share.ID,
		"archive_id": share.ArchiveID,
		"file_path":  share.FilePath,
		"job_id":     share.JobID,
		"created_by": share.CreatedBy,
		"created_at": share.CreatedAt,
		"archive":    archive,
	})
}

// ================= 高可用 HA API 处理函数 =================

func (s *Server) handleArchivePin(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ArchiveID string `json:"archive_id"`
		Pinned    bool   `json:"pinned"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}
	if currentUser.Role != model.RoleAdmin && archive.Username != currentUser.Username {
		http.Error(w, "无权修改该日志包的保护状态", http.StatusForbidden)
		return
	}

	updated, err := s.store.SetArchivePinned(req.ArchiveID, req.Pinned)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	pinDesc := "锁定日志包(防自动清理与防误删)"
	if !req.Pinned {
		pinDesc = "解除日志包锁定保护"
	}
	s.RecordAuditLog(r, currentUser, "archive", "pin", archive.ID, archive.Filename, pinDesc, "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(updated)
}

// executeChartForFile 统一执行单个日志文件的时序图表解析 (自动兼容远程 Worker 存储代理与本地执行)
func (s *Server) executeChartForFile(ctx context.Context, archive *model.LogArchive, rule *model.ChartScriptRule, filePath string, opts worker.ChartEngineOptions) (*model.ChartDataResponse, error) {
	if archive == nil || rule == nil || filePath == "" {
		return nil, errors.New("缺少必要的归档、规则或文件路径参数")
	}

	// 远程存储节点代理转发
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		execPayload := worker.ChartExecReq{
			ExtractPath:          archive.ExtractPath,
			FilePath:             filePath,
			Rule:                 rule,
			TargetGroup:          opts.TargetGroup,
			StartTime:            opts.StartTime,
			EndTime:              opts.EndTime,
			MaxPoints:            opts.MaxPoints,
			BucketCount:          opts.BucketCount,
			CoreDrilldown:        opts.CoreDrilldown,
			ViewMode:             opts.ViewMode,
			MetricDimension:      opts.MetricDimension,
			DeviceExcludePattern: opts.DeviceExcludePattern,
			DeviceIncludePattern: opts.DeviceIncludePattern,
		}
		payloadBytes, err := json.Marshal(execPayload)
		if err != nil {
			return nil, err
		}
		url := fmt.Sprintf("http://%s:%d/api/worker/chart/execute", archive.StorageNodeIP, archive.StorageNodePort)
		postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payloadBytes))
		if err != nil {
			return nil, err
		}
		postReq.Header.Set("Content-Type", "application/json")
		postReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		postResp, err := s.httpClient.Do(postReq)
		if err != nil {
			return nil, fmt.Errorf("业务节点连接失败: %w", err)
		}
		defer postResp.Body.Close()
		if postResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(postResp.Body)
			return nil, fmt.Errorf("worker 状态码 %d: %s", postResp.StatusCode, string(body))
		}
		var remoteResp model.ChartDataResponse
		if err := json.NewDecoder(postResp.Body).Decode(&remoteResp); err != nil {
			return nil, err
		}
		return &remoteResp, nil
	}

	// 本地执行 (单节点或本地存储模式)
	fullPath := filepath.Join(archive.ExtractPath, filePath)
	if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
		return nil, errors.New("非法文件路径")
	}

	engine := worker.NewChartEngine()
	return engine.ExecuteScriptWithOptions(ctx, rule, fullPath, opts)
}

// extractMeaningfulNodeName 从单个相对路径中推断有意义的节点名称
func extractMeaningfulNodeName(relPath string) string {
	norm := filepath.ToSlash(relPath)
	reNode := regexp.MustCompile(`(?i)(?:^|/)(node[-_]?\d+|host[-_]?\d+|osd[._]?\d+|server[-_]?\d+|\d{1,3}(?:\.\d{1,3}){3}[^/]*)`)
	if m := reNode.FindStringSubmatch(norm); len(m) > 1 {
		return m[1]
	}
	dir := filepath.Dir(norm)
	if dir != "." && dir != "/" && dir != "" {
		parts := strings.Split(dir, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			p := parts[i]
			if p == "" || p == "." {
				continue
			}
			lower := strings.ToLower(p)
			if lower != "var" && lower != "etc" && lower != "usr" && lower != "tmp" && lower != "log" && lower != "logs" {
				return p
			}
		}
	}
	base := filepath.Base(norm)
	if base != "" && base != "." {
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	return "单机/默认节点"
}

// InferDivergentNodeNames 计算一组文件路径中最开始不一样的那一级目录作为节点名称
func InferDivergentNodeNames(paths []string) map[string]string {
	result := make(map[string]string, len(paths))
	if len(paths) == 0 {
		return result
	}
	if len(paths) == 1 {
		result[paths[0]] = extractMeaningfulNodeName(paths[0])
		return result
	}

	type pathDirs struct {
		raw  string
		dirs []string
	}
	parsed := make([]pathDirs, len(paths))
	maxDepth := 0
	for i, p := range paths {
		norm := filepath.ToSlash(p)
		dir := filepath.Dir(norm)
		var dirs []string
		if dir != "." && dir != "/" && dir != "" {
			dirs = strings.Split(dir, "/")
		}
		parsed[i] = pathDirs{raw: p, dirs: dirs}
		if len(dirs) > maxDepth {
			maxDepth = len(dirs)
		}
	}

	// 逐层扫描，寻找最开始出现不同目录名的层级
	divergentLevel := -1
	for lvl := 0; lvl < maxDepth; lvl++ {
		seen := make(map[string]bool)
		hasMissing := false
		for _, pd := range parsed {
			if lvl < len(pd.dirs) {
				seen[pd.dirs[lvl]] = true
			} else {
				hasMissing = true
			}
		}
		// 若当前层级出现了多个不同目录名，或者有些路径在此层已终止而有些还有更深目录 -> 当前层级为最开始不一样的目录层级
		if len(seen) > 1 || (len(seen) == 1 && hasMissing) {
			divergentLevel = lvl
			break
		}
	}

	for _, pd := range parsed {
		if divergentLevel >= 0 && divergentLevel < len(pd.dirs) {
			result[pd.raw] = pd.dirs[divergentLevel]
		} else {
			result[pd.raw] = extractMeaningfulNodeName(pd.raw)
		}
	}
	return result
}

// detectArchiveAvailableCharts 嗅探归档包内所有匹配的时序/火焰图表文件，按图表类型聚类并提取多节点分布
func (s *Server) detectArchiveAvailableCharts(archive *model.LogArchive) (*model.AvailableChartsResponse, error) {
	if archive == nil {
		return nil, errors.New("archive is nil")
	}

	files := s.getArchiveFiles(archive)
	return s.detectArchiveChartsFromFiles(archive, files)
}

func (s *Server) detectArchiveChartsFromFiles(archive *model.LogArchive, files []*model.LogFileItem) (*model.AvailableChartsResponse, error) {
	if files == nil {
		files = []*model.LogFileItem{}
	}

	rules, err := s.store.ListChartScripts()
	if err != nil {
		rules = []*model.ChartScriptRule{}
	}

	// 缓存预编译正则
	type compiledRule struct {
		rule  *model.ChartScriptRule
		regex *regexp.Regexp
	}
	var cRules []compiledRule
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		pat := strings.TrimSpace(r.FilePattern)
		if pat == "" {
			continue
		}
		cr := compiledRule{rule: r}
		if reg, err := regexp.Compile(pat); err == nil {
			cr.regex = reg
		}
		cRules = append(cRules, cr)
	}

	formatSize := func(b int64) string {
		if b < 1024 {
			return fmt.Sprintf("%d B", b)
		} else if b < 1024*1024 {
			return fmt.Sprintf("%.1f KB", float64(b)/1024)
		} else if b < 1024*1024*1024 {
			return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
		}
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	}

	enrichCategoryAndMeta := func(rule *model.ChartScriptRule) (cat, label, icon, viewMode string, tags, options []string) {
		idLower := strings.ToLower(rule.ID)
		nameLower := strings.ToLower(rule.Name)
		inter := strings.ToLower(rule.Interpreter)

		if strings.Contains(idLower, "iostat") || strings.Contains(nameLower, "iostat") || strings.Contains(inter, "iostat") {
			return "disk", "磁盘 I/O", "💽", "line",
				[]string{"%util", "r_await", "w_await", "IOPS", "aqu-sz"},
				[]string{"%util", "w_await", "r_await", "r/s", "w/s", "rkB/s", "wkB/s"}
		}
		if strings.Contains(idLower, "vmstat") || strings.Contains(nameLower, "vmstat") || strings.Contains(inter, "vmstat") {
			return "cpu", "CPU 与负载", "⚡", "line",
				[]string{"cpu_util", "run_queue", "free_mem", "context_switch", "iowait"},
				[]string{"cpu_util", "us", "sy", "wa", "r", "free_mb", "cs", "in"}
		}
		if strings.Contains(idLower, "mpstat") || strings.Contains(nameLower, "mpstat") || strings.Contains(inter, "mpstat") {
			return "cpu", "CPU 与负载", "⚡", "heatmap",
				[]string{"%usr", "%sys", "%iowait", "多核时序热力图"},
				[]string{"%usr", "%sys", "%iowait", "%soft", "%util"}
		}
		if strings.Contains(idLower, "sar_dev") || strings.Contains(nameLower, "sar") || strings.Contains(inter, "sar_dev") {
			return "network", "网络流量", "🌐", "line",
				[]string{"rxkB/s", "txkB/s", "rxpck/s", "txpck/s", "drop/err"},
				[]string{"rxkB/s", "txkB/s", "rxpck/s", "txpck/s", "%ifutil"}
		}
		if strings.Contains(idLower, "meminfo") || strings.Contains(nameLower, "meminfo") || strings.Contains(inter, "meminfo") {
			return "memory", "内存全景", "🧠", "line",
				[]string{"MemAvailable", "MemFree", "Dirty", "Slab", "AnonPages"},
				[]string{"MemAvailable", "MemFree", "Dirty", "Slab"}
		}
		if strings.Contains(idLower, "buddyinfo") || strings.Contains(nameLower, "buddyinfo") || strings.Contains(inter, "buddyinfo") {
			return "memory", "内存全景", "🧠", "line",
				[]string{"碎片化比率", "Order 0~10", "高阶空闲"},
				[]string{"碎片化比率", "Order 0", "Order 10"}
		}
		if strings.Contains(idLower, "interrupt") || strings.Contains(nameLower, "interrupt") || strings.Contains(inter, "interrupt") {
			return "interrupts", "中断调度", "🔀", "line",
				[]string{"IRQs/s", "IPI核间", "LOC时钟", "网卡中断"},
				[]string{"总中断速率", "LOC", "RES"}
		}
		if strings.Contains(idLower, "perf") || strings.Contains(nameLower, "perf") || strings.Contains(inter, "perf") {
			return "perf", "性能火焰图", "🔥", "flamegraph",
				[]string{"调用栈火焰图", "热点函数", "内核符号"},
				[]string{"总采样占比"}
		}
		if strings.Contains(idLower, "pump") || strings.Contains(nameLower, "pump") || strings.Contains(inter, "pump") {
			return "pump", "业务打点", "📊", "line",
				[]string{"时延打点", "QPS吞吐", "聚类分组"},
				[]string{"延时均值", "打点QPS"}
		}
		if strings.Contains(idLower, "ipcs") || strings.Contains(nameLower, "ipcs") || strings.Contains(inter, "ipcs") {
			return "system", "进程间通信", "📦", "line",
				[]string{"共享内存", "信号量", "消息队列"},
				[]string{"共享内存字节", "信号量集"}
		}
		return "custom", "自定义分析", "📈", "line",
			[]string{"自定义指标"},
			[]string{"默认指标"}
	}

	var matchedItems []model.AvailableChartItem
	categoryCounts := make(map[string]int)

	for _, f := range files {
		if f.IsDirectory || f.Size == 0 || model.IsInternalIndexFile(f.RelativePath) {
			continue
		}
		fileName := filepath.Base(f.RelativePath)

		for _, cr := range cRules {
			isMatched := false
			if cr.regex != nil {
				if cr.regex.MatchString(f.RelativePath) || cr.regex.MatchString(fileName) {
					isMatched = true
				}
			}
			if !isMatched {
				if m, _ := filepath.Match(cr.rule.FilePattern, fileName); m {
					isMatched = true
				}
			}

			if isMatched {
				host := extractMeaningfulNodeName(f.RelativePath)

				cat, label, icon, viewMode, tags, _ := enrichCategoryAndMeta(cr.rule)
				categoryCounts[cat]++

				matchedItems = append(matchedItems, model.AvailableChartItem{
					FileRelativePath:  f.RelativePath,
					FileName:          fileName,
					FileSize:          f.Size,
					FileSizeFormatted: formatSize(f.Size),
					HostOrNode:        host,
					RuleID:            cr.rule.ID,
					RuleName:          cr.rule.Name,
					Category:          cat,
					CategoryLabel:     label,
					CategoryIcon:      icon,
					Interpreter:       cr.rule.Interpreter,
					ViewMode:          viewMode,
					Description:       cr.rule.Description,
					MetricTags:        tags,
				})
			}
		}
	}

	// 聚类为 ChartFamily
	familyMap := make(map[string]*model.ChartFamily)
	for _, item := range matchedItems {
		fam, ok := familyMap[item.RuleID]
		if !ok {
			var targetRule *model.ChartScriptRule
			for _, cr := range cRules {
				if cr.rule.ID == item.RuleID {
					targetRule = cr.rule
					break
				}
			}
			_, _, _, _, _, options := enrichCategoryAndMeta(targetRule)
			fam = &model.ChartFamily{
				FamilyID:       "family_" + item.RuleID,
				RuleID:         item.RuleID,
				RuleName:       item.RuleName,
				Category:       item.Category,
				CategoryLabel:  item.CategoryLabel,
				CategoryIcon:   item.CategoryIcon,
				ViewMode:       item.ViewMode,
				SupportedModes: []string{"overlay", "delta"},
				MetricOptions:  options,
				CompareEnabled: targetRule != nil && targetRule.EnableCompare,
				NodeItems:      []model.AvailableChartItem{},
			}
			familyMap[item.RuleID] = fam
		}
		fam.NodeItems = append(fam.NodeItems, item)
	}

	var families []model.ChartFamily
	nodeSet := make(map[string]bool)
	chartNodeMap := make(map[string]string)

	for _, fam := range familyMap {
		var famPaths []string
		for _, ni := range fam.NodeItems {
			famPaths = append(famPaths, ni.FileRelativePath)
		}
		divergentNames := InferDivergentNodeNames(famPaths)
		nodeDedup := make(map[string]bool)
		for idx := range fam.NodeItems {
			path := fam.NodeItems[idx].FileRelativePath
			if name, ok := divergentNames[path]; ok && name != "" {
				fam.NodeItems[idx].HostOrNode = name
			}
			chartNodeMap[fam.RuleID+"#"+path] = fam.NodeItems[idx].HostOrNode
			nodeDedup[fam.NodeItems[idx].HostOrNode] = true
			nodeSet[fam.NodeItems[idx].HostOrNode] = true
		}
		fam.NodeCount = len(nodeDedup)
		families = append(families, *fam)
	}

	// 同步更新 matchedItems 里的 HostOrNode
	for i := range matchedItems {
		key := matchedItems[i].RuleID + "#" + matchedItems[i].FileRelativePath
		if n, ok := chartNodeMap[key]; ok {
			matchedItems[i].HostOrNode = n
		}
	}

	// 排序 families：覆盖节点数降序，相同按规则名称升序
	sort.Slice(families, func(i, j int) bool {
		if families[i].NodeCount != families[j].NodeCount {
			return families[i].NodeCount > families[j].NodeCount
		}
		return families[i].RuleName < families[j].RuleName
	})

	var nodes []string
	for n := range nodeSet {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)

	catLabelMap := map[string]struct{ label, icon string }{
		"disk":       {"磁盘 I/O", "💽"},
		"cpu":        {"CPU 与负载", "⚡"},
		"memory":     {"内存全景", "🧠"},
		"network":    {"网络流量", "🌐"},
		"interrupts": {"中断调度", "🔀"},
		"perf":       {"性能火焰图", "🔥"},
		"pump":       {"业务打点", "📊"},
		"system":     {"进程间通信", "📦"},
		"custom":     {"自定义分析", "📈"},
	}

	var categories []model.ChartCategoryCount
	for k, count := range categoryCounts {
		meta := catLabelMap[k]
		if meta.label == "" {
			meta.label = k
			meta.icon = "📈"
		}
		categories = append(categories, model.ChartCategoryCount{
			Key:   k,
			Label: meta.label,
			Icon:  meta.icon,
			Count: count,
		})
	}
	sort.Slice(categories, func(i, j int) bool {
		return categories[i].Count > categories[j].Count
	})

	resp := &model.AvailableChartsResponse{
		ArchiveID:   archive.ID,
		ArchiveName: archive.Filename,
		TotalCharts: len(matchedItems),
		Categories:  categories,
		Nodes:       nodes,
		Families:    families,
		Charts:      matchedItems,
	}

	return resp, nil
}

// asyncPrewarmAvailableCharts 在用户浏览图表大厅时，后台无感预热高频/PUMP时序解析缓存
func (s *Server) asyncPrewarmAvailableCharts(archive *model.LogArchive, charts []model.AvailableChartItem) {
	if archive == nil || len(charts) == 0 {
		return
	}
	// 针对 pump 业务打点等高开销时序文件进行 JIT 预热
	var targetCharts []model.AvailableChartItem
	for _, c := range charts {
		if c.Category == "pump" || strings.Contains(strings.ToLower(c.RuleID), "pump") || strings.Contains(strings.ToLower(c.Interpreter), "pump") {
			targetCharts = append(targetCharts, c)
		}
	}
	if len(targetCharts) == 0 {
		return
	}

	engine := worker.NewChartEngine()
	for _, item := range targetCharts {
		rule, err := s.store.GetChartScript(item.RuleID)
		if err != nil || rule == nil || !rule.Enabled {
			continue
		}
		fullPath := filepath.Join(archive.ExtractPath, item.FileRelativePath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = engine.ExecuteScriptWithOptions(ctx, rule, fullPath, worker.ChartEngineOptions{
			TargetGroup: "__all__",
			MaxPoints:   1500,
			BucketCount: 1000,
			ViewMode:    "",
		})
		cancel()
	}
}

// handleChartCompare 多节点跨机时序性能共图对比与基线偏差分析
func (s *Server) handleChartCompare(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 方法", http.StatusMethodNotAllowed)
		return
	}

	var req model.ChartCompareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.RuleID == "" || len(req.FilePaths) == 0 {
		http.Error(w, "缺少必要的 rule_id 或 file_paths", http.StatusBadRequest)
		return
	}

	rule, err := s.store.GetChartScript(req.RuleID)
	if err != nil || rule == nil {
		http.Error(w, "未找到指定的图表解析规则", http.StatusNotFound)
		return
	}
	if !rule.Enabled {
		http.Error(w, "图表解析规则已被禁用", http.StatusBadRequest)
		return
	}
	if !rule.EnableCompare {
		http.Error(w, fmt.Sprintf("图表规则「%s」未开启跨节点共图对比功能", rule.Name), http.StatusBadRequest)
		return
	}

	type nodeParseResult struct {
		filePath string
		nodeName string
		chart    *model.ChartDataResponse
		err      error
	}

	results := make([]nodeParseResult, len(req.FilePaths))
	var wg sync.WaitGroup

	divergentMap := InferDivergentNodeNames(req.FilePaths)
	inferNodeFromPath := func(idx int, p string) string {
		if idx < len(req.Nodes) && req.Nodes[idx] != "" {
			return req.Nodes[idx]
		}
		if name, ok := divergentMap[p]; ok && name != "" {
			return name
		}
		return fmt.Sprintf("节点 %d", idx+1)
	}

	maxPoints := req.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1200
	}

	targetMetrics := []string{}
	if len(req.Metrics) > 0 {
		for _, m := range req.Metrics {
			m = strings.TrimSpace(m)
			if m != "" {
				targetMetrics = append(targetMetrics, m)
			}
		}
	} else if strings.TrimSpace(req.Metric) != "" {
		targetMetrics = append(targetMetrics, strings.TrimSpace(req.Metric))
	}

	for i, fp := range req.FilePaths {
		wg.Add(1)
		go func(idx int, path string) {
			defer wg.Done()
			nodeName := inferNodeFromPath(idx, path)
			opts := worker.ChartEngineOptions{
				StartTime:   req.StartTime,
				EndTime:     req.EndTime,
				MaxPoints:   maxPoints,
				TargetGroup: "__all__",
				ViewMode:    "line",
			}
			chartData, err := s.executeChartForFile(r.Context(), archive, rule, path, opts)
			results[idx] = nodeParseResult{
				filePath: path,
				nodeName: nodeName,
				chart:    chartData,
				err:      err,
			}
		}(i, fp)
	}
	wg.Wait()

	var validResults []nodeParseResult
	var orderedGroups []model.ChartGroupMeta
	groupSeen := make(map[string]bool)
	groupMetricsMap := make(map[string][]string)
	metricLabelsMap := make(map[string]string)
	groupMetricSeen := make(map[string]map[string]bool)
	availableMetricsMap := make(map[string]bool)
	availableDevicesMap := make(map[string]bool)

	for _, res := range results {
		if res.err == nil && res.chart != nil {
			validResults = append(validResults, res)
			for _, grp := range res.chart.Groups {
				if grp.Name != "" && !groupSeen[grp.Name] {
					groupSeen[grp.Name] = true
					orderedGroups = append(orderedGroups, grp)
				}
			}
			for _, s := range res.chart.Series {
				grpName := s.Group
				if grpName == "" && len(res.chart.Groups) > 0 {
					grpName = res.chart.Groups[0].Name
				}
				mKey := s.Metric
				if mKey == "" {
					mKey = s.Name
				}
				if mKey != "" {
					availableMetricsMap[mKey] = true
					if _, exists := metricLabelsMap[mKey]; !exists && s.Name != "" {
						metricLabelsMap[mKey] = s.Name
					}
					if grpName != "" {
						if groupMetricSeen[grpName] == nil {
							groupMetricSeen[grpName] = make(map[string]bool)
						}
						if !groupMetricSeen[grpName][mKey] {
							groupMetricSeen[grpName][mKey] = true
							groupMetricsMap[grpName] = append(groupMetricsMap[grpName], mKey)
						}
					}
				}
				if s.Target != "" && !strings.EqualFold(s.Target, "baseline") && !strings.EqualFold(s.Target, "all") && !strings.Contains(s.Target, " ") {
					availableDevicesMap[s.Target] = true
				}
			}
		}
	}

	if len(validResults) == 0 {
		var firstErr string
		for _, res := range results {
			if res.err != nil {
				firstErr = res.err.Error()
				break
			}
		}
		http.Error(w, "多节点解析全部失败: "+firstErr, http.StatusInternalServerError)
		return
	}

	// 确定当前生效的指标分组 (优先使用请求指定的 TargetGroup，默认取第 1 个分组)
	effectiveGroup := strings.TrimSpace(req.TargetGroup)
	if effectiveGroup == "" || !groupSeen[effectiveGroup] {
		if len(orderedGroups) > 0 {
			effectiveGroup = orderedGroups[0].Name
		}
	}

	// 若未显式传入 metrics，优先选取当前分组下的前 1~4 个指标
	if len(targetMetrics) == 0 {
		if effectiveGroup != "" && len(groupMetricsMap[effectiveGroup]) > 0 {
			for idx, m := range groupMetricsMap[effectiveGroup] {
				if idx >= 4 {
					break
				}
				targetMetrics = append(targetMetrics, m)
			}
		} else if len(validResults[0].chart.Series) > 0 {
			m := validResults[0].chart.Series[0].Metric
			if m == "" {
				m = validResults[0].chart.Series[0].Name
			}
			targetMetrics = append(targetMetrics, m)
		} else {
			targetMetrics = append(targetMetrics, "default")
		}
	}

	// 1. 构建时间轴对齐网格与分桶 (Peak-Preserving Bucketing)
	timeSet := make(map[string]bool)
	for _, res := range validResults {
		if res.chart.XAxis.Data != nil {
			for _, t := range res.chart.XAxis.Data {
				timeSet[t] = true
			}
		}
	}

	var allTimestamps []string
	for t := range timeSet {
		allTimestamps = append(allTimestamps, t)
	}
	sort.Strings(allTimestamps)

	var unifiedTimestamps []string
	type bucketRange struct {
		startIdx int
		endIdx   int
	}
	var buckets []bucketRange

	if len(allTimestamps) > maxPoints {
		step := float64(len(allTimestamps)) / float64(maxPoints)
		buckets = make([]bucketRange, maxPoints)
		unifiedTimestamps = make([]string, maxPoints)
		for i := 0; i < maxPoints; i++ {
			s := int(float64(i) * step)
			e := int(float64(i+1) * step)
			if e > len(allTimestamps) {
				e = len(allTimestamps)
			}
			if s >= len(allTimestamps) {
				s = len(allTimestamps) - 1
			}
			buckets[i] = bucketRange{startIdx: s, endIdx: e}
			unifiedTimestamps[i] = allTimestamps[s]
		}
	} else {
		unifiedTimestamps = allTimestamps
		buckets = make([]bucketRange, len(allTimestamps))
		for i := range allTimestamps {
			buckets[i] = bucketRange{startIdx: i, endIdx: i + 1}
		}
	}

	timeToBucket := make(map[string]int, len(allTimestamps))
	for bIdx, b := range buckets {
		for i := b.startIdx; i < b.endIdx; i++ {
			timeToBucket[allTimestamps[i]] = bIdx
		}
	}

	// 2. 针对勾选的每个指标，分别构建多节点折线图组 (MetricCompareGroup)
	var metricCharts []model.MetricCompareGroup

	for _, curMetric := range targetMetrics {
		var curSeries []model.ChartSeries
		curUnit := ""

		for _, res := range validResults {
			var matchedSeries *model.ChartSeries

			// 筛选候选系列：若指定了 TargetDevice，优先筛选对应设备的系列
			candidateSeries := res.chart.Series
			if req.TargetDevice != "" {
				var devSeries []model.ChartSeries
				for _, s := range res.chart.Series {
					if strings.EqualFold(s.Target, req.TargetDevice) {
						devSeries = append(devSeries, s)
					}
				}
				if len(devSeries) > 0 {
					candidateSeries = devSeries
				}
			}

			// 第 1 轮：优先在 effectiveGroup 下严格匹配 Metric 或 Name
			if effectiveGroup != "" {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Group, effectiveGroup) {
						if strings.EqualFold(s.Metric, curMetric) || strings.EqualFold(s.Name, curMetric) {
							matchedSeries = &s
							break
						}
					}
				}
			}

			// 第 2 轮：跨分组严格匹配 Metric 或 Name
			if matchedSeries == nil {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Metric, curMetric) || strings.EqualFold(s.Name, curMetric) {
						matchedSeries = &s
						break
					}
				}
			}

			// 第 3 轮：在 effectiveGroup 下包含匹配
			if matchedSeries == nil && effectiveGroup != "" {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Group, effectiveGroup) {
						if strings.Contains(strings.ToLower(s.Name), strings.ToLower(curMetric)) ||
							(s.Metric != "" && strings.Contains(strings.ToLower(curMetric), strings.ToLower(s.Metric))) {
							matchedSeries = &s
							break
						}
					}
				}
			}

			// 第 4 轮：全局包含匹配
			if matchedSeries == nil {
				for _, s := range candidateSeries {
					if strings.Contains(strings.ToLower(s.Name), strings.ToLower(curMetric)) ||
						(s.Metric != "" && strings.Contains(strings.ToLower(curMetric), strings.ToLower(s.Metric))) {
						matchedSeries = &s
						break
					}
				}
			}

			// 第 5 轮：兜底匹配
			if matchedSeries == nil && len(candidateSeries) > 0 && len(targetMetrics) == 1 {
				matchedSeries = &candidateSeries[0]
			}

			if matchedSeries == nil {
				continue
			}

			if curUnit == "" && matchedSeries.Unit != "" {
				curUnit = matchedSeries.Unit
			}

			alignedVals := make([]float64, len(unifiedTimestamps))
			alignedLines := make([]int, len(unifiedTimestamps))
			hasBucketVal := make([]bool, len(unifiedTimestamps))
			srcTimes := res.chart.XAxis.Data
			srcLines := matchedSeries.LineNumbers
			if len(srcLines) == 0 {
				srcLines = res.chart.XAxis.LineNumbers
			}

			for srcIdx, t := range srcTimes {
				if bIdx, ok := timeToBucket[t]; ok {
					if srcIdx < len(matchedSeries.Data) {
						v := matchedSeries.Data[srcIdx]
						// 桶内保留峰值 (Peak-preserving: 最大值)
						if !hasBucketVal[bIdx] || v > alignedVals[bIdx] {
							alignedVals[bIdx] = v
							if srcIdx < len(srcLines) {
								alignedLines[bIdx] = srcLines[srcIdx]
							}
							hasBucketVal[bIdx] = true
						}
					}
				}
			}

			var lastVal float64
			var lastLine int
			for i := 0; i < len(unifiedTimestamps); i++ {
				if hasBucketVal[i] {
					lastVal = alignedVals[i]
					lastLine = alignedLines[i]
				} else {
					alignedVals[i] = lastVal
					alignedLines[i] = lastLine
				}
			}

			seriesName := fmt.Sprintf("[%s] %s", res.nodeName, matchedSeries.Name)
			curSeries = append(curSeries, model.ChartSeries{
				Name:        seriesName,
				Metric:      curMetric,
				Group:       "多节点对比",
				Target:      res.nodeName,
				Unit:        matchedSeries.Unit,
				ChartType:   "line",
				Tags:        map[string]string{"node": res.nodeName, "file": res.filePath, "metric": curMetric},
				Data:        alignedVals,
				LineNumbers: alignedLines,
			})
		}

		if len(curSeries) > 0 {
			metricCharts = append(metricCharts, model.MetricCompareGroup{
				Metric: curMetric,
				Unit:   curUnit,
				Series: curSeries,
			})
		}
	}

	// 兼容原单系列输出 (使用首个指标的系列)
	var alignedSeries []model.ChartSeries
	var primaryUnit string
	primaryMetric := targetMetrics[0]
	if len(metricCharts) > 0 {
		alignedSeries = metricCharts[0].Series
		primaryUnit = metricCharts[0].Unit
		primaryMetric = metricCharts[0].Metric
	}

	// 3. 计算首指标集群基线与偏斜度 (兼容保留)
	baselineVals := make([]float64, len(unifiedTimestamps))
	for tIdx := range unifiedTimestamps {
		var slotVals []float64
		for _, s := range alignedSeries {
			if tIdx < len(s.Data) {
				slotVals = append(slotVals, s.Data[tIdx])
			}
		}
		if len(slotVals) > 0 {
			sort.Float64s(slotVals)
			mid := len(slotVals) / 2
			if len(slotVals)%2 == 0 {
				baselineVals[tIdx] = (slotVals[mid-1] + slotVals[mid]) / 2.0
			} else {
				baselineVals[tIdx] = slotVals[mid]
			}
		}
	}

	baselineSeries := &model.ChartSeries{
		Name:      fmt.Sprintf("[集群基线中位数] %s", primaryMetric),
		Metric:    primaryMetric,
		Group:     "集群基线",
		Target:    "baseline",
		Unit:      primaryUnit,
		ChartType: "line",
		Data:      baselineVals,
	}

	var nodeSkews []model.NodeComparisonSkew
	for _, s := range alignedSeries {
		nodeName := s.Tags["node"]
		var sumVal, peakVal float64
		for _, v := range s.Data {
			sumVal += v
			if v > peakVal {
				peakVal = v
			}
		}
		avgVal := 0.0
		if len(s.Data) > 0 {
			avgVal = sumVal / float64(len(s.Data))
		}
		nodeSkews = append(nodeSkews, model.NodeComparisonSkew{
			Node:      nodeName,
			PeakValue: math.Round(peakVal*100) / 100,
			AvgValue:  math.Round(avgVal*100) / 100,
		})
	}

	var deltaSeries []model.ChartSeries
	for _, s := range alignedSeries {
		nodeName := s.Tags["node"]
		deltaVals := make([]float64, len(unifiedTimestamps))
		for idx, v := range s.Data {
			deltaVals[idx] = math.Round((v-baselineVals[idx])*100) / 100
		}
		deltaSeries = append(deltaSeries, model.ChartSeries{
			Name:        fmt.Sprintf("[%s] 相对基线偏差 Δ", nodeName),
			Metric:      primaryMetric,
			Group:       "相对偏差",
			Target:      nodeName,
			Unit:        primaryUnit,
			ChartType:   "line",
			Tags:        s.Tags,
			Data:        deltaVals,
			LineNumbers: s.LineNumbers,
		})
	}

	var availableMetrics []string
	for m := range availableMetricsMap {
		availableMetrics = append(availableMetrics, m)
	}
	sort.Strings(availableMetrics)

	var availableDevices []string
	for d := range availableDevicesMap {
		availableDevices = append(availableDevices, d)
	}
	sort.Strings(availableDevices)

	response := &model.MultiNodeChartResponse{
		Title:            fmt.Sprintf("多节点 %s 性能共图对比 (%d 节点)", primaryMetric, len(validResults)),
		Metric:           primaryMetric,
		Metrics:          targetMetrics,
		Unit:             primaryUnit,
		XAxis:            model.ChartXAxis{Label: "采集时间", Type: "time", Data: unifiedTimestamps},
		Series:           alignedSeries,
		MetricCharts:     metricCharts,
		BaselineSeries:   baselineSeries,
		DeltaSeries:      deltaSeries,
		NodeSkews:        nodeSkews,
		Groups:           orderedGroups,
		TargetGroup:      effectiveGroup,
		GroupMetrics:     groupMetricsMap,
		MetricLabels:     metricLabelsMap,
		AvailableMetrics: availableMetrics,
		AvailableDevices: availableDevices,
		Downsampled:      len(unifiedTimestamps) < len(timeSet),
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

// detectArchiveGlobalTimeRange 探测全量日志包的时间跨度，优先提取规则匹配报告事件的最早/最晚时间，并融合日志文件物理时间
func (s *Server) detectArchiveGlobalTimeRange(ctx context.Context, archive *model.LogArchive) (string, string, error) {
	if archive == nil {
		return "", "", errors.New("归档不存在")
	}

	var minTime, maxTime string

	// 1. 尝试从已扫描生成的诊断报告中提取所有异常事件的时间跨度
	if rep, err := s.store.GetReport(archive.ID); err == nil && rep != nil && len(rep.Events) > 0 {
		for _, ev := range rep.Events {
			ts := strings.TrimSpace(ev.Timestamp)
			if ts == "" {
				continue
			}
			if minTime == "" || ts < minTime {
				minTime = ts
			}
			if maxTime == "" || ts > maxTime {
				maxTime = ts
			}
		}
	}

	// 2. 尝试从解压物理文件快速探测日志首末时间
	files := s.getArchiveFiles(archive)
	if len(files) > 0 {
		count := 0
		for _, f := range files {
			if f.IsDirectory {
				continue
			}
			lower := strings.ToLower(f.RelativePath)
			if strings.HasSuffix(lower, ".log") || strings.HasSuffix(lower, ".txt") || strings.Contains(lower, "log") {
				localPath, _, cleanup, rErr := s.resolveSingleLogFile(ctx, archive, f.RelativePath)
				if rErr == nil {
					sTime, eTime, dErr := DetectFileTimeRange(localPath)
					if cleanup != nil {
						cleanup()
					}
					if dErr == nil {
						if sTime != "" && (minTime == "" || sTime < minTime) {
							minTime = sTime
						}
						if eTime != "" && (maxTime == "" || eTime > maxTime) {
							maxTime = eTime
						}
					}
				}
				count++
				if count >= 15 {
					break
				}
			}
		}
	}

	return minTime, maxTime, nil
}
