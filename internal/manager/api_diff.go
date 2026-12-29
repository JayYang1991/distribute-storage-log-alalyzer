package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

func (s *Server) handleAnalysisDiff(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Mode       string   `json:"mode"`
		ArchiveIDA string   `json:"archive_id_a"`
		SubPathA   string   `json:"sub_path_a"`
		ArchiveIDB string   `json:"archive_id_b"`
		SubPathB   string   `json:"sub_path_b"`
		ArchiveID  string   `json:"archive_id"`
		FilePath   string   `json:"file_path"`
		StartTimeA string   `json:"start_time_a"`
		EndTimeA   string   `json:"end_time_a"`
		StartTimeB string   `json:"start_time_b"`
		EndTimeB   string   `json:"end_time_b"`
		ProfileID  string   `json:"profile_id"`
		LogLevels  []string `json:"log_levels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var customProfile *model.ConfigDiffProfile
	if req.ProfileID != "" {
		if p, pErr := s.store.GetConfigProfile(req.ProfileID); pErr == nil {
			customProfile = p
		}
	}

	var report *model.DiffReport
	var err error

	if req.Mode == "timerange" || (req.FilePath != "" && (req.StartTimeA != "" || req.StartTimeB != "")) {
		archID := req.ArchiveID
		if archID == "" {
			archID = req.ArchiveIDA
		}
		if archID == "" {
			http.Error(w, "archive_id 不能为空", http.StatusBadRequest)
			return
		}
		report, err = s.CompareFileTimeRangesWithOptions(archID, req.FilePath, req.StartTimeA, req.EndTimeA, req.StartTimeB, req.EndTimeB, req.LogLevels, customProfile)
	} else {
		if req.ArchiveIDA == "" || req.ArchiveIDB == "" {
			http.Error(w, "archive_id_a 和 archive_id_b 均不能为空", http.StatusBadRequest)
			return
		}
		report, err = s.CompareArchiveScopesWithOptions(req.ArchiveIDA, req.SubPathA, req.ArchiveIDB, req.SubPathB, req.LogLevels, customProfile)
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

// handleAnalysisTemplates 提取指定归档包的通用 Drain 模式聚类模板
func (s *Server) handleAnalysisTemplates(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	archiveID := r.URL.Query().Get("archive_id")
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}
	arc, err := s.store.GetArchive(archiveID)
	if err != nil || arc == nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}
	if isArchiveNonReadyStatus(arc) || strings.TrimSpace(arc.ExtractPath) == "" {
		http.Error(w, "归档尚未就绪，请等待解包完成后再查询日志模板", http.StatusBadRequest)
		return
	}
	templates := s.archiveLogTemplates(arc)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(templates)
}

// archiveLogTemplates uses the same bounded scan for UI and AI context.
func (s *Server) archiveLogTemplates(arc *model.LogArchive) []model.LogTemplate {
	miner := indexer.NewDrainMiner(0.55, 4)
	if prepRules, pErr := s.store.ListPreprocessRules(); pErr == nil {
		var activeRules []*model.PreprocessRule
		for _, pr := range prepRules {
			if pr.Enabled {
				activeRules = append(activeRules, pr)
			}
		}
		if len(activeRules) > 0 {
			miner.SetPreprocessRules(activeRules)
		}
	}
	mineArchiveSamples(arc.ExtractPath, miner, 2000)
	templates := miner.GetTemplates()
	for i := range templates {
		if arc.ExtractPath != "" && templates[i].SampleFile != "" {
			if rel, err := filepath.Rel(arc.ExtractPath, templates[i].SampleFile); err == nil {
				templates[i].SampleFile = rel
			}
		}
		templates[i].ArchiveID = arc.ID
	}
	return templates
}

// handleSystemUpgrade 管理员上传新版安装包执行一键平滑升级

func (s *Server) handleConfigDiffProfiles(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodGet {
		u, err := s.authenticate(r)
		if err != nil || !u.HasPermission(model.PermDiffManage) {
			http.Error(w, "无配置差分模板变更权限", http.StatusForbidden)
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		profiles, err := s.store.ListConfigProfiles()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if profiles == nil {
			profiles = []*model.ConfigDiffProfile{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(profiles)

	case http.MethodPost:
		var p model.ConfigDiffProfile
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(p.Name) == "" {
			http.Error(w, "规则名称不能为空", http.StatusBadRequest)
			return
		}
		if p.ID == "" {
			p.ID = fmt.Sprintf("profile_%d", time.Now().UnixNano())
		}
		if err := s.store.SaveConfigProfile(&p); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleConfigDiffProfileItem 查询、修改与删除指定自研规则
func (s *Server) handleConfigDiffProfileItem(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodGet {
		u, err := s.authenticate(r)
		if err != nil || !u.HasPermission(model.PermDiffManage) {
			http.Error(w, "无配置差分模板变更权限", http.StatusForbidden)
			return
		}
	}

	prefix := "/api/diff/config-profiles/"
	id := strings.TrimPrefix(r.URL.Path, prefix)
	if id == "" {
		http.Error(w, "缺少 profile_id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		p, err := s.store.GetConfigProfile(id)
		if err != nil || p == nil {
			http.Error(w, "未找到指定的配置差分规则", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)

	case http.MethodPut:
		var req model.ConfigDiffProfile
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		existing, err := s.store.GetConfigProfile(id)
		if err != nil || existing == nil {
			http.Error(w, "规则未找到", http.StatusNotFound)
			return
		}
		if strings.TrimSpace(req.Name) != "" {
			existing.Name = req.Name
		}
		existing.Description = req.Description
		existing.Targets = req.Targets
		existing.NoiseKeys = req.NoiseKeys
		existing.RiskRules = req.RiskRules
		existing.Enabled = req.Enabled
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveConfigProfile(existing); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		if err := s.store.DeleteConfigProfile(id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleConfigDiffProfileTest 规则在线调试台 (Rule Playground)
func (s *Server) handleConfigDiffProfileTest(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		SampleContent string            `json:"sample_content"`
		Primitive     string            `json:"primitive"`
		Options       map[string]string `json:"options"`
		NoiseKeys     []string          `json:"noise_keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	kv := parseByPrimitive(req.SampleContent, req.Primitive, req.Options)
	filteredKV := FilterNoiseKeys(kv, req.NoiseKeys)

	type KeyValItem struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	var items []KeyValItem
	for k, v := range filteredKV {
		items = append(items, KeyValItem{Key: k, Value: v})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].Key < items[j].Key
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"total_keys": len(items),
		"raw_keys":   len(kv),
		"items":      items,
	})
}

// ================= 自定义时序图表脚本规则管理 API =================

// handleChartScripts 列表与新建图表脚本规则 (支持 JSON 与表单文件上传)
