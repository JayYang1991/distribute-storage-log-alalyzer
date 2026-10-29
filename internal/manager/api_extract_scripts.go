package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// handleExtractScripts 列表与新建定制解压脚本规则 (仅管理员可配置)
func (s *Server) handleExtractScripts(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListExtractScripts()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		// 权限防护：只有管理员可配置
		if !currentUser.HasPermission(model.PermExtractScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		contentType := r.Header.Get("Content-Type")
		var rule model.ExtractScriptRule

		if strings.HasPrefix(contentType, "multipart/form-data") {
			if err := r.ParseMultipartForm(10 << 20); err != nil { // 10MB
				http.Error(w, "解析表单数据失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()

			rule.Name = strings.TrimSpace(r.FormValue("name"))
			rule.ArchivePattern = strings.TrimSpace(r.FormValue("archive_pattern"))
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
			rule.AutoUnpackNested = r.FormValue("auto_unpack_nested") != "false"
			rule.AutoMergePrefixes = r.FormValue("auto_merge_prefixes") != "false"
			rule.Enabled = r.FormValue("enabled") == "true" || r.FormValue("enabled") == "on" || r.FormValue("enabled") == "1"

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
				http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		rule.Name = strings.TrimSpace(rule.Name)
		rule.ArchivePattern = strings.TrimSpace(rule.ArchivePattern)
		rule.ScriptContent = strings.TrimSpace(rule.ScriptContent)

		if rule.Name == "" || rule.ArchivePattern == "" || rule.ScriptContent == "" {
			http.Error(w, "规则名称、目标压缩包匹配正则与脚本内容均不可为空", http.StatusBadRequest)
			return
		}

		// 正则合法性校验
		if _, err := regexp.Compile(rule.ArchivePattern); err != nil {
			http.Error(w, "压缩包匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 安全沙箱高危指令静态审查
		if err := worker.ValidateExtractScriptContent(rule.ScriptContent); err != nil {
			http.Error(w, "脚本安全审查拦截: "+err.Error(), http.StatusBadRequest)
			return
		}

		if rule.Interpreter == "" {
			rule.Interpreter = "/bin/bash"
		}
		if rule.Priority <= 0 {
			rule.Priority = 10
		}
		if rule.TimeoutSec <= 0 {
			rule.TimeoutSec = 300
		}
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("extract_script_%d", time.Now().UnixNano())
		}
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()

		if err := s.store.SaveExtractScript(&rule); err != nil {
			http.Error(w, "保存定制解压脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "extract_script", "add", rule.ID, rule.Name,
			fmt.Sprintf("解释器: %s, 正则: %s, 优先级: %d", rule.Interpreter, rule.ArchivePattern, rule.Priority),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleExtractScriptItem 单个脚本规则查看、更新与删除
func (s *Server) handleExtractScriptItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/extract-scripts/")
	if id == "" {
		http.Error(w, "缺少规则 ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rule, err := s.store.GetExtractScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodPut:
		// 权限防护：只有管理员可配置
		if !currentUser.HasPermission(model.PermExtractScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		existing, err := s.store.GetExtractScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}

		var update model.ExtractScriptRule
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if update.Name != "" {
			existing.Name = strings.TrimSpace(update.Name)
		}
		if update.ArchivePattern != "" {
			pattern := strings.TrimSpace(update.ArchivePattern)
			if _, err := regexp.Compile(pattern); err != nil {
				http.Error(w, "压缩包匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
				return
			}
			existing.ArchivePattern = pattern
		}
		if update.Interpreter != "" {
			existing.Interpreter = strings.TrimSpace(update.Interpreter)
		}
		if update.ScriptContent != "" {
			content := strings.TrimSpace(update.ScriptContent)
			if err := worker.ValidateExtractScriptContent(content); err != nil {
				http.Error(w, "脚本安全审查拦截: "+err.Error(), http.StatusBadRequest)
				return
			}
			existing.ScriptContent = content
		}
		if update.ScriptName != "" {
			existing.ScriptName = update.ScriptName
		}
		if update.Description != "" {
			existing.Description = strings.TrimSpace(update.Description)
		}
		if update.Priority > 0 {
			existing.Priority = update.Priority
		}
		if update.TimeoutSec > 0 {
			existing.TimeoutSec = update.TimeoutSec
		}
		existing.AutoUnpackNested = update.AutoUnpackNested
		existing.AutoMergePrefixes = update.AutoMergePrefixes
		existing.Enabled = update.Enabled
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveExtractScript(existing); err != nil {
			http.Error(w, "更新定制解压脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "extract_script", "update", existing.ID, existing.Name,
			fmt.Sprintf("更新解压脚本规则状态 (启用: %v, 正则: %s)", existing.Enabled, existing.ArchivePattern),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		// 权限防护：只有管理员可配置
		if !currentUser.HasPermission(model.PermExtractScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		existing, err := s.store.GetExtractScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}

		if err := s.store.DeleteExtractScript(id); err != nil {
			http.Error(w, "删除规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "extract_script", "delete", id, existing.Name,
			fmt.Sprintf("删除定制解压脚本规则: %s", existing.Name), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleExtractScriptTest 在线测试文件名匹配解压脚本规则
func (s *Server) handleExtractScriptTest(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	if !currentUser.HasPermission(model.PermExtractScriptManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误", http.StatusBadRequest)
		return
	}

	req.Filename = strings.TrimSpace(req.Filename)
	if req.Filename == "" {
		http.Error(w, "测试文件名不可为空", http.StatusBadRequest)
		return
	}

	matchedRule, err := s.store.FindMatchingExtractScript(req.Filename)
	if err != nil {
		http.Error(w, "查找规则异常: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if matchedRule != nil {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"matched": true,
			"rule":    matchedRule,
		})
	} else {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"matched": false,
			"message": "未匹配到任何已启用的定制解压脚本规则，将使用系统内置解压引擎",
		})
	}
}
