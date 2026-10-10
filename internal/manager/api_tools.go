package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// handleTools 列表查看与上传工具程序 (上传仅管理员)
func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		tools, err := s.store.ListTools()
		if err != nil {
			http.Error(w, "查询工具列表失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tools)

	case http.MethodPost:
		// 权限防护：只允许管理员上传
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可上传工具程序", http.StatusForbidden)
			return
		}

		// 单文件上限 300MB
		r.Body = http.MaxBytesReader(w, r.Body, 300<<20)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			http.Error(w, "解析上传表单失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()

		file, header, err := r.FormFile("tool_file")
		if err != nil {
			file, header, err = r.FormFile("file")
		}
		if err != nil {
			http.Error(w, "未检测到上传的工具文件: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()

		name := strings.TrimSpace(r.FormValue("name"))
		fileName := strings.TrimSpace(r.FormValue("filename"))
		if fileName == "" && header != nil {
			fileName = header.Filename
		}
		fileName = strings.TrimSpace(fileName)
		if name == "" {
			name = fileName
		}

		// 安全白名单与系统关键指令保留字黑名单校验
		if !model.IsValidToolFileName(fileName) {
			http.Error(w, fmt.Sprintf("非法或系统保留工具文件名: %s (必须为常规字符且禁止使用系统保留命令)", fileName), http.StatusBadRequest)
			return
		}

		targetScope := model.ToolTargetScope(strings.TrimSpace(r.FormValue("target_scope")))
		if targetScope == "" {
			targetScope = model.ToolTargetAll // 默认全部节点
		}
		if targetScope != model.ToolTargetAll && targetScope != model.ToolTargetManager &&
			targetScope != model.ToolTargetWorkers && targetScope != model.ToolTargetCustom {
			targetScope = model.ToolTargetAll
		}

		var targetNodes []string
		if nodesStr := r.FormValue("target_nodes"); nodesStr != "" {
			for _, n := range strings.Split(nodesStr, ",") {
				n = strings.TrimSpace(n)
				if n != "" {
					targetNodes = append(targetNodes, n)
				}
			}
		}

		description := strings.TrimSpace(r.FormValue("description"))
		version := strings.TrimSpace(r.FormValue("version"))
		enabled := r.FormValue("enabled") != "false"

		// 读取文件内容并计算 SHA256 哈希
		fileBuf := new(bytes.Buffer)
		hasher := sha256.New()
		writer := io.MultiWriter(fileBuf, hasher)
		fileSize, err := io.Copy(writer, file)
		if err != nil {
			http.Error(w, "读取上传文件失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if fileSize == 0 {
			http.Error(w, "上传的文件内容不可为空", http.StatusBadRequest)
			return
		}
		fileHash := hex.EncodeToString(hasher.Sum(nil))
		fileBytes := fileBuf.Bytes()

		tool := &model.ToolProgram{
			ID:          fmt.Sprintf("tool_%d", time.Now().UnixNano()),
			Name:        name,
			FileName:    fileName,
			FileSize:    fileSize,
			FileHash:    fileHash,
			TargetScope: targetScope,
			TargetNodes: targetNodes,
			Description: description,
			Version:     version,
			Enabled:     enabled,
			SyncStatus:  make(map[string]model.ToolSyncNodeStatus),
			CreatedBy:   currentUser.Username,
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}

		// 1. 若分发目标包含 Manager：保存至 Manager 本地工具目录 <DataDir>/tools/bin/
		if targetScope == model.ToolTargetAll || targetScope == model.ToolTargetManager {
			mgrToolsDir := model.GetToolsBinDir(s.cfg.DataDir)
			if mkErr := os.MkdirAll(mgrToolsDir, 0755); mkErr == nil {
				targetPath := filepath.Join(mgrToolsDir, fileName)
				if writeErr := os.WriteFile(targetPath, fileBytes, 0755); writeErr == nil {
					tool.SyncStatus["manager"] = model.ToolSyncNodeStatus{
						NodeID:   "manager",
						NodeName: "管理节点 (本地)",
						NodeRole: "manager",
						NodeAddr: fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port),
						Status:   "synced",
						Message:  "本地保存成功",
						SyncedAt: time.Now(),
					}
				} else {
					tool.SyncStatus["manager"] = model.ToolSyncNodeStatus{
						NodeID:   "manager",
						NodeName: "管理节点 (本地)",
						NodeRole: "manager",
						Status:   "failed",
						Message:  "写入本地文件失败: " + writeErr.Error(),
						SyncedAt: time.Now(),
					}
				}
			}
		}

		// 2. 先持久化元数据到 BoltDB
		if err := s.store.SaveTool(tool); err != nil {
			http.Error(w, "保存工具元数据失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 3. 异步并发推送分发至 Worker 节点
		if targetScope != model.ToolTargetManager {
			go func(t *model.ToolProgram, b []byte) {
				s.distributeToolToWorkers(t, b)
			}(tool, fileBytes)
		}

		// 4. 记录审计日志
		s.RecordAuditLog(r, currentUser, "tool", "upload", tool.ID, tool.Name,
			fmt.Sprintf("上传工具程序: %s (命令: %s, 范围: %s, 大小: %d 字节, SHA256: %s)",
				tool.Name, tool.FileName, tool.TargetScope, tool.FileSize, tool.FileHash),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(tool)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleToolItem 单个工具程序的详情、更新与删除
func (s *Server) handleToolItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/tools/")
	if id == "" {
		http.Error(w, "缺少工具ID", http.StatusBadRequest)
		return
	}

	// 针对子路径 /api/tools/{id}/sync 的处理
	if strings.HasSuffix(id, "/sync") {
		realID := strings.TrimSuffix(id, "/sync")
		s.handleToolSync(w, r, realID, currentUser)
		return
	}

	tool, err := s.store.GetTool(id)
	if err != nil || tool == nil {
		http.Error(w, "工具程序不存在", http.StatusNotFound)
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tool)

	case http.MethodPut:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可更新工具程序", http.StatusForbidden)
			return
		}

		var req struct {
			Name        string                `json:"name"`
			Description string                `json:"description"`
			Version     string                `json:"version"`
			TargetScope model.ToolTargetScope `json:"target_scope"`
			TargetNodes []string              `json:"target_nodes"`
			Enabled     *bool                 `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if strings.TrimSpace(req.Name) != "" {
			tool.Name = strings.TrimSpace(req.Name)
		}
		tool.Description = strings.TrimSpace(req.Description)
		tool.Version = strings.TrimSpace(req.Version)
		if req.TargetScope != "" {
			tool.TargetScope = req.TargetScope
		}
		if req.TargetNodes != nil {
			tool.TargetNodes = req.TargetNodes
		}
		if req.Enabled != nil {
			tool.Enabled = *req.Enabled
		}
		tool.UpdatedAt = time.Now()

		if err := s.store.SaveTool(tool); err != nil {
			http.Error(w, "更新工具元数据失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "tool", "update", tool.ID, tool.Name,
			fmt.Sprintf("更新工具配置: 启用=%v, 目标范围=%s", tool.Enabled, tool.TargetScope),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tool)

	case http.MethodDelete:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可删除工具程序", http.StatusForbidden)
			return
		}

		// 1. 从 BoltDB 移除元数据
		if err := s.store.DeleteTool(tool.ID); err != nil {
			http.Error(w, "删除工具失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 2. 移除 Manager 本地文件
		mgrFilePath := filepath.Join(model.GetToolsBinDir(s.cfg.DataDir), tool.FileName)
		_ = os.Remove(mgrFilePath)

		// 3. 异步并发通知所有 Worker 节点清理本地该工具
		go func(fileName string) {
			s.cleanToolFromWorkers(fileName)
		}(tool.FileName)

		s.RecordAuditLog(r, currentUser, "tool", "delete", tool.ID, tool.Name,
			fmt.Sprintf("删除工具程序: %s (%s)", tool.Name, tool.FileName),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "deleted"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleToolSync 针对单个工具触发全集群重新分发同步
func (s *Server) handleToolSync(w http.ResponseWriter, r *http.Request, toolID string, currentUser *model.User) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可触发工具同步", http.StatusForbidden)
		return
	}

	tool, err := s.store.GetTool(toolID)
	if err != nil || tool == nil {
		http.Error(w, "工具程序未找到", http.StatusNotFound)
		return
	}

	// 读取二进制数据 (优先从 Manager 本地 tools/bin 读取)
	mgrFilePath := filepath.Join(model.GetToolsBinDir(s.cfg.DataDir), tool.FileName)
	fileBytes, err := os.ReadFile(mgrFilePath)
	if err != nil {
		http.Error(w, fmt.Sprintf("无法读取本地工具文件 (%s): %v", mgrFilePath, err), http.StatusInternalServerError)
		return
	}

	// 同步分发至节点
	go func(t *model.ToolProgram, b []byte) {
		s.distributeToolToWorkers(t, b)
	}(tool, fileBytes)

	s.RecordAuditLog(r, currentUser, "tool", "sync", tool.ID, tool.Name,
		fmt.Sprintf("触发单工具重新分发: %s -> %s", tool.Name, tool.TargetScope),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": "已触发节点分发同步任务",
		"tool_id": tool.ID,
	})
}

// handleToolsSyncAll 触发全量已启用工具向全集群节点的一键全量同步
func (s *Server) handleToolsSyncAll(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可触发全量工具同步", http.StatusForbidden)
		return
	}

	tools, err := s.store.ListTools()
	if err != nil {
		http.Error(w, "获取工具列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	count := 0
	for _, tool := range tools {
		if !tool.Enabled {
			continue
		}
		mgrFilePath := filepath.Join(model.GetToolsBinDir(s.cfg.DataDir), tool.FileName)
		if fileBytes, err := os.ReadFile(mgrFilePath); err == nil {
			count++
			go func(t *model.ToolProgram, b []byte) {
				s.distributeToolToWorkers(t, b)
			}(tool, fileBytes)
		}
	}

	s.RecordAuditLog(r, currentUser, "tool", "sync_all", "", "全部工具",
		fmt.Sprintf("触发全量工具程序同步 (共 %d 项已启用工具)", count),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"message":        fmt.Sprintf("已触发 %d 个启用工具程序的集群全量同步", count),
		"synced_tools": count,
	})
}

// distributeToolToWorkers 并发推送工具二进制到 Worker 节点，并实时更新 BoltDB 中该工具的节点同步状态
func (s *Server) distributeToolToWorkers(tool *model.ToolProgram, fileBytes []byte) {
	if tool == nil || len(fileBytes) == 0 {
		return
	}

	nodes, err := s.store.ListNodes()
	if err != nil {
		log.Printf("[Tool Sync] 获取节点列表失败: %v", err)
		return
	}

	var wg sync.WaitGroup
	for _, n := range nodes {
		// 仅处理 Worker 角色节点
		if n.Role != "worker" && n.Role != "" {
			continue
		}
		// 检查节点是否在目标分发范围中
		if !s.isNodeInToolScope(n, tool) {
			continue
		}

		wg.Add(1)
		go func(node *model.Node) {
			defer wg.Done()
			status := s.sendToolToWorker(node, tool, fileBytes)
			_ = s.store.UpdateToolSyncStatus(tool.ID, node.ID, status)
		}(n)
	}
	wg.Wait()
}

// isNodeInToolScope 判断节点是否符合工具分发目标范围
func (s *Server) isNodeInToolScope(node *model.Node, tool *model.ToolProgram) bool {
	switch tool.TargetScope {
	case model.ToolTargetAll, model.ToolTargetWorkers:
		return true
	case model.ToolTargetManager:
		return false
	case model.ToolTargetCustom:
		for _, targetID := range tool.TargetNodes {
			if targetID == node.ID || targetID == node.Name || targetID == node.IP {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// sendToolToWorker 向单个 Worker 节点发送 HTTP 同步请求
func (s *Server) sendToolToWorker(node *model.Node, tool *model.ToolProgram, fileBytes []byte) model.ToolSyncNodeStatus {
	nodeAddr := fmt.Sprintf("http://%s:%d", node.IP, node.Port)
	res := model.ToolSyncNodeStatus{
		NodeID:   node.ID,
		NodeName: node.Name,
		NodeRole: "worker",
		NodeAddr: nodeAddr,
		Status:   "pending",
		SyncedAt: time.Now(),
	}

	if node.Status != "online" && node.Status != "" {
		res.Status = "failed"
		res.Message = fmt.Sprintf("节点当前处于离线或非就绪状态 (%s)", node.Status)
		return res
	}

	// 构造 multipart/form-data
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	_ = mw.WriteField("filename", tool.FileName)
	_ = mw.WriteField("file_hash", tool.FileHash)
	_ = mw.WriteField("tool_id", tool.ID)

	part, err := mw.CreateFormFile("tool_file", tool.FileName)
	if err != nil {
		res.Status = "failed"
		res.Message = "构造表单数据失败: " + err.Error()
		return res
	}
	if _, err := part.Write(fileBytes); err != nil {
		res.Status = "failed"
		res.Message = "写入表单文件流失败: " + err.Error()
		return res
	}
	_ = mw.Close()

	syncURL := fmt.Sprintf("%s/api/worker/tools/sync", nodeAddr)
	req, err := http.NewRequest(http.MethodPost, syncURL, body)
	if err != nil {
		res.Status = "failed"
		res.Message = "创建 HTTP 请求失败: " + err.Error()
		return res
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		res.Status = "failed"
		res.Message = "推送工具连接 Worker 失败: " + err.Error()
		return res
	}
	defer resp.Body.Close()

	respData, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		res.Status = "failed"
		res.Message = fmt.Sprintf("Worker 返回错误 (HTTP %d): %s", resp.StatusCode, string(respData))
		return res
	}

	res.Status = "synced"
	res.Message = "已同步就绪"
	return res
}

// cleanToolFromWorkers 从 Worker 节点并发删除指定的工具程序
func (s *Server) cleanToolFromWorkers(fileName string) {
	nodes, err := s.store.ListNodes()
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 10 * time.Second}
	var wg sync.WaitGroup
	for _, n := range nodes {
		if n.Role != "worker" && n.Role != "" {
			continue
		}
		wg.Add(1)
		go func(node *model.Node) {
			defer wg.Done()
			delURL := fmt.Sprintf("http://%s:%d/api/worker/tools/%s", node.IP, node.Port, fileName)
			req, err := http.NewRequest(http.MethodDelete, delURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, doErr := client.Do(req)
				if doErr == nil {
					_ = resp.Body.Close()
				}
			}
		}(n)
	}
	wg.Wait()
}
