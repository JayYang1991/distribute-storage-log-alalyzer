package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func (s *Server) registerLogKBRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/logkb/bundles/upload", s.handleLogKBBundleUpload)
	mux.HandleFunc("/api/logkb/bundles/", s.handleLogKBBundleItem)
	mux.HandleFunc("/api/logkb/bundles", s.handleLogKBBundles)
	mux.HandleFunc("/api/logkb/search", s.handleLogKBSearch)
}

func newLogKBBundleID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "kb_" + time.Now().Format("20060102150405") + "_" + hex.EncodeToString(b[:])
}

func normalizeComponentList(raw []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if !seen[key] {
				seen[key] = true
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func (s *Server) handleLogKBBundles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermArchiveView) && !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
		http.Error(w, "无权限查看 LogKB 知识库", http.StatusForbidden)
		return
	}
	list, err := s.store.ListLogKBBundles()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []*model.LogKBBundleAsset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bundles": list,
		"total":   len(list),
	})
}

func (s *Server) handleLogKBBundleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
		http.Error(w, "缺少知识库或智能体管理权限", http.StatusForbidden)
		return
	}

	if err := r.ParseMultipartForm(128 << 20); err != nil {
		http.Error(w, "解析上传表单失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "请上传 LogKB Bundle 文件 (.tar.gz / .jsonl)", http.StatusBadRequest)
		return
	}
	defer file.Close()

	bundleDir := s.logkbBundleDir()
	if err := os.MkdirAll(bundleDir, 0755); err != nil {
		http.Error(w, "创建知识库存储目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	id := newLogKBBundleID()
	ext := ".tar.gz"
	lowerName := strings.ToLower(hdr.Filename)
	if strings.HasSuffix(lowerName, ".jsonl") {
		ext = ".jsonl"
	} else if strings.HasSuffix(lowerName, ".json") {
		ext = ".json"
	}
	destPath := filepath.Join(bundleDir, id+ext)
	outFile, err := os.Create(destPath)
	if err != nil {
		http.Error(w, "写入知识库文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := io.Copy(outFile, file); err != nil {
		_ = outFile.Close()
		_ = os.Remove(destPath)
		http.Error(w, "保存知识库文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = outFile.Close()

	manifest, cardCount, pointCount, err := inspectLogKBBundleFile(destPath)
	if err != nil {
		_ = os.Remove(destPath)
		http.Error(w, "LogKB 知识库校验失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = strings.TrimSuffix(strings.TrimSuffix(hdr.Filename, ".tar.gz"), ".jsonl")
	}
	desc := strings.TrimSpace(r.FormValue("description"))

	var rawComps []string
	if compJSON := strings.TrimSpace(r.FormValue("components")); compJSON != "" {
		if strings.HasPrefix(compJSON, "[") {
			_ = json.Unmarshal([]byte(compJSON), &rawComps)
		} else {
			rawComps = append(rawComps, compJSON)
		}
	}
	rawComps = append(rawComps, r.Form["component"]...)
	components := normalizeComponentList(rawComps)

	var repoID, commit string
	if len(manifest.Sources) > 0 {
		repoID = manifest.Sources[0].RepoID
		commit = manifest.Sources[0].Commit
	}
	now := time.Now().UTC()
	asset := &model.LogKBBundleAsset{
		ID:              id,
		Name:            name,
		Description:     desc,
		GenerationID:    manifest.GenerationID,
		RepoID:          repoID,
		SourceCommit:    commit,
		ProductVersions: manifest.ProductVersions,
		Components:      components,
		Dimensions:      manifest.Dimensions,
		Distance:        manifest.Distance,
		CardCount:       cardCount,
		PointCount:      pointCount,
		BundlePath:      destPath,
		Enabled:         true,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.store.SaveLogKBBundle(asset); err != nil {
		_ = os.Remove(destPath)
		http.Error(w, "保存知识库元数据失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) handleLogKBBundleItem(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/logkb/bundles/"))
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "无效的知识库 ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		if !user.HasPermission(model.PermArchiveView) && !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
			http.Error(w, "无权限查看 LogKB 知识库", http.StatusForbidden)
			return
		}
		asset, err := s.store.GetLogKBBundle(id)
		if err != nil {
			http.Error(w, "知识库不存在", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, asset)
	case http.MethodPut:
		if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
			http.Error(w, "缺少知识库或智能体管理权限", http.StatusForbidden)
			return
		}
		asset, err := s.store.GetLogKBBundle(id)
		if err != nil {
			http.Error(w, "知识库不存在", http.StatusNotFound)
			return
		}
		var body struct {
			Name        *string  `json:"name"`
			Description *string  `json:"description"`
			Components  []string `json:"components"`
			HasComps    bool     `json:"-"`
			Enabled     *bool    `json:"enabled"`
		}
		var rawMap map[string]json.RawMessage
		data, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err := json.Unmarshal(data, &body); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.Unmarshal(data, &rawMap)
		if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
			asset.Name = strings.TrimSpace(*body.Name)
		}
		if body.Description != nil {
			asset.Description = strings.TrimSpace(*body.Description)
		}
		if _, ok := rawMap["components"]; ok {
			asset.Components = normalizeComponentList(body.Components)
		}
		if body.Enabled != nil {
			asset.Enabled = *body.Enabled
		}
		asset.UpdatedAt = time.Now().UTC()
		if err := s.store.SaveLogKBBundle(asset); err != nil {
			http.Error(w, "更新失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, asset)
	case http.MethodDelete:
		if !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
			http.Error(w, "缺少知识库或智能体管理权限", http.StatusForbidden)
			return
		}
		if err := s.store.DeleteLogKBBundle(id); err != nil {
			http.Error(w, "删除失败: "+err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleLogKBSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !user.HasPermission(model.PermArchiveView) && !user.HasPermission(model.PermAIManage) && !user.HasPermission(model.PermDiagnosisManage) {
		http.Error(w, "无权限检索 LogKB 知识库", http.StatusForbidden)
		return
	}
	var req struct {
		Query      string   `json:"query"`
		Component  string   `json:"component,omitempty"`
		Components []string `json:"components,omitempty"`
		TopK       int      `json:"top_k,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}
	hits := s.searchLogKBBundles(r.Context(), req.Query, req.Component, req.Components, req.TopK)
	candidates := aggregateLogKBScopeCandidates(hits)
	if hits == nil {
		hits = []model.LogKBSearchHit{}
	}
	if candidates == nil {
		candidates = []model.LogKBScopeCandidate{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hits":             hits,
		"scope_candidates": candidates,
		"total":            len(hits),
	})
}
