package manager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"

	"golang.org/x/crypto/bcrypt"
)

func (s *Server) startSessionCleanup(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			s.sessions.Range(func(key, val interface{}) bool {
				if info, ok := val.(SessionInfo); ok {
					if now.After(info.ExpiresAt) {
						s.sessions.Delete(key)
					}
				}
				return true
			})
		}
	}
}

// authenticateAPIToken 校验独立 API Token 凭证有效性
func (s *Server) authenticateAPIToken(tokenStr string) (*model.User, error) {
	if tokenStr == "" {
		return nil, errors.New("token is empty")
	}
	// 计算 SHA-256 哈希
	h := sha256.Sum256([]byte(tokenStr))
	hashStr := hex.EncodeToString(h[:])

	var tok *model.APIToken
	if v, ok := s.apiTokens.Load(hashStr); ok {
		tok = v.(*model.APIToken)
	} else if s.store != nil {
		if t, err := s.store.GetAPITokenByHash(hashStr); err == nil && t != nil {
			tok = t
			if tok.Status == "active" {
				s.apiTokens.Store(hashStr, tok)
			}
		}
	}
	if tok == nil {
		if strings.HasPrefix(tokenStr, "dlat_") {
			return nil, fmt.Errorf("无效的 API Token 凭证")
		}
		return nil, errors.New("api token not found")
	}
	if tok.Status != "active" {
		return nil, fmt.Errorf("API Token 已被吊销或禁用")
	}
	if tok.ExpiresAt != nil && time.Now().After(*tok.ExpiresAt) {
		return nil, fmt.Errorf("API Token 已过期")
	}

	// 节流异步更新最后使用时间（每 token 至少间隔 30s 写一次 bbolt）
	if s.store != nil {
		now := time.Now()
		shouldWrite := true
		if prev, ok := s.apiTokenLastUsedAt.Load(tok.ID); ok {
			if last, ok := prev.(time.Time); ok && now.Sub(last) < 30*time.Second {
				shouldWrite = false
			}
		}
		if shouldWrite {
			s.apiTokenLastUsedAt.Store(tok.ID, now)
			go func(tokID string, ts time.Time) {
				_ = s.store.UpdateAPITokenLastUsed(tokID, ts)
			}(tok.ID, now)
		}
	}

	// 返回独立的身份主体（不与任何用户绑定，记录其自己的名字与 token 角色）
	return &model.User{
		ID:               tok.ID,
		Username:         tok.Name,
		Role:             model.RoleToken,
		DisplayName:      "API Token (" + tok.Name + ")",
		Status:           tok.Status,
		Permissions:      tok.Permissions,
		SpaceQuotaBytes:  tok.SpaceQuotaBytes,
		UsedStorageBytes: tok.UsedStorageBytes,
		IsAPIToken:       true,
		TokenID:          tok.ID,
		TokenName:        tok.Name,
		TokenPermissions: tok.Permissions,
	}, nil
}

const authCacheTTL = 2 * time.Second

type userAuthCacheEntry struct {
	user      model.User
	epoch     uint64
	expiresAt time.Time
}

func (s *Server) invalidateUserAuthCache(username string) {
	if username == "" {
		s.userAuthCache.Range(func(k, _ interface{}) bool {
			s.userAuthCache.Delete(k)
			return true
		})
		return
	}
	s.userAuthCache.Delete(username)
}

func (s *Server) lookupUserCached(username string) (*model.User, error) {
	now := time.Now()
	epoch := s.store.UserCacheEpoch()
	if v, ok := s.userAuthCache.Load(username); ok {
		if entry, ok := v.(userAuthCacheEntry); ok && entry.epoch == epoch && now.Before(entry.expiresAt) {
			cp := entry.user
			return &cp, nil
		}
	}
	user, err := s.store.GetUserByUsername(username)
	if err != nil {
		s.userAuthCache.Delete(username)
		return nil, err
	}
	if user != nil {
		s.userAuthCache.Store(username, userAuthCacheEntry{
			user:      *user,
			epoch:     epoch,
			expiresAt: now.Add(authCacheTTL),
		})
	}
	return user, nil
}

func (s *Server) authenticate(r *http.Request) (*model.User, error) {
	token := r.Header.Get("Authorization")
	token = strings.TrimPrefix(token, "Bearer ")
	if token == "" {
		token = r.Header.Get("X-API-Token")
	}
	if token == "" {
		if cookie, err := r.Cookie("session_token"); err == nil {
			token = cookie.Value
		}
	}
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		token = r.Header.Get("X-Share-Token")
	}
	if token == "" {
		token = r.URL.Query().Get("share")
	}
	if token == "" {
		return nil, fmt.Errorf("未登录或 Token 缺失")
	}

	// 1. 如果带有 API Token 前缀或通过 X-API-Token 传入，优先进行独立 API Token 鉴权
	if strings.HasPrefix(token, "dlat_") || r.Header.Get("X-API-Token") != "" {
		return s.authenticateAPIToken(token)
	}

	// 2. 检查普通会话
	val, ok := s.sessions.Load(token)
	if ok {
		var username string
		if info, isInfo := val.(SessionInfo); isInfo {
			if time.Now().After(info.ExpiresAt) {
				s.sessions.Delete(token)
				return nil, fmt.Errorf("登录会话已过期，请重新登录")
			}
			username = info.Username
		} else if u, isStr := val.(string); isStr {
			username = u
		}
		user, err := s.lookupUserCached(username)
		if err != nil {
			return nil, fmt.Errorf("用户不存在")
		}
		if user.Status != "" && user.Status != "active" {
			return nil, fmt.Errorf("该用户已被禁用")
		}
		return user, nil
	}

	// 3. 兜底检查是否是不带前缀命中的 API Token
	if tokUser, err := s.authenticateAPIToken(token); err == nil && tokUser != nil {
		return tokUser, nil
	}

	// 4. 检查是否是有效的分享凭证 (Share Token，用于免登录只读浏览与下载日志)
	if share, err := s.store.GetShareLink(token); err == nil && share != nil {
		return &model.User{
			ID:          "guest_" + share.ID,
			Username:    "guest",
			Role:        "guest",
			DisplayName: "访客 (分享链接)",
			Status:      "active",
		}, nil
	}

	// 5. 若浏览器携带了已过期的 session_token Cookie 或旧 Authorization 会话，但同时携带了有效的分享凭证，则降级为分享访客鉴权
	if r.Header.Get("X-API-Token") == "" && !strings.HasPrefix(token, "dlat_") {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken != "" {
			if share, err := s.store.GetShareLink(shareToken); err == nil && share != nil {
				return &model.User{
					ID:          "guest_" + share.ID,
					Username:    "guest",
					Role:        "guest",
					DisplayName: "访客 (分享链接)",
					Status:      "active",
				}, nil
			}
		}
	}

	return nil, fmt.Errorf("登录会话已过期，请重新登录")
}

// ================= 客户端元数据与审计助手 =================

func getClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 {
			ip := strings.TrimSpace(parts[0])
			if ip != "" {
				return ip
			}
		}
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func parseFlexTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	formats := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
		"2006/01/02 15:04:05",
		"2006/01/02",
	}
	for _, f := range formats {
		if t, err := time.ParseInLocation(f, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间: %s", s)
}

// RecordAuditLog 记录一条用户变更类操作审计日志
func (s *Server) RecordAuditLog(r *http.Request, user *model.User, module, action, targetID, targetDesc, detail, status, errorMsg string, durationMs int64) {
	username := "anonymous"
	userRole := "guest"
	if user != nil {
		username = user.Username
		userRole = user.Role
	}
	clientIP := "internal"
	userAgent := "mcp/chat-gateway"
	if r != nil {
		clientIP = getClientIP(r)
		userAgent = r.UserAgent()
	}

	logItem := &model.AuditLog{
		ID:         fmt.Sprintf("audit_%d_%d", time.Now().UnixNano(), time.Now().Nanosecond()%10000),
		Timestamp:  time.Now(),
		Username:   username,
		UserRole:   userRole,
		ClientIP:   clientIP,
		UserAgent:  userAgent,
		Module:     module,
		Action:     action,
		TargetID:   targetID,
		TargetDesc: targetDesc,
		Detail:     detail,
		Status:     status,
		ErrorMsg:   errorMsg,
		DurationMs: durationMs,
	}

	if err := s.store.SaveAuditLog(logItem); err != nil {
		log.Printf("⚠️ 记录审计日志失败: %v", err)
	}
}

// ================= 认证接口与防爆破限流 =================

var (
	loginFailuresMu sync.Mutex
	loginFailures   = make(map[string][]time.Time)
)

func isLoginLocked(key string) bool {
	loginFailuresMu.Lock()
	defer loginFailuresMu.Unlock()

	now := time.Now()
	cutoff := now.Add(-5 * time.Minute)
	attempts := loginFailures[key]
	var recent []time.Time
	for _, t := range attempts {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	loginFailures[key] = recent
	return len(recent) >= 5
}

func recordLoginFailure(key string) {
	loginFailuresMu.Lock()
	defer loginFailuresMu.Unlock()
	loginFailures[key] = append(loginFailures[key], time.Now())
}

func recordLoginSuccess(key string) {
	loginFailuresMu.Lock()
	defer loginFailuresMu.Unlock()
	delete(loginFailures, key)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	lockKey := getClientIP(r) + ":" + req.Username
	if isLoginLocked(lockKey) {
		s.recordSystemLog("WARN", "auth", "manager", fmt.Sprintf("登录触发频控锁定: user=%s ip=%s", req.Username, getClientIP(r)), "")
		http.Error(w, "登录失败次数过多，该 IP/账号已临时锁定，请 5 分钟后再试", http.StatusTooManyRequests)
		return
	}

	user, err := s.store.GetUserByUsername(req.Username)
	if err != nil || user == nil {
		recordLoginFailure(lockKey)
		s.recordSystemLog("WARN", "auth", "manager", fmt.Sprintf("登录失败（用户不存在）: user=%s ip=%s", req.Username, getClientIP(r)), "")
		s.RecordAuditLog(r, nil, "认证授权", "用户登录", req.Username, fmt.Sprintf("用户 %s 登录失败", req.Username), "用户名不存在", "failed", "用户名或密码错误", time.Since(startTime).Milliseconds())
		http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		recordLoginFailure(lockKey)
		s.recordSystemLog("WARN", "auth", "manager", fmt.Sprintf("登录失败（密码错误）: user=%s ip=%s", req.Username, getClientIP(r)), "")
		s.RecordAuditLog(r, user, "认证授权", "用户登录", req.Username, fmt.Sprintf("用户 %s 登录密码错误", req.Username), "密码校验失败", "failed", "用户名或密码错误", time.Since(startTime).Milliseconds())
		http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
		return
	}

	if user.Status != "active" {
		s.recordSystemLog("WARN", "auth", "manager", fmt.Sprintf("登录被拒绝（账号已禁用）: user=%s ip=%s", req.Username, getClientIP(r)), "")
		s.RecordAuditLog(r, user, "认证授权", "用户登录", req.Username, fmt.Sprintf("被禁用用户 %s 尝试登录", req.Username), "账号已被禁用", "failed", "该用户已被禁用", time.Since(startTime).Milliseconds())
		http.Error(w, "该用户已被禁用", http.StatusForbidden)
		return
	}

	recordLoginSuccess(lockKey)

	// 生成 Session Token (默认 24 小时过期)
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	now := time.Now()
	s.sessions.Store(token, SessionInfo{
		Username:  user.Username,
		Role:      user.Role,
		CreatedAt: now,
		ExpiresAt: now.Add(24 * time.Hour),
	})

	// 设置 session_token Cookie，有效期 24 小时
	isSecure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    token,
		Path:     "/",
		MaxAge:   86400,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecure,
	})

	// 更新使用量
	if usage, err := s.store.CalculateUserStorageUsage(user.Username); err == nil {
		user.UsedStorageBytes = usage
	}

	sanitized := *user
	sanitized.PasswordHash = ""
	sanitized.SystemVersion = config.DisplayVersion()

	s.RecordAuditLog(r, user, "认证授权", "用户登录", user.Username, fmt.Sprintf("用户 %s 成功登录系统", user.Username), fmt.Sprintf("角色: %s", user.Role), "success", "", time.Since(startTime).Milliseconds())

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"token": token,
		"user":  sanitized,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	currentUser, _ := s.authenticate(r)
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		if cookie, err := r.Cookie("session_token"); err == nil {
			token = cookie.Value
		}
	}
	if token != "" {
		s.sessions.Delete(token)
	}
	// 清理客户端 Cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})

	if currentUser != nil {
		s.RecordAuditLog(r, currentUser, "认证授权", "退出登录", currentUser.Username, fmt.Sprintf("用户 %s 退出系统登录", currentUser.Username), "", "success", "", 0)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": "已成功登出",
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if usage, err := s.store.CalculateUserStorageUsage(user.Username); err == nil {
		user.UsedStorageBytes = usage
	}
	sanitized := *user
	sanitized.PasswordHash = ""
	sanitized.SystemVersion = config.DisplayVersion()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sanitized)
}

// ================= 用户管理接口 =================
