package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
	"dist-log-analyzer/internal/worker"
)

func (s *Server) handleArchiveSubArchives(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
	if isArchiveNonReadyStatus(archive) || archive.ExtractPath == "" {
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
}

func (s *Server) handleArchiveFilesList(w http.ResponseWriter, archive *model.LogArchive) {
	if isArchiveNonReadyStatus(archive) || archive.ExtractPath == "" {
		http.Error(w, "日志仍在解包分析中，请稍后刷新", http.StatusBadRequest)
		return
	}

	files := s.getArchiveFiles(archive)
	if files == nil {
		files = []*model.LogFileItem{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(files)
}

func (s *Server) handleArchiveFileTimeRange(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveTreeNodes(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
	if isArchiveNonReadyStatus(archive) || archive.ExtractPath == "" {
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
}

func (s *Server) handleArchiveChartMatch(w http.ResponseWriter, r *http.Request) {
	filePath := r.URL.Query().Get("file")
	if filePath == "" {
		http.Error(w, "缺少文件参数 file", http.StatusBadRequest)
		return
	}
	rulesList, err := s.store.ListChartScripts()
	if err != nil {
		rulesList = []*model.ChartScriptRule{}
	}
	fileName := filepath.Base(filePath)
	var matched []*model.ChartScriptRule
	for _, rule := range rulesList {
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
}

func (s *Server) handleArchiveAvailableCharts(w http.ResponseWriter, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveChartExecute(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveFileContent(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
	relPath := r.URL.Query().Get("path")
	if relPath == "" {
		http.Error(w, "缺少文件相对路径参数 path", http.StatusBadRequest)
		return
	}
	if model.IsInternalIndexFile(relPath) {
		http.Error(w, "系统内部索引文件禁止直接浏览", http.StatusForbidden)
		return
	}

	// 若日志存放在远程业务节点，代理从该节点获取（带明确超时与错误透传，不再静默回退本地）
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		targetURL := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%s&limit=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath),
			url.QueryEscape(r.URL.Query().Get("start_line")), url.QueryEscape(r.URL.Query().Get("limit")))
		proxyCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()

		req, err := http.NewRequestWithContext(proxyCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			http.Error(w, fmt.Sprintf("构造存储节点请求失败: %v", err), http.StatusInternalServerError)
			return
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		resp, err := s.httpClient.Do(req)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			status := http.StatusBadGateway
			if errors.Is(err, context.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			}
			http.Error(w, fmt.Sprintf("读取存储节点文件失败: %v", err), status)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			msg := strings.TrimSpace(string(errBody))
			if msg == "" {
				msg = fmt.Sprintf("存储节点返回错误 (HTTP %d)", resp.StatusCode)
			}
			http.Error(w, msg, resp.StatusCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(w, resp.Body)
		return
	}

	fullPath := filepath.Join(archive.ExtractPath, relPath)
	if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
		http.Error(w, "非法文件路径", http.StatusForbidden)
		return
	}

	startLine, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	lines, hasMore, actualStart, totalLines, err := worker.ReadFileLinesWithIndexAndStart(fullPath, startLine, limit)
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

func (s *Server) handleArchiveDownloadFile(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveDownload(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveUpdateMeta(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin, isOwner bool) {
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
}

func (s *Server) handleArchiveRedetectCategory(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin, isOwner bool) {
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
}

func (s *Server) handleArchiveReparseVersion(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin, isOwner bool) {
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
	if isArchiveNonReadyStatus(archive) || archive.ExtractPath == "" {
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
}

func (s *Server) handleArchiveReExtract(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin bool) {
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
}

func (s *Server) handleArchiveReDiagnose(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin, isOwner bool) {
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
}

func (s *Server) handleArchiveRetry(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive, isAdmin, isOwner bool) {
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
}

func (s *Server) handleArchiveExtractLogs(w http.ResponseWriter, archive *model.LogArchive) {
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
}

func (s *Server) handleArchiveDelete(w http.ResponseWriter, r *http.Request, currentUser *model.User, archive *model.LogArchive) {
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
	if isArchiveNonReadyStatus(archive) {
		return "", fmt.Errorf("归档尚未就绪，请等待解压完成后再重新检测分类")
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
	if isArchiveNonReadyStatus(archive) || strings.TrimSpace(archive.ExtractPath) == "" {
		return nil, fmt.Errorf("归档尚未就绪，请等待解压完成后再重新诊断")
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
		targetURL := fmt.Sprintf("http://%s:%d/api/worker/tasks/diagnose", archive.StorageNodeIP, archive.StorageNodePort)
		client := &http.Client{Timeout: 10 * time.Minute}
		req, rErr := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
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
		changed := oldCat != newCat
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
