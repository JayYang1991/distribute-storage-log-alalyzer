package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"

	"golang.org/x/crypto/bcrypt"
)

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可访问用户管理", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		users, err := s.store.ListUsers()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, u := range users {
			u.PasswordHash = ""
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(users)

	case http.MethodPost:
		var req struct {
			Username        string   `json:"username"`
			Password        string   `json:"password"`
			Role            string   `json:"role"`
			SpaceQuotaBytes int64    `json:"space_quota_bytes"`
			Permissions     []string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Username == "" || req.Password == "" {
			http.Error(w, "用户名和密码不能为空", http.StatusBadRequest)
			return
		}
		if req.Role == "" {
			req.Role = model.RoleUser
		}

		hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		var perms []string
		if req.Role == model.RoleAdmin {
			perms = nil
		} else if req.Permissions != nil {
			seen := make(map[string]bool)
			for _, p := range req.Permissions {
				p = strings.TrimSpace(p)
				if p != "" && !seen[p] {
					seen[p] = true
					perms = append(perms, p)
				}
			}
		} else {
			perms = append([]string{}, model.DefaultUserPermissions...)
		}

		newUser := &model.User{
			ID:              fmt.Sprintf("usr_%d", time.Now().UnixNano()),
			Username:        req.Username,
			PasswordHash:    string(hash),
			Role:            req.Role,
			SpaceQuotaBytes: req.SpaceQuotaBytes,
			Permissions:     perms,
			Status:          "active",
			CreatedAt:       time.Now(),
		}
		if err := s.store.SaveUser(newUser); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.store.EnsureUserDirectories(req.Username)

		s.RecordAuditLog(r, currentUser, "用户管理", "创建用户", newUser.Username,
			fmt.Sprintf("创建新用户 %s (%s)", newUser.Username, newUser.Role),
			fmt.Sprintf("角色: %s, 配额: %d, 权限数: %d", newUser.Role, newUser.SpaceQuotaBytes, len(newUser.Permissions)),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(newUser)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleUserItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "权限不足", http.StatusForbidden)
		return
	}

	targetUsername := strings.TrimPrefix(r.URL.Path, "/api/users/")
	if targetUsername == "" {
		http.Error(w, "Username missing", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut:
		var req struct {
			Password        string    `json:"password"`
			Role            string    `json:"role"`
			SpaceQuotaBytes *int64    `json:"space_quota_bytes"`
			Status          string    `json:"status"`
			DisplayName     string    `json:"display_name"`
			Email           string    `json:"email"`
			Remark          string    `json:"remark"`
			Permissions     *[]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		user, err := s.store.GetUserByUsername(targetUsername)
		if err != nil {
			http.Error(w, "用户未找到", http.StatusNotFound)
			return
		}

		// 安全防护：禁止降级默认超级管理员 admin 的角色，禁止禁用 admin 账号
		if targetUsername == "admin" {
			if req.Role != "" && req.Role != model.RoleAdmin {
				http.Error(w, "默认超级管理员 admin 的管理员角色禁止变更", http.StatusBadRequest)
				return
			}
			if req.Status != "" && req.Status != "active" {
				http.Error(w, "默认超级管理员 admin 禁止被禁用", http.StatusBadRequest)
				return
			}
		}

		if req.Password != "" {
			hash, _ := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
			user.PasswordHash = string(hash)
		}
		if req.Role != "" {
			if req.Role != model.RoleAdmin && req.Role != model.RoleUser {
				http.Error(w, "无效的用户角色", http.StatusBadRequest)
				return
			}
			user.Role = req.Role
		}
		if req.SpaceQuotaBytes != nil {
			if *req.SpaceQuotaBytes < 0 {
				*req.SpaceQuotaBytes = 0
			}
			user.SpaceQuotaBytes = *req.SpaceQuotaBytes
		}
		if req.Status != "" {
			if req.Status != "active" && req.Status != "disabled" {
				http.Error(w, "无效的账号状态", http.StatusBadRequest)
				return
			}
			user.Status = req.Status
		}
		if req.Permissions != nil && targetUsername != "admin" {
			seen := make(map[string]bool)
			var perms []string
			for _, p := range *req.Permissions {
				p = strings.TrimSpace(p)
				if p != "" && !seen[p] {
					seen[p] = true
					perms = append(perms, p)
				}
			}
			user.Permissions = perms
		}
		user.DisplayName = strings.TrimSpace(req.DisplayName)
		user.Email = strings.TrimSpace(req.Email)
		user.Remark = strings.TrimSpace(req.Remark)
		user.UpdatedAt = time.Now()

		_ = s.store.SaveUser(user)

		s.RecordAuditLog(r, currentUser, "用户管理", "修改用户", targetUsername,
			fmt.Sprintf("修改用户 %s 资料", targetUsername),
			fmt.Sprintf("角色: %s, 状态: %s, 配额: %d, 权限数: %d", user.Role, user.Status, user.SpaceQuotaBytes, len(user.Permissions)),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(user)

	case http.MethodDelete:
		if err := s.store.DeleteUser(targetUsername); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// 销毁该被删除用户在内存中的所有活跃登录 Token
		s.sessions.Range(func(key, val interface{}) bool {
			if info, ok := val.(SessionInfo); ok && info.Username == targetUsername {
				s.sessions.Delete(key)
			} else if u, ok := val.(string); ok && u == targetUsername {
				s.sessions.Delete(key)
			}
			return true
		})

		s.RecordAuditLog(r, currentUser, "用户管理", "删除用户", targetUsername,
			fmt.Sprintf("删除用户 %s", targetUsername),
			"", "success", "", 0)

		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handlePermissions 获取系统细分权限列表及说明
func (s *Server) handlePermissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(model.AllPermissionMetas)
}

// handleUserChangePassword 处理用户修改密码请求
// 规则：
// 1. 必须先验证当前登录用户 (currentUser) 的密码；
// 2. 普通用户仅能修改自身密码；
// 3. 管理员可修改自身及任意其他用户的密码。
func (s *Server) handleUserChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		TargetUsername  string `json:"target_username"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求参数解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	req.CurrentPassword = strings.TrimSpace(req.CurrentPassword)
	req.TargetUsername = strings.TrimSpace(req.TargetUsername)
	req.NewPassword = strings.TrimSpace(req.NewPassword)

	if req.CurrentPassword == "" {
		http.Error(w, "必须输入当前登录用户的密码以确认操作身份", http.StatusBadRequest)
		return
	}
	if req.NewPassword == "" {
		http.Error(w, "新密码不能为空", http.StatusBadRequest)
		return
	}
	if len(req.NewPassword) < 6 {
		http.Error(w, "新密码长度至少需要 6 位字符", http.StatusBadRequest)
		return
	}

	// 1. 验证当前登录用户的密码是否正确
	freshCurrent, err := s.store.GetUserByUsername(currentUser.Username)
	if err != nil {
		http.Error(w, "获取当前用户信息失败", http.StatusInternalServerError)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(freshCurrent.PasswordHash), []byte(req.CurrentPassword)); err != nil {
		http.Error(w, "当前登录用户密码验证失败，禁止修改密码", http.StatusForbidden)
		return
	}

	// 2. 确定目标用户并进行越权检查
	targetUsername := req.TargetUsername
	if targetUsername == "" {
		targetUsername = currentUser.Username
	}

	if targetUsername != currentUser.Username && currentUser.Role != model.RoleAdmin {
		http.Error(w, "权限不足：普通用户仅可修改自己的密码", http.StatusForbidden)
		return
	}

	// 3. 查询目标用户
	targetUser, err := s.store.GetUserByUsername(targetUsername)
	if err != nil {
		http.Error(w, "目标用户不存在: "+targetUsername, http.StatusNotFound)
		return
	}

	// 4. 加密新密码并保存
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		http.Error(w, "新密码加密失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	targetUser.PasswordHash = string(newHash)
	if err := s.store.SaveUser(targetUser); err != nil {
		http.Error(w, "保存新密码失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "用户管理", "修改密码", targetUsername,
		fmt.Sprintf("修改用户 %s 的密码", targetUsername), "", "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": fmt.Sprintf("用户【%s】的密码已成功修改！", targetUsername),
	})
}

// ================= 集群与节点管理接口 =================
