package manager

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
)

func (s *Server) registerEmbeddingTEIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/embedding/models/upload/init", s.handleEmbeddingUploadInit)
	mux.HandleFunc("/api/embedding/models/upload/chunk", s.handleEmbeddingUploadChunk)
	mux.HandleFunc("/api/embedding/models/upload/complete", s.handleEmbeddingUploadComplete)
	mux.HandleFunc("/api/embedding/models/register-local", s.handleEmbeddingRegisterLocal)
	mux.HandleFunc("/api/embedding/models", s.handleEmbeddingModels)

	mux.HandleFunc("/api/embedding/tei/preflight", s.handleTEIPreflight)
	mux.HandleFunc("/api/embedding/tei/deploy", s.handleTEIDeploy)
	mux.HandleFunc("/api/embedding/tei/stop", s.handleTEIStop)
	mux.HandleFunc("/api/embedding/tei/status", s.handleTEIStatus)
	mux.HandleFunc("/api/embedding/tei/logs", s.handleTEILogs)
	mux.HandleFunc("/api/embedding/tei/test", s.handleTEITest)
	mux.HandleFunc("/api/embedding/tei/logkb-config", s.handleTEILogKBConfig)
}

func (s *Server) embeddingBaseDir() string {
	dataDir := "./data"
	if s.cfg != nil && strings.TrimSpace(s.cfg.DataDir) != "" {
		dataDir = s.cfg.DataDir
	}
	return filepath.Join(dataDir, "embedding_models")
}

func (s *Server) embeddingUploadTmpDir() string {
	dataDir := "./data"
	if s.cfg != nil && strings.TrimSpace(s.cfg.DataDir) != "" {
		dataDir = s.cfg.DataDir
	}
	return filepath.Join(dataDir, "embedding_uploads")
}

func randomID(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func (s *Server) handleEmbeddingModels(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		list, err := s.store.ListEmbeddingModels()
		if err != nil {
			http.Error(w, "查询 Embedding 模型列表失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if list == nil {
			list = []*model.EmbeddingModelAsset{}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"models": list})

	case http.MethodDelete:
		if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermRuntimeManage) {
			http.Error(w, "缺少模型管理权限", http.StatusForbidden)
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "id 不能为空", http.StatusBadRequest)
			return
		}
		deps, _ := s.store.ListTEIDeployments()
		for _, dep := range deps {
			if dep.ModelID == id && (dep.Status == "running" || dep.Status == "starting") {
				http.Error(w, "该模型正被运行中的 TEI 实例占用，请先停止部署", http.StatusConflict)
				return
			}
		}
		asset, _ := s.store.GetEmbeddingModel(id)
		if err := s.store.DeleteEmbeddingModel(id); err != nil {
			http.Error(w, "删除模型记录失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if asset != nil && asset.SourceType == "upload" {
			target := filepath.Join(s.embeddingBaseDir(), filepath.Base(id))
			_ = os.RemoveAll(target)
		}
		s.RecordAuditLog(r, user, "AI知识库", "删除", id, "Embedding模型", "删除Embedding模型资产", "success", "", 0)
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleEmbeddingUploadInit 初始化分片流式上传任务
func (s *Server) handleEmbeddingUploadInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermRuntimeManage) {
		http.Error(w, "缺少模型上传权限", http.StatusForbidden)
		return
	}

	var req struct {
		Name     string `json:"name"`
		FileName string `json:"file_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.FileName) == "" {
		http.Error(w, "file_name 不能为空", http.StatusBadRequest)
		return
	}

	uploadID := randomID("embup")
	tmpDir := s.embeddingUploadTmpDir()
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		http.Error(w, "创建上传缓存目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	meta := map[string]string{
		"upload_id": uploadID,
		"name":      strings.TrimSpace(req.Name),
		"file_name": filepath.Base(strings.TrimSpace(req.FileName)),
	}
	metaRaw, _ := json.Marshal(meta)
	_ = os.WriteFile(filepath.Join(tmpDir, uploadID+".meta.json"), metaRaw, 0644)
	f, err := os.OpenFile(filepath.Join(tmpDir, uploadID+".part"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		http.Error(w, "创建分片文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = f.Close()

	writeJSON(w, http.StatusOK, map[string]string{"upload_id": uploadID})
}

// handleEmbeddingUploadChunk 流式追加单个分片到磁盘（零全量内存缓冲）
func (s *Server) handleEmbeddingUploadChunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermRuntimeManage) {
		http.Error(w, "缺少模型上传权限", http.StatusForbidden)
		return
	}

	uploadID := filepath.Base(strings.TrimSpace(r.URL.Query().Get("upload_id")))
	if uploadID == "" || uploadID == "." {
		http.Error(w, "upload_id 不能为空", http.StatusBadRequest)
		return
	}

	partPath := filepath.Join(s.embeddingUploadTmpDir(), uploadID+".part")
	f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		http.Error(w, "上传任务不存在或已过期: "+err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()

	written, err := io.Copy(f, r.Body)
	if err != nil {
		http.Error(w, "写入分片失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"upload_id": uploadID, "chunk_bytes": written})
}

// handleEmbeddingUploadComplete 合并完成上传、安全解压并校验 HuggingFace 模型结构
func (s *Server) handleEmbeddingUploadComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermRuntimeManage) {
		http.Error(w, "缺少模型上传权限", http.StatusForbidden)
		return
	}

	var req struct {
		UploadID string `json:"upload_id"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.UploadID) == "" {
		http.Error(w, "upload_id 不能为空", http.StatusBadRequest)
		return
	}

	uploadID := filepath.Base(strings.TrimSpace(req.UploadID))
	tmpDir := s.embeddingUploadTmpDir()
	metaRaw, err := os.ReadFile(filepath.Join(tmpDir, uploadID+".meta.json"))
	if err != nil {
		http.Error(w, "找不到上传会话元数据", http.StatusNotFound)
		return
	}
	var meta map[string]string
	_ = json.Unmarshal(metaRaw, &meta)

	partPath := filepath.Join(tmpDir, uploadID+".part")
	origName := meta["file_name"]
	archivePath := filepath.Join(tmpDir, uploadID+"_"+origName)
	if err := os.Rename(partPath, archivePath); err != nil {
		http.Error(w, "归档文件准备失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() {
		_ = os.Remove(archivePath)
		_ = os.Remove(filepath.Join(tmpDir, uploadID+".meta.json"))
	}()

	modelID := randomID("emb")
	extractRoot := filepath.Join(s.embeddingBaseDir(), modelID)
	if err := embeddingruntime.ExtractModelArchive(archivePath, extractRoot); err != nil {
		_ = os.RemoveAll(extractRoot)
		http.Error(w, "解压模型压缩包失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	inspected, err := embeddingruntime.InspectAndValidateModelDir(extractRoot)
	if err != nil {
		_ = os.RemoveAll(extractRoot)
		http.Error(w, "HuggingFace 模型目录校验失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	displayName := strings.TrimSpace(req.Name)
	if displayName == "" {
		displayName = meta["name"]
	}
	if displayName == "" {
		displayName = strings.TrimSuffix(strings.TrimSuffix(origName, ".tar.gz"), ".zip")
	}

	now := time.Now().UTC()
	asset := &model.EmbeddingModelAsset{
		ID:                     modelID,
		Name:                   displayName,
		SourceType:             "upload",
		NodeID:                 "manager",
		LocalDir:               inspected.ResolvedDir,
		SizeBytes:              inspected.SizeBytes,
		SHA256:                 inspected.SHA256,
		Dimensions:             inspected.Dimensions,
		MaxSequenceLength:      inspected.MaxSequenceLength,
		ModelType:              inspected.ModelType,
		RecommendedQueryPrefix: inspected.RecommendedQueryPrefix,
		Status:                 "ready",
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if err := s.store.SaveEmbeddingModel(asset); err != nil {
		http.Error(w, "保存模型元数据失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, user, "AI知识库", "导入", asset.ID, asset.Name, fmt.Sprintf("分片上传导入Embedding模型(dim=%d)", asset.Dimensions), "success", "", 0)
	writeJSON(w, http.StatusOK, asset)
}

// handleEmbeddingRegisterLocal 支持直接注册 Manager 本机或指定 Worker 节点上的已有模型目录
func (s *Server) handleEmbeddingRegisterLocal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermRuntimeManage) {
		http.Error(w, "缺少模型注册权限", http.StatusForbidden)
		return
	}

	var req struct {
		Name     string `json:"name"`
		NodeID   string `json:"node_id"`
		LocalDir string `json:"local_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.LocalDir) == "" {
		http.Error(w, "local_dir 不能为空", http.StatusBadRequest)
		return
	}

	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		nodeID = "manager"
	}
	localDir := strings.TrimSpace(req.LocalDir)

	var inspected *embeddingruntime.ModelInspectResult
	if nodeID == "manager" {
		inspected, err = embeddingruntime.InspectAndValidateModelDir(localDir)
		if err != nil {
			http.Error(w, "模型目录校验失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		payload, _ := json.Marshal(map[string]string{"local_dir": localDir})
		respBytes, statusCode, callErr := s.callWorkerEmbeddingAPI(nodeID, http.MethodPost, "/api/worker/embedding/models/register-local", bytes.NewReader(payload), "application/json")
		if callErr != nil {
			http.Error(w, "连接目标 Worker 失败: "+callErr.Error(), http.StatusBadGateway)
			return
		}
		if statusCode != http.StatusOK {
			http.Error(w, "Worker 模型目录校验失败: "+strings.TrimSpace(string(respBytes)), http.StatusBadRequest)
			return
		}
		var res embeddingruntime.ModelInspectResult
		if err := json.Unmarshal(respBytes, &res); err != nil {
			http.Error(w, "解析 Worker 响应失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		inspected = &res
	}

	displayName := strings.TrimSpace(req.Name)
	if displayName == "" {
		displayName = filepath.Base(inspected.ResolvedDir)
	}
	now := time.Now().UTC()
	asset := &model.EmbeddingModelAsset{
		ID:                     randomID("emb"),
		Name:                   displayName,
		SourceType:             "local_path",
		NodeID:                 nodeID,
		LocalDir:               inspected.ResolvedDir,
		SizeBytes:              inspected.SizeBytes,
		SHA256:                 inspected.SHA256,
		Dimensions:             inspected.Dimensions,
		MaxSequenceLength:      inspected.MaxSequenceLength,
		ModelType:              inspected.ModelType,
		RecommendedQueryPrefix: inspected.RecommendedQueryPrefix,
		Status:                 "ready",
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if err := s.store.SaveEmbeddingModel(asset); err != nil {
		http.Error(w, "保存模型元数据失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, user, "AI知识库", "导入", asset.ID, asset.Name, fmt.Sprintf("注册本地路径模型[%s:%s]", nodeID, asset.LocalDir), "success", "", 0)
	writeJSON(w, http.StatusOK, asset)
}
