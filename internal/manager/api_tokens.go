package manager

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

var tokenNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,64}$`)

// handleAPITokens 处理 API Token 的列表获取与创建 (仅系统管理员可用)
func (s *Server) handleAPITokens(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录会话已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅超级管理员有权管理 API Token 凭证", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		tokens, err := s.store.ListAPITokens()
		if err != nil {
			http.Error(w, fmt.Sprintf("查询 Token 列表失败: %v", err), http.StatusInternalServerError)
			return
		}
		if tokens == nil {
			tokens = []*model.APIToken{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tokens)

	case http.MethodPost:
		var req struct {
			Name            string   `json:"name"`
			Permissions     []string `json:"permissions"`
			SpaceQuotaBytes int64    `json:"space_quota_bytes"`
			Description     string   `json:"description"`
			ExpiresInDays   int      `json:"expires_in_days"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		name := strings.TrimSpace(req.Name)
		if !tokenNamePattern.MatchString(name) {
			http.Error(w, "Token 名称不合法: 须为 2-64 位的字母、数字、下划线或连字符", http.StatusBadRequest)
			return
		}

		// 检查命名冲突：不可与已有用户同名（防止伪造人类用户身份）
		if existingUser, err := s.store.GetUserByUsername(name); err == nil && existingUser != nil {
			http.Error(w, fmt.Sprintf("Token 名称 “%s” 与已有系统用户名冲突，请指定独立凭证名称", name), http.StatusConflict)
			return
		}
		// 检查命名冲突：不可与已有 Token 重复
		if existingTok, err := s.store.GetAPITokenByName(name); err == nil && existingTok != nil {
			http.Error(w, fmt.Sprintf("Token 名称 “%s” 已存在，请更换名称", name), http.StatusConflict)
			return
		}

		if len(req.Permissions) == 0 {
			http.Error(w, "必须为 Token 分配至少一个细分操作权限", http.StatusBadRequest)
			return
		}

		// 生成 32 字节高熵随机明文 Token
		rawBytes := make([]byte, 32)
		if _, err := rand.Read(rawBytes); err != nil {
			http.Error(w, "生成高熵随机安全凭证失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		plainToken := "dlat_" + hex.EncodeToString(rawBytes)

		// 计算 SHA-256 哈希值
		h := sha256.Sum256([]byte(plainToken))
		tokenHash := hex.EncodeToString(h[:])

		// 构造显示前缀（例如 dlat_a1b2c3d4...9f0a）
		tokenPrefix := plainToken[:9] + "..." + plainToken[len(plainToken)-4:]

		var expiresAt *time.Time
		if req.ExpiresInDays > 0 {
			exp := time.Now().AddDate(0, 0, req.ExpiresInDays)
			expiresAt = &exp
		}

		apiToken := &model.APIToken{
			ID:               fmt.Sprintf("tok_%d", time.Now().UnixNano()),
			Name:             name,
			TokenHash:        tokenHash,
			TokenPrefix:      tokenPrefix,
			Permissions:      req.Permissions,
			SpaceQuotaBytes:  req.SpaceQuotaBytes,
			Description:      strings.TrimSpace(req.Description),
			Status:           "active",
			ExpiresAt:        expiresAt,
			CreatedAt:        time.Now(),
			CreatedBy:        currentUser.Username,
			UsedStorageBytes: 0,
		}

		if err := s.store.SaveAPIToken(apiToken); err != nil {
			http.Error(w, "保存 API Token 失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 同步到内存极速路由缓存
		s.apiTokens.Store(tokenHash, apiToken)

		// 确保存储目录就绪
		_ = s.store.EnsureUserDirectories(name)

		// 记录操作审计
		s.RecordAuditLog(r, currentUser, "Token管理", "创建Token", apiToken.ID,
			fmt.Sprintf("创建 API Token: %s", apiToken.Name),
			fmt.Sprintf("权限数: %d, 配额: %d 字节, 说明: %s", len(apiToken.Permissions), apiToken.SpaceQuotaBytes, apiToken.Description),
			"success", "", 0)

		// 仅在创建成功时携带一次明文 Token 返回给调用方展示
		apiToken.Token = plainToken

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(apiToken)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAPITokenItem 处理单个 Token 的查看、状态变更与删除
func (s *Server) handleAPITokenItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录会话已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅超级管理员有权管理 API Token 凭证", http.StatusForbidden)
		return
	}

	subPath := strings.TrimPrefix(r.URL.Path, "/api/tokens/")
	parts := strings.Split(strings.Trim(subPath, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "未指定 Token ID", http.StatusBadRequest)
		return
	}
	id := parts[0]

	tok, err := s.store.GetAPITokenByID(id)
	if err != nil || tok == nil {
		http.Error(w, "未找到指定的 API Token", http.StatusNotFound)
		return
	}

	// 支持子动作: /api/tokens/{id}/revoke 与 /api/tokens/{id}/enable
	if len(parts) > 1 {
		action := parts[1]
		switch action {
		case "revoke":
			if r.Method != http.MethodPost {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			tok.Status = "revoked"
			if err := s.store.SaveAPIToken(tok); err != nil {
				http.Error(w, "更新 Token 状态失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			s.apiTokens.Delete(tok.TokenHash)

			s.RecordAuditLog(r, currentUser, "Token管理", "吊销Token", tok.ID,
				fmt.Sprintf("吊销 API Token: %s", tok.Name), "", "success", "", 0)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"success": true,
				"message": "Token 已成功吊销",
				"status":  tok.Status,
			})
			return

		case "enable":
			if r.Method != http.MethodPost {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			tok.Status = "active"
			if err := s.store.SaveAPIToken(tok); err != nil {
				http.Error(w, "更新 Token 状态失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			s.apiTokens.Store(tok.TokenHash, tok)

			s.RecordAuditLog(r, currentUser, "Token管理", "启用Token", tok.ID,
				fmt.Sprintf("重新启用 API Token: %s", tok.Name), "", "success", "", 0)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"success": true,
				"message": "Token 已重新启用",
				"status":  tok.Status,
			})
			return

		default:
			http.Error(w, "不支持的操作", http.StatusBadRequest)
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tok)

	case http.MethodDelete:
		if err := s.store.DeleteAPIToken(id); err != nil {
			http.Error(w, "删除 API Token 失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.apiTokens.Delete(tok.TokenHash)

		s.RecordAuditLog(r, currentUser, "Token管理", "删除Token", tok.ID,
			fmt.Sprintf("删除 API Token: %s", tok.Name), "", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"success": true,
			"message": "Token 已成功删除",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}
