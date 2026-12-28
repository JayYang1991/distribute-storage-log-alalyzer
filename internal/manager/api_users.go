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
		// 如果 Content-Type 包含 multipart/form-data，直接委托 handleImportUsers 处理
		if strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
			s.handleImportUsers(w, r)
			return
		}

		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		trimmed := bytes.TrimSpace(bodyBytes)
		if bytes.HasPrefix(trimmed, []byte("[")) {
			// 如果请求体为 JSON 数组，委托 handleImportUsers 处理
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			s.handleImportUsers(w, r)
			return
		}

		var req struct {
			Username        string   `json:"username"`
			Password        string   `json:"password"`
			Role            string   `json:"role"`
			SpaceQuotaBytes int64    `json:"space_quota_bytes"`
			Permissions     []string `json:"permissions"`
			DisplayName     string   `json:"display_name"`
			Email           string   `json:"email"`
			Remark          string   `json:"remark"`
		}
		if err := json.Unmarshal(bodyBytes, &req); err != nil {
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
			DisplayName:     strings.TrimSpace(req.DisplayName),
			Email:           strings.TrimSpace(req.Email),
			Remark:          strings.TrimSpace(req.Remark),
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
		s.invalidateUserAuthCache(targetUsername)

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
		s.invalidateUserAuthCache(targetUsername)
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

// handleImportUsers 处理通过 JSON 文件批量或单条导入系统用户
func (s *Server) handleImportUsers(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可导入系统用户", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var rawBytes []byte
	contentType := r.Header.Get("Content-Type")

	backupPassword := strings.TrimSpace(r.FormValue("password"))
	if backupPassword == "" {
		backupPassword = strings.TrimSpace(r.FormValue("backup_password"))
	}
	if backupPassword == "" {
		backupPassword = strings.TrimSpace(r.Header.Get("X-Backup-Password"))
	}
	if backupPassword == "" {
		backupPassword = strings.TrimSpace(r.URL.Query().Get("password"))
	}

	if strings.Contains(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			http.Error(w, "解析上传表单失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()

		// 从已解析的表单中进一步补获密码
		if backupPassword == "" {
			if vals := r.MultipartForm.Value["password"]; len(vals) > 0 {
				backupPassword = strings.TrimSpace(vals[0])
			}
		}
		if backupPassword == "" {
			if vals := r.MultipartForm.Value["backup_password"]; len(vals) > 0 {
				backupPassword = strings.TrimSpace(vals[0])
			}
		}

		var file io.Reader
		f, _, err := r.FormFile("file")
		if err == nil {
			defer f.Close()
			file = f
		} else {
			// 寻找任意上传的文件字段
			if r.MultipartForm != nil && len(r.MultipartForm.File) > 0 {
				for _, fHeaders := range r.MultipartForm.File {
					if len(fHeaders) > 0 {
						opened, errOpen := fHeaders[0].Open()
						if errOpen == nil {
							defer opened.Close()
							file = opened
							break
						}
					}
				}
			}
		}

		if file == nil {
			http.Error(w, "未找到上传的文件 (字段名需为 file)", http.StatusBadRequest)
			return
		}

		b, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = b
	} else {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = b
	}

	rawBytes = bytes.TrimSpace(rawBytes)
	// 去除 UTF-8 BOM
	if bytes.HasPrefix(rawBytes, []byte("\xef\xbb\xbf")) {
		rawBytes = bytes.TrimPrefix(rawBytes, []byte("\xef\xbb\xbf"))
		rawBytes = bytes.TrimSpace(rawBytes)
	}

	if len(rawBytes) == 0 {
		http.Error(w, "导入内容为空", http.StatusBadRequest)
		return
	}

	// 预检是否为口令加密备份信封
	if IsEncryptedBackup(rawBytes) {
		if backupPassword == "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":        "error",
				"need_password": true,
				"error":         "该文件为口令加密备份包，请输入备份解密口令以继续导入",
			})
			return
		}

		var envelope EncryptedBackupEnvelope
		if err := json.Unmarshal(rawBytes, &envelope); err != nil {
			http.Error(w, "解析加密备份信封失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		decrypted, err := DecryptBackupPayload(&envelope, backupPassword)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = bytes.TrimSpace(decrypted)
	}

	// 预检是否为全量系统非默认配置备份包
	var fullPkg model.FullConfigBackupPackage
	if err := json.Unmarshal(rawBytes, &fullPkg); err == nil && (fullPkg.BackupType == "full_system_config" || fullPkg.Configurations.Users != nil || fullPkg.Configurations.Rules != nil || fullPkg.Configurations.Tools != nil) {
		res, err := s.applyFullConfigurations(&fullPkg)
		if err != nil {
			http.Error(w, "还原全量配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "系统配置", "还原配置备份", "全量系统配置",
			res["message"].(string), fmt.Sprintf("%+v", res["summary"]), "success", "", 0)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(res)
		return
	}

	type userImportItem struct {
		Username        string          `json:"username"`
		Password        string          `json:"password"`
		PasswordHash    string          `json:"password_hash"`
		Role            string          `json:"role"`
		SpaceQuotaBytes int64           `json:"space_quota_bytes"`
		Status          string          `json:"status"`
		DisplayName     string          `json:"display_name"`
		Email           string          `json:"email"`
		Remark          string          `json:"remark"`
		Permissions     []string        `json:"permissions"`
		AIConfig        *model.AIConfig `json:"ai_config,omitempty"`
	}

	var items []userImportItem

	if bytes.HasPrefix(rawBytes, []byte("[")) {
		if err := json.Unmarshal(rawBytes, &items); err != nil {
			http.Error(w, "JSON 数组格式解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	} else if bytes.HasPrefix(rawBytes, []byte("{")) {
		// 尝试包裹对象 {"users": [...]}
		var wrapper struct {
			Users []userImportItem `json:"users"`
		}
		if err := json.Unmarshal(rawBytes, &wrapper); err == nil && len(wrapper.Users) > 0 {
			items = wrapper.Users
		} else {
			// 单个用户对象
			var single userImportItem
			if err := json.Unmarshal(rawBytes, &single); err != nil {
				http.Error(w, "JSON 对象格式解析失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			items = []userImportItem{single}
		}
	} else {
		http.Error(w, "无效的 JSON 格式 (必须以 [ 或 { 开头)", http.StatusBadRequest)
		return
	}

	if len(items) == 0 {
		http.Error(w, "未识别到有效的用户数据", http.StatusBadRequest)
		return
	}

	createdCount := 0
	updatedCount := 0
	skippedCount := 0
	var errorMsgs []string

	for idx, item := range items {
		username := strings.TrimSpace(item.Username)
		if username == "" {
			errorMsgs = append(errorMsgs, fmt.Sprintf("第 %d 条记录跳过: 用户名不能为空", idx+1))
			skippedCount++
			continue
		}

		role := strings.ToLower(strings.TrimSpace(item.Role))
		if role != model.RoleAdmin {
			role = model.RoleUser
		}

		status := strings.ToLower(strings.TrimSpace(item.Status))
		if status != "disabled" {
			status = "active"
		}

		quota := item.SpaceQuotaBytes
		if quota < 0 {
			quota = 0
		}

		var perms []string
		if role == model.RoleAdmin {
			perms = nil
		} else if item.Permissions != nil {
			seen := make(map[string]bool)
			for _, p := range item.Permissions {
				p = strings.TrimSpace(p)
				if p != "" && !seen[p] {
					seen[p] = true
					perms = append(perms, p)
				}
			}
		} else {
			perms = append([]string{}, model.DefaultUserPermissions...)
		}

		existingUser, err := s.store.GetUserByUsername(username)
		if err == nil && existingUser != nil {
			// 用户已存在 -> 执行更新
			if username == "admin" {
				// 保护超级管理员 admin 的角色与状态
				existingUser.Role = model.RoleAdmin
				existingUser.Status = "active"
			} else {
				existingUser.Role = role
				existingUser.Status = status
				existingUser.Permissions = perms
			}

			if strings.TrimSpace(item.Password) != "" {
				hash, err := bcrypt.GenerateFromPassword([]byte(item.Password), bcrypt.DefaultCost)
				if err != nil {
					errorMsgs = append(errorMsgs, fmt.Sprintf("用户【%s】密码加密失败: %v", username, err))
					skippedCount++
					continue
				}
				existingUser.PasswordHash = string(hash)
			} else if strings.TrimSpace(item.PasswordHash) != "" {
				existingUser.PasswordHash = strings.TrimSpace(item.PasswordHash)
			}

			existingUser.SpaceQuotaBytes = quota
			if item.DisplayName != "" {
				existingUser.DisplayName = strings.TrimSpace(item.DisplayName)
			}
			if item.Email != "" {
				existingUser.Email = strings.TrimSpace(item.Email)
			}
			if item.Remark != "" {
				existingUser.Remark = strings.TrimSpace(item.Remark)
			}
			existingUser.UpdatedAt = time.Now()

			if err := s.store.SaveUser(existingUser); err != nil {
				errorMsgs = append(errorMsgs, fmt.Sprintf("更新用户【%s】失败: %v", username, err))
				skippedCount++
				continue
			}
			if item.AIConfig != nil && item.AIConfig.IsConfigured() {
				_ = s.store.SaveUserAIConfig(username, item.AIConfig)
			}
			updatedCount++
		} else {
			// 用户不存在 -> 创建新用户
			var userPwdHash string
			if strings.TrimSpace(item.Password) != "" {
				hash, err := bcrypt.GenerateFromPassword([]byte(item.Password), bcrypt.DefaultCost)
				if err != nil {
					errorMsgs = append(errorMsgs, fmt.Sprintf("用户【%s】密码加密失败: %v", username, err))
					skippedCount++
					continue
				}
				userPwdHash = string(hash)
			} else if strings.TrimSpace(item.PasswordHash) != "" {
				userPwdHash = strings.TrimSpace(item.PasswordHash)
			} else {
				errorMsgs = append(errorMsgs, fmt.Sprintf("用户【%s】创建失败: 登录密码或密码哈希不能为空", username))
				skippedCount++
				continue
			}

			newUser := &model.User{
				ID:              fmt.Sprintf("usr_%d", time.Now().UnixNano()),
				Username:        username,
				PasswordHash:    userPwdHash,
				Role:            role,
				SpaceQuotaBytes: quota,
				Permissions:     perms,
				Status:          status,
				DisplayName:     strings.TrimSpace(item.DisplayName),
				Email:           strings.TrimSpace(item.Email),
				Remark:          strings.TrimSpace(item.Remark),
				CreatedAt:       time.Now(),
				UpdatedAt:       time.Now(),
			}

			if err := s.store.SaveUser(newUser); err != nil {
				errorMsgs = append(errorMsgs, fmt.Sprintf("保存新用户【%s】失败: %v", username, err))
				skippedCount++
				continue
			}
			_ = s.store.EnsureUserDirectories(username)
			if item.AIConfig != nil && item.AIConfig.IsConfigured() {
				_ = s.store.SaveUserAIConfig(username, item.AIConfig)
			}
			createdCount++
		}
	}

	s.RecordAuditLog(r, currentUser, "用户管理", "导入用户", fmt.Sprintf("%d 名用户", len(items)),
		fmt.Sprintf("从 JSON 文件导入系统用户: 成功新增 %d 个，更新 %d 个，跳过 %d 个", createdCount, updatedCount, skippedCount),
		fmt.Sprintf("新增: %d, 更新: %d, 跳过: %d", createdCount, updatedCount, skippedCount),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": fmt.Sprintf("用户导入完成: 成功新增 %d 个，更新 %d 个，跳过 %d 个", createdCount, updatedCount, skippedCount),
		"total":   len(items),
		"created": createdCount,
		"updated": updatedCount,
		"skipped": skippedCount,
		"errors":  errorMsgs,
	})
}

// handleExportUsers 导出系统全量用户配置备份 (支持口令加密与脱敏双模，支持管理员及带 user:export 细分权限的 API Token)
func (s *Server) handleExportUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	// 权限校验：仅超级管理员 (admin) 或具备 "user:export" 权限的自动化 API Token 允许访问
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermUserExport) {
		http.Error(w, "缺少导出用户配置备份权限 (user:export 或系统管理员)", http.StatusForbidden)
		return
	}

	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	password := strings.TrimSpace(r.URL.Query().Get("password"))
	if password == "" {
		password = strings.TrimSpace(r.Header.Get("X-Backup-Password"))
	}

	if r.Method == http.MethodPost && r.Body != nil {
		bodyBytes, _ := io.ReadAll(r.Body)
		if len(bodyBytes) > 0 {
			var postReq struct {
				Mode     string `json:"mode"`
				Scope    string `json:"scope"`
				Password string `json:"password"`
			}
			if err := json.Unmarshal(bodyBytes, &postReq); err == nil {
				if postReq.Mode != "" {
					mode = strings.ToLower(strings.TrimSpace(postReq.Mode))
				}
				if postReq.Scope != "" {
					scope = strings.ToLower(strings.TrimSpace(postReq.Scope))
				}
				if postReq.Password != "" {
					password = strings.TrimSpace(postReq.Password)
				}
			}
		}
	}

	// 默认导出模式为口令加密模式 (encrypted)
	if mode == "" {
		mode = "encrypted"
	}
	// 默认备份范围为全量非默认系统配置 (full)
	if scope == "" {
		scope = "full"
	}

	if mode == "encrypted" && len(password) < 6 {
		http.Error(w, "口令加密备份模式下，备份加密口令长度不得少于 6 位", http.StatusBadRequest)
		return
	}

	callerDesc := currentUser.Username
	if currentUser.IsAPIToken {
		callerDesc = fmt.Sprintf("API Token (%s)", currentUser.TokenName)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	var filename string

	// 1. 全量非默认系统配置备份 (包含用户、Token、规则、工具程序二进制、脚本、图表聚类、配置模版、分类、AI知识库与战队)
	if scope == "full" || scope == "all" {
		pkg, err := s.collectFullConfigurations(mode, callerDesc)
		if err != nil {
			http.Error(w, "收集全量配置备份失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		if mode == "encrypted" {
			rawPlain, err := json.MarshalIndent(pkg, "", "  ")
			if err != nil {
				http.Error(w, "生成备份数据失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			totalItems := pkg.Summary.Users + pkg.Summary.APITokens + pkg.Summary.Rules + pkg.Summary.Tools + pkg.Summary.PreprocessRules + pkg.Summary.ExtractScripts + pkg.Summary.ChartScripts
			envelope, err := EncryptBackupPayloadWithMagic(rawPlain, password, totalItems, BackupMagicConfig)
			if err != nil {
				http.Error(w, "加密配置备份失败: "+err.Error(), http.StatusInternalServerError)
				return
			}

			filename = fmt.Sprintf("config-backup-encrypted-%s.json", time.Now().Format("20060102-150405"))
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
			_ = json.NewEncoder(w).Encode(envelope)
		} else {
			filename = fmt.Sprintf("config-backup-masked-%s.json", time.Now().Format("20060102-150405"))
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			_ = enc.Encode(pkg)
		}

		s.RecordAuditLog(r, currentUser, "系统配置", "导出配置备份", "全量系统配置",
			fmt.Sprintf("导出全量非默认系统配置备份: %s (模式: %s, 规则 %d 条, 工具 %d 个, 用户 %d 名, 操作主体: %s)", filename, mode, pkg.Summary.Rules, pkg.Summary.Tools, pkg.Summary.Users, callerDesc),
			filename, "success", "", 0)
		return
	}

	// 2. 仅用户账号与专属 AI 配置备份
	users, err := s.store.ListUsers()
	if err != nil {
		http.Error(w, "读取用户列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var exportItems []model.UserExportItem
	for _, u := range users {
		item := model.UserExportItem{
			Username:        u.Username,
			Role:            u.Role,
			SpaceQuotaBytes: u.SpaceQuotaBytes,
			Status:          u.Status,
			DisplayName:     u.DisplayName,
			Email:           u.Email,
			Remark:          u.Remark,
			Permissions:     u.Permissions,
			CreatedAt:       u.CreatedAt,
			UpdatedAt:       u.UpdatedAt,
		}

		// 读取个性化大模型配置
		if aiCfg, err := s.store.GetUserAIConfig(u.Username); err == nil && aiCfg != nil {
			cloned := *aiCfg
			if len(aiCfg.Models) > 0 {
				cloned.Models = make([]model.AIModelProfile, len(aiCfg.Models))
				copy(cloned.Models, aiCfg.Models)
			}
			item.AIConfig = &cloned
		}

		if mode == "encrypted" {
			item.PasswordHash = u.PasswordHash
		} else {
			// 脱敏模式：剔除密码哈希，掩码 AI 配置中的 APIKey
			item.PasswordHash = ""
			if item.AIConfig != nil {
				item.AIConfig.APIKey = maskAPIKey(item.AIConfig.APIKey)
				for i := range item.AIConfig.Models {
					item.AIConfig.Models[i].APIKey = maskAPIKey(item.AIConfig.Models[i].APIKey)
				}
			}
		}

		exportItems = append(exportItems, item)
	}

	if mode == "encrypted" {
		rawPlain, err := json.MarshalIndent(exportItems, "", "  ")
		if err != nil {
			http.Error(w, "生成备份数据失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		envelope, err := EncryptBackupPayloadWithMagic(rawPlain, password, len(exportItems), BackupMagicUser)
		if err != nil {
			http.Error(w, "加密备份数据失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		filename = fmt.Sprintf("users-backup-encrypted-%s.json", time.Now().Format("20060102-150405"))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		_ = json.NewEncoder(w).Encode(envelope)
	} else {
		filename = fmt.Sprintf("users-backup-masked-%s.json", time.Now().Format("20060102-150405"))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(exportItems)
	}

	s.RecordAuditLog(r, currentUser, "用户管理", "导出配置备份", fmt.Sprintf("%d 名用户", len(exportItems)),
		fmt.Sprintf("导出用户配置备份文件: %s (模式: %s, 操作主体: %s)", filename, mode, callerDesc),
		filename, "success", "", 0)
}

// ================= 集群与节点管理接口 =================
