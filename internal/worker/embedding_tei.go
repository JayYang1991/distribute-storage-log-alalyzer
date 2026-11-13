package worker

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
)

func (a *Agent) registerEmbeddingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/worker/embedding/preflight", a.handleEmbeddingPreflight)
	mux.HandleFunc("/api/worker/embedding/models/sync", a.handleEmbeddingModelSync)
	mux.HandleFunc("/api/worker/embedding/models/register-local", a.handleEmbeddingModelRegisterLocal)
	mux.HandleFunc("/api/worker/embedding/tei/deploy", a.handleEmbeddingTEIDeploy)
	mux.HandleFunc("/api/worker/embedding/tei/stop", a.handleEmbeddingTEIStop)
	mux.HandleFunc("/api/worker/embedding/tei/status", a.handleEmbeddingTEIStatus)
	mux.HandleFunc("/api/worker/embedding/tei/logs", a.handleEmbeddingTEILogs)
	mux.HandleFunc("/api/worker/embedding/tei/test", a.handleEmbeddingTEITest)
}

func (a *Agent) requireClusterAuth(w http.ResponseWriter, r *http.Request) bool {
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return false
	}
	return true
}

func (a *Agent) handleEmbeddingPreflight(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	res := embeddingruntime.RunPreflight(r.Context(), a.nodeID, r.URL.Query().Get("binary"))
	writeWorkerJSON(w, http.StatusOK, res)
}

// handleEmbeddingModelSync 接收 Manager 流式推送的 .tar.gz 模型归档，支持同 SHA256 秒传跳过
func (a *Agent) handleEmbeddingModelSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}

	modelID := strings.TrimSpace(r.URL.Query().Get("model_id"))
	expectedSHA := strings.TrimSpace(r.URL.Query().Get("sha256"))
	checkOnly := r.URL.Query().Get("check_only") == "1"
	if modelID == "" {
		http.Error(w, "model_id 不能为空", http.StatusBadRequest)
		return
	}

	baseDir := filepath.Join(a.cfg.DataDir, "embedding_models", filepath.Base(modelID))
	if expectedSHA != "" {
		if existing, err := embeddingruntime.InspectAndValidateModelDir(baseDir); err == nil && existing.SHA256 == expectedSHA {
			writeWorkerJSON(w, http.StatusOK, map[string]interface{}{
				"status":       "already_synced",
				"resolved_dir": existing.ResolvedDir,
				"sha256":       existing.SHA256,
				"dimensions":   existing.Dimensions,
			})
			return
		}
	}
	if checkOnly {
		writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"status": "missing"})
		return
	}

	_ = os.RemoveAll(baseDir)
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		http.Error(w, "创建模型目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpArchive := filepath.Join(a.cfg.DataDir, "embedding_models", filepath.Base(modelID)+".sync.tar.gz")
	outFile, err := os.OpenFile(tmpArchive, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		http.Error(w, "创建临时归档失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := io.Copy(outFile, r.Body); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpArchive)
		http.Error(w, "接收模型数据流失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	_ = outFile.Close()
	defer os.Remove(tmpArchive)

	if err := embeddingruntime.ExtractModelArchive(tmpArchive, baseDir); err != nil {
		_ = os.RemoveAll(baseDir)
		http.Error(w, "解压模型归档失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	inspected, err := embeddingruntime.InspectAndValidateModelDir(baseDir)
	if err != nil {
		_ = os.RemoveAll(baseDir)
		http.Error(w, "模型校验失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	writeWorkerJSON(w, http.StatusOK, map[string]interface{}{
		"status":       "synced",
		"resolved_dir": inspected.ResolvedDir,
		"sha256":       inspected.SHA256,
		"dimensions":   inspected.Dimensions,
		"size_bytes":   inspected.SizeBytes,
	})
}

func (a *Agent) handleEmbeddingModelRegisterLocal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	var req struct {
		LocalDir string `json:"local_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.LocalDir) == "" {
		http.Error(w, "无效的 local_dir 请求", http.StatusBadRequest)
		return
	}
	inspected, err := embeddingruntime.InspectAndValidateModelDir(strings.TrimSpace(req.LocalDir))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeWorkerJSON(w, http.StatusOK, inspected)
}

func (a *Agent) handleEmbeddingTEIDeploy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	var req struct {
		Deployment model.TEIDeployment       `json:"deployment"`
		Asset      model.EmbeddingModelAsset `json:"asset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求参数解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	if a.teiMgr == nil {
		a.teiMgr = embeddingruntime.NewManager(nil)
	}
	dep, err := a.teiMgr.Deploy(r.Context(), &req.Deployment, &req.Asset)
	if err != nil {
		writeWorkerJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error":      err.Error(),
			"deployment": dep,
		})
		return
	}
	writeWorkerJSON(w, http.StatusOK, dep)
}

func (a *Agent) handleEmbeddingTEIStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	var req struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeploymentID == "" {
		http.Error(w, "deployment_id 不能为空", http.StatusBadRequest)
		return
	}
	if a.teiMgr != nil {
		_ = a.teiMgr.Stop(r.Context(), req.DeploymentID)
	}
	writeWorkerJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (a *Agent) handleEmbeddingTEIStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	depID := r.URL.Query().Get("deployment_id")
	if a.teiMgr == nil || depID == "" {
		writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"found": false})
		return
	}
	st := a.teiMgr.Status(depID)
	if st == nil {
		writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"found": false})
		return
	}
	writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"found": true, "deployment": st})
}

func (a *Agent) handleEmbeddingTEILogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	depID := r.URL.Query().Get("deployment_id")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	var lines []string
	if a.teiMgr != nil && depID != "" {
		lines = a.teiMgr.Logs(r.Context(), depID, tail)
	}
	writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"lines": lines})
}

func (a *Agent) handleEmbeddingTEITest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireClusterAuth(w, r) {
		return
	}
	var req struct {
		EndpointURL string `json:"endpoint_url"`
		ExpectedDim int    `json:"expected_dim"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.EndpointURL == "" {
		http.Error(w, "endpoint_url 不能为空", http.StatusBadRequest)
		return
	}
	res := embeddingruntime.TestEndpoint(r.Context(), req.EndpointURL, req.ExpectedDim)
	writeWorkerJSON(w, http.StatusOK, res)
}

func writeWorkerJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
