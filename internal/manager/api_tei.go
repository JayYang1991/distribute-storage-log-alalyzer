package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
)

func (s *Server) resolveWorkerBaseURL(nodeID string) (string, *model.Node, error) {
	if s.store == nil {
		return "", nil, fmt.Errorf("store 未初始化")
	}
	nodes, err := s.store.ListNodes()
	if err != nil {
		return "", nil, err
	}
	for _, n := range nodes {
		if n.ID == nodeID {
			return fmt.Sprintf("http://%s:%d", n.IP, n.Port), n, nil
		}
	}
	return "", nil, fmt.Errorf("未找到目标 Worker 节点: %s", nodeID)
}

func (s *Server) callWorkerEmbeddingAPI(nodeID, method, path string, body io.Reader, contentType string) ([]byte, int, error) {
	baseURL, _, err := s.resolveWorkerBaseURL(nodeID)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		return nil, 0, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if s.cfg != nil && s.cfg.ClusterToken != "" {
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return raw, resp.StatusCode, nil
}

func (s *Server) handleTEIPreflight(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	if nodeID == "" || nodeID == "manager" {
		res := embeddingruntime.RunPreflight(r.Context(), "manager", r.URL.Query().Get("binary"))
		writeJSON(w, http.StatusOK, res)
		return
	}

	raw, code, err := s.callWorkerEmbeddingAPI(nodeID, http.MethodGet, "/api/worker/embedding/preflight", nil, "")
	if err != nil {
		http.Error(w, "查询 Worker 体检信息失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func (s *Server) handleTEIDeploy(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, "缺少部署 TEI 服务权限", http.StatusForbidden)
		return
	}

	var req model.TEIDeployment
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的部署参数: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.ModelID == "" {
		http.Error(w, "model_id 不能为空", http.StatusBadRequest)
		return
	}
	asset, err := s.store.GetEmbeddingModel(req.ModelID)
	if err != nil || asset == nil {
		http.Error(w, "找不到指定的 Embedding 模型", http.StatusNotFound)
		return
	}

	if req.ID == "" {
		req.ID = randomID("tei")
	}
	if req.NodeID == "" {
		req.NodeID = asset.NodeID
		if req.NodeID == "" {
			req.NodeID = "manager"
		}
	}
	if req.BindHost == "" {
		if req.NodeID == "manager" {
			req.BindHost = "127.0.0.1"
		} else {
			req.BindHost = "0.0.0.0"
		}
	}
	if req.Port <= 0 {
		req.Port = 8081
	}
	req.Dimensions = asset.Dimensions
	req.ModelName = asset.Name
	req.CreatedAt = time.Now().UTC()
	req.UpdatedAt = req.CreatedAt

	if req.NodeID == "manager" {
		if asset.NodeID != "manager" && asset.NodeID != "" {
			http.Error(w, "该模型仅注册在远程 Worker 节点上，无法直接在 Manager 本机部署", http.StatusBadRequest)
			return
		}
		dep, dErr := s.getTEIManager().Deploy(r.Context(), &req, asset)
		if dErr != nil {
			http.Error(w, "Manager 本机部署 TEI 失败: "+dErr.Error(), http.StatusBadRequest)
			return
		}
		_ = s.store.SaveTEIDeployment(dep)
		s.RecordAuditLog(r, user, "AI知识库", "创建", dep.ID, asset.Name, "在 Manager 本机部署 TEI CPU", "success", "", 0)
		writeJSON(w, http.StatusOK, dep)
		return
	}

	// 部署到指定 Worker 节点
	if asset.NodeID != "manager" && asset.NodeID != req.NodeID {
		http.Error(w, fmt.Sprintf("本地路径模型绑定于节点 %s，无法直接部署到 %s", asset.NodeID, req.NodeID), http.StatusBadRequest)
		return
	}

	workerAsset := *asset
	if asset.NodeID == "manager" {
		// 先进行 SHA256 秒传检查，未命中再流式同步模型包到 Worker
		checkRaw, checkCode, checkErr := s.callWorkerEmbeddingAPI(
			req.NodeID,
			http.MethodPost,
			fmt.Sprintf("/api/worker/embedding/models/sync?model_id=%s&sha256=%s&check_only=1", asset.ID, asset.SHA256),
			nil,
			"",
		)
		if checkErr != nil || checkCode != http.StatusOK {
			http.Error(w, fmt.Sprintf("检查 Worker 模型缓存失败: %v", checkErr), http.StatusBadGateway)
			return
		}
		var checkResp map[string]interface{}
		_ = json.Unmarshal(checkRaw, &checkResp)
		if checkResp["status"] == "already_synced" {
			if dir, ok := checkResp["resolved_dir"].(string); ok && dir != "" {
				workerAsset.LocalDir = dir
			}
		} else {
			pr, pw := io.Pipe()
			go func() {
				err := embeddingruntime.PackModelDirTarGz(asset.LocalDir, pw)
				_ = pw.CloseWithError(err)
			}()
			syncRaw, syncCode, syncErr := s.callWorkerEmbeddingAPI(
				req.NodeID,
				http.MethodPost,
				fmt.Sprintf("/api/worker/embedding/models/sync?model_id=%s&sha256=%s", asset.ID, asset.SHA256),
				pr,
				"application/gzip",
			)
			if syncErr != nil || syncCode != http.StatusOK {
				http.Error(w, fmt.Sprintf("同步模型到 Worker 失败 (%d): %v %s", syncCode, syncErr, string(syncRaw)), http.StatusBadGateway)
				return
			}
			var syncResp map[string]interface{}
			_ = json.Unmarshal(syncRaw, &syncResp)
			if dir, ok := syncResp["resolved_dir"].(string); ok && dir != "" {
				workerAsset.LocalDir = dir
			}
		}
	}

	payload, _ := json.Marshal(map[string]interface{}{
		"deployment": req,
		"asset":      workerAsset,
	})
	depRaw, depCode, depErr := s.callWorkerEmbeddingAPI(req.NodeID, http.MethodPost, "/api/worker/embedding/tei/deploy", bytes.NewReader(payload), "application/json")
	if depErr != nil || depCode != http.StatusOK {
		http.Error(w, fmt.Sprintf("Worker 部署 TEI 失败 (%d): %v %s", depCode, depErr, string(depRaw)), http.StatusBadGateway)
		return
	}

	var depResult model.TEIDeployment
	if err := json.Unmarshal(depRaw, &depResult); err == nil {
		if _, wNode, nErr := s.resolveWorkerBaseURL(req.NodeID); nErr == nil && wNode.IP != "" {
			depResult.EndpointURL = fmt.Sprintf("http://%s:%d", wNode.IP, depResult.Port)
		}
		_ = s.store.SaveTEIDeployment(&depResult)
		s.RecordAuditLog(r, user, "AI知识库", "创建", depResult.ID, asset.Name, fmt.Sprintf("下发部署 TEI CPU 到节点 %s", req.NodeID), "success", "", 0)
		writeJSON(w, http.StatusOK, depResult)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(depRaw)
}

func (s *Server) handleTEIStop(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, "缺少停止 TEI 服务权限", http.StatusForbidden)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "id 不能为空", http.StatusBadRequest)
		return
	}
	dep, err := s.store.GetTEIDeployment(req.ID)
	if err != nil || dep == nil {
		http.Error(w, "找不到指定的 TEI 部署", http.StatusNotFound)
		return
	}

	if dep.NodeID == "manager" || dep.NodeID == "" {
		_ = s.getTEIManager().Stop(r.Context(), dep.ID)
	} else {
		payload, _ := json.Marshal(map[string]string{"deployment_id": dep.ID})
		_, _, _ = s.callWorkerEmbeddingAPI(dep.NodeID, http.MethodPost, "/api/worker/embedding/tei/stop", bytes.NewReader(payload), "application/json")
	}
	dep.Status = "stopped"
	dep.UpdatedAt = time.Now().UTC()
	_ = s.store.SaveTEIDeployment(dep)
	s.RecordAuditLog(r, user, "AI知识库", "更新", dep.ID, dep.ModelName, "停止 TEI CPU 实例", "success", "", 0)
	writeJSON(w, http.StatusOK, dep)
}

func (s *Server) handleTEIStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	list, err := s.store.ListTEIDeployments()
	if err != nil {
		http.Error(w, "查询部署列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	for i, dep := range list {
		if dep.NodeID == "manager" || dep.NodeID == "" {
			if live := s.getTEIManager().Status(dep.ID); live != nil {
				list[i] = live
			}
		} else if dep.Status == "starting" || dep.Status == "running" {
			if raw, code, callErr := s.callWorkerEmbeddingAPI(dep.NodeID, http.MethodGet, "/api/worker/embedding/tei/status?deployment_id="+dep.ID, nil, ""); callErr == nil && code == http.StatusOK {
				var resp struct {
					Found      bool                 `json:"found"`
					Deployment *model.TEIDeployment `json:"deployment"`
				}
				if json.Unmarshal(raw, &resp) == nil && resp.Found && resp.Deployment != nil {
					resp.Deployment.EndpointURL = dep.EndpointURL
					list[i] = resp.Deployment
					_ = s.store.SaveTEIDeployment(resp.Deployment)
				}
			}
		}
	}
	if list == nil {
		list = []*model.TEIDeployment{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"deployments": list})
}

func (s *Server) handleTEILogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	dep, err := s.store.GetTEIDeployment(id)
	if err != nil || dep == nil {
		http.Error(w, "找不到指定的部署", http.StatusNotFound)
		return
	}
	if dep.NodeID == "manager" || dep.NodeID == "" {
		lines := s.getTEIManager().Logs(r.Context(), dep.ID, 100)
		writeJSON(w, http.StatusOK, map[string]interface{}{"lines": lines})
		return
	}
	raw, code, callErr := s.callWorkerEmbeddingAPI(dep.NodeID, http.MethodGet, "/api/worker/embedding/tei/logs?tail=100&deployment_id="+dep.ID, nil, "")
	if callErr != nil {
		http.Error(w, "读取 Worker 日志失败: "+callErr.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func (s *Server) handleTEITest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "id 不能为空", http.StatusBadRequest)
		return
	}
	dep, err := s.store.GetTEIDeployment(req.ID)
	if err != nil || dep == nil {
		http.Error(w, "找不到指定的部署", http.StatusNotFound)
		return
	}
	res := embeddingruntime.TestEndpoint(r.Context(), dep.EndpointURL, dep.Dimensions)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTEILogKBConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	dep, err := s.store.GetTEIDeployment(id)
	if err != nil || dep == nil {
		http.Error(w, "找不到指定的部署", http.StatusNotFound)
		return
	}
	asset, _ := s.store.GetEmbeddingModel(dep.ModelID)
	queryPrefix := ""
	modelName := dep.ModelName
	if asset != nil {
		queryPrefix = asset.RecommendedQueryPrefix
		if modelName == "" {
			modelName = asset.Name
		}
	}
	cfgSnippet := map[string]interface{}{
		"embedding": map[string]interface{}{
			"base_url":     strings.TrimRight(dep.EndpointURL, "/") + "/v1",
			"model":        modelName,
			"dimensions":   dep.Dimensions,
			"distance":     "Cosine",
			"query_prefix": queryPrefix,
			"batch_size":   dep.MaxClientBatchSize,
		},
	}
	writeJSON(w, http.StatusOK, cfgSnippet)
}
