package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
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

func extractShareToken(r *http.Request) string {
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
	return shareToken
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
		share, sErr := s.store.GetShareLink(extractShareToken(r))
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

	if len(parts) == 2 {
		switch parts[1] {
		case "sub-archives":
			s.handleArchiveSubArchives(w, r, archive)
			return
		case "files":
			s.handleArchiveFilesList(w, archive)
			return
		case "file-timerange", "timerange":
			s.handleArchiveFileTimeRange(w, r, archive)
			return
		case "tree-nodes":
			s.handleArchiveTreeNodes(w, r, archive)
			return
		case "chart-match":
			s.handleArchiveChartMatch(w, r)
			return
		case "available-charts":
			s.handleArchiveAvailableCharts(w, archive)
			return
		case "chart-compare":
			s.handleChartCompare(w, r, archive)
			return
		case "chart-execute":
			s.handleArchiveChartExecute(w, r, archive)
			return
		case "file-content":
			s.handleArchiveFileContent(w, r, archive)
			return
		case "download-file", "file-download":
			s.handleArchiveDownloadFile(w, r, archive)
			return
		case "append":
			s.handleAppendArchive(w, r, currentUser, archive)
			return
		case "download", "download-archive":
			s.handleArchiveDownload(w, r, archive)
			return
		case "redetect-category", "redetect":
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				s.handleArchiveRedetectCategory(w, r, currentUser, archive, isAdmin, isOwner)
				return
			}
		case "reparse-version":
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				s.handleArchiveReparseVersion(w, r, currentUser, archive, isAdmin, isOwner)
				return
			}
		case "re-extract", "reextract":
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				s.handleArchiveReExtract(w, r, currentUser, archive, isAdmin)
				return
			}
		case "diagnose", "rediagnose", "re-diagnose":
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				s.handleArchiveReDiagnose(w, r, currentUser, archive, isAdmin, isOwner)
				return
			}
		case "retry":
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				s.handleArchiveRetry(w, r, currentUser, archive, isAdmin, isOwner)
				return
			}
		case "extract-logs", "extract-log":
			if r.Method == http.MethodGet {
				s.handleArchiveExtractLogs(w, archive)
				return
			}
		}
	}

	// 更新归档包标签、备注与软件版本信息（支持局部更新，例如仅修改软件版本）
	if len(parts) == 1 && (r.Method == http.MethodPut || r.Method == http.MethodPost) {
		s.handleArchiveUpdateMeta(w, r, currentUser, archive, isAdmin, isOwner)
		return
	}

	// 删除归档包
	if r.Method == http.MethodDelete {
		s.handleArchiveDelete(w, r, currentUser, archive)
		return
	}

	// 单包元数据
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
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
		share, sErr := s.store.GetShareLink(extractShareToken(r))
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
		share, sErr := s.store.GetShareLink(extractShareToken(r))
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

	var archive *model.LogArchive
	if strings.TrimSpace(share.ArchiveID) != "" || strings.TrimSpace(share.JobID) == "" {
		archive, err = s.store.GetArchive(share.ArchiveID)
		if err != nil {
			http.Error(w, "关联的归档日志已不存在或已删除", http.StatusNotFound)
			return
		}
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
