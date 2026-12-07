package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func parseVersionRuleRequest(r *http.Request) (*model.SoftwareVersionRule, error) {
	var rule model.SoftwareVersionRule
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			return nil, fmt.Errorf("解析表单数据失败: %w", err)
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		rule.Name = strings.TrimSpace(r.FormValue("name"))
		rule.Software = strings.TrimSpace(r.FormValue("software"))
		rule.FilePattern = strings.TrimSpace(r.FormValue("file_pattern"))
		rule.ParserMode = strings.TrimSpace(r.FormValue("parser_mode"))
		rule.RegexPattern = strings.TrimSpace(r.FormValue("regex_pattern"))
		rule.Interpreter = strings.TrimSpace(r.FormValue("interpreter"))
		rule.Description = strings.TrimSpace(r.FormValue("description"))
		if prioStr := r.FormValue("priority"); prioStr != "" {
			var p int
			if _, err := fmt.Sscanf(prioStr, "%d", &p); err == nil && p > 0 {
				rule.Priority = p
			}
		}
		if toStr := r.FormValue("timeout_sec"); toStr != "" {
			var to int
			if _, err := fmt.Sscanf(toStr, "%d", &to); err == nil && to > 0 {
				rule.TimeoutSec = to
			}
		}
		enabledRaw := strings.TrimSpace(r.FormValue("enabled"))
		rule.Enabled = enabledRaw == "" || enabledRaw == "true" || enabledRaw == "on" || enabledRaw == "1"

		file, header, err := r.FormFile("script_file")
		if err == nil && header != nil {
			defer file.Close()
			buf := new(bytes.Buffer)
			if _, err := io.Copy(buf, file); err == nil {
				rule.ScriptContent = buf.String()
				rule.ScriptName = header.Filename
			}
		}
		if rule.ScriptContent == "" {
			rule.ScriptContent = strings.TrimSpace(r.FormValue("script_content"))
		}
	} else {
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			return nil, fmt.Errorf("请求格式错误: %w", err)
		}
	}

	rule.Name = strings.TrimSpace(rule.Name)
	rule.Software = strings.TrimSpace(rule.Software)
	rule.FilePattern = strings.TrimSpace(rule.FilePattern)
	rule.ParserMode = strings.ToLower(strings.TrimSpace(rule.ParserMode))
	if rule.ParserMode == "" {
		if rule.ScriptContent != "" && rule.RegexPattern == "" {
			rule.ParserMode = "script"
		} else {
			rule.ParserMode = "regex"
		}
	}
	rule.RegexPattern = strings.TrimSpace(rule.RegexPattern)
	rule.ScriptContent = strings.TrimSpace(rule.ScriptContent)
	rule.Interpreter = strings.TrimSpace(rule.Interpreter)
	rule.Description = strings.TrimSpace(rule.Description)
	if rule.Priority <= 0 {
		rule.Priority = 100
	}
	if rule.TimeoutSec <= 0 {
		rule.TimeoutSec = 10
	}
	return &rule, nil
}

// validateVersionRuleService 校验版本识别规则关联的服务名称必须存在于系统服务定义中，并规范化为标准名称
func (s *Server) validateVersionRuleService(serviceName string) (string, error) {
	trimmed := strings.TrimSpace(serviceName)
	if trimmed == "" {
		return "", fmt.Errorf("请选择服务名称")
	}
	cats, err := s.store.ListCategories()
	if err != nil {
		return "", fmt.Errorf("读取系统服务定义失败: %w", err)
	}
	for _, c := range cats {
		if c != nil && strings.EqualFold(strings.TrimSpace(c.Name), trimmed) {
			return c.Name, nil
		}
	}
	return "", fmt.Errorf("服务名称 %q 未在系统服务定义中配置，请先在「系统服务定义」中添加", trimmed)
}

// handleVersionRules 列表与新建软件版本识别规则
func (s *Server) handleVersionRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListVersionRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		if !currentUser.HasPermission(model.PermExtractScriptManage) && !currentUser.HasPermission(model.PermRuleEdit) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		rule, err := parseVersionRuleRequest(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := worker.ValidateVersionRule(rule); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		canonicalService, err := s.validateVersionRuleService(rule.Software)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule.Software = canonicalService
		rule.ID = fmt.Sprintf("vrule_%d", time.Now().UnixNano())
		rule.Author = currentUser.Username
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()

		if err := s.store.SaveVersionRule(rule); err != nil {
			http.Error(w, "保存版本识别规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "version_rule", "create", rule.ID, rule.Name,
			fmt.Sprintf("模式: %s, 软件: %s, 目标文件: %s", rule.ParserMode, rule.Software, rule.FilePattern),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleVersionRuleItem 单条版本识别规则更新与删除
func (s *Server) handleVersionRuleItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermExtractScriptManage) && !currentUser.HasPermission(model.PermRuleEdit) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/version-rules/")
	id = strings.TrimSpace(strings.TrimSuffix(id, "/"))
	if id == "" {
		http.Error(w, "无效的规则 ID", http.StatusBadRequest)
		return
	}

	existing, err := s.store.GetVersionRule(id)
	if err != nil || existing == nil {
		http.Error(w, "版本识别规则不存在", http.StatusNotFound)
		return
	}

	switch r.Method {
	case http.MethodPut:
		updated, err := parseVersionRuleRequest(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if updated.ScriptContent == "" && updated.ParserMode == "script" && existing.ScriptContent != "" {
			updated.ScriptContent = existing.ScriptContent
			updated.ScriptName = existing.ScriptName
		}
		if err := worker.ValidateVersionRule(updated); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		canonicalService, err := s.validateVersionRuleService(updated.Software)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		updated.Software = canonicalService
		updated.ID = existing.ID
		updated.Author = existing.Author
		updated.CreatedAt = existing.CreatedAt
		updated.UpdatedAt = time.Now()
		if updated.ScriptName == "" {
			updated.ScriptName = existing.ScriptName
		}

		if err := s.store.SaveVersionRule(updated); err != nil {
			http.Error(w, "更新版本识别规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "version_rule", "update", updated.ID, updated.Name,
			fmt.Sprintf("模式: %s, 启用: %v", updated.ParserMode, updated.Enabled),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(updated)

	case http.MethodDelete:
		if err := s.store.DeleteVersionRule(id); err != nil {
			http.Error(w, "删除版本识别规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "version_rule", "delete", id, existing.Name, "", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleVersionRuleTest 在线测试版本识别规则
func (s *Server) handleVersionRuleTest(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermExtractScriptManage) && !currentUser.HasPermission(model.PermRuleEdit) {
		http.Error(w, "缺少此模块的操作权限", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Rule          model.SoftwareVersionRule `json:"rule"`
		SamplePath    string                    `json:"sample_path"`
		SampleContent string                    `json:"sample_content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.Rule.Enabled = true
	if err := worker.ValidateVersionRule(&req.Rule); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	matched, version, testErr := worker.TestVersionRule(r.Context(), &req.Rule, req.SamplePath, req.SampleContent)
	resp := map[string]interface{}{
		"file_matched": matched,
		"version":      version,
		"matched":      matched && version != "",
	}
	if testErr != nil {
		resp["error"] = testErr.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
