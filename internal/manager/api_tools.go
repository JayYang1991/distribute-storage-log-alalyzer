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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// writeToolJSONError 统一输出结构化工具程序错误，方便前端展示行号、堆栈与 SRE 处置方案
func writeToolJSONError(w http.ResponseWriter, status int, code, msg, details, solution string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"code":     code,
		"error":    msg,
		"details":  details,
		"solution": solution,
	})
}

// validateToolScriptContent 静态预检脚本安全、CRLF 清洗及语法合法性 (支持 Bash / Python / 二进制 ELF)
func validateToolScriptContent(fileName string, content []byte) ([]byte, error) {
	if len(content) == 0 {
		return content, fmt.Errorf("脚本文件内容为空")
	}

	// 1. 若为 Linux ELF 二进制可执行文件 (以 \x7fELF 开头)，直接放行
	if bytes.HasPrefix(content, []byte("\x7fELF")) {
		return content, nil
	}

	// 2. 文本脚本：自动识别并转换 Windows CRLF (\r\n) 为 Linux LF (\n)
	if bytes.Contains(content, []byte("\r\n")) {
		content = bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	}

	lowerName := strings.ToLower(fileName)
	isBash := strings.HasSuffix(lowerName, ".sh") || strings.HasSuffix(lowerName, ".bash")
	isPython := strings.HasSuffix(lowerName, ".py")

	// 嗅探 Shebang
	if bytes.HasPrefix(content, []byte("#!")) {
		firstLine := content
		if idx := bytes.IndexByte(content, '\n'); idx != -1 {
			firstLine = content[:idx]
		}
		if bytes.Contains(firstLine, []byte("bash")) || bytes.Contains(firstLine, []byte("/sh")) {
			isBash = true
		} else if bytes.Contains(firstLine, []byte("python")) {
			isPython = true
		}
	}

	// 3. Bash 静态语法检查 (bash -n)
	if isBash {
		if bashPath, err := exec.LookPath("bash"); err == nil && bashPath != "" {
			cmd := exec.Command(bashPath, "-n")
			cmd.Stdin = bytes.NewReader(content)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errMsg := strings.TrimSpace(string(out))
				if errMsg == "" {
					errMsg = err.Error()
				}
				return nil, fmt.Errorf("Bash 脚本语法错误: %s", errMsg)
			}
		}
	}

	// 4. Python 静态语法检查 (python3 ast.parse)
	if isPython {
		if pyPath, err := exec.LookPath("python3"); err == nil && pyPath != "" {
			pyCheckScript := `import ast, sys
try:
    ast.parse(sys.stdin.read())
except SyntaxError as e:
    sys.stderr.write(f"第 {e.lineno} 行语法错误: {e.msg}\n")
    sys.exit(1)
except Exception as e:
    sys.stderr.write(f"解析失败: {e}\n")
    sys.exit(1)
`
			cmd := exec.Command(pyPath, "-c", pyCheckScript)
			cmd.Stdin = bytes.NewReader(content)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errMsg := strings.TrimSpace(string(out))
				if errMsg == "" {
					errMsg = err.Error()
				}
				return nil, fmt.Errorf("Python 脚本语法错误: %s", errMsg)
			}
		}
	}

	return content, nil
}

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
		if !currentUser.HasPermission(model.PermToolManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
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
			writeToolJSONError(w, http.StatusBadRequest, "INVALID_FILENAME", "非法或系统保留工具文件名",
				fmt.Sprintf("工具文件名 %q 不符合规范或属于系统保留指令", fileName),
				"工具文件名必须为普通英文字符/数字/下划线组合，且禁止使用系统保留命令如 bash, rm, sudo 等")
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

		// 读取文件内容并执行静态预检
		fileBuf := new(bytes.Buffer)
		if _, copyErr := io.Copy(fileBuf, file); copyErr != nil {
			writeToolJSONError(w, http.StatusInternalServerError, "FILE_READ_ERROR", "读取上传文件失败", copyErr.Error(), "请重新尝试上传文件")
			return
		}
		validatedBytes, vErr := validateToolScriptContent(fileName, fileBuf.Bytes())
		if vErr != nil {
			writeToolJSONError(w, http.StatusBadRequest, "SCRIPT_VALIDATION_ERROR", "上传脚本预检未通过", vErr.Error(), "请根据错误提示行号排查语法错误，或在本地运行 bash -n / python3 校验")
			return
		}
		if len(validatedBytes) == 0 {
			writeToolJSONError(w, http.StatusBadRequest, "EMPTY_FILE_ERROR", "上传的文件内容不可为空", "", "请选择有效的脚本或二进制程序文件")
			return
		}

		fileBytes := validatedBytes
		fileSize := int64(len(fileBytes))
		hasher := sha256.New()
		hasher.Write(fileBytes)
		fileHash := hex.EncodeToString(hasher.Sum(nil))

		// 检查是否已存在同名工具程序，若存在则原位覆盖更新，避免产生无主孤立工具副本
		existingTools, _ := s.store.ListTools()
		var tool *model.ToolProgram
		for _, t := range existingTools {
			if t.FileName == fileName {
				tool = t
				break
			}
		}

		if tool != nil {
			tool.Name = name
			tool.FileSize = fileSize
			tool.FileHash = fileHash
			tool.TargetScope = targetScope
			tool.TargetNodes = targetNodes
			tool.Description = description
			tool.Version = version
			tool.Enabled = enabled
			tool.UpdatedAt = time.Now()
		} else {
			tool = &model.ToolProgram{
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
		if !currentUser.HasPermission(model.PermToolManage) {
			writeToolJSONError(w, http.StatusForbidden, "FORBIDDEN", "无权限更新工具程序", "需要工具程序管理权限 (tool:manage)", "请联系管理员授予工具程序管理权限")
			return
		}

		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "multipart/form-data") {
			r.Body = http.MaxBytesReader(w, r.Body, 300<<20)
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				writeToolJSONError(w, http.StatusBadRequest, "FORM_PARSE_ERROR", "解析重新上传表单失败", err.Error(), "请检查上传文件大小是否超过 300MB 限制")
				return
			}
			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()

			if name := strings.TrimSpace(r.FormValue("name")); name != "" {
				tool.Name = name
			}
			tool.Description = strings.TrimSpace(r.FormValue("description"))
			tool.Version = strings.TrimSpace(r.FormValue("version"))

			if scope := model.ToolTargetScope(strings.TrimSpace(r.FormValue("target_scope"))); scope != "" {
				tool.TargetScope = scope
			}
			if nodesStr := r.FormValue("target_nodes"); nodesStr != "" {
				var targetNodes []string
				if strings.HasPrefix(nodesStr, "[") {
					_ = json.Unmarshal([]byte(nodesStr), &targetNodes)
				} else {
					for _, n := range strings.Split(nodesStr, ",") {
						if n = strings.TrimSpace(n); n != "" {
							targetNodes = append(targetNodes, n)
						}
					}
				}
				tool.TargetNodes = targetNodes
			}
			if enabledStr := r.FormValue("enabled"); enabledStr != "" {
				tool.Enabled = enabledStr == "true" || enabledStr == "1"
			}

			// 检查是否附带了重新上传的程序/脚本文件
			var reuploadedBytes []byte
			file, _, fErr := r.FormFile("tool_file")
			if fErr != nil {
				file, _, fErr = r.FormFile("file")
			}
			if fErr == nil && file != nil {
				defer file.Close()
				rawBuf := new(bytes.Buffer)
				if _, cErr := io.Copy(rawBuf, file); cErr != nil {
					writeToolJSONError(w, http.StatusInternalServerError, "FILE_READ_ERROR", "读取重新上传的文件流失败", cErr.Error(), "请重新尝试上传文件")
					return
				}
				validatedBytes, vErr := validateToolScriptContent(tool.FileName, rawBuf.Bytes())
				if vErr != nil {
					writeToolJSONError(w, http.StatusBadRequest, "SCRIPT_VALIDATION_ERROR", "重新上传脚本预检未通过", vErr.Error(), "请根据错误提示行号排查语法错误，或在本地运行 bash -n / python3 校验")
					return
				}
				if len(validatedBytes) == 0 {
					writeToolJSONError(w, http.StatusBadRequest, "EMPTY_FILE_ERROR", "重新上传的文件内容不可为空", "", "请选择有效的程序文件")
					return
				}

				reuploadedBytes = validatedBytes
				tool.FileSize = int64(len(reuploadedBytes))
				hasher := sha256.New()
				hasher.Write(reuploadedBytes)
				tool.FileHash = hex.EncodeToString(hasher.Sum(nil))

				// 覆盖保存至 Manager 本地工具目录 <DataDir>/tools/bin/
				if tool.TargetScope == model.ToolTargetAll || tool.TargetScope == model.ToolTargetManager {
					mgrToolsDir := model.GetToolsBinDir(s.cfg.DataDir)
					if mkErr := os.MkdirAll(mgrToolsDir, 0755); mkErr == nil {
						targetPath := filepath.Join(mgrToolsDir, tool.FileName)
						if writeErr := os.WriteFile(targetPath, reuploadedBytes, 0755); writeErr == nil {
							tool.SyncStatus["manager"] = model.ToolSyncNodeStatus{
								NodeID:   "manager",
								NodeName: "管理节点 (本地)",
								NodeRole: "manager",
								NodeAddr: fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port),
								Status:   "synced",
								Message:  "重新上传覆盖成功",
								SyncedAt: time.Now(),
							}
						} else {
							tool.SyncStatus["manager"] = model.ToolSyncNodeStatus{
								NodeID:   "manager",
								NodeName: "管理节点 (本地)",
								NodeRole: "manager",
								Status:   "failed",
								Message:  "覆盖本地文件失败: " + writeErr.Error(),
								SyncedAt: time.Now(),
							}
						}
					}
				}
			}

			tool.UpdatedAt = time.Now()
			if err := s.store.SaveTool(tool); err != nil {
				writeToolJSONError(w, http.StatusInternalServerError, "DB_SAVE_ERROR", "保存工具元数据失败", err.Error(), "请检查存储服务状态")
				return
			}

			// 若存在新上传文件且包含 Worker 目标，立即并发向各节点推送最新版本
			if len(reuploadedBytes) > 0 && tool.TargetScope != model.ToolTargetManager {
				go func(t *model.ToolProgram, b []byte) {
					s.distributeToolToWorkers(t, b)
				}(tool, reuploadedBytes)
			}

			s.RecordAuditLog(r, currentUser, "tool", "reupload", tool.ID, tool.Name,
				fmt.Sprintf("重新上传/更新工具程序: %s (附带新文件=%v, 大小=%d 字节, SHA256=%s)",
					tool.Name, len(reuploadedBytes) > 0, tool.FileSize, tool.FileHash),
				"success", "", 0)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(tool)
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
			writeToolJSONError(w, http.StatusBadRequest, "INVALID_JSON", "请求格式错误", err.Error(), "请检查 JSON 数据格式")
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
			writeToolJSONError(w, http.StatusInternalServerError, "DB_SAVE_ERROR", "更新工具元数据失败", err.Error(), "请检查存储服务状态")
			return
		}

		s.RecordAuditLog(r, currentUser, "tool", "update", tool.ID, tool.Name,
			fmt.Sprintf("更新工具配置: 启用=%v, 目标范围=%s", tool.Enabled, tool.TargetScope),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tool)

	case http.MethodDelete:
		if !currentUser.HasPermission(model.PermToolManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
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
	if !currentUser.HasPermission(model.PermToolManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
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
	if !currentUser.HasPermission(model.PermToolManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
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
		"status":       "ok",
		"message":      fmt.Sprintf("已触发 %d 个启用工具程序的集群全量同步", count),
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
		// 若该节点其实是 Manager 自身 (例如单机部署或节点登记了 Manager 本身)，本地已有工具落地，直接更新状态避免发往非 Worker 服务造成 404
		if s.isManagerSelf(n) {
			_ = s.store.UpdateToolSyncStatus(tool.ID, n.ID, model.ToolSyncNodeStatus{
				NodeID:   n.ID,
				NodeName: n.Name,
				NodeRole: n.Role,
				NodeAddr: fmt.Sprintf("http://%s:%d", n.IP, n.Port),
				Status:   "synced",
				Message:  "管理节点本地已同步就绪",
				SyncedAt: time.Now(),
			})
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

// isManagerSelfAddr 判断指定的 IP 和端口是否属于 Manager 自身
func (s *Server) isManagerSelfAddr(ip string, port int) bool {
	if s.cfg == nil || port != s.cfg.Port {
		return false
	}
	ip = strings.TrimSpace(ip)
	if ip == "127.0.0.1" || ip == "localhost" || ip == "::1" || ip == "0.0.0.0" {
		return true
	}
	if s.cfg.AdvertiseIP != "" && ip == s.cfg.AdvertiseIP {
		return true
	}
	if s.cfg.ListenHost != "" && ip == s.cfg.ListenHost {
		return true
	}
	return false
}

// isManagerSelf 判断节点是否为 Manager 节点自身
func (s *Server) isManagerSelf(node *model.Node) bool {
	if node == nil {
		return false
	}
	if node.Role == "manager" {
		return true
	}
	return s.isManagerSelfAddr(node.IP, node.Port)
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
		if resp.StatusCode == http.StatusNotFound {
			res.Message = fmt.Sprintf("Worker 接口未找到 (HTTP 404): 目标节点 [%s:%d] 运行的 Worker 进程版本过低未支持工具同步 (若已升级请在节点执行重启以生效新进程: sudo systemctl restart 'dist-log-worker*' 或 ./scripts/service.sh restart worker)", node.IP, node.Port)
		} else {
			res.Message = fmt.Sprintf("Worker 返回错误 (HTTP %d): %s", resp.StatusCode, string(respData))
		}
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
		if s.isManagerSelf(n) {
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

// handleWorkerToolSyncProxy 兼容处理发往 Manager 本地端口的 Worker 工具同步请求 (如单机一体化模式或测试场景)
func (s *Server) handleWorkerToolSyncProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}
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
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, fmt.Sprintf("非法或系统保留工具文件名: %s", fileName), http.StatusBadRequest)
		return
	}

	toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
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

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "ok",
		"filename":  fileName,
		"file_size": written,
		"file_hash": actualHash,
		"path":      targetPath,
	})
}

// handleWorkerToolItemProxy 兼容处理发往 Manager 的单工具删除/查看请求
func (s *Server) handleWorkerToolItemProxy(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}
	fileName := strings.TrimPrefix(r.URL.Path, "/api/worker/tools/")
	fileName = strings.TrimSpace(fileName)
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, "非法工具文件名", http.StatusBadRequest)
		return
	}
	toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
	targetPath := filepath.Join(toolsDir, fileName)
	if !model.IsSafeSubpath(toolsDir, targetPath) {
		http.Error(w, "非法路径", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		_ = os.Remove(targetPath)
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

// handleWorkerToolsProxy 兼容处理发往 Manager 的工具列表查询
func (s *Server) handleWorkerToolsProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}
	toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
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
