package manager

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/encoding/simplifiedchinese"
)

type SessionInfo struct {
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Server struct {
	cfg                  *config.Config
	store                *store.Store
	scheduler            *Scheduler
	ha                   *HAManager
	aiSvc                *ai.Service
	sessions             sync.Map // token -> SessionInfo (兼容量化兼容 string)
	server               *http.Server
	staticFS             http.FileSystem
	httpClient           *http.Client
	searchRequestsTotal  uint64
	searchLatencySumMs   uint64
}

func NewServer(cfg *config.Config, s *store.Store, staticFS http.FileSystem) *Server {
	transport := &http.Transport{
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 50,
		IdleConnTimeout:     90 * time.Second,
	}

	aiService, err := ai.NewService(s, cfg.AI)
	if err != nil {
		log.Printf("⚠️ 初始化 AI 智能服务失败: %v", err)
	}

	srv := &Server{
		cfg:       cfg,
		store:     s,
		scheduler: NewScheduler(s, cfg.ClusterToken),
		ha:        NewHAManager(cfg, s),
		aiSvc:     aiService,
		staticFS:  staticFS,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Minute,
		},
	}
	// 清理已废弃的旧预置规则 (Ceph, HDFS, MinIO 以及原 DistributedSystem 专用规则，仅保留 Generic 通用规则)
	if existingRules, err := s.ListRules(); err == nil {
		for _, er := range existingRules {
			if strings.EqualFold(er.StorageType, "DistributedSystem") ||
				strings.EqualFold(er.StorageType, "Ceph") ||
				strings.EqualFold(er.StorageType, "HDFS") ||
				strings.EqualFold(er.StorageType, "MinIO") ||
				strings.EqualFold(er.StorageType, "GlusterFS") ||
				strings.HasPrefix(er.ID, "rule_dist_") ||
				strings.HasPrefix(er.ID, "rule_ceph_") ||
				strings.HasPrefix(er.ID, "rule_hdfs_") ||
				strings.HasPrefix(er.ID, "rule_minio_") {
				_ = s.DeleteRule(er.ID)
			}
		}
	}

	// 初始化或增量补充内置通用分布式系统预设规则 (自动平滑迁移已有规则的限定范围、5层架构分层与因果角色)
	for _, r := range rules.DefaultPresets() {
		existing, _ := s.GetRule(r.ID)
		if existing == nil {
			_ = s.SaveRule(r)
		} else {
			updated := false
			if existing.FilePathPattern == "" && r.FilePathPattern != "" {
				existing.FilePathPattern = r.FilePathPattern
				updated = true
			}
			if existing.Layer <= 0 && r.Layer > 0 {
				existing.Layer = r.Layer
				updated = true
			}
			if existing.Role == "" && r.Role != "" {
				existing.Role = r.Role
				updated = true
			}
			if updated {
				_ = s.SaveRule(existing)
			}
		}
	}
	return srv
}

func (s *Server) Start(ctx context.Context) error {
	// 启动 HA 状态机与数据同步
	s.ha.Start(ctx)

	// 启动业务计算节点心跳存活与自动故障告警监控协程
	go s.startNodeHealthAndAlarmMonitor(ctx)

	// 启动登录会话后台过期清理协程 (24h 过期)
	go s.startSessionCleanup(ctx)

	mux := http.NewServeMux()

	// 静态前端文件托管
	if s.staticFS != nil {
		fileServer := http.FileServer(s.staticFS)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			if strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".html") || p == "/" {
				w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			} else if strings.HasSuffix(p, ".svg") || strings.HasSuffix(p, ".png") || strings.HasSuffix(p, ".woff2") {
				w.Header().Set("Cache-Control", "public, max-age=86400")
			}
			fileServer.ServeHTTP(w, r)
		})
	}

	// 高可用 HA 路由
	mux.HandleFunc("/api/ha/status", s.handleHAStatus)
	mux.HandleFunc("/api/ha/config", s.handleHAConfig)
	mux.HandleFunc("/api/ha/heartbeat", s.handleHAHeartbeat)
	mux.HandleFunc("/api/ha/snapshot", s.handleHASnapshot)
	mux.HandleFunc("/api/ha/switchover", s.handleHASwitchover)
	mux.HandleFunc("/api/ha/promote", s.handleHAPromote)
	mux.HandleFunc("/api/ha/demote", s.handleHADemote)

	// 告警管理路由
	mux.HandleFunc("/api/alarms", s.handleAlarms)
	mux.HandleFunc("/api/alarms/report", s.handleAlarmReport)
	mux.HandleFunc("/api/alarms/summary", s.handleAlarmSummary)
	mux.HandleFunc("/api/alarms/clear-resolved", s.handleClearResolvedAlarms)
	mux.HandleFunc("/api/alarms/", s.handleAlarmItem)

	// 认证与用户管理
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/me", s.handleAuthMe)
	mux.HandleFunc("/api/users", s.handleUsers)
	mux.HandleFunc("/api/users/change-password", s.handleUserChangePassword)
	mux.HandleFunc("/api/users/", s.handleUserItem)
	mux.HandleFunc("/api/permissions", s.handlePermissions)

	// 集群与节点管理
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/nodes/maintenance", s.handleNodeMaintenance)
	mux.HandleFunc("/api/nodes/", s.handleNodeItem)
	mux.HandleFunc("/api/nodes/deploy", s.handleDeployWorker)
	mux.HandleFunc("/api/nodes/detect-disks", s.handleDetectDisks)
	mux.HandleFunc("/api/cluster/heartbeat", s.handleClusterHeartbeat)
	mux.HandleFunc("/api/cluster/archive-callback", s.handleClusterArchiveCallback)
	mux.HandleFunc("/api/cluster/binary", s.handleDownloadBinary)
	mux.HandleFunc("/api/agent/install.sh", s.handleAgentInstallScript)
	mux.HandleFunc("/api/system/backup", s.handleSystemBackup)
	mux.HandleFunc("/api/system/upgrade", s.handleSystemUpgrade)
	mux.HandleFunc("/api/system/upgrade/logs", s.handleSystemUpgradeLogs)
	mux.HandleFunc("/api/system/upgrade/logs/detail", s.handleSystemUpgradeLogDetail)

	// 操作审计日志
	mux.HandleFunc("/api/audit/logs", s.handleAuditLogs)
	mux.HandleFunc("/api/audit/modules", s.handleAuditModules)
	mux.HandleFunc("/api/audit/export", s.handleAuditExport)
	mux.HandleFunc("/api/audit/clear", s.handleAuditClear)

	// 日志归档管理
	mux.HandleFunc("/api/archives", s.handleArchives)
	mux.HandleFunc("/api/archives/check-tag", s.handleCheckArchiveTag)
	mux.HandleFunc("/api/archives/upload", s.handleUploadArchive)
	mux.HandleFunc("/api/archives/pin", s.handleArchivePin)
	mux.HandleFunc("/api/archives/redetect-categories", s.handleRedetectArchiveCategories)
	mux.HandleFunc("/api/archives/", s.handleArchiveItem)
	mux.HandleFunc("/api/settings/retention", s.handleRetentionSettings)

	// 日志快速分享
	mux.HandleFunc("/api/shares", s.handleShares)
	mux.HandleFunc("/api/shares/", s.handleShareItem)

	// 检索
	mux.HandleFunc("/api/search", s.handleSearch)

	// 规则与诊断报告
	mux.HandleFunc("/api/rules", s.handleRules)
	mux.HandleFunc("/api/rules/export", s.handleExportRules)
	mux.HandleFunc("/api/rules/import", s.handleImportRules)
	mux.HandleFunc("/api/rules/reset", s.handleResetDefaultRules)
	mux.HandleFunc("/api/rules/reset-defaults", s.handleResetDefaultRules)
	mux.HandleFunc("/api/rules/", s.handleRuleItem)
	mux.HandleFunc("/api/reports/", s.handleReports)

	// 服务分类管理 (Generic 与自定义类型)
	mux.HandleFunc("/api/categories", s.handleCategories)
	mux.HandleFunc("/api/categories/", s.handleCategoryItem)

	// AI 大模型智能根因诊断与专有知识库
	mux.HandleFunc("/api/reports/ai-stream/", s.handleAIDiagnosisStream)
	mux.HandleFunc("/api/reports/ai-stream-file", s.handleAISingleFileStream)
	mux.HandleFunc("/api/reports/ai-stream-file/chat", s.handleAISingleFileChat)
	mux.HandleFunc("/api/reports/ai-stream-workflow", s.handleAIWorkflowStream)
	mux.HandleFunc("/api/reports/ai-copilot/stream", s.handleAICopilotStream)
	mux.HandleFunc("/api/reports/ai-copilot/history", s.handleAICopilotHistory)
	mux.HandleFunc("/api/ai/config", s.handleAIConfig)
	mux.HandleFunc("/api/ai/config/test", s.handleAIConfigTest)
	mux.HandleFunc("/api/ai/knowledge", s.handleAIKnowledge)
	mux.HandleFunc("/api/ai/glossary/export", s.handleAIGlossaryExport)
	mux.HandleFunc("/api/ai/glossary/template", s.handleAIGlossaryExport)
	mux.HandleFunc("/api/ai/glossary/import", s.handleAIGlossaryImport)
	mux.HandleFunc("/api/ai/workflows", s.handleAIWorkflows)
	mux.HandleFunc("/api/ai/workflows/examples", s.handleAIWorkflowExamples)
	mux.HandleFunc("/api/ai/noise", s.handleAINoise)
	mux.HandleFunc("/api/ai/noise/proposals", s.handleAINoiseProposals)
	mux.HandleFunc("/api/ai/noise/proposals/review", s.handleAINoiseProposalReview)
	mux.HandleFunc("/api/ai/noise/template", s.handleAINoiseTemplate)
	mux.HandleFunc("/api/ai/noise/export", s.handleAINoiseTemplate)
	mux.HandleFunc("/api/ai/noise/import", s.handleAINoiseImport)

	// 通用分布式日志分析增强：基准差分对比与模板聚类
	mux.HandleFunc("/api/analysis/diff", s.handleAnalysisDiff)
	mux.HandleFunc("/api/analysis/templates", s.handleAnalysisTemplates)
	mux.HandleFunc("/api/diff/config-profiles", s.handleConfigDiffProfiles)
	mux.HandleFunc("/api/diff/config-profiles/", s.handleConfigDiffProfileItem)
	mux.HandleFunc("/api/diff/config-profiles/test", s.handleConfigDiffProfileTest)

	// 管理员文本预处理与变量掩码定制扩展
	mux.HandleFunc("/api/preprocess/rules", s.handlePreprocessRules)
	mux.HandleFunc("/api/preprocess/rules/", s.handlePreprocessRuleItem)
	mux.HandleFunc("/api/preprocess/test", s.handlePreprocessTest)

	// 自定义时序图表解析脚本管理与执行
	mux.HandleFunc("/api/chart-scripts", s.handleChartScripts)
	mux.HandleFunc("/api/chart-scripts/", s.handleChartScriptItem)

	// 运维监控度量与微服务标准探针
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/metrics", s.handleMetrics)

	addr := fmt.Sprintf("%s:%d", s.cfg.ListenHost, s.cfg.Port)
	s.server = &http.Server{
		Addr:    addr,
		Handler: s.corsMiddleware(s.haStateGuardMiddleware(mux)),
	}

	log.Printf("[Manager] 管理组件控制台已启动: http://%s (广播地址: %s)", addr, s.cfg.AdvertiseIP)

	// 启动后台日志生命周期与磁盘容量自愈巡检协程
	go s.StartRetentionLoop(ctx)

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.server.Shutdown(shutdownCtx)
	}()

	if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// ================= 中间件与认证辅助 =================

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Cluster-Token")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// haStateGuardMiddleware 高可用状态守卫中间件：当本节点为 Standby 备机时，严禁就地写入任何业务数据，防止下次同步被主节点快照冲刷覆盖
func (s *Server) haStateGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 放行只读方法 (GET, HEAD, OPTIONS)
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}

		// 放行内部集群通信、探针与 HA 同步控制接口
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/ha/") ||
			strings.HasPrefix(path, "/api/cluster/") ||
			strings.HasPrefix(path, "/api/alarms/report") ||
			path == "/healthz" || path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		// 检查当前节点是否为 Active 活跃主节点
		if s.ha != nil && !s.ha.IsActive() {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-HA-Role", "standby")
			w.WriteHeader(http.StatusMisdirectedRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":   "当前节点为高可用备用节点 (Standby)，处于只读锁定保护状态，严禁写入数据。请连接活跃管理节点执行操作。",
				"ha_role": "standby",
			})
			return
		}

		next.ServeHTTP(w, r)
	})
}

// startSessionCleanup 定时清理过期的登录 Session Token (默认 24h 有效期)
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

func (s *Server) authenticate(r *http.Request) (*model.User, error) {
	token := r.Header.Get("Authorization")
	token = strings.TrimPrefix(token, "Bearer ")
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
		user, err := s.store.GetUserByUsername(username)
		if err != nil {
			return nil, fmt.Errorf("用户不存在")
		}
		if user.Status != "" && user.Status != "active" {
			return nil, fmt.Errorf("该用户已被禁用")
		}
		return user, nil
	}

	// 检查是否是有效的分享凭证 (Share Token，用于免登录只读浏览日志)
	if share, err := s.store.GetShareLink(token); err == nil && share != nil {
		return &model.User{
			ID:          "guest_" + share.ID,
			Username:    "guest",
			Role:        "guest",
			DisplayName: "访客 (分享链接)",
			Status:      "active",
		}, nil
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
	clientIP := getClientIP(r)
	userAgent := r.UserAgent()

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

// ================= 认证接口 =================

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

	user, err := s.store.GetUserByUsername(req.Username)
	if err != nil || user == nil {
		s.RecordAuditLog(r, nil, "认证授权", "用户登录", req.Username, fmt.Sprintf("用户 %s 登录失败", req.Username), "用户名不存在", "failed", "用户名或密码错误", time.Since(startTime).Milliseconds())
		http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		s.RecordAuditLog(r, user, "认证授权", "用户登录", req.Username, fmt.Sprintf("用户 %s 登录密码错误", req.Username), "密码校验失败", "failed", "用户名或密码错误", time.Since(startTime).Milliseconds())
		http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
		return
	}

	if user.Status != "active" {
		s.RecordAuditLog(r, user, "认证授权", "用户登录", req.Username, fmt.Sprintf("被禁用用户 %s 尝试登录", req.Username), "账号已被禁用", "failed", "该用户已被禁用", time.Since(startTime).Milliseconds())
		http.Error(w, "该用户已被禁用", http.StatusForbidden)
		return
	}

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
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    token,
		Path:     "/",
		MaxAge:   86400,
		HttpOnly: true,
	})

	// 更新使用量
	if usage, err := s.store.CalculateUserStorageUsage(user.Username); err == nil {
		user.UsedStorageBytes = usage
	}

	sanitized := *user
	sanitized.PasswordHash = ""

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
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sanitized)
}

// ================= 用户管理接口 =================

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

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		nodes, err := s.store.ListNodes()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// 检查心跳超时（15秒）
		now := time.Now()
		for _, n := range nodes {
			if n.Role == "worker" && n.Status == "online" && now.Sub(n.LastHeartbeat) > 15*time.Second {
				n.Status = "offline"
				_ = s.store.SaveNode(n)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nodes)

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "只有管理员可添加业务组件节点", http.StatusForbidden)
			return
		}

		var req struct {
			Name       string `json:"name"`
			IP         string `json:"ip"`
			Port       int    `json:"port"`
			MountPoint string `json:"mount_point"`
			DiskDevice string `json:"disk_device"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		req.IP = strings.TrimSpace(req.IP)
		if req.IP == "" || req.Port <= 0 {
			http.Error(w, "业务组件节点 IP 地址与端口不能为空且端口必须大于0", http.StatusBadRequest)
			return
		}

		// 核心唯一性防呆校验：以 IP 和端口作为唯一标识，禁止重复添加！
		if existing, err := s.store.GetNodeByAddr(req.IP, req.Port); err == nil && existing != nil {
			if existing.Status != "failed" {
				http.Error(w, fmt.Sprintf("分布式业务组件节点添加失败：节点 [%s:%d] 已存在于集群中 (名称: %s, 状态: %s)，禁止重复添加！", req.IP, req.Port, existing.Name, existing.Status), http.StatusBadRequest)
				return
			}
		}

		if req.Name == "" {
			req.Name = fmt.Sprintf("worker-%s-%d", strings.ReplaceAll(req.IP, ".", "-"), req.Port)
		}
		nodeID := fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(req.IP, ".", "_"), req.Port)
		_ = s.store.ClearDecommissionedByAddr(req.IP, req.Port)
		_ = s.store.ClearDecommissionedNode(nodeID)
		_ = s.store.DeleteNodeByAddr(req.IP, req.Port)

		newNode := &model.Node{
			ID:            nodeID,
			Name:          req.Name,
			IP:            req.IP,
			Port:          req.Port,
			Role:          "worker",
			Status:        "online",
			MountPoint:    req.MountPoint,
			DiskDevice:    req.DiskDevice,
			JoinedAt:      time.Now(),
			LastHeartbeat: time.Now(),
		}
		if err := s.store.SaveNode(newNode); err != nil {
			http.Error(w, fmt.Sprintf("保存业务组件节点失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "node", "add", newNode.ID, newNode.Name,
			fmt.Sprintf("地址: %s:%d, 挂载点: %s, 磁盘: %s", newNode.IP, newNode.Port, newNode.MountPoint, newNode.DiskDevice),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(newNode)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

type RemoveNodeRequest struct {
	Action       string `json:"action"`         // "migrate" | "retain" | "delete"
	TargetNodeID string `json:"target_node_id"` // 当 action == "migrate" 时的目标节点 ID
}

func (s *Server) handleNodeItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	parts := strings.Split(path, "/")
	id := parts[0]

	// 支持 POST /api/nodes/{id}/remove
	if len(parts) >= 2 && parts[1] == "remove" && r.Method == http.MethodPost {
		var req RemoveNodeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.handleRemoveNode(w, r, id, req)
		return
	}

	if r.Method == http.MethodDelete {
		originNode, _ := s.store.GetNode(id)
		nodeName := id
		if originNode != nil && originNode.Name != "" {
			nodeName = originNode.Name
		}
		_ = s.store.DecommissionNode(id)
		_, _ = s.store.ResolveAlarm(id, model.AlarmTypeNodeOffline)
		s.RecordAuditLog(r, currentUser, "node", "delete", id, nodeName, "下线并注销节点", "success", "", 0)
		if originNode != nil && originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handleRemoveNode(w http.ResponseWriter, r *http.Request, nodeID string, req RemoveNodeRequest) {
	originNode, err := s.store.GetNode(nodeID)
	if err != nil {
		http.Error(w, "目标节点不存在", http.StatusNotFound)
		return
	}

	archives, _ := s.store.ListArchivesByNode(nodeID)
	action := req.Action
	if action == "" {
		action = "retain" // 默认保留数据
	}

	migratedCount := 0

	switch action {
	case "migrate":
		targetNodeID := req.TargetNodeID
		if targetNodeID == "" || targetNodeID == nodeID {
			http.Error(w, "迁移数据必须指定有效的接收目标节点", http.StatusBadRequest)
			return
		}

		if targetNodeID == "manager_primary" || targetNodeID == "local" {
			http.Error(w, "禁止将数据迁移至管理节点系统盘，日志只能保存在业务存储节点上以避免系统盘被占满", http.StatusBadRequest)
			return
		}

		targetWorker, err := s.store.GetNode(targetNodeID)
		if err != nil || targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
			http.Error(w, "指定的目标接收业务节点不存在或已下线", http.StatusBadRequest)
			return
		}

		rulesList, _ := s.store.ListRules()

		for _, arc := range archives {
			// 1. 获取原节点上的压缩包文件流
			var reader io.ReadCloser
			if originNode.Role == "manager" || originNode.IP == "" {
				localPath := filepath.Join(s.store.GetUserArchiveDir(arc.Username), arc.Filename)
				f, err := os.Open(localPath)
				if err != nil {
					continue
				}
				reader = f
			} else {
				dlURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-archive?username=%s&filename=%s",
					originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.Filename))
				req, err := http.NewRequest(http.MethodGet, dlURL, nil)
				if err != nil {
					continue
				}
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err != nil || resp.StatusCode != http.StatusOK {
					if resp != nil {
						resp.Body.Close()
					}
					continue
				}
				reader = resp.Body
			}

			noiseRules, _ := s.store.GetAINoiseRules()
			upRes, err := s.forwardUploadToWorker(targetWorker, reader, arc.Filename, arc.ID, arc.Username, arc.UserID, rulesList, noiseRules, arc.CustomMergePrefixes)
			reader.Close()
			if err == nil && upRes != nil {
				arc.StorageNodeID = targetWorker.ID
				arc.StorageNodeName = targetWorker.Name
				arc.StorageNodeIP = targetWorker.IP
				arc.StorageNodePort = targetWorker.Port
				arc.ExtractPath = upRes.ExtractPath
				if len(upRes.Files) > 0 {
					arc.FileCount = len(upRes.Files)
				}
				if upRes.TotalLines > 0 {
					arc.TotalLines = upRes.TotalLines
				}
				_ = s.store.SaveArchive(arc)
				migratedCount++

				// 通知原 Worker 释放该日志包磁盘空间
				if originNode.IP != "" && originNode.Port > 0 {
					cleanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/clean-archive?username=%s&archive_id=%s&filename=%s",
						originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.ID), url.QueryEscape(arc.Filename))
					cleanReq, err := http.NewRequest(http.MethodPost, cleanURL, nil)
					if err == nil {
						cleanReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
						client := &http.Client{Timeout: 5 * time.Second}
						_, _ = client.Do(cleanReq)
					}
				}
			}
		}

		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_migrate", nodeID, originNode.Name,
			fmt.Sprintf("迁移 %d 个日志包至节点 %s", migratedCount, req.TargetNodeID), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":         "ok",
			"message":        fmt.Sprintf("业务节点已成功移除，已将 %d 个日志归档包迁移至目标节点", migratedCount),
			"migrated_count": migratedCount,
		})
		return

	case "delete":
		for _, arc := range archives {
			if originNode.IP != "" && originNode.Port > 0 {
				cleanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/clean-archive?username=%s&archive_id=%s&filename=%s",
					originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.ID), url.QueryEscape(arc.Filename))
				cleanReq, err := http.NewRequest(http.MethodPost, cleanURL, nil)
				if err == nil {
					cleanReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
					client := &http.Client{Timeout: 5 * time.Second}
					_, _ = client.Do(cleanReq)
				}
			}
			_ = s.store.DeleteArchive(arc.ID, arc.Username, true)
		}
		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_delete", nodeID, originNode.Name,
			fmt.Sprintf("彻底注销节点并删除关联 %d 个日志包", len(archives)), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": fmt.Sprintf("业务节点已成功移除，其关联的 %d 个日志归档包数据已彻底清理", len(archives)),
		})
		return

	case "retain":
		fallthrough
	default:
		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_retain", nodeID, originNode.Name,
			fmt.Sprintf("从集群注销节点并保留物理存储 %d 个日志包", len(archives)), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": fmt.Sprintf("业务节点已成功从集群注销，其物理存储的 %d 个日志归档包数据已完整保留", len(archives)),
		})
		return
	}
}

// handleDetectDisks 远程探测目标主机的物理磁盘
func (s *Server) handleDetectDisks(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "只有管理员可探测远程磁盘", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var opts SSHDeployOptions
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if opts.Host == "" || opts.Username == "" {
		http.Error(w, "目标主机 IP 与 SSH 用户名不能为空", http.StatusBadRequest)
		return
	}

	disks, err := DetectRemoteDisks(opts)
	if err != nil {
		http.Error(w, fmt.Sprintf("探测远程磁盘失败: %v", err), http.StatusBadRequest)
		return
	}
	if disks == nil {
		disks = []model.DiskInfo{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(disks)
}

// handleDeployWorker Web 界面上一键 SSH 远程部署安装业务组件
func (s *Server) handleDeployWorker(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "只有管理员可执行远程部署", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var opts SSHDeployOptions
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if opts.Host == "" || opts.Username == "" {
		http.Error(w, "目标主机 IP 与 SSH 用户名不能为空", http.StatusBadRequest)
		return
	}

	opts.Host = strings.TrimSpace(opts.Host)
	if opts.WorkerPort <= 0 {
		opts.WorkerPort = 8081
	}

	disks := opts.GetDiskList()
	if len(disks) == 0 {
		http.Error(w, "安全策略限制：严禁使用系统盘存放日志！请至少选择一块独立的物理存储盘", http.StatusBadRequest)
		return
	}

	// 核心唯一性防呆校验：以 IP 和端口作为唯一标识，检查所有待部署实例的端口是否重复，禁止重复添加！
	for idx := range disks {
		targetPort := opts.WorkerPort + idx
		if existing, err := s.store.GetNodeByAddr(opts.Host, targetPort); err == nil && existing != nil {
			if existing.Status != "failed" {
				http.Error(w, fmt.Sprintf("分布式业务组件节点添加失败：节点 [%s:%d] 已存在于集群中 (名称: %s, 状态: %s)，禁止重复添加！", opts.Host, targetPort, existing.Name, existing.Status), http.StatusBadRequest)
				return
			}
		}
	}

	// 自动补充 Manager 接入地址与集群凭据
	if opts.ManagerURL == "" {
		opts.ManagerURL = fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port)
	}
	opts.ClusterToken = s.cfg.ClusterToken

	if opts.NodeName == "" {
		opts.NodeName = fmt.Sprintf("worker-%s", strings.ReplaceAll(opts.Host, ".", "-"))
	}

	var targetPorts []int
	for idx := range disks {
		targetPorts = append(targetPorts, opts.WorkerPort+idx)
	}

	// 创建临时节点记录
	nodeID := fmt.Sprintf("node_%s", strings.ReplaceAll(opts.Host, ".", "_"))

	// 部署前彻底清理该主机及各盘对应端口的历史注销/下线黑名单，允许节点重新加入集群
	_ = s.store.ClearDecommissionedByAddr(opts.Host, targetPorts...)
	_ = s.store.ClearDecommissionedNode(nodeID)
	for idx, d := range disks {
		diskName := filepath.Base(d)
		subNodeID := fmt.Sprintf("worker_%s-%s_%d", opts.NodeName, diskName, opts.WorkerPort+idx)
		_ = s.store.ClearDecommissionedNode(subNodeID)
	}

	// 清理该地址可能残留的历史失败记录，避免冲突
	for _, p := range targetPorts {
		_ = s.store.DeleteNodeByAddr(opts.Host, p)
	}

	node := &model.Node{
		ID:            nodeID,
		Name:          opts.NodeName,
		IP:            opts.Host,
		Port:          opts.WorkerPort,
		Role:          "worker",
		Status:        "installing",
		DiskDevice:    strings.Join(disks, ", "),
		MountPoint:    opts.MountPoint,
		FSType:        opts.FSType,
		JoinedAt:      time.Now(),
		LastHeartbeat: time.Now(),
	}
	_ = s.store.SaveNode(node)

	// 异步执行远程 SSH 部署
	go func() {
		var logBuf bytes.Buffer
		mw := io.MultiWriter(os.Stdout, &logBuf)
		deployErr := DeployWorkerViaSSH(opts, mw)

		node.InstallLog = logBuf.String()
		if deployErr != nil {
			node.Status = "failed"
			log.Printf("[Manager] 节点 %s 远程一键部署失败: %v", opts.Host, deployErr)
			_ = s.store.SaveNode(node)
		} else {
			// 如果部署成功且创建了具体的磁盘子 Worker，清理临时的部署占位节点记录
			_ = s.store.DeleteNode(nodeID)
			log.Printf("[Manager] 节点 %s 远程一键部署成功，各磁盘独立 Worker 实例已接管服务", opts.Host)
		}
	}()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "远程安装任务已下发，正在进行 SSH 自动化推包与部署",
		"node_id": nodeID,
	})
}

// handleClusterHeartbeat Worker 心跳接收
func (s *Server) handleClusterHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "集群通信 Token 验证失败", http.StatusUnauthorized)
		return
	}

	var node model.Node
	if err := json.NewDecoder(r.Body).Decode(&node); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node.IP = strings.TrimSpace(node.IP)

	// 核心唯一性保障：以 IP 和端口作为唯一标识，统一管理节点记录
	existing, err := s.store.GetNodeByAddr(node.IP, node.Port)
	if err == nil && existing != nil {
		if existing.Status == "installing" {
			// 该节点处于一键部署/安装阶段，Worker 进程已成功拉起并主动发送首跳心跳
			// 彻底放行该节点，清除所有历史注销黑名单
			_ = s.store.ClearDecommissionedNode(existing.ID)
			_ = s.store.ClearDecommissionedNode(node.ID)
			_ = s.store.ClearDecommissionedByAddr(node.IP, node.Port)

			// 若部署占位节点 ID 与 Worker 实际上报 ID 不一致，清理临时的占位节点
			if existing.ID != node.ID {
				_ = s.store.DeleteNode(existing.ID)
			}
			if node.ID == "" {
				node.ID = fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(node.IP, ".", "_"), node.Port)
			}
			if node.JoinedAt.IsZero() {
				node.JoinedAt = time.Now()
			}
			node.Status = "online"
		} else {
			if s.store.IsNodeDecommissioned(existing.ID) || s.store.IsNodeDecommissioned(node.ID) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGone) // 410 Gone
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "decommissioned",
					"action":  "shutdown",
					"message": "该节点已从集群移除注销，拒绝心跳",
				})
				return
			}
			// 继承并统一节点 ID 与元数据，杜绝同一 IP:Port 在集群中出现重复节点
			node.ID = existing.ID
			if node.Name == "" {
				node.Name = existing.Name
			}
			if node.DiskDevice == "" {
				node.DiskDevice = existing.DiskDevice
			}
			if node.JoinedAt.IsZero() {
				node.JoinedAt = existing.JoinedAt
			}
			if existing.Status == "maintenance" {
				node.Status = "maintenance"
			} else {
				node.Status = "online"
			}
		}
	} else {
		if s.store.IsNodeDecommissioned(node.ID) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone) // 410 Gone
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "decommissioned",
				"action":  "shutdown",
				"message": "该节点已从集群移除注销，拒绝心跳",
			})
			return
		}
		if node.ID == "" {
			node.ID = fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(node.IP, ".", "_"), node.Port)
		}
		node.JoinedAt = time.Now()
		node.Status = "online"
	}

	node.LastHeartbeat = time.Now()
	_ = s.store.SaveNode(&node)

	// 自动消警：节点重新上报心跳，自动解除此前的离线失联告警
	_, _ = s.store.ResolveAlarm(node.ID, model.AlarmTypeNodeOffline)

	w.WriteHeader(http.StatusOK)
}

// handleDownloadBinary 供 Worker 节点远程下载的二进制
func (s *Server) handleDownloadBinary(w http.ResponseWriter, r *http.Request) {
	execPath, err := os.Executable()
	if err != nil {
		http.Error(w, "Binary not found", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, execPath)
}

// handleAgentInstallScript 返回一键安装业务组件的 Shell 脚本
func (s *Server) handleAgentInstallScript(w http.ResponseWriter, r *http.Request) {
	mgrURL := fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port)
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -e

INSTALL_LOG="/tmp/dist-log-worker-install.log"
mkdir -p "$(dirname "$INSTALL_LOG")" 2>/dev/null || true
{
    echo "=========================================="
    echo "  业务组件一键接入安装日志"
    echo "  启动时间: $(date '+%%Y-%%m-%%d %%H:%%M:%%S')"
    echo "  主机名称: $(hostname 2>/dev/null || echo 'unknown')"
    echo "  执行用户: $(whoami) (UID: $(id -u))"
    echo "=========================================="
} >> "$INSTALL_LOG"

exec > >(tee -a "$INSTALL_LOG") 2>&1

on_agent_install_error() {
    local exit_code=$?
    local line_no=$1
    local cmd_str=$2
    echo ""
    echo "❌ [安装异常终止] 脚本在第 $line_no 行执行失败: $cmd_str (退出码: $exit_code)"
    echo "  ▶ 诊断日志已保存至: $INSTALL_LOG"
    if [ -d "/opt/dist-log-worker/logs" ]; then
        cp -f "$INSTALL_LOG" "/opt/dist-log-worker/logs/install.log" 2>/dev/null || true
    fi
    exit "$exit_code"
}
trap 'on_agent_install_error ${LINENO} "$BASH_COMMAND"' ERR

echo "=========================================="
echo "  分布式系统日志分析系统 - 业务组件一键接入"
echo "=========================================="
INSTALL_DIR="/opt/dist-log-worker"
mkdir -p "$INSTALL_DIR/bin" "$INSTALL_DIR/data" "$INSTALL_DIR/logs"

echo "[1/3] 正在下载业务组件可执行程序..."
curl -sSL -o "$INSTALL_DIR/bin/dist-log-analyzer" "%s/api/cluster/binary" || wget -qO "$INSTALL_DIR/bin/dist-log-analyzer" "%s/api/cluster/binary"
chmod +x "$INSTALL_DIR/bin/dist-log-analyzer"

echo "[2/3] 配置后台常驻服务并启动..."
pkill -f "$INSTALL_DIR/bin/dist-log-analyzer worker" || true

nohup "$INSTALL_DIR/bin/dist-log-analyzer" worker \
  --port=8081 \
  --manager-url="%s" \
  --cluster-token="%s" \
  --advertise-ip="$(hostname -I | awk '{print $1}')" \
  --data-dir="$INSTALL_DIR/data" > "$INSTALL_DIR/logs/worker.log" 2>&1 &

sleep 2
echo "[3/3] 验证启动状态..."
if pgrep -f "$INSTALL_DIR/bin/dist-log-analyzer worker" > /dev/null; then
    echo ">>> 业务组件安装成功！已顺利向管理节点注册上线！"
    cp -f "$INSTALL_LOG" "$INSTALL_DIR/logs/install.log" 2>/dev/null || true
    echo ">>> 完整安装日志已归档至: $INSTALL_DIR/logs/install.log"
else
    echo ">>> 启动可能出现异常，请查看日志: $INSTALL_DIR/logs/worker.log 或 $INSTALL_LOG"
    exit 1
fi
`, mgrURL, mgrURL, mgrURL, s.cfg.ClusterToken)

	w.Header().Set("Content-Type", "text/x-shellscript")
	_, _ = w.Write([]byte(script))
}

// ================= 日志归档与文件管理 =================

func parseTags(tagsStr string) []string {
	tagsStr = strings.TrimSpace(tagsStr)
	if tagsStr == "" {
		return nil
	}
	var jsonTags []string
	if err := json.Unmarshal([]byte(tagsStr), &jsonTags); err == nil {
		var res []string
		for _, t := range jsonTags {
			t = strings.TrimSpace(t)
			if t != "" {
				res = append(res, t)
			}
		}
		return res
	}

	cleaned := strings.ReplaceAll(tagsStr, "，", ",")
	cleaned = strings.ReplaceAll(cleaned, "；", ",")
	cleaned = strings.ReplaceAll(cleaned, ";", ",")
	var res []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(cleaned, ",") {
		part = strings.TrimSpace(part)
		if part != "" && !seen[part] {
			seen[part] = true
			res = append(res, part)
		}
	}
	return res
}

// findDuplicateTag 检查给定的标签列表中是否有任何一个与现有归档冲突（不区分大小写，可排除指定的归档自身，极速短路查询）
func (s *Server) findDuplicateTag(tags []string, excludeArchiveID string) (duplicateTag string, matchedArchive *model.LogArchive) {
	if len(tags) == 0 {
		return "", nil
	}
	dup, matched, err := s.store.CheckArchiveTagConflict(tags, excludeArchiveID)
	if err != nil {
		return "", nil
	}
	return dup, matched
}

func (s *Server) handleCheckArchiveTag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	excludeID := strings.TrimSpace(r.URL.Query().Get("exclude_id"))

	w.Header().Set("Content-Type", "application/json")
	if tag == "" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"exists": false,
			"tag":    "",
		})
		return
	}

	tags := parseTags(tag)
	if len(tags) == 0 {
		tags = []string{tag}
	}

	dupTag, matchedArc := s.findDuplicateTag(tags, excludeID)
	if dupTag != "" && matchedArc != nil {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"exists":             true,
			"tag":                dupTag,
			"matched_archive_id": matchedArc.ID,
			"matched_filename":   matchedArc.Filename,
		})
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"exists": false,
		"tag":    tag,
	})
}


func (s *Server) handleArchives(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermArchiveView) {
		http.Error(w, "缺少日志查看权限 (archive:view)", http.StatusForbidden)
		return
	}

	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	filterUser := ""
	if scope == "mine" {
		filterUser = currentUser.Username
	}

	// 全员共享模式：默认列出所有成员上传的日志包；当指定 scope=mine 时筛选当前用户
	archives, err := s.store.ListArchives(filterUser, filterUser == "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	tagFilter := strings.TrimSpace(r.URL.Query().Get("tag"))
	keyword := strings.TrimSpace(r.URL.Query().Get("keyword"))

	if tagFilter != "" || keyword != "" {
		tagLower := strings.ToLower(tagFilter)
		kwLower := strings.ToLower(keyword)
		var filtered []*model.LogArchive
		for _, a := range archives {
			matchTag := true
			if tagLower != "" {
				matchTag = false
				for _, t := range a.Tags {
					if strings.ToLower(t) == tagLower || strings.Contains(strings.ToLower(t), tagLower) {
						matchTag = true
						break
					}
				}
			}

			matchKw := true
			if kwLower != "" {
				matchKw = strings.Contains(strings.ToLower(a.Filename), kwLower) ||
					strings.Contains(strings.ToLower(a.Remark), kwLower)
				if !matchKw {
					for _, t := range a.Tags {
						if strings.Contains(strings.ToLower(t), kwLower) {
							matchKw = true
							break
						}
					}
				}
			}

			if matchTag && matchKw {
				filtered = append(filtered, a)
			}
		}
		archives = filtered
	}

	if archives == nil {
		archives = make([]*model.LogArchive, 0)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archives)
}

type workerUploadResult struct {
	Status      string                 `json:"status"`
	ArchiveID   string                 `json:"archive_id"`
	Category    string                 `json:"category,omitempty"`
	Files       []*model.LogFileItem   `json:"files,omitempty"`
	TotalLines  int64                  `json:"total_lines,omitempty"`
	ExtractPath string                 `json:"extract_path"`
	Report      *model.DiagnosisReport `json:"report,omitempty"`
}

func (s *Server) forwardUploadToWorker(node *model.Node, file io.Reader, filename string, archiveID, username, userID string, rulesList []*model.Rule, noiseRules []model.AINoiseRule, customPrefixes []string) (*workerUploadResult, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	rulesData, _ := json.Marshal(rulesList)
	noiseData, _ := json.Marshal(noiseRules)
	categories, _ := s.store.ListCategories()
	categoriesData, _ := json.Marshal(categories)

	go func() {
		var copyErr error
		defer func() {
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
			} else {
				_ = pw.Close()
			}
		}()

		if err := mw.WriteField("archive_id", archiveID); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("username", username); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("user_id", userID); err != nil {
			copyErr = err
			return
		}
		if err := mw.WriteField("rules", string(rulesData)); err != nil {
			copyErr = err
			return
		}
		if len(noiseRules) > 0 {
			if err := mw.WriteField("noise_rules", string(noiseData)); err != nil {
				copyErr = err
				return
			}
		}
		if len(categories) > 0 {
			if err := mw.WriteField("categories", string(categoriesData)); err != nil {
				copyErr = err
				return
			}
		}
		if len(customPrefixes) > 0 {
			if err := mw.WriteField("custom_prefixes", strings.Join(customPrefixes, ",")); err != nil {
				copyErr = err
				return
			}
		}

		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			copyErr = err
			return
		}

		// 64KB 流式传输缓冲区，避免大文件占用堆内存
		buf := make([]byte, 64*1024)
		if _, copyErr = io.CopyBuffer(part, file, buf); copyErr != nil {
			return
		}
		copyErr = mw.Close()
	}()

	url := fmt.Sprintf("http://%s:%d/api/worker/storage/upload", node.IP, node.Port)
	req, err := http.NewRequest(http.MethodPost, url, pr)
	if err != nil {
		_ = pr.Close()
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("worker 存储失败 (%d): %s", resp.StatusCode, string(body))
	}

	var res workerUploadResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Server) handleClusterArchiveCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "集群通信 Token 验证失败", http.StatusUnauthorized)
		return
	}

	var req model.ArchiveCallbackReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档包记录未找到", http.StatusNotFound)
		return
	}

	archive.Status = req.Status
	archive.ErrorMsg = req.ErrorMsg
	if req.Category != "" {
		archive.Category = req.Category
	} else if req.Report != nil && req.Report.Category != "" {
		archive.Category = req.Report.Category
	}
	if req.DiagnoseStatus != "" {
		archive.DiagnoseStatus = req.DiagnoseStatus
	}
	if req.Status == "ready" {
		if req.FileCount > 0 {
			archive.FileCount = req.FileCount
		}
		if req.TotalLines > 0 {
			archive.TotalLines = req.TotalLines
		}
		archive.FinishTime = time.Now()
		if req.ExtractPath != "" {
			archive.ExtractPath = req.ExtractPath
		}
	}

	if req.Report != nil {
		archive.HasReport = true
		archive.DiagnoseStatus = "completed"
		_ = s.store.SaveReport(req.Report)
	} else if archive.DiagnoseStatus == "" {
		archive.DiagnoseStatus = "running"
	}

	if err := s.store.SaveArchive(archive); err != nil {
		http.Error(w, fmt.Sprintf("保存归档状态失败: %v", err), http.StatusInternalServerError)
		return
	}

	log.Printf("[Manager Callback] 归档包 %s 状态已成功更新为 %s (总行数: %d, 文件数: %d)",
		archive.ID, archive.Status, archive.TotalLines, archive.FileCount)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok"})
}

func (s *Server) handleUploadArchive(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式无权上传日志包", http.StatusForbidden)
		return
	}
	if !currentUser.HasPermission(model.PermArchiveUpload) {
		http.Error(w, "缺少上传日志权限 (archive:upload)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 限制内存缓冲上限为 32MB，超出部分自动流式落入安全临时文件，杜绝大文件并发上传导致 OOM 崩溃
	err = r.ParseMultipartForm(32 << 20)
	if err != nil {
		http.Error(w, fmt.Sprintf("上传文件解析失败: %v", err), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "请选择需要上传的日志文件压缩包", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// 存储配额校验
	if err := s.store.CheckUserQuota(currentUser.Username, header.Size); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}

	targetNodeID := r.FormValue("target_node_id")
	tagsStr := r.FormValue("tags")
	remark := r.FormValue("remark")
	tags := parseTags(tagsStr)
	// 仅由管理员在系统全局设置中统一配置，上传日志压缩包页面不提供配置，自动应用管理员全局配置
	var customPrefixes []string
	if retCfg, _ := s.store.GetRetentionConfig(); retCfg != nil && len(retCfg.DefaultMergePrefixes) > 0 {
		customPrefixes = retCfg.DefaultMergePrefixes
	}

	// 1. 标签必填且不可为空 (标签为唯一标识)
	if len(tags) == 0 {
		http.Error(w, "必须输入日志归档标签，标签为归档唯一标识", http.StatusBadRequest)
		return
	}

	// 2. 标签唯一性检查：不可与系统中任何已有归档标签重复
	if dupTag, matchedArc := s.findDuplicateTag(tags, ""); dupTag != "" {
		http.Error(w, fmt.Sprintf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matchedArc.Filename), http.StatusBadRequest)
		return
	}

	archiveID := fmt.Sprintf("arc_%d", time.Now().UnixNano())

	// 检查目标存储节点：日志只能保存在业务存储上，严禁写入管理节点系统盘
	if targetNodeID == "manager_primary" || targetNodeID == "local" {
		http.Error(w, "禁止选择管理节点存储日志！日志包只能保存在业务存储节点上，避免管理节点系统盘被占满。", http.StatusBadRequest)
		return
	}

	var targetWorker *model.Node
	if targetNodeID == "auto" || targetNodeID == "" {
		// 自动智能调度：优先使用已使用容量最低的业务节点存放
		targetWorker = s.scheduler.PickLowestUsageWorker(header.Size)
		if targetWorker != nil {
			log.Printf("[Manager] 智能容量调度生效：选定已用容量最低的业务节点 %s (已用: %d MB, 剩余: %d MB) 存放日志包 %s",
				targetWorker.Name, targetWorker.Resource.DiskUsedMB, targetWorker.Resource.DiskFreeMB, header.Filename)
		}
	} else {
		targetWorker, _ = s.store.GetNode(targetNodeID)
		// 如果用户指定的节点不在线，自动重新回退到容量最低的在线节点
		if targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
			log.Printf("[Manager] 用户指定的业务节点不可用，自动重定向至已用容量最低的在线业务节点")
			targetWorker = s.scheduler.PickLowestUsageWorker(header.Size)
		}
	}

	// 若无可用的在线业务节点，直接拒绝并报错，避免占用管理节点系统盘
	if targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
		http.Error(w, "当前无可用业务存储节点（无在线业务节点或业务节点剩余磁盘容量不足），日志只能保存在业务存储节点上，禁止存入管理节点系统盘以防占满系统盘。请先接入或启动业务存储节点。", http.StatusBadRequest)
		return
	}

	// 直接存储并分发至选定的业务节点存储硬盘
	ruleList, _ := s.store.ListRules()
	log.Printf("[Manager] 用户 %s 选定将日志包 %s 存放在业务节点 %s (%s:%d)",
		currentUser.Username, header.Filename, targetWorker.Name, targetWorker.IP, targetWorker.Port)

	noiseRules, _ := s.store.GetAINoiseRules()
	wRes, err := s.forwardUploadToWorker(targetWorker, file, header.Filename, archiveID, currentUser.Username, currentUser.ID, ruleList, noiseRules, customPrefixes)
	if err != nil {
		http.Error(w, fmt.Sprintf("上传至目标业务节点存储失败: %v", err), http.StatusInternalServerError)
		return
	}

	status := "ready"
	if wRes.Status != "" {
		status = wRes.Status
	}

	category := "Generic"
	if wRes.Category != "" {
		category = wRes.Category
	} else if wRes.Report != nil && wRes.Report.Category != "" {
		category = wRes.Report.Category
	}

	archive := &model.LogArchive{
		ID:                  archiveID,
		UserID:              currentUser.ID,
		Username:            currentUser.Username,
		Filename:            header.Filename,
		Category:            category,
		Size:                header.Size,
		Format:              detectArchiveFormat(header.Filename),
		Status:              status,
		DiagnoseStatus:      "running",
		HasReport:           wRes.Report != nil,
		FileCount:           len(wRes.Files),
		TotalLines:          wRes.TotalLines,
		ExtractPath:         wRes.ExtractPath,
		StorageNodeID:       targetWorker.ID,
		StorageNodeName:     targetWorker.Name,
		StorageNodeIP:       targetWorker.IP,
		StorageNodePort:     targetWorker.Port,
		AssignedWorker:      targetWorker.Name,
		Tags:                tags,
		Remark:              strings.TrimSpace(remark),
		CustomMergePrefixes: customPrefixes,
		UploadTime:          time.Now(),
		FinishTime:          time.Now(),
	}

	if wRes.Report != nil {
		archive.DiagnoseStatus = "completed"
		_ = s.store.SaveReport(wRes.Report)
	}
	_ = s.store.SaveArchive(archive)

	s.RecordAuditLog(r, currentUser, "archive", "upload", archiveID, header.Filename,
		fmt.Sprintf("大小: %d 字节, 分配节点: %s, 标签: %s", header.Size, targetWorker.Name, strings.Join(tags, ",")),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

func (s *Server) handleArchiveItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/archives/")
	parts := strings.Split(path, "/")
	archiveID := parts[0]

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}

	isAdmin := currentUser.Role == model.RoleAdmin
	isOwner := archive.Username == currentUser.Username

	// 访客（基于分享链接访问）安全校验：必须匹配该分享凭证所授权的 archive_id
	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != archiveID {
			http.Error(w, "分享凭证无效或无权访问此日志包", http.StatusForbidden)
			return
		}
	} else if r.Method != http.MethodDelete {
		if !currentUser.HasPermission(model.PermArchiveView) {
			http.Error(w, "缺少日志查看权限 (archive:view)", http.StatusForbidden)
			return
		}
	}

	// 获取内部子压缩包/独立子节点列表 (用于同包内基准差分比对，支持 ?dir= 逐层下钻，或 ?all=true 全量快速搜索)
	if len(parts) == 2 && parts[1] == "sub-archives" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志包解包尚未完成，请稍后重试", http.StatusBadRequest)
			return
		}
		subDir := r.URL.Query().Get("dir")
		fetchAll := r.URL.Query().Get("all") == "true" || r.URL.Query().Get("recursive") == "true"

		// 若日志存放在远程业务节点，代理从该业务节点获取目录列表
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/tree-nodes?archive_id=%s&extract_path=%s&dir=%s",
				archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath), url.QueryEscape(subDir))
			req, err := http.NewRequest(http.MethodGet, reqURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						var remoteNodes []*model.TreeNodeItem
						if err := json.NewDecoder(resp.Body).Decode(&remoteNodes); err == nil {
							resp.Body.Close()
							remoteSubs := make([]model.SubArchiveItem, 0)
							for _, rn := range remoteNodes {
								if rn.IsDirectory {
									remoteSubs = append(remoteSubs, model.SubArchiveItem{
										Name:       rn.Name,
										Path:       rn.RelativePath,
										TotalFiles: rn.ChildCount,
										TotalSize:  rn.Size,
										HasNested:  rn.ChildCount > 0,
									})
								}
							}
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(remoteSubs)
							return
						}
					}
					resp.Body.Close()
				}
			}
		}

		if fetchAll {
			subs, err := DetectAllSubArchives(archive.ExtractPath)
			if err != nil {
				subs = []model.SubArchiveItem{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(subs)
			return
		}

		subs, err := DetectSubArchives(archive.ExtractPath, subDir)
		if err != nil {
			subs = []model.SubArchiveItem{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(subs)
		return
	}

	// 获取文件树
	if len(parts) == 2 && parts[1] == "files" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志仍在解包分析中，请稍后刷新", http.StatusBadRequest)
			return
		}

		files := s.getArchiveFiles(archive)
		if files == nil {
			files = []*model.LogFileItem{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(files)
		return
	}

	// 快速探测目标日志文件的时间跨度 (起始时间与结束时间)
	if len(parts) == 2 && parts[1] == "file-timerange" {
		targetFile := r.URL.Query().Get("file")
		if targetFile == "" {
			http.Error(w, "缺少 file 参数", http.StatusBadRequest)
			return
		}
		localPath, cleanRelPath, cleanup, err := s.resolveSingleLogFile(r.Context(), archive, targetFile)
		if err != nil {
			http.Error(w, "无法获取或定位目标日志文件: "+err.Error(), http.StatusNotFound)
			return
		}
		if cleanup != nil {
			defer cleanup()
		}

		startTime, endTime, err := DetectFileTimeRange(localPath)
		if err != nil {
			http.Error(w, fmt.Sprintf("探测文件时间跨度失败: %v", err), http.StatusInternalServerError)
			return
		}
		resp := map[string]string{
			"file":       cleanRelPath,
			"start_time": startTime,
			"end_time":   endTime,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 按需懒加载目录节点 (单层直接子项读取，彻底避免一次性遍历海量文件导致网络和页面假死)
	if len(parts) == 2 && parts[1] == "tree-nodes" {
		if archive.ExtractPath == "" {
			http.Error(w, "日志仍在解包分析中，请稍后刷新", http.StatusBadRequest)
			return
		}

		subDir := r.URL.Query().Get("dir")

		// 若日志存放在远程业务节点，代理从该业务节点获取
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/tree-nodes?archive_id=%s&extract_path=%s&dir=%s",
				archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath), url.QueryEscape(subDir))
			req, err := http.NewRequest(http.MethodGet, reqURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						var remoteNodes []*model.TreeNodeItem
						if err := json.NewDecoder(resp.Body).Decode(&remoteNodes); err == nil {
							resp.Body.Close()
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(remoteNodes)
							return
						}
					}
					resp.Body.Close()
				}
			}
		}

		targetDir := archive.ExtractPath
		if subDir != "" {
			targetDir = filepath.Join(archive.ExtractPath, subDir)
		}
		if !model.IsSafeSubpath(archive.ExtractPath, targetDir) {
			http.Error(w, "非法访问路径", http.StatusForbidden)
			return
		}

		cleanTarget := filepath.Clean(targetDir)
		entries, err := os.ReadDir(cleanTarget)
		if err != nil {
			if os.IsNotExist(err) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]*model.TreeNodeItem{})
				return
			}
			http.Error(w, fmt.Sprintf("无法读取目录: %v", err), http.StatusInternalServerError)
			return
		}

		nodes := make([]*model.TreeNodeItem, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			fullChildPath := filepath.Join(cleanTarget, name)
			rel, rErr := filepath.Rel(archive.ExtractPath, fullChildPath)
			if rErr != nil || model.IsInternalIndexFile(rel) {
				continue
			}

			info, iErr := entry.Info()
			if iErr != nil {
				continue
			}

			isDir := entry.IsDir()
			childCount := 0
			if isDir {
				if subEntries, err := os.ReadDir(fullChildPath); err == nil {
					for _, se := range subEntries {
						if !strings.HasPrefix(se.Name(), ".") && !model.IsInternalIndexFile(se.Name()) {
							childCount++
						}
					}
				}
			}

			nodes = append(nodes, &model.TreeNodeItem{
				ArchiveID:    archive.ID,
				Name:         name,
				RelativePath: rel,
				Size:         info.Size(),
				ModTime:      info.ModTime(),
				IsDirectory:  isDir,
				ChildCount:   childCount,
			})
		}

		sort.Slice(nodes, func(i, j int) bool {
			if nodes[i].IsDirectory != nodes[j].IsDirectory {
				return nodes[i].IsDirectory
			}
			return nodes[i].Name < nodes[j].Name
		})

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nodes)
		return
	}

	// 嗅探当前文件是否匹配自定义图表脚本规则
	if len(parts) == 2 && parts[1] == "chart-match" {
		filePath := r.URL.Query().Get("file")
		if filePath == "" {
			http.Error(w, "缺少文件参数 file", http.StatusBadRequest)
			return
		}
		rules, err := s.store.ListChartScripts()
		if err != nil {
			rules = []*model.ChartScriptRule{}
		}
		fileName := filepath.Base(filePath)
		var matched []*model.ChartScriptRule
		for _, rule := range rules {
			if !rule.Enabled {
				continue
			}
			pat := strings.TrimSpace(rule.FilePattern)
			if pat == "" {
				continue
			}
			isMatched := false
			if re, err := regexp.Compile(pat); err == nil {
				if re.MatchString(filePath) || re.MatchString(fileName) {
					isMatched = true
				}
			}
			if !isMatched {
				if m, _ := filepath.Match(pat, fileName); m {
					isMatched = true
				}
			}
			if isMatched {
				matched = append(matched, rule)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(matched)
		return
	}

	// 执行自定义图表脚本解析与数据获取
	if len(parts) == 2 && parts[1] == "chart-execute" {
		if r.Method != http.MethodPost {
			http.Error(w, "仅支持 POST 方法", http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			FilePath      string `json:"file_path"`
			ScriptRuleID  string `json:"script_rule_id"`
			TargetGroup   string `json:"target_group,omitempty"`
			StartTime     string `json:"start_time,omitempty"`
			EndTime       string `json:"end_time,omitempty"`
			MaxPoints     int    `json:"max_points,omitempty"`
			BucketCount     int    `json:"bucket_count,omitempty"`
			CoreDrilldown   string `json:"core_drilldown,omitempty"`
			ViewMode             string `json:"view_mode,omitempty"`
			MetricDimension      string `json:"metric_dimension,omitempty"`
			DeviceExcludePattern string `json:"device_exclude_pattern,omitempty"`
			DeviceIncludePattern string `json:"device_include_pattern,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if req.FilePath == "" || req.ScriptRuleID == "" {
			http.Error(w, "缺少必要参数 file_path 或 script_rule_id", http.StatusBadRequest)
			return
		}

		rule, err := s.store.GetChartScript(req.ScriptRuleID)
		if err != nil || rule == nil {
			http.Error(w, "未找到指定的图表解析脚本规则", http.StatusNotFound)
			return
		}
		if !rule.Enabled {
			http.Error(w, "该图表解析脚本规则已被禁用", http.StatusBadRequest)
			return
		}

		// 若日志存放在远程业务节点，代理转发至 Worker 节点执行
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			execPayload := worker.ChartExecReq{
				ExtractPath:          archive.ExtractPath,
				FilePath:             req.FilePath,
				Rule:                 rule,
				TargetGroup:          req.TargetGroup,
				StartTime:            req.StartTime,
				EndTime:              req.EndTime,
				MaxPoints:            req.MaxPoints,
				BucketCount:          req.BucketCount,
				CoreDrilldown:        req.CoreDrilldown,
				ViewMode:             req.ViewMode,
				MetricDimension:      req.MetricDimension,
				DeviceExcludePattern: req.DeviceExcludePattern,
				DeviceIncludePattern: req.DeviceIncludePattern,
			}
			payloadBytes, _ := json.Marshal(execPayload)
			url := fmt.Sprintf("http://%s:%d/api/worker/chart/execute", archive.StorageNodeIP, archive.StorageNodePort)
			postReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(payloadBytes))
			if err != nil {
				http.Error(w, "构造请求失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			postReq.Header.Set("Content-Type", "application/json")
			postReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			postResp, err := s.httpClient.Do(postReq)
			if err != nil {
				http.Error(w, "业务节点连接失败: "+err.Error(), http.StatusBadGateway)
				return
			}
			defer postResp.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(postResp.StatusCode)
			_, _ = io.Copy(w, postResp.Body)
			return
		}

		// 本地执行 (单节点或本地存储模式)
		fullPath := filepath.Join(archive.ExtractPath, req.FilePath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			http.Error(w, "非法文件路径", http.StatusForbidden)
			return
		}

		engine := worker.NewChartEngine()
		dataResp, err := engine.ExecuteScriptWithOptions(r.Context(), rule, fullPath, worker.ChartEngineOptions{
			TargetGroup:          req.TargetGroup,
			StartTime:            req.StartTime,
			EndTime:              req.EndTime,
			MaxPoints:            req.MaxPoints,
			BucketCount:          req.BucketCount,
			CoreDrilldown:        req.CoreDrilldown,
			ViewMode:             req.ViewMode,
			MetricDimension:      req.MetricDimension,
			DeviceExcludePattern: req.DeviceExcludePattern,
			DeviceIncludePattern: req.DeviceIncludePattern,
		})
		if err != nil {
			http.Error(w, "图表解析执行失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dataResp)
		return
	}

	// 查看具体文件内容 (带分页行支持)
	if len(parts) == 2 && parts[1] == "file-content" {
		relPath := r.URL.Query().Get("path")
		if relPath == "" {
			http.Error(w, "缺少文件相对路径参数 path", http.StatusBadRequest)
			return
		}
		if model.IsInternalIndexFile(relPath) {
			http.Error(w, "系统内部索引文件禁止直接浏览", http.StatusForbidden)
			return
		}

		// 若日志存放在远程业务节点，代理从该节点获取
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			url := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%s&limit=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath),
				r.URL.Query().Get("start_line"), r.URL.Query().Get("limit"))
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		fullPath := filepath.Join(archive.ExtractPath, relPath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			http.Error(w, "非法文件路径", http.StatusForbidden)
			return
		}

		startLine, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

		lines, hasMore, totalLines, err := worker.ReadFileLinesWithIndex(fullPath, startLine, limit)
		if err != nil {
			http.Error(w, fmt.Sprintf("无法读取文件: %v", err), http.StatusInternalServerError)
			return
		}

		respMap := map[string]interface{}{
			"file_path":  relPath,
			"start_line": startLine,
			"line_count": len(lines),
			"lines":      lines,
			"has_more":   hasMore,
		}
		if totalLines > 0 {
			respMap["total_lines"] = totalLines
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respMap)
		return
	}

	// 下载指定的日志文件
	if len(parts) == 2 && (parts[1] == "download-file" || parts[1] == "file-download") {
		relPath := r.URL.Query().Get("path")
		if relPath == "" {
			http.Error(w, "缺少文件相对路径参数 path", http.StatusBadRequest)
			return
		}
		if model.IsInternalIndexFile(relPath) {
			http.Error(w, "系统内部索引文件禁止下载", http.StatusForbidden)
			return
		}

		// 若日志存放在远程业务节点，代理从该业务节点下载
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath))
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, remoteURL, nil)
			if err == nil {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						fileName := filepath.Base(relPath)
						if cd := resp.Header.Get("Content-Disposition"); cd != "" {
							w.Header().Set("Content-Disposition", cd)
						} else {
							w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fileName))
						}
						if ct := resp.Header.Get("Content-Type"); ct != "" {
							w.Header().Set("Content-Type", ct)
						} else {
							w.Header().Set("Content-Type", "application/octet-stream")
						}
						if cl := resp.Header.Get("Content-Length"); cl != "" {
							w.Header().Set("Content-Length", cl)
						}
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		// 本地读取解压目录下的指定日志文件
		fullPath := filepath.Join(archive.ExtractPath, relPath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			http.Error(w, "非法文件路径", http.StatusForbidden)
			return
		}

		f, err := os.Open(fullPath)
		if err != nil {
			http.Error(w, "无法读取文件: "+err.Error(), http.StatusNotFound)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "目标不是有效文件", http.StatusBadRequest)
			return
		}

		fileName := filepath.Base(fullPath)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fileName))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		http.ServeContent(w, r, fileName, info.ModTime(), f)
		return
	}

	// 下载原始日志归档压缩包
	if len(parts) == 2 && (parts[1] == "download" || parts[1] == "download-archive") {
		// 若日志存放在远程业务节点，代理从该业务节点下载
		if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
			remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-archive?username=%s&filename=%s",
				archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(archive.Username), url.QueryEscape(archive.Filename))
			proxyReq, pErr := http.NewRequestWithContext(r.Context(), http.MethodGet, remoteURL, nil)
			if pErr == nil {
				proxyReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(proxyReq)
				if err == nil {
					if resp.StatusCode == http.StatusOK {
						defer resp.Body.Close()
						if cd := resp.Header.Get("Content-Disposition"); cd != "" {
							w.Header().Set("Content-Disposition", cd)
						} else {
							w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, archive.Filename))
						}
						if ct := resp.Header.Get("Content-Type"); ct != "" {
							w.Header().Set("Content-Type", ct)
						} else {
							w.Header().Set("Content-Type", "application/octet-stream")
						}
						if cl := resp.Header.Get("Content-Length"); cl != "" {
							w.Header().Set("Content-Length", cl)
						}
						_, _ = io.Copy(w, resp.Body)
						return
					}
					resp.Body.Close()
				}
			}
		}

		archiveDir := s.store.GetUserArchiveDir(archive.Username)
		fullPath := filepath.Join(archiveDir, archive.Filename)
		f, err := os.Open(fullPath)
		if err != nil {
			http.Error(w, "归档压缩包不存在或无法打开: "+err.Error(), http.StatusNotFound)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "无法读取归档文件", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, archive.Filename))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		http.ServeContent(w, r, archive.Filename, info.ModTime(), f)
		return
	}

	// 更新归档包标签与备注信息
	if len(parts) == 1 && (r.Method == http.MethodPut || r.Method == http.MethodPost) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权修改该日志包的标签与备注", http.StatusForbidden)
			return
		}
		var req struct {
			Tags   interface{} `json:"tags"`
			Remark string      `json:"remark"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch t := req.Tags.(type) {
		case string:
			archive.Tags = parseTags(t)
		case []interface{}:
			var rawList []string
			for _, item := range t {
				if s, ok := item.(string); ok {
					rawList = append(rawList, s)
				}
			}
			data, _ := json.Marshal(rawList)
			archive.Tags = parseTags(string(data))
		}

		if len(archive.Tags) == 0 {
			http.Error(w, "日志归档标签不能为空，标签为归档唯一标识", http.StatusBadRequest)
			return
		}
		if dupTag, matchedArc := s.findDuplicateTag(archive.Tags, archive.ID); dupTag != "" {
			http.Error(w, fmt.Sprintf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matchedArc.Filename), http.StatusBadRequest)
			return
		}

		archive.Remark = strings.TrimSpace(req.Remark)
		if err := s.store.SaveArchive(archive); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "archive", "update", archive.ID, archive.Filename,
			fmt.Sprintf("更新标签: %s, 备注: %s", strings.Join(archive.Tags, ","), archive.Remark),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(archive)
		return
	}

	// 重新检测归档包分类
	if len(parts) == 2 && (parts[1] == "redetect-category" || parts[1] == "redetect") && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新检测该日志包的分类", http.StatusForbidden)
			return
		}
		oldCat := archive.Category
		newCat, err := s.RedetectArchiveCategory(archive, nil)
		if err != nil {
			http.Error(w, "重新检测分类失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "archive", "redetect_category", archive.ID, archive.Filename,
			fmt.Sprintf("原分类: %s -> 新分类: %s", oldCat, newCat),
			"success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":       "ok",
			"archive_id":   archive.ID,
			"filename":     archive.Filename,
			"old_category": oldCat,
			"category":     newCat,
			"changed":      oldCat != newCat,
			"message":      fmt.Sprintf("重新检测完成，分类为: %s", newCat),
		})
		return
	}

	// 重新执行智能故障诊断
	if len(parts) == 2 && (parts[1] == "diagnose" || parts[1] == "rediagnose" || parts[1] == "re-diagnose") && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新诊断该日志归档包", http.StatusForbidden)
			return
		}
		report, err := s.ReDiagnoseArchive(archive)
		if err != nil {
			http.Error(w, "重新诊断失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "report", "rediagnose", archive.ID, archive.Filename,
			"重新触发规则匹配与诊断", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
		return
	}

	// 重新触发解包与分析调度
	if len(parts) == 2 && parts[1] == "retry" && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if !isAdmin && !isOwner {
			http.Error(w, "无权重新调度该日志归档包", http.StatusForbidden)
			return
		}
		archive.Status = "extracting"
		archive.ErrorMsg = ""
		_ = s.store.SaveArchive(archive)
		s.scheduler.DispatchAnalyzeTask(archive)
		s.RecordAuditLog(r, currentUser, "archive", "retry", archive.ID, archive.Filename,
			"重新触发解包与分析调度", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已重新触发解包与分析调度",
		})
		return
	}

	// 删除归档包
	if r.Method == http.MethodDelete {
		if !currentUser.CanDeleteArchive(archive.Username) {
			http.Error(w, "无权删除该日志归档包 (仅管理员或日志上传者本人可删除)", http.StatusForbidden)
			return
		}
		if archive.Pinned {
			http.Error(w, "该日志包处于保护锁定状态，请先解除锁定后再执行删除", http.StatusBadRequest)
			return
		}

		if err := s.DeleteArchiveStorageAndMeta(archive); err != nil {
			s.RecordAuditLog(r, currentUser, "archive", "delete", archive.ID, archive.Filename,
				"删除归档包及磁盘数据失败: "+err.Error(), "failed", err.Error(), 0)
			http.Error(w, fmt.Sprintf("清理失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "archive", "delete", archive.ID, archive.Filename,
			fmt.Sprintf("彻底清理归档包 (大小: %d 字节)", archive.Size), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "日志包及占用磁盘空间已彻底清理",
		})
		return
	}

	// 单包元数据
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

// getArchiveFiles 获取归档包内文件列表（支持远程 Worker 存储节点与本地存储）
func (s *Server) getArchiveFiles(archive *model.LogArchive) []*model.LogFileItem {
	if archive == nil || archive.ExtractPath == "" {
		return nil
	}

	// 若日志存放在远程业务节点，代理从该业务节点获取
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		reqURL := fmt.Sprintf("http://%s:%d/api/worker/storage/files?archive_id=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, archive.ID, url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequest(http.MethodGet, reqURL, nil)
		if err == nil {
			req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			resp, err := s.httpClient.Do(req)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					var remoteFiles []*model.LogFileItem
					if err := json.NewDecoder(resp.Body).Decode(&remoteFiles); err == nil {
						resp.Body.Close()
						filtered := make([]*model.LogFileItem, 0, len(remoteFiles))
						for _, f := range remoteFiles {
							if !model.IsInternalIndexFile(f.RelativePath) {
								filtered = append(filtered, f)
							}
						}
						return filtered
					}
				}
				resp.Body.Close()
			}
		}
	}

	// 本地读取
	var files []*model.LogFileItem
	_ = filepath.Walk(archive.ExtractPath, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(archive.ExtractPath, p)
		if rel == "." || model.IsInternalIndexFile(rel) {
			return nil
		}
		files = append(files, &model.LogFileItem{
			ArchiveID:    archive.ID,
			RelativePath: rel,
			Size:         info.Size(),
			ModTime:      info.ModTime(),
			IsDirectory:  info.IsDir(),
		})
		return nil
	})
	return files
}

// RedetectArchiveCategory 重新检测指定日志归档包的组件分类并持久化更新
func (s *Server) RedetectArchiveCategory(archive *model.LogArchive, categories []*model.ComponentCategory) (string, error) {
	if archive == nil {
		return "", fmt.Errorf("archive cannot be nil")
	}
	if categories == nil {
		var err error
		categories, err = s.store.ListCategories()
		if err != nil {
			return "", err
		}
	}

	files := s.getArchiveFiles(archive)
	newCategory := rules.IdentifyArchiveCategory(archive.Filename, files, categories)
	archive.Category = newCategory
	if err := s.store.SaveArchive(archive); err != nil {
		return "", err
	}

	// 同步更新关联诊断报告中的分类（若存在）
	if rep, err := s.store.GetReport(archive.ID); err == nil && rep != nil {
		rep.Category = newCategory
		_ = s.store.SaveReport(rep)
	}

	return newCategory, nil
}

// ReDiagnoseArchive 重新执行指定归档包的故障规则诊断并持久化更新诊断报告
func (s *Server) ReDiagnoseArchive(archive *model.LogArchive) (*model.DiagnosisReport, error) {
	if archive == nil {
		return nil, fmt.Errorf("archive cannot be nil")
	}

	ruleList, err := s.store.ListRules()
	if err != nil {
		return nil, fmt.Errorf("获取规则库失败: %w", err)
	}
	noiseRules, _ := s.store.GetAINoiseRules()

	// 若分类为空，尝试重新识别分类
	if archive.Category == "" {
		categories, _ := s.store.ListCategories()
		files := s.getArchiveFiles(archive)
		archive.Category = rules.IdentifyArchiveCategory(archive.Filename, files, categories)
	}

	// 1. 若日志存放于远程 Worker 业务节点，优先分派给远程 Worker 执行高并发诊断
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		reqBody := map[string]interface{}{
			"archive_id":   archive.ID,
			"user_id":      archive.UserID,
			"archive_path": archive.Filename,
			"extract_dir":  archive.ExtractPath,
			"category":     archive.Category,
			"rules":        ruleList,
			"noise_rules":  noiseRules,
		}
		data, _ := json.Marshal(reqBody)
		url := fmt.Sprintf("http://%s:%d/api/worker/tasks/diagnose", archive.StorageNodeIP, archive.StorageNodePort)
		client := &http.Client{Timeout: 10 * time.Minute}
		req, rErr := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
		var resp *http.Response
		var err error
		if rErr == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			resp, err = client.Do(req)
		} else {
			err = rErr
		}
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var res struct {
					Status string                 `json:"status"`
					Report *model.DiagnosisReport `json:"report"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&res); err == nil && res.Report != nil {
					if res.Report.Category == "" {
						res.Report.Category = archive.Category
					}
					// 保留既有 AI 根因推演结果（若有）
					if existing, _ := s.store.GetReport(archive.ID); existing != nil && existing.AIAnalysis != nil && res.Report.AIAnalysis == nil {
						res.Report.AIAnalysis = existing.AIAnalysis
					}
					archive.HasReport = true
					archive.DiagnoseStatus = "completed"
					_ = s.store.SaveArchive(archive)
					_ = s.store.SaveReport(res.Report)
					return res.Report, nil
				}
			}
		}
		log.Printf("[ReDiagnose] 远程 Worker 执行诊断失败或不可达，降级本地执行: %v", err)
	}

	// 2. 本地执行诊断
	extractDir := archive.ExtractPath
	if extractDir == "" {
		extractDir = s.store.GetUserExtractDir(archive.Username, archive.ID)
	}

	info, err := os.Stat(extractDir)
	if err != nil || !info.IsDir() {
		// 若解压目录不存在但压缩包在，尝试本地解压
		archivePath := filepath.Join(s.store.GetUserArchiveDir(archive.Username), archive.Filename)
		if aInfo, aErr := os.Stat(archivePath); aErr == nil && !aInfo.IsDir() {
			files, totalLines, exErr := worker.ExtractArchive(archivePath, extractDir, archive.CustomMergePrefixes...)
			if exErr != nil {
				return nil, fmt.Errorf("解压目录不存在且重新解压失败: %w", exErr)
			}
			archive.ExtractPath = extractDir
			archive.FileCount = len(files)
			archive.TotalLines = totalLines
			archive.Status = "ready"
		} else {
			return nil, fmt.Errorf("未找到解压目录或归档文件: %s", extractDir)
		}
	}

	engine := rules.NewEngineWithNoise(ruleList, noiseRules)
	report, err := engine.DiagnoseDirectory(archive.ID, archive.UserID, archive.Filename, extractDir, archive.Category)
	if err != nil {
		return nil, fmt.Errorf("诊断执行失败: %w", err)
	}
	report.Category = archive.Category

	// 保留既有 AI 深度分析推演结果（若之前已生成）
	if existing, _ := s.store.GetReport(archive.ID); existing != nil && existing.AIAnalysis != nil && report.AIAnalysis == nil {
		report.AIAnalysis = existing.AIAnalysis
	}

	archive.HasReport = true
	archive.DiagnoseStatus = "completed"
	_ = s.store.SaveArchive(archive)
	if err := s.store.SaveReport(report); err != nil {
		return nil, fmt.Errorf("保存诊断报告失败: %w", err)
	}

	return report, nil
}

// handleRedetectArchiveCategories 批量或全量重新检测已上传日志包的组件分类
func (s *Server) handleRedetectArchiveCategories(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "仅支持 POST/PUT 方法", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	isAdmin := currentUser.Role == model.RoleAdmin

	var req struct {
		ArchiveIDs []string `json:"archive_ids,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	categories, err := s.store.ListCategories()
	if err != nil {
		http.Error(w, "获取组件分类列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var allArchives []*model.LogArchive
	if isAdmin {
		allArchives, err = s.store.ListArchives("", true)
	} else {
		allArchives, err = s.store.ListArchives(currentUser.Username, false)
	}
	if err != nil {
		http.Error(w, "获取日志归档列表失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetMap := make(map[string]bool)
	for _, id := range req.ArchiveIDs {
		targetMap[strings.TrimSpace(id)] = true
	}

	type RedetectItemResult struct {
		ID          string `json:"id"`
		Filename    string `json:"filename"`
		OldCategory string `json:"old_category"`
		NewCategory string `json:"new_category"`
		Changed     bool   `json:"changed"`
	}

	var results []RedetectItemResult
	total := 0
	updated := 0

	for _, a := range allArchives {
		if a == nil {
			continue
		}
		if len(targetMap) > 0 && !targetMap[a.ID] {
			continue
		}
		// 权限校验：非管理员只能操作自己上传的日志包
		if !isAdmin && a.Username != currentUser.Username {
			continue
		}

		total++
		oldCat := a.Category
		newCat, err := s.RedetectArchiveCategory(a, categories)
		if err != nil {
			continue
		}
		changed := (oldCat != newCat)
		if changed {
			updated++
		}
		results = append(results, RedetectItemResult{
			ID:          a.ID,
			Filename:    a.Filename,
			OldCategory: oldCat,
			NewCategory: newCat,
			Changed:     changed,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"total":   total,
		"updated": updated,
		"results": results,
		"message": fmt.Sprintf("已完成 %d 个日志包的分类重新检测，其中 %d 个分类已更新", total, updated),
	})
}

// ================= 日志检索中心 =================

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	defer func() {
		s.RecordSearchMetrics(time.Since(startTime))
	}()

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var q model.SearchQuery
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if q.ArchiveID == "" {
		http.Error(w, "请选择要检索的日志包", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(q.ArchiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}

	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != q.ArchiveID {
			http.Error(w, "分享凭证无效或无权检索此日志", http.StatusForbidden)
			return
		}
	}

	if archive.ExtractPath == "" || archive.Status != "ready" {
		http.Error(w, "该日志包尚未就绪，解包分析中", http.StatusBadRequest)
		return
	}

	// 若存放在指定的远程业务节点，向该节点下发检索任务
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		url := fmt.Sprintf("http://%s:%d/api/worker/tasks/search", archive.StorageNodeIP, archive.StorageNodePort)
		taskReq := map[string]interface{}{
			"extract_dir": archive.ExtractPath,
			"query":       q,
		}
		data, _ := json.Marshal(taskReq)
		req, reqErr := http.NewRequestWithContext(r.Context(), "POST", url, bytes.NewReader(data))
		if reqErr == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					defer resp.Body.Close()
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.Copy(w, resp.Body)
					return
				}
				resp.Body.Close()
			}
		}
	}

	// 本地执行检索
	resp, err := worker.SearchLogsContext(r.Context(), archive.ExtractPath, &q)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, fmt.Sprintf("检索失败: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// ================= 服务分类管理 =================

func (s *Server) handleCategories(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cats, err := s.store.ListCategories()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cats)

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可添加或管理服务分类", http.StatusForbidden)
			return
		}
		var cat model.ComponentCategory
		if err := json.NewDecoder(r.Body).Decode(&cat); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cat.Name = strings.TrimSpace(cat.Name)
		cat.Remark = strings.TrimSpace(cat.Remark)
		cat.DetectPattern = strings.TrimSpace(cat.DetectPattern)

		if cat.Name == "" {
			http.Error(w, "分类名称不能为空", http.StatusBadRequest)
			return
		}
		if strings.EqualFold(cat.Name, "ALL") {
			http.Error(w, "不能将分类命名为保留关键字 ALL", http.StatusBadRequest)
			return
		}

		existing, _ := s.store.GetCategoryByName(cat.Name)
		if existing != nil {
			http.Error(w, fmt.Sprintf("已存在相同名称的服务分类: %s", cat.Name), http.StatusBadRequest)
			return
		}

		if cat.ID == "" {
			cat.ID = fmt.Sprintf("cat_%d", time.Now().UnixNano())
		}
		cat.IsBuiltin = false
		cat.CreatedAt = time.Now()
		cat.UpdatedAt = time.Now()

		if err := s.store.SaveCategory(&cat); err != nil {
			http.Error(w, fmt.Sprintf("保存服务分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "add", cat.ID, cat.Name,
			fmt.Sprintf("探测规则: %s, 备注: %s", cat.DetectPattern, cat.Remark),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cat)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleCategoryItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	catID := strings.TrimPrefix(r.URL.Path, "/api/categories/")
	if catID == "" {
		http.Error(w, "缺少分类 ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cat, err := s.store.GetCategory(catID)
		if err != nil || cat == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cat)

	case http.MethodPut:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可修改服务分类", http.StatusForbidden)
			return
		}
		var update model.ComponentCategory
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		existing, err := s.store.GetCategory(catID)
		if err != nil || existing == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}

		update.Name = strings.TrimSpace(update.Name)
		if update.Name == "" {
			http.Error(w, "分类名称不能为空", http.StatusBadRequest)
			return
		}

		if existing.IsBuiltin {
			// 内置 Generic 分类不允许更名
			if !strings.EqualFold(update.Name, existing.Name) {
				http.Error(w, "内置 Generic 基础分类不可更改名称", http.StatusBadRequest)
				return
			}
		} else {
			if strings.EqualFold(update.Name, "ALL") || strings.EqualFold(update.Name, "Generic") {
				http.Error(w, "不可更名为保留关键字 ALL 或 Generic", http.StatusBadRequest)
				return
			}
			// 校验更名冲突
			if !strings.EqualFold(update.Name, existing.Name) {
				dup, _ := s.store.GetCategoryByName(update.Name)
				if dup != nil && dup.ID != existing.ID {
					http.Error(w, fmt.Sprintf("已存在相同名称的服务分类: %s", update.Name), http.StatusBadRequest)
					return
				}
			}
			existing.Name = update.Name
		}

		existing.Remark = strings.TrimSpace(update.Remark)
		existing.DetectPattern = strings.TrimSpace(update.DetectPattern)
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveCategory(existing); err != nil {
			http.Error(w, fmt.Sprintf("更新服务分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "update", existing.ID, existing.Name,
			fmt.Sprintf("探测规则: %s, 备注: %s", existing.DetectPattern, existing.Remark),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可删除服务分类", http.StatusForbidden)
			return
		}
		existing, err := s.store.GetCategory(catID)
		if err != nil || existing == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}
		if existing.IsBuiltin || strings.EqualFold(existing.Name, "Generic") || catID == "cat_generic" {
			http.Error(w, "内置通用 Generic 分类受系统保护，不可删除", http.StatusBadRequest)
			return
		}
		if err := s.store.DeleteCategory(catID); err != nil {
			http.Error(w, fmt.Sprintf("删除分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "delete", catID, existing.Name,
			"删除服务分类", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// validateAndNormalizeRuleCategories 验证规则的适用服务类型（支持逗号分隔多选），必须为分类管理中定义的分类或 ALL
func (s *Server) validateAndNormalizeRuleCategories(rawStorage string, isNoise bool) (string, error) {
	validCats, err := s.store.ListCategories()
	if err != nil {
		return "", err
	}
	validCatMap := make(map[string]string)
	for _, c := range validCats {
		validCatMap[strings.ToLower(c.Name)] = c.Name
	}

	parts := strings.FieldsFunc(rawStorage, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	})

	var canonicalList []string
	seen := make(map[string]bool)
	hasAll := false

	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		if strings.EqualFold(name, "ALL") || name == "*" {
			hasAll = true
			continue
		}
		canonical, ok := validCatMap[strings.ToLower(name)]
		if !ok {
			if isNoise {
				return "", fmt.Errorf("服务类型 [%s] 未在服务分类管理中定义，只能选择“服务分类管理”定义的分类或选择 ALL", name)
			}
			return "", fmt.Errorf("服务类型 [%s] 未在服务分类管理中定义，只能选择“服务分类管理”定义的分类", name)
		}
		if !seen[canonical] {
			seen[canonical] = true
			canonicalList = append(canonicalList, canonical)
		}
	}

	if isNoise {
		if hasAll || len(canonicalList) == 0 {
			return "ALL", nil
		}
		return strings.Join(canonicalList, ", "), nil
	}

	// 故障匹配规则
	if hasAll {
		return "ALL", nil
	}
	if len(canonicalList) == 0 {
		return "Generic", nil
	}
	return strings.Join(canonicalList, ", "), nil
}

// sameRuleCategories 检查两个分类字符串是否等价 (忽略顺序和大小写)
func sameRuleCategories(a, b string) bool {
	partsA := splitCategoryParts(a)
	partsB := splitCategoryParts(b)
	if len(partsA) != len(partsB) {
		return false
	}
	setA := make(map[string]bool)
	for _, p := range partsA {
		setA[strings.ToLower(p)] = true
	}
	for _, p := range partsB {
		if !setA[strings.ToLower(p)] {
			return false
		}
	}
	return true
}

// noiseCategoriesOverlap 检查两个误报抑制分类字符串是否重叠 (或任一包含 ALL)
func noiseCategoriesOverlap(a, b string) bool {
	partsA := splitCategoryParts(a)
	partsB := splitCategoryParts(b)
	for _, pa := range partsA {
		if strings.EqualFold(pa, "ALL") || pa == "*" {
			return true
		}
	}
	for _, pb := range partsB {
		if strings.EqualFold(pb, "ALL") || pb == "*" {
			return true
		}
	}
	for _, pa := range partsA {
		for _, pb := range partsB {
			if strings.EqualFold(pa, pb) {
				return true
			}
		}
	}
	return false
}

func splitCategoryParts(s string) []string {
	var res []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	}) {
		p = strings.TrimSpace(p)
		if p != "" {
			res = append(res, p)
		}
	}
	return res
}

// ================= 规则管理与诊断报告 =================

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		if !currentUser.HasPermission(model.PermRuleView) {
			http.Error(w, "缺少查询规则权限 (rule:view)", http.StatusForbidden)
			return
		}
		ruleList, err := s.store.ListRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ruleList)

	case http.MethodPost:
		if !currentUser.HasPermission(model.PermRuleAdd) {
			http.Error(w, "缺少增加规则权限 (rule:add)", http.StatusForbidden)
			return
		}
		var rule model.Rule
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule.Name = strings.TrimSpace(rule.Name)
		rule.Pattern = strings.TrimSpace(rule.Pattern)
		rule.FilePathPattern = strings.TrimSpace(rule.FilePathPattern)
		if rule.Name == "" || rule.Pattern == "" {
			http.Error(w, "规则名称与匹配表达式不能为空", http.StatusBadRequest)
			return
		}

		normStorage, err := s.validateAndNormalizeRuleCategories(rule.StorageType, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule.StorageType = normStorage

		if rule.Severity == "" {
			rule.Severity = model.SeverityCritical
		}

		// 检查重复规则拦截 (按名称或按特征+组件+文件范围)
		existingRules, err := s.store.ListRules()
		if err == nil {
			for _, er := range existingRules {
				if strings.EqualFold(strings.TrimSpace(er.Name), rule.Name) {
					http.Error(w, fmt.Sprintf("已存在相同名称的规则: %s", er.Name), http.StatusBadRequest)
					return
				}
				if strings.TrimSpace(er.Pattern) == rule.Pattern &&
					sameRuleCategories(er.StorageType, rule.StorageType) &&
					strings.TrimSpace(er.FilePathPattern) == rule.FilePathPattern {
					http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的规则: %s", er.Name), http.StatusBadRequest)
					return
				}
			}
		}

		if rule.Layer <= 0 || rule.Role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(rule.Name, rule.Pattern, rule.StorageType, rule.Description)
			if rule.Layer <= 0 {
				rule.Layer = inferredLayer
			}
			if rule.Role == "" {
				rule.Role = inferredRole
			}
		}
		rule.ID = fmt.Sprintf("rule_custom_%d", time.Now().UnixNano())
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()
		if err := s.store.SaveRule(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "故障规则", "新增规则", rule.ID,
			fmt.Sprintf("新增规则 %s (特征: %s)", rule.Name, rule.Pattern),
			fmt.Sprintf("组件: %s, 级别: %s, 分层: L%d", rule.StorageType, rule.Severity, rule.Layer),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRuleItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	ruleID := strings.TrimPrefix(r.URL.Path, "/api/rules/")

	switch r.Method {
	case http.MethodPut:
		if !currentUser.HasPermission(model.PermRuleEdit) {
			http.Error(w, "缺少修改规则权限 (rule:edit)", http.StatusForbidden)
			return
		}
		var req model.Rule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule, err := s.store.GetRule(ruleID)
		if err != nil {
			http.Error(w, "Rule not found", http.StatusNotFound)
			return
		}
		reqName := strings.TrimSpace(req.Name)
		reqPattern := strings.TrimSpace(req.Pattern)
		reqStorage := strings.TrimSpace(req.StorageType)
		reqFilePath := strings.TrimSpace(req.FilePathPattern)
		if reqName == "" || reqPattern == "" {
			http.Error(w, "规则名称与匹配表达式不能为空", http.StatusBadRequest)
			return
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(req.StorageType, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reqStorage = normStorage

		// 检查修改后的规则是否与其他已有规则冲突拦截
		existingRules, _ := s.store.ListRules()
		for _, er := range existingRules {
			if er.ID == ruleID {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(er.Name), reqName) {
				http.Error(w, fmt.Sprintf("已存在相同名称的规则: %s", er.Name), http.StatusBadRequest)
				return
			}
			if strings.TrimSpace(er.Pattern) == reqPattern &&
				sameRuleCategories(er.StorageType, reqStorage) &&
				strings.TrimSpace(er.FilePathPattern) == reqFilePath {
				http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的规则: %s", er.Name), http.StatusBadRequest)
				return
			}
		}

		rule.Name = reqName
		rule.StorageType = reqStorage
		rule.Severity = req.Severity
		rule.Pattern = reqPattern
		rule.IsRegex = req.IsRegex
		rule.FilePathPattern = reqFilePath
		rule.Description = req.Description
		rule.Suggestion = req.Suggestion
		rule.ValueMapping = req.ValueMapping
		rule.Enabled = req.Enabled
		if req.Layer <= 0 || req.Role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(reqName, reqPattern, reqStorage, req.Description)
			if req.Layer <= 0 {
				req.Layer = inferredLayer
			}
			if req.Role == "" {
				req.Role = inferredRole
			}
		}
		rule.Layer = req.Layer
		rule.Role = req.Role
		rule.Suppresses = req.Suppresses
		rule.UpdatedAt = time.Now()
		_ = s.store.SaveRule(rule)

		s.RecordAuditLog(r, currentUser, "故障规则", "修改规则", rule.ID,
			fmt.Sprintf("修改规则 %s (特征: %s)", rule.Name, rule.Pattern),
			fmt.Sprintf("启用: %v, 组件: %s, 级别: %s, 分层: L%d", rule.Enabled, rule.StorageType, rule.Severity, rule.Layer),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodPatch:
		if !currentUser.HasPermission(model.PermRuleEdit) {
			http.Error(w, "缺少修改规则权限 (rule:edit)", http.StatusForbidden)
			return
		}
		var patchReq struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patchReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule, err := s.store.GetRule(ruleID)
		if err != nil {
			http.Error(w, "Rule not found", http.StatusNotFound)
			return
		}
		if patchReq.Enabled != nil {
			rule.Enabled = *patchReq.Enabled
		}
		rule.UpdatedAt = time.Now()
		_ = s.store.SaveRule(rule)

		s.RecordAuditLog(r, currentUser, "故障规则", "修改规则", rule.ID,
			fmt.Sprintf("切换规则 %s 启用状态为 %v", rule.Name, rule.Enabled),
			"", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodDelete:
		if !currentUser.HasPermission(model.PermRuleDelete) {
			http.Error(w, "缺少删除规则权限 (rule:delete)", http.StatusForbidden)
			return
		}
		_ = s.store.DeleteRule(ruleID)

		s.RecordAuditLog(r, currentUser, "故障规则", "删除规则", ruleID,
			fmt.Sprintf("删除规则 %s", ruleID),
			"", "success", "", 0)

		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleExportRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleExport) && !currentUser.HasPermission(model.PermRuleView) {
		http.Error(w, "缺少导出规则权限 (rule:export)", http.StatusForbidden)
		return
	}

	ruleList, err := s.store.ListRules()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"rules.json\"")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(ruleList)
		return
	}

	// 默认导出 CSV 格式，带 UTF-8 BOM 以兼容 Excel
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"fault_rules.csv\"")
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{
		"name",
		"storage_type",
		"severity",
		"pattern",
		"is_regex",
		"file_path_pattern",
		"description",
		"suggestion",
		"enabled",
		"value_mapping",
		"layer",
		"role",
	})

	// 1. 若当前不存在规则，导出示例数据
	if len(ruleList) == 0 {
		examples := [][]string{
			{"分布式服务节点异常下线或退出", "ClusterNode", "CRITICAL", `node\.\d+ down|failed to start service`, "true", "service.*\\.log", "服务守护进程异常下线或崩溃退出", "排查对应节点系统资源负荷与内存 OOM 记录", "true", "", "3", "origin"},
			{"集群服务代理丢失心跳", "ServiceBroker", "FATAL", "Broker: Lost heartbeat from node", "false", "broker.*\\.log", "工作节点失联超过心跳容忍阈值", "检查网络连通性及对应节点宿主机负荷", "true", "", "3", "origin"},
			{"分布式数据库实例 I/O 挂起", "DistributedDB", "CRITICAL", "node timeout|instance not found", "true", "db-instance.*\\.log", "数据实例离线或底层读写挂起", "检查磁盘与存储卷健康状态与读写响应", "true", "", "1", "origin"},
			{"通用系统底层硬件 I/O 错误码", "Generic", "FATAL", `Buffer I/O error on dev (\w+), code (0x\w+)`, "true", "kern.log", "操作系统检测到块设备 $1 硬件错误: $map2 ($2)", "检查节点底层设备状态并排查故障", "true", `{"0x15":"链路超时重置","0x20":"坏道ECC无法恢复"}`, "1", "origin"},
		}
		for _, ex := range examples {
			_ = writer.Write(ex)
		}
		return
	}

	// 2. 存在规则则导出所有规则
	for _, rule := range ruleList {
		if rule == nil {
			continue
		}
		isRegexStr := "false"
		if rule.IsRegex {
			isRegexStr = "true"
		}
		enabledStr := "true"
		if !rule.Enabled {
			enabledStr = "false"
		}
		mappingStr := ""
		if len(rule.ValueMapping) > 0 {
			if b, err := json.Marshal(rule.ValueMapping); err == nil {
				mappingStr = string(b)
			}
		}
		layerVal := rule.Layer
		roleVal := rule.Role
		if layerVal <= 0 || roleVal == "" {
			il, ir := model.InferRuleLayerAndRole(rule.Name, rule.Pattern, rule.StorageType, rule.Description)
			if layerVal <= 0 {
				layerVal = il
			}
			if roleVal == "" {
				roleVal = ir
			}
		}
		_ = writer.Write([]string{
			rule.Name,
			rule.StorageType,
			rule.Severity,
			rule.Pattern,
			isRegexStr,
			rule.FilePathPattern,
			rule.Description,
			rule.Suggestion,
			enabledStr,
			mappingStr,
			strconv.Itoa(layerVal),
			roleVal,
		})
	}
}

// decodeToUTF8 自动检测并转换文件字节流为 UTF-8 编码
// 深度兼容 Windows 环境：自动转换 GBK / GB18030 / CP936（Windows Excel 默认 ANSI 编码），支持 UTF-16 LE/BE（含或不含 BOM）与 UTF-8 BOM
func decodeToUTF8(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}

	// 1. 检查 UTF-16 LE BOM (0xFF, 0xFE)
	if bytes.HasPrefix(raw, []byte{0xFF, 0xFE}) {
		b := raw[2:]
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = uint16(b[2*i]) | (uint16(b[2*i+1]) << 8)
		}
		return []byte(string(utf16.Decode(u16)))
	}

	// 2. 检查 UTF-16 BE BOM (0xFE, 0xFF)
	if bytes.HasPrefix(raw, []byte{0xFE, 0xFF}) {
		b := raw[2:]
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = (uint16(b[2*i]) << 8) | uint16(b[2*i+1])
		}
		return []byte(string(utf16.Decode(u16)))
	}

	// 3. 检查无 BOM 的 UTF-16 LE (如 ASCII 字符高字节为 0x00)
	if len(raw) >= 4 && raw[1] == 0x00 && raw[3] == 0x00 {
		b := raw
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = uint16(b[2*i]) | (uint16(b[2*i+1]) << 8)
		}
		decoded := []byte(string(utf16.Decode(u16)))
		if utf8.Valid(decoded) {
			return decoded
		}
	}

	// 4. 去除常见的 UTF-8 BOM
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	// 5. 判断是否已经是合法的 UTF-8 编码
	if utf8.Valid(raw) {
		return raw
	}

	// 6. 如果不是合法 UTF-8，针对 Windows 环境默认 ANSI 保存（如 Excel CSV 默认保存为 GBK/GB18030/CP936），自动转码为 UTF-8
	if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decoded) {
		return decoded
	}
	if decodedGBK, err := simplifiedchinese.GBK.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decodedGBK) {
		return decodedGBK
	}

	return raw
}

// parseRulesFromBytes 从二进制字节流解析规则（自适应 Windows GBK/GB18030/CP936、UTF-16、UTF-8 BOM、CSV/TSV/JSON 格式、多别名表头及无头表格）
func parseRulesFromBytes(raw []byte, filenameHint string) ([]model.Rule, error) {
	// 自动适配 Windows 编码 (GBK/GB18030/UTF-16/UTF-8 BOM) 转为标准 UTF-8
	raw = decodeToUTF8(raw)

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("文件内容为空")
	}

	lowerHint := strings.ToLower(filenameHint)
	isExplicitJSON := strings.HasSuffix(lowerHint, ".json")
	isExplicitCSV := strings.HasSuffix(lowerHint, ".csv") || strings.HasSuffix(lowerHint, ".tsv")
	looksLikeJSON := bytes.HasPrefix(trimmed, []byte("[")) || bytes.HasPrefix(trimmed, []byte("{"))

	// 优先根据内容形态或扩展名判定 JSON
	if (looksLikeJSON && !isExplicitCSV) || isExplicitJSON {
		var rules []model.Rule
		if err := json.Unmarshal(trimmed, &rules); err == nil && len(rules) > 0 {
			for i := range rules {
				if rules[i].Layer <= 0 || rules[i].Role == "" {
					il, ir := model.InferRuleLayerAndRole(rules[i].Name, rules[i].Pattern, rules[i].StorageType, rules[i].Description)
					if rules[i].Layer <= 0 {
						rules[i].Layer = il
					}
					if rules[i].Role == "" {
						rules[i].Role = ir
					}
				}
			}
			return rules, nil
		}

		// 尝试各种包装对象格式: {"rules": [...]}, {"data": [...]}, {"items": [...]}, {"list": [...]}, {"rule_list": [...]}, {"ruleList": [...]}
		var objWrapper map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &objWrapper); err == nil {
			for _, key := range []string{"rules", "data", "items", "list", "rule_list", "ruleList", "Rules", "Data", "Items", "List"} {
				if rawList, exists := objWrapper[key]; exists {
					var subRules []model.Rule
					if err := json.Unmarshal(rawList, &subRules); err == nil && len(subRules) > 0 {
						return subRules, nil
					}
				}
			}
			// 支持嵌套二层: {"code": 200, "data": {"rules": [...]}}
			if dataRaw, ok := objWrapper["data"]; ok {
				var innerWrapper map[string]json.RawMessage
				if err := json.Unmarshal(dataRaw, &innerWrapper); err == nil {
					for _, key := range []string{"rules", "items", "list", "rule_list", "ruleList", "Rules"} {
						if subRaw, exists := innerWrapper[key]; exists {
							var subRules []model.Rule
							if err := json.Unmarshal(subRaw, &subRules); err == nil && len(subRules) > 0 {
								return subRules, nil
							}
						}
					}
				}
			}
		}

		// 如果明确是 JSON 文件，但解析失败则返回具体错误
		if isExplicitJSON {
			return nil, fmt.Errorf("无法解析规则 JSON 数据: 格式不符合规范")
		}
	}

	// 否则作为 CSV / TSV 进行解析
	// 嗅探分隔符
	firstLine := string(trimmed)
	if idx := strings.IndexAny(firstLine, "\r\n"); idx != -1 {
		firstLine = firstLine[:idx]
	}
	var delimiter rune = ','
	if strings.Contains(firstLine, "\t") && !strings.Contains(firstLine, ",") {
		delimiter = '\t'
	} else if strings.Contains(firstLine, ";") && !strings.Contains(firstLine, ",") {
		delimiter = ';'
	}

	reader := csv.NewReader(bytes.NewReader(trimmed))
	reader.Comma = delimiter
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	records, err := reader.ReadAll()
	if err != nil {
		// 若因逗号解析失败且未尝试过分号，则退化尝试分号
		if delimiter == ',' && strings.Contains(string(trimmed), ";") {
			r2 := csv.NewReader(bytes.NewReader(trimmed))
			r2.Comma = ';'
			r2.FieldsPerRecord = -1
			r2.LazyQuotes = true
			if rec2, err2 := r2.ReadAll(); err2 == nil && len(rec2) > 0 {
				records = rec2
				err = nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("解析规则 CSV 文件失败: %v", err)
		}
	}

	if len(records) == 0 {
		return nil, fmt.Errorf("CSV 内容为空")
	}

	// 清洗表头
	cleanStr := func(s string) string {
		s = strings.TrimPrefix(s, "\ufeff")
		return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
	}

	headerRow := records[0]
	colMap := make(map[string]int)
	for i, h := range headerRow {
		colMap[cleanStr(h)] = i
	}

	hasHeaderCol := func(names ...string) bool {
		for _, n := range names {
			if _, ok := colMap[cleanStr(n)]; ok {
				return true
			}
		}
		return false
	}

	isHeaderPresent := hasHeaderCol("name", "规则名称", "名称", "pattern", "匹配特征", "特征")

	var dataRows [][]string
	if isHeaderPresent {
		dataRows = records[1:]
	} else {
		// 无表头，按标准列顺序映射
		dataRows = records
		colMap["name"] = 0
		colMap["storage_type"] = 1
		colMap["severity"] = 2
		colMap["pattern"] = 3
		colMap["is_regex"] = 4
		colMap["file_path_pattern"] = 5
		colMap["description"] = 6
		colMap["suggestion"] = 7
		colMap["enabled"] = 8
		colMap["value_mapping"] = 9
	}

	getCol := func(row []string, names ...string) string {
		for _, name := range names {
			if idx, ok := colMap[cleanStr(name)]; ok && idx < len(row) {
				v := strings.TrimSpace(row[idx])
				if v != "" {
					return v
				}
			}
		}
		return ""
	}

	now := time.Now()
	var importedRules []model.Rule
	for _, row := range dataRows {
		name := getCol(row, "name", "规则名称", "名称", "rulename", "rule_name", "title", "标题", "规则名")
		pattern := getCol(row, "pattern", "匹配特征", "特征", "特征内容", "匹配内容", "正则表达式", "正则", "keyword", "keywords", "match", "expr", "expression")

		// 容错降级：若未按列名匹配到，但列数量充足，尝试位置匹配
		if name == "" && len(row) > 0 {
			name = strings.TrimSpace(row[0])
		}
		if pattern == "" {
			if len(row) > 3 {
				pattern = strings.TrimSpace(row[3])
			} else if len(row) > 1 {
				pattern = strings.TrimSpace(row[1])
			}
		}

		// 检查是否全空行
		allBlank := true
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				allBlank = false
				break
			}
		}
		if allBlank {
			continue
		}

		// 忽略注释行
		if strings.HasPrefix(strings.TrimSpace(name), "#") || strings.HasPrefix(strings.TrimSpace(name), "//") {
			continue
		}

		isRegexStr := strings.ToLower(getCol(row, "is_regex", "是否正则", "类型", "isregex", "regex", "is_re"))
		isRegex := isRegexStr == "true" || strings.Contains(isRegexStr, "正则")
		enabledStr := strings.ToLower(getCol(row, "enabled", "状态", "启用", "enable", "is_enabled", "是否启用"))
		enabled := enabledStr != "false" && !strings.Contains(enabledStr, "禁用")
		storageType := getCol(row, "storage_type", "服务类型", "服务分类", "服务", "组件类型", "组件", "分类", "组件分类", "category", "component", "storagetype", "type")
		if storageType == "" {
			storageType = "Generic"
		}
		severity := strings.ToUpper(getCol(row, "severity", "严重级别", "级别", "level", "severity_level", "等级"))
		if severity == "" {
			severity = model.SeverityCritical
		}
		mappingStr := getCol(row, "value_mapping", "valuemapping", "mapping", "value_map", "捕获映射", "映射字典", "正则表达式捕获映射字典", "捕获映射字典", "valuemappings", "mappings")
		valMapping := model.ParseValueMapping(mappingStr)

		rawLayer := getCol(row, "layer", "架构分层", "分层", "层级", "架构层", "技术分层")
		rawRole := strings.ToLower(getCol(row, "role", "规则角色", "角色", "性质", "类型角色"))
		layer := model.NormalizeLayer(rawLayer, 0)
		role := rawRole
		if role != model.RuleRoleOrigin && role != model.RuleRoleSymptom {
			role = ""
		}
		if layer <= 0 || role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(name, pattern, storageType, getCol(row, "description", "故障描述", "描述"))
			if layer <= 0 {
				layer = inferredLayer
			}
			if role == "" {
				role = inferredRole
			}
		}

		importedRules = append(importedRules, model.Rule{
			ID:              fmt.Sprintf("rule_%d", time.Now().UnixNano()),
			Name:            name,
			StorageType:     storageType,
			Severity:        severity,
			Pattern:         pattern,
			IsRegex:         isRegex,
			FilePathPattern: getCol(row, "file_path_pattern", "作用文件", "路径", "path", "filepath", "file_pattern", "filepattern", "文件路径", "文件", "target_file", "files"),
			Description:     getCol(row, "description", "故障描述", "描述", "desc", "详情", "说明"),
			Suggestion:      getCol(row, "suggestion", "建议", "处置建议", "排查建议", "解决建议", "solution", "advice", "处置方案"),
			ValueMapping:    valMapping,
			Layer:           layer,
			Role:            role,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		})
	}

	return importedRules, nil
}

func (s *Server) handleImportRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleImport) && !currentUser.HasPermission(model.PermRuleAdd) {
		http.Error(w, "缺少导入规则权限 (rule:import)", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var content []byte
	filename := ""

	// 检查是否为 multipart 上传
	if strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "读取上传文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()
		if header != nil {
			filename = header.Filename
		}
		content, err = io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取上传规则文件内容失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		// 普通请求体
		var err error
		content, err = io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取规则请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	importedRules, err := parseRulesFromBytes(content, filename)
	if err != nil {
		http.Error(w, "解析规则文件失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	if len(importedRules) == 0 {
		http.Error(w, "导入的规则列表为空，未能识别到有效规则（请检查文件内容或表头是否包含 规则名称/name 与 匹配特征/pattern）", http.StatusBadRequest)
		return
	}

	existingRules, _ := s.store.ListRules()
	nameMap := make(map[string]*model.Rule)
	idMap := make(map[string]*model.Rule)
	sigMap := make(map[string]*model.Rule)
	for _, er := range existingRules {
		if er.ID != "" {
			idMap[er.ID] = er
		}
		nameKey := strings.ToLower(strings.TrimSpace(er.Name))
		if nameKey != "" {
			nameMap[nameKey] = er
		}
		st := strings.ToLower(strings.TrimSpace(er.StorageType))
		if st == "" {
			st = "generic"
		}
		sigKey := strings.TrimSpace(er.Pattern) + "###" + st + "###" + strings.TrimSpace(er.FilePathPattern)
		sigMap[sigKey] = er
	}

	addedCount := 0
	updatedCount := 0
	skippedCount := 0

	// 1. 深度校验导入规则的字段合法性（服务类型、规则名称、匹配特征、正则表达式、严重级别等）
	type validatedRule struct {
		rule        model.Rule
		normStorage string
		normSev     string
	}
	var validatedList []validatedRule

	for idx, ir := range importedRules {
		irName := strings.TrimSpace(ir.Name)
		irPattern := strings.TrimSpace(ir.Pattern)

		if irName == "" {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则缺少必填字段【规则名称/name】", idx+1), http.StatusBadRequest)
			return
		}
		if len(irName) > 256 {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】名称过长（最大 256 字符）", idx+1, irName), http.StatusBadRequest)
			return
		}

		if irPattern == "" {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】缺少必填字段【匹配特征/pattern】", idx+1, irName), http.StatusBadRequest)
			return
		}

		// 正则表达式有效性校验
		if ir.IsRegex {
			if _, err := regexp.Compile(irPattern); err != nil {
				http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的正则表达式不合法: %v", idx+1, irName, err), http.StatusBadRequest)
				return
			}
		}

		// 服务类型合法性校验 (必须存在于服务分类管理中，支持 ALL 或逗号分隔多选)
		normStorage, err := s.validateAndNormalizeRuleCategories(ir.StorageType, false)
		if err != nil {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】服务类型不合法: %v", idx+1, irName, err), http.StatusBadRequest)
			return
		}

		// 严重级别校验 (FATAL, CRITICAL, WARNING, INFO)
		rawSev := strings.TrimSpace(ir.Severity)
		var severity string
		if rawSev == "" {
			severity = model.SeverityCritical
		} else {
			switch strings.ToUpper(rawSev) {
			case "FATAL", "PANIC", "EMERGENCY":
				severity = model.SeverityFatal
			case "CRITICAL", "ERROR", "ERR", "HIGH":
				severity = model.SeverityCritical
			case "WARNING", "WARN", "MEDIUM", "MED":
				severity = model.SeverityWarning
			case "INFO", "NOTICE", "DEBUG", "LOW":
				severity = model.SeverityInfo
			default:
				http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的严重级别 [%s] 不合法，有效取值为: FATAL, CRITICAL, WARNING, INFO", idx+1, irName, rawSev), http.StatusBadRequest)
				return
			}
		}

		// 作用文件路径通配符语法校验
		fp := strings.TrimSpace(ir.FilePathPattern)
		if fp != "" && fp != "*" {
			for _, part := range strings.Split(fp, ",") {
				p := strings.TrimSpace(part)
				if p != "" {
					if _, err := filepath.Match(p, "test.log"); err != nil {
						http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的作用文件路径通配符 [%s] 语法不合法: %v", idx+1, irName, p, err), http.StatusBadRequest)
						return
					}
				}
			}
		}

		validatedList = append(validatedList, validatedRule{
			rule:        ir,
			normStorage: normStorage,
			normSev:     severity,
		})
	}

	for _, vr := range validatedList {
		ir := vr.rule
		irName := strings.TrimSpace(ir.Name)
		irPattern := strings.TrimSpace(ir.Pattern)
		storageType := vr.normStorage
		severity := vr.normSev
		filePathPattern := strings.TrimSpace(ir.FilePathPattern)

		nameKey := strings.ToLower(irName)
		sigKey := irPattern + "###" + strings.ToLower(storageType) + "###" + filePathPattern

		var targetRule *model.Rule
		if ir.ID != "" && idMap[ir.ID] != nil {
			targetRule = idMap[ir.ID]
		} else if nameMap[nameKey] != nil {
			targetRule = nameMap[nameKey]
		} else if sigMap[sigKey] != nil {
			targetRule = sigMap[sigKey]
		}

		if targetRule != nil {
			// 检查是否与已有规则完全相同（完全相同则去重跳过，不重复新增或冗余更新）
			sameMapping := len(targetRule.ValueMapping) == len(ir.ValueMapping)
			if sameMapping && len(targetRule.ValueMapping) > 0 {
				for k, v := range ir.ValueMapping {
					if targetRule.ValueMapping[k] != v {
						sameMapping = false
						break
					}
				}
			}
			if targetRule.Name == irName &&
				strings.EqualFold(targetRule.StorageType, storageType) &&
				targetRule.Severity == severity &&
				targetRule.Pattern == irPattern &&
				targetRule.IsRegex == ir.IsRegex &&
				targetRule.FilePathPattern == filePathPattern &&
				strings.TrimSpace(targetRule.Description) == strings.TrimSpace(ir.Description) &&
				strings.TrimSpace(targetRule.Suggestion) == strings.TrimSpace(ir.Suggestion) &&
				targetRule.Enabled == ir.Enabled &&
				sameMapping {
				skippedCount++
				continue
			}

			// 存在差异则执行更新合并
			targetRule.Name = irName
			targetRule.StorageType = storageType
			targetRule.Severity = severity
			targetRule.Pattern = irPattern
			targetRule.IsRegex = ir.IsRegex
			targetRule.FilePathPattern = filePathPattern
			targetRule.Description = ir.Description
			targetRule.Suggestion = ir.Suggestion
			targetRule.ValueMapping = ir.ValueMapping
			if ir.Layer > 0 {
				targetRule.Layer = ir.Layer
			}
			if ir.Role != "" {
				targetRule.Role = ir.Role
			}
			targetRule.Enabled = ir.Enabled
			targetRule.UpdatedAt = time.Now()

			_ = s.store.SaveRule(targetRule)
			updatedCount++
			nameMap[nameKey] = targetRule
			idMap[targetRule.ID] = targetRule
			sigMap[sigKey] = targetRule
		} else {
			// 新增规则
			newID := fmt.Sprintf("rule_custom_%d_%d", time.Now().UnixNano(), addedCount)
			if ir.ID != "" {
				newID = ir.ID
			}
			now := time.Now()
			ruleLayer := ir.Layer
			ruleRole := ir.Role
			if ruleLayer <= 0 || ruleRole == "" {
				il, irRole := model.InferRuleLayerAndRole(irName, irPattern, storageType, ir.Description)
				if ruleLayer <= 0 {
					ruleLayer = il
				}
				if ruleRole == "" {
					ruleRole = irRole
				}
			}
			newRule := &model.Rule{
				ID:              newID,
				Name:            irName,
				StorageType:     storageType,
				Severity:        severity,
				Pattern:         irPattern,
				IsRegex:         ir.IsRegex,
				FilePathPattern: filePathPattern,
				Description:     ir.Description,
				Suggestion:      ir.Suggestion,
				ValueMapping:    ir.ValueMapping,
				Layer:           ruleLayer,
				Role:            ruleRole,
				Enabled:         ir.Enabled,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			_ = s.store.SaveRule(newRule)
			addedCount++
			nameMap[nameKey] = newRule
			idMap[newRule.ID] = newRule
			sigMap[sigKey] = newRule
		}
	}

	s.RecordAuditLog(r, currentUser, "rule", "import", "batch", filename,
		fmt.Sprintf("导入规则完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", addedCount, updatedCount, skippedCount),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": fmt.Sprintf("规则导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条规则", addedCount, updatedCount, skippedCount),
		"added":   addedCount,
		"updated": updatedCount,
		"skipped": skippedCount,
	})
}

func (s *Server) handleResetDefaultRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleEdit) {
		http.Error(w, "缺少恢复预设规则权限 (rule:edit)", http.StatusForbidden)
		return
	}
	// 清理已废弃的旧预置规则 (仅保留 Generic 通用规则)
	if existingRules, err := s.store.ListRules(); err == nil {
		for _, er := range existingRules {
			if strings.EqualFold(er.StorageType, "DistributedSystem") ||
				strings.EqualFold(er.StorageType, "Ceph") ||
				strings.EqualFold(er.StorageType, "HDFS") ||
				strings.EqualFold(er.StorageType, "MinIO") ||
				strings.EqualFold(er.StorageType, "GlusterFS") ||
				strings.HasPrefix(er.ID, "rule_dist_") ||
				strings.HasPrefix(er.ID, "rule_ceph_") ||
				strings.HasPrefix(er.ID, "rule_hdfs_") ||
				strings.HasPrefix(er.ID, "rule_minio_") {
				_ = s.store.DeleteRule(er.ID)
			}
		}
	}
	for _, rule := range rules.DefaultPresets() {
		_ = s.store.SaveRule(rule)
	}

	s.RecordAuditLog(r, currentUser, "rule", "reset_defaults", "all_preset_rules", "恢复预设规则",
		"清理废弃规则并重新加载系统默认预设规则", "success", "", 0)

	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleReports(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	archiveID := strings.TrimPrefix(r.URL.Path, "/api/reports/")
	archiveID = strings.TrimSuffix(archiveID, "/rediagnose")
	archiveID = strings.TrimSuffix(archiveID, "/diagnose")
	archiveID = strings.TrimSuffix(archiveID, "/re-diagnose")
	archiveID = strings.Trim(archiveID, "/")

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档不存在", http.StatusNotFound)
		return
	}

	isAdmin := currentUser.Role == "admin"
	isOwner := archive.UserID == currentUser.ID

	if currentUser.Role == "guest" {
		shareToken := r.Header.Get("X-Share-Token")
		if shareToken == "" {
			shareToken = r.URL.Query().Get("share")
		}
		if shareToken == "" {
			shareToken = r.URL.Query().Get("token")
		}
		if shareToken == "" {
			shareToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		share, sErr := s.store.GetShareLink(shareToken)
		if sErr != nil || share == nil || share.ArchiveID != archiveID {
			http.Error(w, "分享凭证无效或无权访问此报告", http.StatusForbidden)
			return
		}
	}

	// 支持通过 POST / PUT 请求触发重新诊断并直接返回更新后的报告
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if currentUser.Role == "guest" || (!isAdmin && !isOwner) {
			http.Error(w, "无权对该日志归档包执行重新诊断", http.StatusForbidden)
			return
		}
		report, err := s.ReDiagnoseArchive(archive)
		if err != nil {
			http.Error(w, "重新诊断失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "report", "rediagnose", archive.ID, archive.Filename,
			"重新触发故障诊断", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
		return
	}

	report, err := s.store.GetReport(archiveID)
	if err != nil {
		http.Error(w, "诊断报告生成中或不存在", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

func detectArchiveFormat(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return "tgz"
	case strings.HasSuffix(lower, ".zip"):
		return "zip"
	case strings.HasSuffix(lower, ".7z"):
		return "7z"
	case strings.HasSuffix(lower, ".tar.bz2"):
		return "tar.bz2"
	case strings.HasSuffix(lower, ".tar"):
		return "tar"
	case strings.HasSuffix(lower, ".gz"):
		return "gz"
	case strings.HasSuffix(lower, ".bz2"):
		return "bz2"
	default:
		return "log"
	}
}

// ================= 日志快速分享 API =================

// handleShares POST /api/shares 创建分享凭证
func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式无法创建新的分享链接", http.StatusForbidden)
		return
	}

	var req struct {
		ArchiveID string `json:"archive_id"`
		FilePath  string `json:"file_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.ArchiveID == "" {
		http.Error(w, "archive_id 不能为空", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	tokenBytes := make([]byte, 16)
	_, _ = rand.Read(tokenBytes)
	shareID := fmt.Sprintf("sh_%s", hex.EncodeToString(tokenBytes))

	share := &model.ShareLink{
		ID:        shareID,
		ArchiveID: req.ArchiveID,
		FilePath:  req.FilePath,
		CreatedBy: currentUser.Username,
		CreatedAt: time.Now(),
		ExpiresAt: time.Time{}, // 永久有效
	}

	if err := s.store.SaveShareLink(share); err != nil {
		http.Error(w, "保存分享记录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"share_id":     share.ID,
		"archive_id":   share.ArchiveID,
		"file_path":    share.FilePath,
		"created_by":   share.CreatedBy,
		"created_at":   share.CreatedAt,
		"archive_name": archive.Filename,
	})
}

// handleShareItem GET /api/shares/{id} 获取分享详情
func (s *Server) handleShareItem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	shareID := strings.TrimPrefix(r.URL.Path, "/api/shares/")
	share, err := s.store.GetShareLink(shareID)
	if err != nil {
		http.Error(w, "分享链接不存在或已过期", http.StatusNotFound)
		return
	}

	archive, err := s.store.GetArchive(share.ArchiveID)
	if err != nil {
		http.Error(w, "关联的归档日志已不存在或已删除", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"share_id":     share.ID,
		"archive_id":   share.ArchiveID,
		"file_path":    share.FilePath,
		"created_by":   share.CreatedBy,
		"created_at":   share.CreatedAt,
		"archive":      archive,
	})
}

// ================= 高可用 HA API 处理函数 =================

func (s *Server) handleHAStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	status := s.ha.GetStatus()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) handleHAConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.ha.GetConfig()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfg)
	case http.MethodPost:
		user, err := s.authenticate(r)
		if err != nil || user == nil || user.Role != model.RoleAdmin {
			http.Error(w, "需要管理员权限", http.StatusForbidden)
			return
		}
		var req config.HAConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 持久化到 store
		if err := s.store.SaveHAConfig(&req); err != nil {
			http.Error(w, "持久化保存高可用配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 动态热更新到运行中的 HAManager
		if err := s.ha.UpdateConfig(req); err != nil {
			http.Error(w, "动态更新高可用配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"message": "高可用与网络自检配置已保存并立即热生效",
			"config":  s.ha.GetConfig(),
			"status":  s.ha.GetStatus(),
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleHAHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 验证集群通信 Token
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	res := map[string]interface{}{
		"role":      s.ha.role,
		"mode":      s.ha.mode,
		"node_name": s.cfg.NodeName,
		"timestamp": time.Now().Unix(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Server) handleHASnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	// 1. 获取当前最新 TxID
	txID, err := s.store.CurrentTxID()
	if err == nil {
		etag := fmt.Sprintf(`W/"tx-%d"`, txID)
		w.Header().Set("ETag", etag)
		w.Header().Set("X-DB-TxID", strconv.Itoa(txID))

		// 检查条件请求头 If-None-Match 或 X-Last-TxID
		clientETag := r.Header.Get("If-None-Match")
		clientTxIDStr := r.Header.Get("X-Last-TxID")
		if clientETag == etag || (clientTxIDStr != "" && clientTxIDStr == strconv.Itoa(txID)) {
			// 数据无任何变动，直接返回 304 Not Modified，节省全量网络流与备机 DB 重载开销
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\"analyzer.db.snapshot\"")

	written, err := s.store.ExportSnapshot(w)
	if err != nil {
		log.Printf("[HA Snapshot] 导出快照流失败: %v (已写入 %d 字节)", err, written)
	} else {
		log.Printf("[HA Snapshot] 成功向备节点输出数据库快照流 (大小: %d 字节, TxID: %d)", written, txID)
	}
}

func (s *Server) handleHASwitchover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil || user.Role != model.RoleAdmin {
		http.Error(w, "需要管理员权限", http.StatusForbidden)
		return
	}

	if err := s.ha.Switchover(); err != nil {
		http.Error(w, fmt.Sprintf("主备平滑倒换失败: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "主备平滑倒换成功",
		"status":  s.ha.GetStatus(),
	})
}

func (s *Server) handleHAPromote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	if err := s.ha.PromoteToActive("收到对端平滑倒换请求"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (s *Server) handleHADemote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	if err := s.ha.DemoteToStandby("收到对端平滑倒换请求"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

// ================= 告警系统 API 与节点心跳存活后台巡检 =================

// startNodeHealthAndAlarmMonitor 后台定时巡检 Worker 节点心跳，感知失联并自动触发/消警
func (s *Server) startNodeHealthAndAlarmMonitor(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 仅 Active 管理节点执行集群节点心跳超期告警检测
			if !s.ha.IsActive() {
				continue
			}
			nodes, err := s.store.ListNodes()
			if err != nil {
				continue
			}
			now := time.Now()
			for _, node := range nodes {
				if node.Role == "worker" {
					if node.Status == "online" && now.Sub(node.LastHeartbeat) > 12*time.Second {
						node.Status = "offline"
						_ = s.store.SaveNode(node)

						// 触发/聚合严重告警
						_, _ = s.store.CreateOrAggregateAlarm(&model.Alarm{
							NodeID:    node.ID,
							NodeName:  node.Name,
							NodeIP:    node.IP,
							Component: "worker",
							AlarmType: model.AlarmTypeNodeOffline,
							Severity:  model.SeverityCritical,
							Title:     fmt.Sprintf("业务计算节点 [%s] 离线失联", node.Name),
							Message:   fmt.Sprintf("计算节点 %s (%s:%d) 超过 12 秒未发送心跳，可能已遭遇网络中断、服务器宕机或服务崩溃", node.Name, node.IP, node.Port),
						})
						log.Printf("[告警监控] 检测到计算节点 [%s] 离线失联，已自动生成 CRITICAL 严重告警！", node.Name)
					}
				}
			}
		}
	}
}

// handleAlarmReport 接收业务组件主动上报的异常告警
func (s *Server) handleAlarmReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if token != s.cfg.ClusterToken {
		http.Error(w, "集群通信凭证无效", http.StatusUnauthorized)
		return
	}

	var req model.AlarmReportReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	nodeName := req.NodeID
	nodeIP := r.RemoteAddr
	if n, err := s.store.GetNode(req.NodeID); err == nil && n != nil {
		nodeName = n.Name
		nodeIP = n.IP
	}

	// 自愈消警分支：当 Worker 检查对应故障恢复时，自动将 active 状态的告警流转为 resolved
	if req.Action == "resolve" {
		resolved, err := s.store.ResolveAlarm(req.NodeID, req.AlarmType)
		if err != nil {
			http.Error(w, "自动消警失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if resolved != nil {
			log.Printf("[告警中心] 收到业务组件 [%s] 故障自愈通知: 自动解除告警 [%s] (%s)",
				nodeName, resolved.AlarmType, resolved.Title)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"action":   "resolve",
			"resolved": resolved != nil,
		})
		return
	}

	alarm := &model.Alarm{
		NodeID:    req.NodeID,
		NodeName:  nodeName,
		NodeIP:    nodeIP,
		Component: "worker",
		AlarmType: req.AlarmType,
		Severity:  req.Severity,
		Title:     req.Title,
		Message:   req.Message,
	}

	created, err := s.store.CreateOrAggregateAlarm(alarm)
	if err != nil {
		http.Error(w, "保存告警失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[告警中心] 收到业务组件 [%s] 异常告警: %s (级别: %s, 频次: %d)",
		nodeName, req.Title, req.Severity, created.Count)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"alarm":  created,
	})
}

// handleAlarms 获取告警列表
func (s *Server) handleAlarms(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "请先登录", http.StatusUnauthorized)
		return
	}

	statusFilter := r.URL.Query().Get("status")
	list, err := s.store.ListAlarms(statusFilter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []*model.Alarm{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

// handleAlarmSummary 获取告警全局指标统计 (未恢复数及各级别统计)
func (s *Server) handleAlarmSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "请先登录", http.StatusUnauthorized)
		return
	}
	sum := s.store.GetAlarmSummary()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sum)
}

// handleClearResolvedAlarms 一键清空已恢复告警
func (s *Server) handleClearResolvedAlarms(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil || user.Role != model.RoleAdmin {
		http.Error(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	count, err := s.store.ClearResolvedAlarms()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.RecordAuditLog(r, user, "alarm", "clear_resolved", "all_resolved", "已恢复告警",
		fmt.Sprintf("清理历史已恢复告警 %d 条", count), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": fmt.Sprintf("已成功清理 %d 条已恢复的历史告警", count),
		"count":   count,
	})
}

// handleAlarmItem 单条告警的操作 (确认、标记解决、删除)
func (s *Server) handleAlarmItem(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil || user == nil || user.Role != model.RoleAdmin {
		http.Error(w, "需要管理员权限", http.StatusForbidden)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/alarms/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "缺少告警 ID", http.StatusBadRequest)
		return
	}
	alarmID := parts[0]

	if len(parts) == 2 {
		action := parts[1]
		if action == "ack" && r.Method == http.MethodPost {
			if err := s.store.AcknowledgeAlarm(alarmID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, user, "alarm", "ack", alarmID, "", "确认系统告警", "success", "", 0)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已标记为已确认"})
			return
		} else if action == "resolve" && r.Method == http.MethodPost {
			if err := s.store.ManualResolveAlarm(alarmID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, user, "alarm", "resolve", alarmID, "", "手动解除系统告警", "success", "", 0)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已标记为已解除"})
			return
		}
	}

	if r.Method == http.MethodDelete {
		if err := s.store.DeleteAlarm(alarmID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, user, "alarm", "delete", alarmID, "", "删除系统告警", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已删除"})
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleArchivePin 切换日志包锁定保护状态 (锁定后禁止自动生命周期清理和防误删)
func (s *Server) handleArchivePin(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ArchiveID string `json:"archive_id"`
		Pinned    bool   `json:"pinned"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil {
		http.Error(w, "归档包不存在", http.StatusNotFound)
		return
	}
	if currentUser.Role != model.RoleAdmin && archive.Username != currentUser.Username {
		http.Error(w, "无权修改该日志包的保护状态", http.StatusForbidden)
		return
	}

	updated, err := s.store.SetArchivePinned(req.ArchiveID, req.Pinned)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	pinDesc := "锁定日志包(防自动清理与防误删)"
	if !req.Pinned {
		pinDesc = "解除日志包锁定保护"
	}
	s.RecordAuditLog(r, currentUser, "archive", "pin", archive.ID, archive.Filename, pinDesc, "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(updated)
}

// handleRetentionSettings 读取与保存日志生命周期与磁盘高水位自愈配置
func (s *Server) handleRetentionSettings(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method == http.MethodGet {
		cfg, err := s.store.GetRetentionConfig()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfg)
		return
	}

	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可修改容量与生命周期配置", http.StatusForbidden)
			return
		}
		var newCfg model.RetentionConfig
		if err := json.NewDecoder(r.Body).Decode(&newCfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if newCfg.RetentionDays < 0 {
			newCfg.RetentionDays = 0
		}
		if newCfg.HighWatermarkPercent <= 0 || newCfg.HighWatermarkPercent > 100 {
			newCfg.HighWatermarkPercent = 85
		}
		if newCfg.EmergencyWatermarkPercent <= 0 || newCfg.EmergencyWatermarkPercent > 100 {
			newCfg.EmergencyWatermarkPercent = 92
		}
		if newCfg.TargetWatermarkPercent <= 0 || newCfg.TargetWatermarkPercent >= newCfg.EmergencyWatermarkPercent {
			newCfg.TargetWatermarkPercent = 75
		}

		var cleanTags []string
		tagSeen := make(map[string]bool)
		for _, t := range newCfg.ExemptTags {
			t = strings.TrimSpace(t)
			if t != "" && !tagSeen[t] {
				tagSeen[t] = true
				cleanTags = append(cleanTags, t)
			}
		}
		newCfg.ExemptTags = cleanTags

		var cleanPrefixes []string
		prefixSeen := make(map[string]bool)
		for _, p := range newCfg.DefaultMergePrefixes {
			for _, part := range strings.FieldsFunc(p, func(r rune) bool {
				return r == ',' || r == '，' || r == ';' || r == '；'
			}) {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" && !prefixSeen[trimmed] {
					prefixSeen[trimmed] = true
					cleanPrefixes = append(cleanPrefixes, trimmed)
				}
			}
		}
		newCfg.DefaultMergePrefixes = cleanPrefixes

		if err := s.store.SaveRetentionConfig(&newCfg); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "system", "retention_update", "retention_config", "生命周期与高水位配置",
			fmt.Sprintf("保留天数: %d, 高水位: %d%%, 紧急水位: %d%%, 目标水位: %d%%",
				newCfg.RetentionDays, newCfg.HighWatermarkPercent, newCfg.EmergencyWatermarkPercent, newCfg.TargetWatermarkPercent),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(newCfg)
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleSystemBackup 在线无锁热快照导出备份
func (s *Server) handleSystemBackup(w http.ResponseWriter, r *http.Request) {
	// 支持从 Authorization Header 或 URL query ?token=... 鉴权
	token := r.URL.Query().Get("token")
	var currentUser *model.User
	var err error
	if token != "" {
		if u, ok := s.sessions.Load(token); ok {
			currentUser, err = s.store.GetUserByUsername(u.(string))
		}
	}
	if currentUser == nil {
		currentUser, err = s.authenticate(r)
	}
	if err != nil || currentUser == nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅系统管理员可执行数据库热备份导出", http.StatusUnauthorized)
		return
	}

	filename := fmt.Sprintf("analyzer-backup-%s.db", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	if err := s.store.BackupSnapshot(w); err != nil {
		log.Printf("[Backup] 导出数据库热快照异常: %v", err)
		http.Error(w, fmt.Sprintf("备份失败: %v", err), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "system", "backup", "snapshot", filename, "导出系统数据库热快照", "success", "", 0)
}

// handleNodeMaintenance 设置节点维护模式 (Drain / Maintenance Mode)
func (s *Server) handleNodeMaintenance(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可调整节点维护状态", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		NodeID      string `json:"node_id"`
		Maintenance bool   `json:"maintenance"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node, err := s.store.GetNode(req.NodeID)
	if err != nil || node == nil {
		http.Error(w, "目标节点不存在", http.StatusNotFound)
		return
	}

	mDesc := "设置节点维护模式(暂停新任务调度)"
	if req.Maintenance {
		node.Status = "maintenance"
		log.Printf("[Maintenance] 管理员 %s 将节点 %s (%s:%d) 置为维护模式 (Drain: 暂停新日志调度分配)",
			currentUser.Username, node.Name, node.IP, node.Port)
	} else {
		node.Status = "online"
		mDesc = "恢复节点上线(恢复新任务调度)"
		log.Printf("[Maintenance] 管理员 %s 将节点 %s (%s:%d) 恢复上线 (恢复新日志调度分配)",
			currentUser.Username, node.Name, node.IP, node.Port)
	}

	if err := s.store.SaveNode(node); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "node", "maintenance", node.ID, node.Name, mDesc, "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(node)
}

// handleAnalysisDiff 触发基准差分对比 (支持跨包对比、同包内多子包对比、同一文件不同时间段对比)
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
		Mode       string `json:"mode"`
		ArchiveIDA string `json:"archive_id_a"`
		SubPathA   string `json:"sub_path_a"`
		ArchiveIDB string `json:"archive_id_b"`
		SubPathB   string `json:"sub_path_b"`
		ArchiveID  string `json:"archive_id"`
		FilePath   string `json:"file_path"`
		StartTimeA string `json:"start_time_a"`
		EndTimeA   string `json:"end_time_a"`
		StartTimeB string `json:"start_time_b"`
		EndTimeB   string `json:"end_time_b"`
		ProfileID  string `json:"profile_id"`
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
		report, err = s.CompareFileTimeRanges(archID, req.FilePath, req.StartTimeA, req.EndTimeA, req.StartTimeB, req.EndTimeB, customProfile)
	} else {
		if req.ArchiveIDA == "" || req.ArchiveIDB == "" {
			http.Error(w, "archive_id_a 和 archive_id_b 均不能为空", http.StatusBadRequest)
			return
		}
		report, err = s.CompareArchiveScopes(req.ArchiveIDA, req.SubPathA, req.ArchiveIDB, req.SubPathB, customProfile)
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
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(templates)
}

// handleSystemUpgrade 管理员上传新版安装包执行一键平滑升级
func (s *Server) handleSystemUpgrade(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅系统管理员可执行在线平滑升级", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseMultipartForm(300 << 20); err != nil {
		http.Error(w, "解析上传表单失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("package")
	if err != nil {
		file, header, err = r.FormFile("file")
	}
	if err != nil {
		http.Error(w, "请提供要升级的安装包文件 (package)", http.StatusBadRequest)
		return
	}
	defer file.Close()

	tempDir, err := os.MkdirTemp("", "upgrade_pkg_*")
	if err != nil {
		http.Error(w, "创建升级临时环境失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetBin, err := extractUpgradeBinary(tempDir, header.Filename, file)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "校验安装包", "升级包校验失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "升级包校验失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 计算目标程序二进制 MD5 校验码
	var packageMD5 string
	if binBytes, readErr := os.ReadFile(targetBin); readErr == nil {
		packageMD5 = fmt.Sprintf("%x", md5.Sum(binBytes))
	}

	currentBin := getSystemInstallBinPath()
	binBak := currentBin + ".bak"
	binDir := filepath.Dir(currentBin)
	_ = os.MkdirAll(binDir, 0755)
	tmpBin := filepath.Join(binDir, fmt.Sprintf(".dist-log-analyzer.upgrade.%d", time.Now().UnixNano()))

	// 先将目标二进制写入同目录临时文件
	if err := copyFile(targetBin, tmpBin); err != nil {
		_ = os.Remove(tmpBin)
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "写入目标程序", "写入程序失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "写入目标程序目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(tmpBin, 0755)

	// 备份当前旧版本至 .bak (通过 rename 或 copy)
	if _, err := os.Stat(currentBin); err == nil {
		_ = os.Rename(currentBin, binBak)
	}

	// 原子覆盖为新版本 (同文件系统 rename 彻底避免 Linux text file busy 问题)
	if err := os.Rename(tmpBin, currentBin); err != nil {
		if _, statErr := os.Stat(binBak); statErr == nil {
			_ = os.Rename(binBak, currentBin)
		}
		_ = os.Remove(tmpBin)
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "原子替换程序", "原子替换失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "原子替换目标程序文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(currentBin, 0755)

	log.Printf("[System Upgrade] 管理员 %s 成功上传并更新了 Manager 本地程序版本 (来源: %s, 目标: %s)，准备协同分发升级各 Worker 节点",
		currentUser.Username, header.Filename, currentBin)

	// 第二阶段：在 Manager 完成本地升级后，自动协同向各纳管 Worker 节点分发最新二进制并执行平滑升级
	workerResults := s.dispatchUpgradeToWorkers(currentBin)
	durationMs := time.Since(startTime).Milliseconds()

	overallStatus := "success"
	for _, wr := range workerResults {
		if wr.Status == "failed" {
			overallStatus = "partial_success"
			break
		}
	}

	upgradeMessage := fmt.Sprintf("系统已先完成 Manager 管理节点升级，并已协同向 %d 个 Worker 节点推送新版本，集群正在平滑重启生效...", len(workerResults))

	// 持久化存储 UpgradeLog
	upgradeLog := &model.UpgradeLog{
		ID:             fmt.Sprintf("upg_%d", startTime.UnixNano()),
		UpgradeTime:    startTime,
		Operator:       currentUser.Username,
		OperatorRole:   currentUser.Role,
		ClientIP:       getClientIP(r),
		PackageName:    header.Filename,
		PackageSize:    header.Size,
		PackageMD5:     packageMD5,
		Status:         overallStatus,
		Message:        upgradeMessage,
		ManagerUpgrade: model.ManagerUpgradeResult{
			Status:     "success",
			TargetBin:  currentBin,
			BackupFile: binBak,
		},
		WorkerUpgrades: workerResults,
		BackupFile:     binBak,
		DurationMs:     durationMs,
		CreatedAt:      time.Now(),
	}
	if saveErr := s.store.SaveUpgradeLog(upgradeLog); saveErr != nil {
		log.Printf("⚠️ 保存系统升级日志失败: %v", saveErr)
	}

	// 记录系统升级操作审计日志
	s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename,
		fmt.Sprintf("平滑升级系统 (包: %s)", header.Filename),
		fmt.Sprintf("包大小: %d 字节, MD5: %s, 协同节点数: %d, 综合结果: %s", header.Size, packageMD5, len(workerResults), overallStatus),
		"success", "", durationMs)

	// 立即向浏览器客户端返回成功状态，告知客户端全集群已进入升级与重连等待流程
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":          "upgrading",
		"message":         upgradeMessage,
		"package":         header.Filename,
		"backup_file":     binBak,
		"manager_upgrade": map[string]interface{}{"status": "success", "target_bin": currentBin, "backup_file": binBak},
		"worker_upgrades": workerResults,
		"upgrade_log_id":  upgradeLog.ID,
	})

	// 延迟 800ms 触发滚动重启，确保当前 HTTP 响应已完整交付客户端网络栈
	go func() {
		time.Sleep(800 * time.Millisecond)
		_ = os.RemoveAll(tempDir)
		if _, err := exec.LookPath("systemctl"); err == nil {
			out, _ := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--no-pager").Output()
			restartedAny := false
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "dist-log-manager") || strings.Contains(line, "dist-log-worker") {
					parts := strings.Fields(line)
					if len(parts) > 0 {
						_ = exec.Command("systemctl", "restart", parts[0]).Run()
						restartedAny = true
					}
				}
			}
			if !restartedAny {
				_ = exec.Command("systemctl", "restart", "dist-log-manager").Run()
			}
		}
	}()
}

// handleAuditLogs 查询用户变更操作审计日志 (支持多维条件过滤与分页)
func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermAuditView) {
		http.Error(w, "缺少查看审计日志权限 (audit:view)", http.StatusForbidden)
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	module := r.URL.Query().Get("module")
	action := r.URL.Query().Get("action")
	username := r.URL.Query().Get("username")
	status := r.URL.Query().Get("status")
	keyword := r.URL.Query().Get("keyword")
	startTimeStr := r.URL.Query().Get("start_time")
	endTimeStr := r.URL.Query().Get("end_time")

	filter := model.AuditLogFilter{
		Module:   module,
		Action:   action,
		Username: username,
		Status:   status,
		Keyword:  keyword,
		Page:     page,
		PageSize: pageSize,
	}

	if startTimeStr != "" {
		if t, err := parseFlexTime(startTimeStr); err == nil {
			filter.StartTime = &t
		}
	}
	if endTimeStr != "" {
		if t, err := parseFlexTime(endTimeStr); err == nil {
			filter.EndTime = &t
		}
	}

	logs, total, err := s.store.GetAuditLogs(filter)
	if err != nil {
		http.Error(w, "获取审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if logs == nil {
		logs = []model.AuditLog{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"logs":      logs,
		"list":      logs,
		"total":     total,
		"page":      filter.Page,
		"page_size": filter.PageSize,
	})
}

// handleAuditModules 返回审计模块与常见动作字典供前端过滤
func (s *Server) handleAuditModules(w http.ResponseWriter, r *http.Request) {
	modules := []map[string]interface{}{
		{"name": "用户管理", "actions": []string{"创建用户", "修改用户", "删除用户", "修改密码"}},
		{"name": "故障规则", "actions": []string{"新增规则", "修改规则", "删除规则", "批量导入规则", "重置预设规则"}},
		{"name": "误报治理", "actions": []string{"新增误报规则", "提交误报提案", "删除误报规则", "批准误报提案", "驳回误报提案", "删除误报提案"}},
		{"name": "系统升级", "actions": []string{"平滑升级系统"}},
		{"name": "日志归档", "actions": []string{"上传日志包", "删除日志包", "重新分析归档", "修改归档标签"}},
		{"name": "集群节点", "actions": []string{"注册计算节点", "注销计算节点", "切换维护模式", "迁移节点归档"}},
		{"name": "告警运维", "actions": []string{"确认告警", "解除告警", "删除告警", "清理已解除告警"}},
		{"name": "服务分类", "actions": []string{"新增分类", "修改分类", "删除分类"}},
		{"name": "预处理清洗", "actions": []string{"新增预处理规则", "修改预处理规则", "删除预处理规则"}},
		{"name": "AI知识库", "actions": []string{"新增术语", "修改术语", "删除术语", "批量导入术语", "新增业务流程", "修改业务流程", "删除业务流程", "更新AI知识库", "更新模型配置"}},
		{"name": "认证授权", "actions": []string{"用户登录", "退出登录"}},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(modules)
}

// handleAuditExport 导出审计日志为标准 CSV 文件
func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermAuditExport) {
		http.Error(w, "缺少导出审计日志权限 (audit:export)", http.StatusForbidden)
		return
	}

	module := r.URL.Query().Get("module")
	action := r.URL.Query().Get("action")
	username := r.URL.Query().Get("username")
	status := r.URL.Query().Get("status")
	keyword := r.URL.Query().Get("keyword")
	startTimeStr := r.URL.Query().Get("start_time")
	endTimeStr := r.URL.Query().Get("end_time")

	filter := model.AuditLogFilter{
		Module:   module,
		Action:   action,
		Username: username,
		Status:   status,
		Keyword:  keyword,
	}

	if startTimeStr != "" {
		if t, err := parseFlexTime(startTimeStr); err == nil {
			filter.StartTime = &t
		}
	}
	if endTimeStr != "" {
		if t, err := parseFlexTime(endTimeStr); err == nil {
			filter.EndTime = &t
		}
	}

	csvData, err := s.store.ExportAuditLogsCSV(filter)
	if err != nil {
		http.Error(w, "导出审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 记录导出审计日志动作本身
	s.RecordAuditLog(r, currentUser, "系统与安全审计", "导出审计日志", "CSV", "导出用户变更操作审计日志", fmt.Sprintf("模块: %s, 关键字: %s", module, keyword), "success", "", 0)

	filename := fmt.Sprintf("audit_logs_%s.csv", time.Now().Format("20060102_150405"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(csvData)
}

// handleAuditClear 管理员按时间清理旧审计日志
func (s *Server) handleAuditClear(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅超级管理员可清理审计日志", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Before string `json:"before"` // 截止时间，如 "2026-01-01"
		Days   int    `json:"days"`   // 或者保留天数，如清理 90 天前的日志
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	var beforeTime time.Time
	if req.Days > 0 {
		beforeTime = time.Now().AddDate(0, 0, -req.Days)
	} else if req.Before != "" {
		if t, err := parseFlexTime(req.Before); err == nil {
			beforeTime = t
		}
	}

	if beforeTime.IsZero() {
		http.Error(w, "请提供合法的清理截止时间 (before) 或保留天数 (days)", http.StatusBadRequest)
		return
	}

	deleted, err := s.store.ClearAuditLogs(beforeTime)
	if err != nil {
		http.Error(w, "清理审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "系统与安全审计", "清理审计日志", "audit_logs", fmt.Sprintf("清理 %s 之前的旧审计日志", beforeTime.Format("2006-01-02 15:04:05")), fmt.Sprintf("清理条数: %d", deleted), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"deleted": deleted,
		"message": fmt.Sprintf("已成功清理 %s 之前的 %d 条旧审计日志", beforeTime.Format("2006-01-02 15:04:05"), deleted),
	})
}

// handleSystemUpgradeLogs 查询系统历次升级日志列表
func (s *Server) handleSystemUpgradeLogs(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermUpgradeView) {
		http.Error(w, "缺少查看系统升级日志权限 (upgrade:view)", http.StatusForbidden)
		return
	}

	logs, err := s.store.GetUpgradeLogs()
	if err != nil {
		http.Error(w, "获取系统升级日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if logs == nil {
		logs = []model.UpgradeLog{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(logs)
}

// handleSystemUpgradeLogDetail 查询单次升级日志详情
func (s *Server) handleSystemUpgradeLogDetail(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermUpgradeView) {
		http.Error(w, "缺少查看系统升级日志权限 (upgrade:view)", http.StatusForbidden)
		return
	}

	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "缺少升级日志 ID 参数", http.StatusBadRequest)
		return
	}

	logItem, err := s.store.GetUpgradeLog(id)
	if err != nil {
		http.Error(w, "未检索到对应的升级日志: "+err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(logItem)
}

// WorkerUpgradeItem 记录单个 Worker 节点协同升级的反馈结果 (别名兼容 model.WorkerUpgradeItem)
type WorkerUpgradeItem = model.WorkerUpgradeItem

// dispatchUpgradeToWorkers 将最新版二进制程序协同分发至所有远端纳管的 Worker 节点执行平滑升级
func (s *Server) dispatchUpgradeToWorkers(binPath string) []WorkerUpgradeItem {
	var results []WorkerUpgradeItem
	nodes, err := s.store.ListNodes()
	if err != nil || len(nodes) == 0 {
		return results
	}

	binData, err := os.ReadFile(binPath)
	if err != nil {
		log.Printf("[System Upgrade] 读取待分发二进制文件失败: %v", err)
		return results
	}

	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, n := range nodes {
		// 仅对 Worker 角色节点执行协同升级
		if n.Role != "worker" && n.Role != "" {
			continue
		}

		wg.Add(1)
		go func(node *model.Node) {
			defer wg.Done()
			item := WorkerUpgradeItem{
				NodeID:   node.ID,
				NodeName: node.Name,
				IP:       node.IP,
				Port:     node.Port,
			}

			upgradeURL := fmt.Sprintf("http://%s:%d/api/worker/upgrade", node.IP, node.Port)
			client := &http.Client{Timeout: 60 * time.Second}
			req, rErr := http.NewRequest(http.MethodPost, upgradeURL, bytes.NewReader(binData))
			if rErr != nil {
				item.Status = "failed"
				item.Message = "构造请求失败: " + rErr.Error()
			} else {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				req.Header.Set("Content-Type", "application/octet-stream")
				resp, doErr := client.Do(req)
				if doErr != nil {
					item.Status = "failed"
					item.Message = "连接 Worker 失败: " + doErr.Error()
				} else {
					defer resp.Body.Close()
					respBody, _ := io.ReadAll(resp.Body)
					if resp.StatusCode != http.StatusOK {
						item.Status = "failed"
						item.Message = fmt.Sprintf("Worker 升级失败 (HTTP %d): %s", resp.StatusCode, string(respBody))
					} else {
						item.Status = "success"
						item.Message = "已成功推送新版本二进制并触发平滑热重启"
					}
				}
			}

			mu.Lock()
			results = append(results, item)
			mu.Unlock()
		}(n)
	}

	wg.Wait()
	return results
}

func extractUpgradeBinary(tempDir, filename string, reader io.Reader) (string, error) {
	pkgPath := filepath.Join(tempDir, filename)
	outFile, err := os.OpenFile(pkgPath, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		return "", fmt.Errorf("创建升级临时文件失败: %v", err)
	}
	if _, err := io.Copy(outFile, reader); err != nil {
		_ = outFile.Close()
		return "", fmt.Errorf("写入升级包失败: %v", err)
	}
	_ = outFile.Close()

	var targetBin string
	if strings.HasSuffix(filename, ".tar.gz") || strings.HasSuffix(filename, ".tgz") {
		cmd := exec.Command("tar", "-zxvf", pkgPath, "-C", tempDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("解包安装包失败: %v, 输出: %s", err, string(out))
		}
		// 递归遍历解压目录，定位 dist-log-analyzer 二进制程序
		_ = filepath.WalkDir(tempDir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() && d.Name() == "dist-log-analyzer" {
				targetBin = path
			}
			return nil
		})
	} else {
		targetBin = pkgPath
	}

	if targetBin == "" {
		return "", fmt.Errorf("升级包内未找到有效的主程序 (dist-log-analyzer)")
	}

	_ = os.Chmod(targetBin, 0755)

	// 执行架构兼容性与执行探针自检
	testCmd := exec.Command(targetBin, "--help")
	if out, err := testCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("新版本程序架构兼容性校验失败: %v, 输出: %s", err, string(out))
	}

	return targetBin, nil
}

func getSystemInstallBinPath() string {
	candidates := []string{
		"/opt/dist-log-analyzer/bin/dist-log-analyzer",
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dist-log-analyzer", "bin", "dist-log-analyzer"))
	}
	if currentExec, err := os.Executable(); err == nil {
		candidates = append([]string{currentExec}, candidates...)
	}

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "/opt/dist-log-analyzer/bin/dist-log-analyzer"
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	_ = os.MkdirAll(filepath.Dir(dst), 0755)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

// ================= 管理员文本预处理定制与变量掩码规则 =================

func (s *Server) handlePreprocessRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListPreprocessRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rules == nil {
			rules = []*model.PreprocessRule{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		currentUser, err := s.authenticate(r)
		if err != nil || currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可配置文本预处理规则", http.StatusForbidden)
			return
		}
		var rule model.PreprocessRule
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}
		rule.Normalize()
		if strings.TrimSpace(rule.Name) == "" || strings.TrimSpace(rule.Pattern) == "" {
			http.Error(w, "规则名称与匹配正则表达式不能为空", http.StatusBadRequest)
			return
		}
		// 校验正则表达式合法性
		if _, err := regexp.Compile(rule.Pattern); err != nil {
			http.Error(w, fmt.Sprintf("无效的正则表达式: %v", err), http.StatusBadRequest)
			return
		}
		if rule.Type == "" {
			rule.Type = model.PreprocessTypeMask
		}
		if rule.Type == model.PreprocessTypeMask && rule.Replacement == "" {
			rule.Replacement = "<*>"
			rule.TargetValue = "<*>"
		}
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("prep_rule_%d", time.Now().UnixNano())
		}
		if err := s.store.SavePreprocessRule(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "add", rule.ID, rule.Name,
			fmt.Sprintf("模式: %s, 替换目标: %s", rule.Pattern, rule.Replacement), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handlePreprocessRuleItem(w http.ResponseWriter, r *http.Request) {
	ruleID := strings.TrimPrefix(r.URL.Path, "/api/preprocess/rules/")
	if ruleID == "" {
		http.Error(w, "缺少 rule_id", http.StatusBadRequest)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可操作", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodPut:
		var req model.PreprocessRule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Normalize()
		existing, err := s.store.GetPreprocessRule(ruleID)
		if err != nil || existing == nil {
			http.Error(w, "预处理规则未找到", http.StatusNotFound)
			return
		}
		if req.Pattern != "" {
			if _, pErr := regexp.Compile(req.Pattern); pErr != nil {
				http.Error(w, fmt.Sprintf("无效的正则表达式: %v", pErr), http.StatusBadRequest)
				return
			}
			existing.Pattern = req.Pattern
		}
		if req.Name != "" {
			existing.Name = req.Name
		}
		if req.Type != "" {
			existing.Type = req.Type
		}
		existing.Replacement = req.Replacement
		existing.TargetValue = req.TargetValue
		existing.Description = req.Description
		existing.Enabled = req.Enabled
		existing.Order = req.Order
		existing.Priority = req.Priority

		if err := s.store.SavePreprocessRule(existing); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "update", existing.ID, existing.Name,
			fmt.Sprintf("模式: %s, 启用: %v", existing.Pattern, existing.Enabled), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		existing, _ := s.store.GetPreprocessRule(ruleID)
		ruleName := ruleID
		if existing != nil && existing.Name != "" {
			ruleName = existing.Name
		}
		if err := s.store.DeletePreprocessRule(ruleID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "delete", ruleID, ruleName,
			"删除预处理清洗规则", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handlePreprocessTest 在线测试预处理与正则清洗效果
func (s *Server) handlePreprocessTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		SampleLog    string                  `json:"sample_log"`
		RawLog       string                  `json:"raw_log"`
		CustomRules  []*model.PreprocessRule `json:"custom_rules,omitempty"`
		UsePersisted *bool                   `json:"use_persisted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	logText := req.SampleLog
	if logText == "" {
		logText = req.RawLog
	}

	// 规则集合：若未显式指定 use_persisted 为 false，则默认加载已启用的持久化规则
	usePersisted := true
	if req.UsePersisted != nil {
		usePersisted = *req.UsePersisted
	}

	var rulesToApply []*model.PreprocessRule
	if usePersisted {
		if stored, err := s.store.ListPreprocessRules(); err == nil {
			rulesToApply = append(rulesToApply, stored...)
		}
	}
	if len(req.CustomRules) > 0 {
		rulesToApply = append(rulesToApply, req.CustomRules...)
	}

	for _, r := range rulesToApply {
		r.Normalize()
	}

	cleaned, level, ts, matchedRules := indexer.PreprocessLogWithRulesDetailed(logText, rulesToApply)
	if matchedRules == nil {
		matchedRules = []string{}
	}

	// 进一步推导进入 Drain 聚类器后的模式模板 (Cluster Pattern)
	clusterPattern := ""
	if cleaned != "" {
		tokens := strings.Fields(cleaned)
		clusterPattern = strings.Join(tokens, " ")
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"raw_log":         logText,
		"sample_log":      logText,
		"cleaned":         cleaned,
		"cleaned_log":     cleaned,
		"level":           level,
		"extracted_level": level,
		"timestamp":       ts,
		"matched_rules":   matchedRules,
		"cluster_pattern": clusterPattern,
		"pattern":         clusterPattern,
	})
}

// ================= 自研分布式系统配置差分规则与调试台 API =================

// handleConfigDiffProfiles 列表与新增自研配置差分规则
func (s *Server) handleConfigDiffProfiles(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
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
func (s *Server) handleChartScripts(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListChartScripts()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可添加时序图表解析脚本", http.StatusForbidden)
			return
		}

		contentType := r.Header.Get("Content-Type")
		var rule model.ChartScriptRule

		if strings.HasPrefix(contentType, "multipart/form-data") {
			// 表单上传本地脚本文件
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
			rule.FilePattern = strings.TrimSpace(r.FormValue("file_pattern"))
			rule.Interpreter = strings.TrimSpace(r.FormValue("interpreter"))
			rule.Description = strings.TrimSpace(r.FormValue("description"))
			rule.DeviceExcludePattern = strings.TrimSpace(r.FormValue("device_exclude_pattern"))
			rule.DeviceIncludePattern = strings.TrimSpace(r.FormValue("device_include_pattern"))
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
			// 若未传独立文件，则取表单中的 script_content 文本
			if rule.ScriptContent == "" {
				rule.ScriptContent = strings.TrimSpace(r.FormValue("script_content"))
			}
		} else {
			// 普通 JSON 提交
			if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
				http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		if rule.Name == "" || rule.FilePattern == "" || rule.ScriptContent == "" {
			http.Error(w, "规则名称、目标文件名匹配正则与脚本内容均不可为空", http.StatusBadRequest)
			return
		}
		if rule.Interpreter == "" {
			rule.Interpreter = "/usr/bin/python3"
		}

		// 正则表达式合法性校验
		if _, err := regexp.Compile(rule.FilePattern); err != nil {
			http.Error(w, "文件名匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
			return
		}

		if rule.ID == "" {
			rule.ID = fmt.Sprintf("chart_script_%d", time.Now().UnixNano())
		}
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()

		if err := s.store.SaveChartScript(&rule); err != nil {
			http.Error(w, "保存图表脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleChartScriptItem 单个脚本规则查看、更新与删除
func (s *Server) handleChartScriptItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/chart-scripts/")
	if id == "" {
		http.Error(w, "缺少规则 ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rule, err := s.store.GetChartScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodPut:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可修改时序图表解析脚本", http.StatusForbidden)
			return
		}

		existing, err := s.store.GetChartScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}

		var updated model.ChartScriptRule
		if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if updated.Name != "" {
			existing.Name = updated.Name
		}
		if updated.FilePattern != "" {
			if _, err := regexp.Compile(updated.FilePattern); err != nil {
				http.Error(w, "文件名匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
				return
			}
			existing.FilePattern = updated.FilePattern
		}
		if updated.Interpreter != "" {
			existing.Interpreter = updated.Interpreter
		}
		if updated.ScriptContent != "" {
			existing.ScriptContent = updated.ScriptContent
		}
		if updated.ScriptName != "" {
			existing.ScriptName = updated.ScriptName
		}
		existing.Description = updated.Description
		existing.DeviceExcludePattern = updated.DeviceExcludePattern
		existing.DeviceIncludePattern = updated.DeviceIncludePattern
		existing.Enabled = updated.Enabled
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveChartScript(existing); err != nil {
			http.Error(w, "更新脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可删除时序图表解析脚本", http.StatusForbidden)
			return
		}

		if err := s.store.DeleteChartScript(id); err != nil {
			http.Error(w, "删除脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// ================= AI 大模型分析与领域知识 API =================

// handleAIDiagnosisStream SSE 流式生成大模型根因分析报告
func (s *Server) handleAIDiagnosisStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	archiveID := r.URL.Query().Get("archive_id")
	if archiveID == "" {
		archiveID = strings.TrimPrefix(r.URL.Path, "/api/reports/ai-stream/")
	}
	archiveID = strings.TrimSpace(archiveID)

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}
	_ = archive

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 分析", http.StatusForbidden)
		return
	}

	report, err := s.store.GetReport(archiveID)
	if err != nil || report == nil {
		http.Error(w, "该日志尚未完成基础规则诊断，请等待解包与规则初筛完成", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "当前连接不支持流式输出 (Streaming unsupported)", http.StatusInternalServerError)
		return
	}

	// 开启 SSE (显式指定 UTF-8 字符集)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	startMsg, _ := json.Marshal(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
		"model":      cfg.Model,
		"provider":   cfg.Provider,
	})
	fmt.Fprintf(w, "data: %s\n\n", startMsg)
	flusher.Flush()

	result, err := s.aiSvc.StreamAnalyzeReportForUser(r.Context(), currentUser.Username, report, func(chunk string) error {
		chunkPayload, _ := json.Marshal(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
		fmt.Fprintf(w, "data: %s\n\n", chunkPayload)
		flusher.Flush()
		return nil
	})

	if err != nil && result == nil {
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		fmt.Fprintf(w, "data: %s\n\n", errMsg)
		flusher.Flush()
		return
	}

	// 将 AI 分析结果持久化到诊断报告中
	report.AIAnalysis = result
	_ = s.store.SaveReport(report)

	doneMsg, _ := json.Marshal(map[string]interface{}{
		"type":   "done",
		"result": result,
	})
	fmt.Fprintf(w, "data: %s\n\n", doneMsg)
	flusher.Flush()
}

// resolveSingleLogFile 为单文件 AI 分析解析并准备本地可读取的日志文件全路径
// 支持：
// 1. 路径规范化 (自动去除 leading slashes/dots，防止 filepath.IsAbs 误判)
// 2. 路径穿越与安全防护 (model.IsSafeSubpath)
// 3. 远程 Worker 节点存储感知：若归档包分配在远程节点，自动通过 Worker Storage 接口下载到本地临时文件
// 4. 本地 ExtractPath 容错与回退：若 ExtractPath 不存在或被清除，自动尝试使用 GetUserExtractDir 或解压原归档包
// 5. 单层包裹目录或路径前缀自适应纠偏：若直接拼接不存在，在 ExtractPath 下匹配单层目录或文件相对路径
func (s *Server) resolveSingleLogFile(ctx context.Context, archive *model.LogArchive, rawFilePath string) (string, string, func(), error) {
	if archive == nil {
		return "", "", nil, fmt.Errorf("归档日志不存在")
	}

	cleanRelPath := filepath.Clean(rawFilePath)
	for strings.HasPrefix(cleanRelPath, "/") || strings.HasPrefix(cleanRelPath, "\\") || strings.HasPrefix(cleanRelPath, "./") {
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "/")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "\\")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "./")
		cleanRelPath = filepath.Clean(cleanRelPath)
	}

	if cleanRelPath == "" || cleanRelPath == "." || strings.HasPrefix(cleanRelPath, "..") || filepath.IsAbs(cleanRelPath) {
		return "", "", nil, fmt.Errorf("非法的文件路径参数")
	}

	// 1. 远程 Worker 存储感知
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanRelPath), url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteURL, nil)
		if err != nil {
			return "", "", nil, fmt.Errorf("创建远程日志拉取请求失败: %w", err)
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return "", "", nil, fmt.Errorf("无法连接远程存储节点拉取日志: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			return "", "", nil, fmt.Errorf("日志文件不存在或为目录: %s", cleanRelPath)
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			return "", "", nil, fmt.Errorf("从存储节点获取日志失败 (HTTP %d): %s", resp.StatusCode, string(b))
		}

		baseName := filepath.Base(cleanRelPath)
		if baseName == "" || baseName == "." {
			baseName = "single_log.log"
		}
		tmpFile, err := os.CreateTemp("", "single_file_ai_*_"+baseName)
		if err != nil {
			return "", "", nil, fmt.Errorf("创建本地临时文件失败: %w", err)
		}
		tmpPath := tmpFile.Name()
		cleanup := func() {
			_ = os.Remove(tmpPath)
		}

		if _, err := io.Copy(tmpFile, resp.Body); err != nil {
			_ = tmpFile.Close()
			cleanup()
			return "", "", nil, fmt.Errorf("缓存远程日志内容失败: %w", err)
		}
		_ = tmpFile.Close()

		return tmpPath, cleanRelPath, cleanup, nil
	}

	// 2. 本地解包目录解析与容错
	extractDir := archive.ExtractPath
	if extractDir == "" && s.store != nil {
		extractDir = s.store.GetUserExtractDir(archive.Username, archive.ID)
	}

	info, err := os.Stat(extractDir)
	if (err != nil || !info.IsDir()) && s.store != nil {
		archivePath := filepath.Join(s.store.GetUserArchiveDir(archive.Username), archive.Filename)
		if aInfo, aErr := os.Stat(archivePath); aErr == nil && !aInfo.IsDir() {
			files, totalLines, exErr := worker.ExtractArchive(archivePath, extractDir, archive.CustomMergePrefixes...)
			if exErr == nil {
				archive.ExtractPath = extractDir
				archive.FileCount = len(files)
				archive.TotalLines = totalLines
				_ = s.store.SaveArchive(archive)
			}
		}
	}

	if extractDir == "" {
		return "", "", nil, fmt.Errorf("该日志尚未解包或解包目录不存在")
	}

	cleanBaseDir := filepath.Clean(extractDir)
	if fi, err := os.Stat(cleanBaseDir); err != nil || !fi.IsDir() {
		return "", "", nil, fmt.Errorf("日志文件不存在或为目录: %s", cleanRelPath)
	}

	candidatePath := filepath.Join(cleanBaseDir, cleanRelPath)
	if !model.IsSafeSubpath(cleanBaseDir, candidatePath) {
		return "", "", nil, fmt.Errorf("跨目录越权访问被阻止")
	}

	if fi, err := os.Stat(candidatePath); err == nil && !fi.IsDir() {
		return candidatePath, cleanRelPath, nil, nil
	}

	// 尝试多级容错定位
	// 2.1 单层包裹目录穿透
	entries, err := os.ReadDir(cleanBaseDir)
	if err == nil {
		var dirList []string
		for _, e := range entries {
			if e.IsDir() {
				dirList = append(dirList, e.Name())
			}
		}
		if len(dirList) == 1 {
			wrapperPath := filepath.Join(cleanBaseDir, dirList[0], cleanRelPath)
			if model.IsSafeSubpath(cleanBaseDir, wrapperPath) {
				if fi, err := os.Stat(wrapperPath); err == nil && !fi.IsDir() {
					return wrapperPath, cleanRelPath, nil, nil
				}
			}
		}
	}

	// 2.2 剥离第一层冗余目录名探测
	parts := strings.Split(filepath.ToSlash(cleanRelPath), "/")
	if len(parts) > 1 {
		strippedRelPath := filepath.FromSlash(strings.Join(parts[1:], "/"))
		strippedPath := filepath.Join(cleanBaseDir, strippedRelPath)
		if model.IsSafeSubpath(cleanBaseDir, strippedPath) {
			if fi, err := os.Stat(strippedPath); err == nil && !fi.IsDir() {
				return strippedPath, cleanRelPath, nil, nil
			}
		}
	}

	// 2.3 遍历目录下匹配唯一同名文件
	var matchedPath string
	matchCount := 0
	targetBase := filepath.Base(cleanRelPath)
	_ = filepath.Walk(cleanBaseDir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(cleanBaseDir, p)
		slashRel := filepath.ToSlash(rel)
		slashClean := filepath.ToSlash(cleanRelPath)
		if slashRel == slashClean || strings.HasSuffix(slashRel, "/"+slashClean) || filepath.Base(p) == targetBase {
			matchedPath = p
			matchCount++
			if matchCount > 1 {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if matchCount == 1 && matchedPath != "" && model.IsSafeSubpath(cleanBaseDir, matchedPath) {
		return matchedPath, cleanRelPath, nil, nil
	}

	return "", "", nil, fmt.Errorf("日志文件不存在或为目录: %s", cleanRelPath)
}

// handleAISingleFileStream 针对单日志文件执行误报白名单过滤与全量 WARN/ERROR AI 深度推演 (SSE 流式)
func (s *Server) handleAISingleFileStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 单文件深度分析", http.StatusForbidden)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" && r.Method == http.MethodPost {
		_ = r.ParseForm()
		archiveID = strings.TrimSpace(r.FormValue("archive_id"))
	}
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
	if filePath == "" && r.Method == http.MethodPost {
		filePath = strings.TrimSpace(r.FormValue("file_path"))
	}
	if filePath == "" {
		http.Error(w, "缺少 file_path 参数", http.StatusBadRequest)
		return
	}

	levelsParam := strings.TrimSpace(r.URL.Query().Get("levels"))
	if levelsParam == "" && r.Method == http.MethodPost {
		levelsParam = strings.TrimSpace(r.FormValue("levels"))
	}
	var targetLevels []string
	if levelsParam != "" {
		for _, part := range strings.Split(levelsParam, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				targetLevels = append(targetLevels, trimmed)
			}
		}
	}
	if len(targetLevels) == 0 {
		targetLevels = []string{"WARN", "WARNING", "ERROR", "CRITICAL", "FATAL"}
	}

	startTime := strings.TrimSpace(r.URL.Query().Get("start_time"))
	if startTime == "" && r.Method == http.MethodPost {
		startTime = strings.TrimSpace(r.FormValue("start_time"))
	}
	endTime := strings.TrimSpace(r.URL.Query().Get("end_time"))
	if endTime == "" && r.Method == http.MethodPost {
		endTime = strings.TrimSpace(r.FormValue("end_time"))
	}
	tailLinesStr := strings.TrimSpace(r.URL.Query().Get("tail_lines"))
	if tailLinesStr == "" && r.Method == http.MethodPost {
		tailLinesStr = strings.TrimSpace(r.FormValue("tail_lines"))
	}
	tailLines, _ := strconv.Atoi(tailLinesStr)

	options := model.SingleFileAIScanOptions{
		StartTime: startTime,
		EndTime:   endTime,
		TailLines: tailLines,
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	fullPath, cleanRelPath, cleanup, resolveErr := s.resolveSingleLogFile(r.Context(), archive, filePath)
	if resolveErr != nil {
		if strings.Contains(resolveErr.Error(), "非法") || strings.Contains(resolveErr.Error(), "越权") {
			http.Error(w, resolveErr.Error(), http.StatusBadRequest)
			return
		}
		if strings.Contains(resolveErr.Error(), "不存在") || strings.Contains(resolveErr.Error(), "目录") {
			http.Error(w, resolveErr.Error(), http.StatusNotFound)
			return
		}
		http.Error(w, resolveErr.Error(), http.StatusInternalServerError)
		return
	}
	if cleanup != nil {
		defer cleanup()
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "当前连接不支持流式输出", http.StatusInternalServerError)
		return
	}

	// 开启 SSE (显式指定 UTF-8 字符集)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	startMsg, _ := json.Marshal(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
		"file_path":  cleanRelPath,
		"model":      cfg.Model,
		"provider":   cfg.Provider,
	})
	fmt.Fprintf(w, "data: %s\n\n", startMsg)
	flusher.Flush()

	onStats := func(stats model.SingleFileAIScanStats) error {
		stats.ArchiveID = archiveID
		statsMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "stats",
			"stats": stats,
		})
		fmt.Fprintf(w, "data: %s\n\n", statsMsg)
		flusher.Flush()
		return nil
	}

	onEvents := func(events []ai.SingleFileEvent) error {
		eventsMsg, _ := json.Marshal(map[string]interface{}{
			"type":   "events",
			"events": events,
		})
		fmt.Fprintf(w, "data: %s\n\n", eventsMsg)
		flusher.Flush()
		return nil
	}

	onLLMStart := func(info ai.SingleFileLLMStartInfo) error {
		llmStartMsg, _ := json.Marshal(map[string]interface{}{
			"type":        "llm_start",
			"is_external": info.IsExternal,
			"provider":    info.Provider,
			"model":       info.Model,
			"base_url":    info.BaseURL,
			"prompt":      info.Prompt,
			"start_time":  time.Now().Format("15:04:05.000"),
		})
		fmt.Fprintf(w, "data: %s\n\n", llmStartMsg)
		flusher.Flush()
		return nil
	}

	onChunk := func(chunk string) error {
		chunkPayload, _ := json.Marshal(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
		fmt.Fprintf(w, "data: %s\n\n", chunkPayload)
		flusher.Flush()
		return nil
	}

	result, err := s.aiSvc.StreamAnalyzeSingleFileWithOptions(
		r.Context(),
		currentUser.Username,
		fullPath,
		cleanRelPath,
		targetLevels,
		options,
		ai.SingleFileAICallbacks{
			OnStats:    onStats,
			OnEvents:   onEvents,
			OnLLMStart: onLLMStart,
			OnChunk:    onChunk,
		},
	)

	if err != nil && result == nil {
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		fmt.Fprintf(w, "data: %s\n\n", errMsg)
		flusher.Flush()
		return
	}

	donePayload := map[string]interface{}{
		"type":   "done",
		"result": result,
	}
	if result != nil {
		donePayload["is_external"] = result.IsExternal
		donePayload["prompt"] = result.Prompt
		donePayload["final_content"] = result.FinalContent
		donePayload["events"] = result.Events
	}
	doneMsg, _ := json.Marshal(donePayload)
	fmt.Fprintf(w, "data: %s\n\n", doneMsg)
	flusher.Flush()
}

// handleAISingleFileChat 针对已生成的单文件分析推演报告提供多轮智能排障 Copilot 追问 (SSE 流式输出)
func (s *Server) handleAISingleFileChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 单文件 Copilot", http.StatusForbidden)
		return
	}

	var req model.SingleFileAIChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的 JSON 请求体: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		http.Error(w, "提问内容 question 不能为空", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "当前连接不支持流式输出", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	onChunk := func(chunk string) error {
		chunkPayload, _ := json.Marshal(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
		fmt.Fprintf(w, "data: %s\n\n", chunkPayload)
		flusher.Flush()
		return nil
	}

	err = s.aiSvc.StreamSingleFileChat(r.Context(), currentUser.Username, req, onChunk)
	if err != nil {
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		fmt.Fprintf(w, "data: %s\n\n", errMsg)
		flusher.Flush()
		return
	}

	doneMsg, _ := json.Marshal(map[string]interface{}{
		"type": "done",
	})
	fmt.Fprintf(w, "data: %s\n\n", doneMsg)
	flusher.Flush()
}

// handleAIWorkflows 业务流程模板管理与基于日志组件匹配自动生效 (GET/POST/DELETE)
func (s *Server) handleAIWorkflows(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
		if archiveID != "" {
			archive, err := s.store.GetArchive(archiveID)
			if err != nil || archive == nil {
				http.Error(w, "归档日志不存在", http.StatusNotFound)
				return
			}
			category := archive.Category
			if category == "" {
				categories, _ := s.store.ListCategories()
				files := s.getArchiveFiles(archive)
				category = rules.IdentifyArchiveCategory(archive.Filename, files, categories)
				archive.Category = category
				_ = s.store.SaveArchive(archive)
			}

			matchedWorkflows, err := s.store.GetAIWorkflowsByCategory(category)
			if err != nil || matchedWorkflows == nil {
				matchedWorkflows = []model.AIWorkflowDefinition{}
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"archive_id":        archiveID,
				"detected_category": category,
				"workflows":         matchedWorkflows,
			})
			return
		}

		// 若未提供 archive_id，返回所有客户维护的流程定义
		allWorkflows, err := s.store.GetAIWorkflows()
		if err != nil || allWorkflows == nil {
			allWorkflows = []model.AIWorkflowDefinition{}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"workflows": allWorkflows,
		})

	case http.MethodPost:
		if currentUser.Role == "guest" {
			http.Error(w, "访客模式不支持修改业务流程", http.StatusForbidden)
			return
		}

		var req model.AIWorkflowDefinition
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" {
			http.Error(w, "业务流程名称不能为空", http.StatusBadRequest)
			return
		}

		if req.ID == "" {
			req.ID = fmt.Sprintf("wf_%d", time.Now().UnixNano())
			req.CreatedAt = time.Now()
		}
		req.UpdatedAt = time.Now()
		req.CreatedBy = currentUser.Username

		// 适用服务类型合法性校验 (必须存在于分类字典中或为 ALL，与诊断规则 100% 对齐)
		rawStorage := strings.TrimSpace(req.StorageType)
		if rawStorage == "" {
			rawStorage = "ALL"
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(rawStorage, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.StorageType = normStorage

		// 格式化步骤次序
		for i := range req.Stages {
			req.Stages[i].Step = i + 1
		}

		existing, _ := s.store.GetAIWorkflows()
		updated := false
		for i, item := range existing {
			if item.ID == req.ID {
				existing[i] = req
				updated = true
				break
			}
		}
		if !updated {
			existing = append(existing, req)
		}

		if err := s.store.SaveAIWorkflows(existing); err != nil {
			http.Error(w, "保存业务流程失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.aiSvc.ReloadKnowledge()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"workflow": req,
		})

	case http.MethodDelete:
		if currentUser.Role == "guest" {
			http.Error(w, "访客模式不支持删除业务流程", http.StatusForbidden)
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "缺少业务流程 id 参数", http.StatusBadRequest)
			return
		}

		existing, _ := s.store.GetAIWorkflows()
		var filtered []model.AIWorkflowDefinition
		found := false
		for _, item := range existing {
			if item.ID == id {
				found = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !found {
			http.Error(w, "未找到目标业务流程", http.StatusNotFound)
			return
		}

		if err := s.store.SaveAIWorkflows(filtered); err != nil {
			http.Error(w, "删除业务流程失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.aiSvc.ReloadKnowledge()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIWorkflowExamples 提供行业参考示例业务流程模板
func (s *Server) handleAIWorkflowExamples(w http.ResponseWriter, r *http.Request) {
	examples := ai.GetDefaultWorkflows()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"examples": examples,
	})
}

// handleAIWorkflowStream 针对业务流程执行多组件日志分治扫描、白名单消噪与全局因果汇总推演 (SSE 流式)
func (s *Server) handleAIWorkflowStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发业务流联合 AI 分析", http.StatusForbidden)
		return
	}

	var archiveID string
	var workflow model.AIWorkflowDefinition

	// 支持 POST JSON 载入完整自定义/即席业务流
	if r.Method == http.MethodPost {
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			var payload struct {
				ArchiveID  string                       `json:"archive_id"`
				WorkflowID string                       `json:"workflow_id"`
				Workflow   *model.AIWorkflowDefinition `json:"workflow"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				archiveID = strings.TrimSpace(payload.ArchiveID)
				if payload.Workflow != nil && len(payload.Workflow.Stages) > 0 {
					workflow = *payload.Workflow
				} else if payload.WorkflowID != "" {
					all, _ := s.store.GetAIWorkflows()
					for _, item := range all {
						if item.ID == payload.WorkflowID {
							workflow = item
							break
						}
					}
				}
			}
		} else {
			_ = r.ParseForm()
			archiveID = strings.TrimSpace(r.FormValue("archive_id"))
			wfID := strings.TrimSpace(r.FormValue("workflow_id"))
			if wfID != "" {
				all, _ := s.store.GetAIWorkflows()
				for _, item := range all {
					if item.ID == wfID {
						workflow = item
						break
					}
				}
			}
		}
	} else if r.Method == http.MethodGet {
		archiveID = strings.TrimSpace(r.URL.Query().Get("archive_id"))
		wfID := strings.TrimSpace(r.URL.Query().Get("workflow_id"))
		if wfID != "" {
			all, _ := s.store.GetAIWorkflows()
			for _, item := range all {
				if item.ID == wfID {
					workflow = item
					break
				}
			}
		}
	}

	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	if len(workflow.Stages) == 0 {
		http.Error(w, "业务流阶段定义为空或未找到目标业务流程", http.StatusBadRequest)
		return
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	if archive.ExtractPath == "" {
		http.Error(w, "该日志包尚未解包或解包目录不存在", http.StatusBadRequest)
		return
	}

	cleanBaseDir := filepath.Clean(archive.ExtractPath)
	if fi, err := os.Stat(cleanBaseDir); err != nil || !fi.IsDir() {
		http.Error(w, "解包目录无法访问", http.StatusNotFound)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "当前连接不支持流式输出", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	startMsg, _ := json.Marshal(map[string]interface{}{
		"type":          "workflow_start",
		"archive_id":    archiveID,
		"workflow_id":   workflow.ID,
		"workflow_name": workflow.Name,
		"total_stages":  len(workflow.Stages),
		"model":         cfg.Model,
		"provider":      cfg.Provider,
	})
	fmt.Fprintf(w, "data: %s\n\n", startMsg)
	flusher.Flush()

	cbs := ai.WorkflowPipelineCallbacks{
		OnStageStart: func(step int, stage model.AIWorkflowStage, resolvedFile string) error {
			msg, _ := json.Marshal(map[string]interface{}{
				"type":           "stage_start",
				"step":           step,
				"stage_name":     stage.Name,
				"component_name": stage.ComponentName,
				"file_path":      resolvedFile,
			})
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
			return nil
		},
		OnStageStats: func(step int, stats model.SingleFileAIScanStats) error {
			msg, _ := json.Marshal(map[string]interface{}{
				"type":  "stage_stats",
				"step":  step,
				"stats": stats,
			})
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
			return nil
		},
		OnStageDone: func(step int, sub model.ComponentSubDiagnosis) error {
			msg, _ := json.Marshal(map[string]interface{}{
				"type":       "stage_done",
				"step":       step,
				"sub_result": sub,
			})
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
			return nil
		},
		OnChunk: func(chunk string) error {
			msg, _ := json.Marshal(map[string]interface{}{
				"type":  "chunk",
				"chunk": chunk,
			})
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
			return nil
		},
	}

	result, err := s.aiSvc.StreamAnalyzeWorkflowForUser(
		r.Context(),
		currentUser.Username,
		archive.ExtractPath,
		workflow,
		cbs,
	)

	if err != nil && result == nil {
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		fmt.Fprintf(w, "data: %s\n\n", errMsg)
		flusher.Flush()
		return
	}

	if result != nil {
		result.DetectedCategory = archive.Category
	}

	doneMsg, _ := json.Marshal(map[string]interface{}{
		"type":   "done",
		"result": result,
	})
	fmt.Fprintf(w, "data: %s\n\n", doneMsg)
	flusher.Flush()
}

// handleAICopilotStream SSE 流式交互多轮排障 Copilot 问答
func (s *Server) handleAICopilotStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持使用 AI Copilot 交互助手", http.StatusForbidden)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	message := strings.TrimSpace(r.URL.Query().Get("message"))
	if message == "" {
		http.Error(w, "缺少 message 参数", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "当前连接不支持流式输出", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	startMsg, _ := json.Marshal(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
	})
	fmt.Fprintf(w, "data: %s\n\n", startMsg)
	flusher.Flush()

	err = s.aiSvc.StreamCopilotChatForUser(r.Context(), currentUser.Username, archiveID, message, func(chunk string) error {
		chunkPayload, _ := json.Marshal(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
		fmt.Fprintf(w, "data: %s\n\n", chunkPayload)
		flusher.Flush()
		return nil
	})

	if err != nil {
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		fmt.Fprintf(w, "data: %s\n\n", errMsg)
		flusher.Flush()
		return
	}

	doneMsg, _ := json.Marshal(map[string]interface{}{
		"type":    "done",
		"history": s.aiSvc.GetCopilotHistoryForUser(currentUser.Username, archiveID),
	})
	fmt.Fprintf(w, "data: %s\n\n", doneMsg)
	flusher.Flush()
}

// handleAICopilotHistory 获取或清理多轮排障历史会话 (用户级隔离)
func (s *Server) handleAICopilotHistory(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		history := s.aiSvc.GetCopilotHistoryForUser(currentUser.Username, archiveID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"archive_id": archiveID,
			"history":    history,
		})

	case http.MethodDelete:
		s.aiSvc.ClearCopilotHistoryForUser(currentUser.Username, archiveID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"archive_id": archiveID,
			"message":    "已重置当前排障会话",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIConfig 管理大模型配置 (支持用户隔离专属配置与系统全局默认配置)
func (s *Server) handleAIConfig(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	scope := strings.TrimSpace(r.URL.Query().Get("scope"))

	switch r.Method {
	case http.MethodGet:
		var cfg model.AIConfig
		var isCustom bool
		if scope == "system" {
			if currentUser.Role != model.RoleAdmin {
				http.Error(w, "仅管理员可查看系统全局默认 AI 配置", http.StatusForbidden)
				return
			}
			cfg = s.aiSvc.GetConfig()
			isCustom = false
		} else {
			cfg, isCustom = s.aiSvc.GetEffectiveConfig(currentUser.Username)
		}

		// 安全脱敏 API Key
		rawKey := cfg.APIKey
		if rawKey != "" && len(rawKey) > 8 {
			cfg.APIKey = rawKey[:4] + "****" + rawKey[len(rawKey)-4:]
		} else if rawKey != "" {
			cfg.APIKey = "********"
		}

		resp := map[string]interface{}{
			"enabled":               cfg.Enabled,
			"provider":              cfg.Provider,
			"base_url":              cfg.BaseURL,
			"model":                 cfg.Model,
			"api_key":               cfg.APIKey,
			"timeout_sec":           cfg.TimeoutSec,
			"auto_analyze_critical": cfg.AutoAnalyzeCritical,
			"is_custom":             isCustom,
			"scope":                 "user",
		}
		if scope == "system" {
			resp["scope"] = "system"
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(resp)

	case http.MethodPost:
		var newCfg model.AIConfig
		if err := json.NewDecoder(r.Body).Decode(&newCfg); err != nil {
			http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		if scope == "system" {
			if currentUser.Role != model.RoleAdmin {
				http.Error(w, "仅管理员可修改系统全局默认 AI 配置", http.StatusForbidden)
				return
			}
			oldCfg := s.aiSvc.GetConfig()
			if strings.Contains(newCfg.APIKey, "****") {
				newCfg.APIKey = oldCfg.APIKey
			}
			if err := s.aiSvc.UpdateConfig(newCfg); err != nil {
				http.Error(w, "更新系统全局配置失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", "system", "系统全局AI模型配置",
				fmt.Sprintf("Provider: %s, 模型: %s, BaseURL: %s", newCfg.Provider, newCfg.Model, newCfg.BaseURL),
				"success", "", 0)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":    "ok",
				"scope":     "system",
				"is_custom": false,
				"message":   "系统全局默认 AI 模型配置更新成功",
			})
			return
		}

		// 用户个人专属隔离配置
		oldCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
		if strings.Contains(newCfg.APIKey, "****") {
			newCfg.APIKey = oldCfg.APIKey
		}

		if err := s.aiSvc.UpdateUserConfig(currentUser.Username, newCfg); err != nil {
			http.Error(w, "更新用户专属配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", currentUser.Username, "个人专属AI模型配置",
			fmt.Sprintf("Provider: %s, 模型: %s, BaseURL: %s", newCfg.Provider, newCfg.Model, newCfg.BaseURL),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":    "ok",
			"scope":     "user",
			"is_custom": true,
			"message":   "个人专属 AI 模型配置保存成功",
		})

	case http.MethodDelete:
		// 重置配置：删除当前用户的个性化配置，恢复继承系统全局默认配置
		if scope == "system" {
			http.Error(w, "系统默认配置不支持直接删除", http.StatusBadRequest)
			return
		}

		if err := s.aiSvc.DeleteUserConfig(currentUser.Username); err != nil {
			http.Error(w, "重置配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", currentUser.Username, "恢复继承全局AI配置",
			"重置个人配置并继承全局默认", "success", "", 0)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":    "ok",
			"scope":     "user",
			"is_custom": false,
			"message":   "已恢复继承系统全局默认 AI 配置",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIConfigTest 针对指定的大模型配置实时探测连通性与模型推理可用性
func (s *Server) handleAIConfigTest(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 请求", http.StatusMethodNotAllowed)
		return
	}

	var testCfg model.AIConfig
	if err := json.NewDecoder(r.Body).Decode(&testCfg); err != nil {
		http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 智能回填脱敏密钥: 若用户前端传过来的 APIKey 包含掩码 ****, 自动使用库中保存的真实未脱敏密钥
	if strings.Contains(testCfg.APIKey, "****") || testCfg.APIKey == "" {
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		if scope == "system" && currentUser.Role == model.RoleAdmin {
			sysCfg := s.aiSvc.GetConfig()
			testCfg.APIKey = sysCfg.APIKey
		} else {
			effCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
			testCfg.APIKey = effCfg.APIKey
		}
	}

	result, err := s.aiSvc.TestConfig(r.Context(), testCfg)
	if err != nil {
		http.Error(w, "探测执行失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(result)
}

// handleAIKnowledge 统一管理领域知识库 (专有术语词典、业务流程、误报白名单)
func (s *Server) handleAIKnowledge(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		glossary, _ := s.store.GetAIGlossary()
		workflows, _ := s.store.GetAIWorkflows()
		noiseRules, _ := s.store.GetAINoiseRules()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"glossary":    glossary,
			"workflows":   workflows,
			"noise_rules": noiseRules,
		})

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可修改专有知识库与业务流程", http.StatusForbidden)
			return
		}
		var payload struct {
			Glossary   []model.AIGlossaryTerm      `json:"glossary"`
			Workflows  []model.AIWorkflowDefinition `json:"workflows"`
			NoiseRules []model.AINoiseRule         `json:"noise_rules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		var specificAuditCount int

		if payload.Glossary != nil {
			oldGlossary, _ := s.store.GetAIGlossary()
			oldGlossaryMap := make(map[string]model.AIGlossaryTerm, len(oldGlossary))
			for _, t := range oldGlossary {
				key := strings.ToUpper(strings.TrimSpace(t.Term))
				if key != "" {
					oldGlossaryMap[key] = t
				}
			}

			newGlossaryMap := make(map[string]model.AIGlossaryTerm, len(payload.Glossary))
			for i := range payload.Glossary {
				term := &payload.Glossary[i]
				term.StorageType = strings.TrimSpace(term.StorageType)
				if term.StorageType == "" {
					http.Error(w, fmt.Sprintf("专有术语 [%s] 必须选择适用服务类型", term.Term), http.StatusBadRequest)
					return
				}
				cats := strings.Split(term.StorageType, ",")
				for _, c := range cats {
					cTrim := strings.TrimSpace(c)
					if cTrim == "" {
						continue
					}
					if strings.EqualFold(cTrim, "ALL") || strings.EqualFold(cTrim, "Generic") || cTrim == "*" {
						continue
					}
					catObj, _ := s.store.GetCategoryByName(cTrim)
					if catObj == nil {
						http.Error(w, fmt.Sprintf("专有术语 [%s] 所选适用服务类型 [%s] 不在已配置服务列表中", term.Term, cTrim), http.StatusBadRequest)
						return
					}
				}
				key := strings.ToUpper(strings.TrimSpace(term.Term))
				if key != "" {
					newGlossaryMap[key] = *term
				}
			}

			_ = s.store.SaveAIGlossary(payload.Glossary)

			// 智能比对新旧专有术语记录细粒度变更审计日志
			for key, newTerm := range newGlossaryMap {
				oldTerm, exists := oldGlossaryMap[key]
				if !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "新增术语", newTerm.Term,
						fmt.Sprintf("新增专有术语 [%s] (%s)", newTerm.Term, newTerm.FullName),
						fmt.Sprintf("适用服务: %s, 所属模块: %s, 业务机理: %s, 连锁影响: %s", newTerm.StorageType, newTerm.Module, newTerm.Definition, newTerm.FailureImpact),
						"success", "", 0)
				} else {
					patternsEqual := func(a, b []string) bool {
						if len(a) != len(b) {
							return false
						}
						m := make(map[string]bool, len(a))
						for _, v := range a {
							m[v] = true
						}
						for _, v := range b {
							if !m[v] {
								return false
							}
						}
						return true
					}
					if strings.TrimSpace(oldTerm.FullName) != strings.TrimSpace(newTerm.FullName) ||
						strings.TrimSpace(oldTerm.StorageType) != strings.TrimSpace(newTerm.StorageType) ||
						strings.TrimSpace(oldTerm.Module) != strings.TrimSpace(newTerm.Module) ||
						strings.TrimSpace(oldTerm.Definition) != strings.TrimSpace(newTerm.Definition) ||
						strings.TrimSpace(oldTerm.FailureImpact) != strings.TrimSpace(newTerm.FailureImpact) ||
						!patternsEqual(oldTerm.CommonPatterns, newTerm.CommonPatterns) {
						specificAuditCount++
						s.RecordAuditLog(r, currentUser, "AI知识库", "修改术语", newTerm.Term,
							fmt.Sprintf("修改专有术语 [%s] (%s)", newTerm.Term, newTerm.FullName),
							fmt.Sprintf("适用服务: %s, 所属模块: %s, 业务机理: %s, 连锁影响: %s", newTerm.StorageType, newTerm.Module, newTerm.Definition, newTerm.FailureImpact),
							"success", "", 0)
					}
				}
			}
			for key, oldTerm := range oldGlossaryMap {
				if _, exists := newGlossaryMap[key]; !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "删除术语", oldTerm.Term,
						fmt.Sprintf("删除专有术语 [%s] (%s)", oldTerm.Term, oldTerm.FullName),
						fmt.Sprintf("已从专有知识库中移除该术语定义 (所属模块: %s)", oldTerm.Module),
						"success", "", 0)
				}
			}
		}

		if payload.Workflows != nil {
			oldWorkflows, _ := s.store.GetAIWorkflows()
			oldWfMap := make(map[string]model.AIWorkflowDefinition, len(oldWorkflows))
			for _, wf := range oldWorkflows {
				key := strings.ToLower(strings.TrimSpace(wf.ID))
				if key != "" {
					oldWfMap[key] = wf
				}
			}

			newWfMap := make(map[string]model.AIWorkflowDefinition, len(payload.Workflows))
			for i := range payload.Workflows {
				wf := &payload.Workflows[i]
				wf.StorageType = strings.TrimSpace(wf.StorageType)
				if wf.StorageType == "" {
					http.Error(w, fmt.Sprintf("业务流程 [%s] 必须选择适用服务类型", wf.Name), http.StatusBadRequest)
					return
				}
				cats := strings.Split(wf.StorageType, ",")
				for _, c := range cats {
					cTrim := strings.TrimSpace(c)
					if cTrim == "" {
						continue
					}
					if strings.EqualFold(cTrim, "ALL") || strings.EqualFold(cTrim, "Generic") || cTrim == "*" {
						continue
					}
					catObj, _ := s.store.GetCategoryByName(cTrim)
					if catObj == nil {
						http.Error(w, fmt.Sprintf("业务流程 [%s] 所选适用服务类型 [%s] 不在已配置服务列表中", wf.Name, cTrim), http.StatusBadRequest)
						return
					}
				}
				key := strings.ToLower(strings.TrimSpace(wf.ID))
				if key != "" {
					newWfMap[key] = *wf
				}
			}

			_ = s.store.SaveAIWorkflows(payload.Workflows)

			// 智能比对新旧流程状态机记录变更审计日志
			for key, newWf := range newWfMap {
				oldWf, exists := oldWfMap[key]
				if !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "新增业务流程", newWf.ID,
						fmt.Sprintf("新增业务流程状态机 [%s] (%s)", newWf.Name, newWf.ID),
						fmt.Sprintf("适用服务: %s, 阶段数: %d, 描述: %s", newWf.StorageType, len(newWf.Stages), newWf.Description),
						"success", "", 0)
				} else {
					if oldWf.Name != newWf.Name || oldWf.StorageType != newWf.StorageType || oldWf.Description != newWf.Description || len(oldWf.Stages) != len(newWf.Stages) {
						specificAuditCount++
						s.RecordAuditLog(r, currentUser, "AI知识库", "修改业务流程", newWf.ID,
							fmt.Sprintf("修改业务流程状态机 [%s] (%s)", newWf.Name, newWf.ID),
							fmt.Sprintf("适用服务: %s, 阶段数: %d, 描述: %s", newWf.StorageType, len(newWf.Stages), newWf.Description),
							"success", "", 0)
					}
				}
			}
			for key, oldWf := range oldWfMap {
				if _, exists := newWfMap[key]; !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "删除业务流程", oldWf.ID,
						fmt.Sprintf("删除业务流程状态机 [%s] (%s)", oldWf.Name, oldWf.ID),
						"已从知识库中移除该业务流程状态机定义",
						"success", "", 0)
				}
			}
		}

		if payload.NoiseRules != nil {
			_ = s.store.SaveAINoiseRules(payload.NoiseRules)
		}

		_ = s.aiSvc.ReloadKnowledge()

		// 若未发生单个术语或流程的具体增删改，记录通用兜底日志
		if specificAuditCount == 0 {
			s.RecordAuditLog(r, currentUser, "AI知识库", "更新AI知识库", "knowledge_base", "领域知识库",
				fmt.Sprintf("术语数: %d, 流程数: %d, 误报白名单数: %d", len(payload.Glossary), len(payload.Workflows), len(payload.NoiseRules)),
				"success", "", 0)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "message": "知识库已保存并生效"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIGlossaryExport 导出专业术语词典为 CSV (带 UTF-8 BOM，Excel 打开无乱码；词库为空时导出默认示例)
func (s *Server) handleAIGlossaryExport(w http.ResponseWriter, r *http.Request) {
	_, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"ai_glossary.csv\"")

	// 写入 UTF-8 BOM 避免 Excel/WPS 打开中文乱码
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{"term", "full_name", "module", "definition", "failure_impact", "common_patterns"})

	var terms []model.AIGlossaryTerm
	if s.store != nil {
		terms, _ = s.store.GetAIGlossary()
	}

	// 若当前词典为空，导出默认领域词典作为模板与示例
	if len(terms) == 0 {
		terms = ai.GetDefaultGlossary()
	}

	for _, t := range terms {
		pats := strings.Join(t.CommonPatterns, "; ")
		_ = writer.Write([]string{
			t.Term,
			t.FullName,
			t.Module,
			t.Definition,
			t.FailureImpact,
			pats,
		})
	}
}

// handleAIGlossaryImport 批量导入专业术语词典 (支持 CSV、JSON 文件及 JSON Body 上传，基于 Term 不区分大小写原子去重与更新)
func (s *Server) handleAIGlossaryImport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可批量导入专业术语词典", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var importedTerms []model.AIGlossaryTerm
	contentType := r.Header.Get("Content-Type")

	if strings.HasPrefix(contentType, "multipart/form-data") {
		err := r.ParseMultipartForm(10 << 20) // 最大 10MB
		if err != nil {
			http.Error(w, "文件解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "未找到上传的文件(表单字段名需为 file): "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()

		rawBytes, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = decodeToUTF8(rawBytes)

		filename := strings.ToLower(header.Filename)
		if strings.HasSuffix(filename, ".json") || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("[")) || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("{")) {
			var errParse error
			importedTerms, errParse = parseAIGlossaryFromJSON(rawBytes)
			if errParse != nil {
				http.Error(w, "JSON 格式解析失败: "+errParse.Error(), http.StatusBadRequest)
				return
			}
		} else {
			var errParse error
			importedTerms, errParse = parseAIGlossaryFromCSV(rawBytes)
			if errParse != nil {
				http.Error(w, errParse.Error(), http.StatusBadRequest)
				return
			}
		}
	} else {
		// application/json 格式
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		var errParse error
		importedTerms, errParse = parseAIGlossaryFromJSON(bodyBytes)
		if errParse != nil {
			http.Error(w, "JSON 请求体解析失败: "+errParse.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(importedTerms) == 0 {
		http.Error(w, "未能从导入内容中解析出有效的术语记录 (请检查 term 列是否为空)", http.StatusBadRequest)
		return
	}

	added, updated, skipped, err := s.store.ImportBatchAIGlossary(importedTerms)
	if err != nil {
		http.Error(w, "批量导入入库失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 重新加载 AI 知识库
	if s.aiSvc != nil {
		_ = s.aiSvc.ReloadKnowledge()
	}

	s.RecordAuditLog(r, currentUser, "AI知识库", "批量导入术语", "batch", "专业术语词典",
		fmt.Sprintf("批量导入专业术语词典完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", added, updated, skipped),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"added_count":    added,
		"updated_count":  updated,
		"skipped_count":  skipped,
		"total_imported": added + updated,
		"message":        fmt.Sprintf("批量导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条术语，AI 知识库已实时生效！", added, updated, skipped),
	})
}

// parseAIGlossaryFromCSV 从 CSV 字节流解析专业术语列表 (智能容错表头中英文别名、多模式分隔符)
func parseAIGlossaryFromCSV(rawBytes []byte) ([]model.AIGlossaryTerm, error) {
	reader := csv.NewReader(bytes.NewReader(rawBytes))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV 格式读取失败: %w", err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("CSV 文件内容为空或仅包含表头")
	}

	cleanStr := func(s string) string {
		s = strings.TrimPrefix(s, "\ufeff")
		return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
	}

	headerRow := records[0]
	colMap := make(map[string]int)
	for i, h := range headerRow {
		colMap[cleanStr(h)] = i
	}

	findCol := func(names ...string) int {
		for _, name := range names {
			if idx, ok := colMap[cleanStr(name)]; ok {
				return idx
			}
		}
		return -1
	}

	termIdx := findCol("term", "术语", "缩写", "专有名词", "名称", "name")
	fullNameIdx := findCol("full_name", "fullname", "全称", "英文全称")
	moduleIdx := findCol("module", "所属模块", "模块", "组件")
	defIdx := findCol("definition", "定义", "机理定义", "核心业务机理定义", "解释", "说明", "desc", "description")
	impactIdx := findCol("failure_impact", "failureimpact", "impact", "故障影响", "影响", "异常影响", "连锁反应与影响", "异常连锁反应与影响")
	patternIdx := findCol("common_patterns", "commonpatterns", "patterns", "常见特征模式", "特征模式", "特征词", "日志常见匹配词", "匹配词", "匹配模式")

	var terms []model.AIGlossaryTerm
	for _, row := range records[1:] {
		getVal := func(idx int) string {
			if idx >= 0 && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
			return ""
		}

		term := getVal(termIdx)
		if term == "" {
			continue
		}

		patStr := getVal(patternIdx)
		var patterns []string
		if patStr != "" {
			splitFn := func(c rune) bool {
				return c == ';' || c == '；' || c == ',' || c == '，' || c == '|' || c == '\n' || c == '\r'
			}
			for _, part := range strings.FieldsFunc(patStr, splitFn) {
				p := strings.TrimSpace(part)
				if p != "" {
					patterns = append(patterns, p)
				}
			}
		}

		terms = append(terms, model.AIGlossaryTerm{
			Term:           term,
			FullName:       getVal(fullNameIdx),
			Module:         getVal(moduleIdx),
			Definition:     getVal(defIdx),
			FailureImpact:  getVal(impactIdx),
			CommonPatterns: patterns,
		})
	}

	return terms, nil
}

// parseAIGlossaryFromJSON 从 JSON 字节流解析专业术语列表 (支持纯数组或带 glossary/terms/data/items 包装的对象)
func parseAIGlossaryFromJSON(rawBytes []byte) ([]model.AIGlossaryTerm, error) {
	var directList []model.AIGlossaryTerm
	if err := json.Unmarshal(rawBytes, &directList); err == nil && len(directList) > 0 {
		var valid []model.AIGlossaryTerm
		for _, t := range directList {
			if strings.TrimSpace(t.Term) != "" {
				valid = append(valid, t)
			}
		}
		if len(valid) > 0 {
			return valid, nil
		}
	}

	var wrapper struct {
		Glossary []model.AIGlossaryTerm `json:"glossary"`
		Terms    []model.AIGlossaryTerm `json:"terms"`
		Data     []model.AIGlossaryTerm `json:"data"`
		Items    []model.AIGlossaryTerm `json:"items"`
	}
	if err := json.Unmarshal(rawBytes, &wrapper); err != nil {
		return nil, err
	}

	var candidate []model.AIGlossaryTerm
	if len(wrapper.Glossary) > 0 {
		candidate = wrapper.Glossary
	} else if len(wrapper.Terms) > 0 {
		candidate = wrapper.Terms
	} else if len(wrapper.Data) > 0 {
		candidate = wrapper.Data
	} else if len(wrapper.Items) > 0 {
		candidate = wrapper.Items
	}

	var valid []model.AIGlossaryTerm
	for _, t := range candidate {
		if strings.TrimSpace(t.Term) != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		return nil, fmt.Errorf("未能从 JSON 中解析出包含有效 term 字段的术语列表")
	}
	return valid, nil
}

// handleAINoise 误报规则增删改查与标记接口
func (s *Server) handleAINoise(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.GetAINoiseRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rules == nil {
			rules = []model.AINoiseRule{}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		var req struct {
			ID              string `json:"id"`
			Pattern         string `json:"pattern"`
			MatchType       string `json:"match_type"`
			FilePathPattern string `json:"file_path_pattern"`
			Reason          string `json:"reason"`
			StorageType     string `json:"storage_type"`
			Enabled         *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Pattern) == "" {
			http.Error(w, "Pattern 不能为空", http.StatusBadRequest)
			return
		}

		matchType := strings.ToLower(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "exact"
		}
		// 验证合法 match_type
		switch matchType {
		case "exact", "template", "normalized", "contains", "prefix", "regex":
		default:
			http.Error(w, "不支持的匹配类型: "+matchType+"，可选: exact, template, normalized, contains, prefix, regex", http.StatusBadRequest)
			return
		}

		pattern := strings.TrimSpace(req.Pattern)
		if matchType == "regex" {
			if _, err := regexp.Compile(pattern); err != nil {
				http.Error(w, "无效的正则表达式: "+err.Error(), http.StatusBadRequest)
				return
			}
		} else if matchType == "template" {
			if _, err := ai.CompileDrainTemplateToRegex(pattern); err != nil {
				http.Error(w, "无效的聚类模板: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = fmt.Sprintf("由工程师 %s 于 %s 手动标记为非致命误报", currentUser.Username, time.Now().Format("2006-01-02 15:04"))
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(req.StorageType, true)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		storageType := normStorage

		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}

		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = fmt.Sprintf("NOISE-CUSTOM-%d", time.Now().UnixNano())
		}

		// 检查重复误报抑制规则拦截 (排除自身ID)
		existingNoiseRules, _ := s.store.GetAINoiseRules()
		for _, er := range existingNoiseRules {
			if id != "" && er.ID == id {
				continue
			}
			samePattern := strings.TrimSpace(er.Pattern) == pattern
			sameFile := strings.TrimSpace(er.FilePathPattern) == strings.TrimSpace(req.FilePathPattern)
			sameType := noiseCategoriesOverlap(er.StorageType, storageType)
			if samePattern && sameFile && sameType {
				http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的误报抑制规则 (ID: %s, 组件: %s)", er.ID, er.StorageType), http.StatusBadRequest)
				return
			}
		}

		now := time.Now()
		rule := model.AINoiseRule{
			ID:              id,
			Pattern:         pattern,
			MatchType:       matchType,
			FilePathPattern: strings.TrimSpace(req.FilePathPattern),
			Reason:          reason,
			StorageType:     storageType,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}

		canDirectAdd := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseAdd)
		if canDirectAdd {
			if err := s.store.SaveSingleAINoiseRule(rule); err != nil {
				http.Error(w, "保存误报规则失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			_ = s.aiSvc.ReloadKnowledge()

			s.RecordAuditLog(r, currentUser, "noise", "add", rule.ID, rule.Pattern,
				fmt.Sprintf("组件: %s, 作用路径: %s, 原因: %s", rule.StorageType, rule.FilePathPattern, rule.Reason),
				"success", "", 0)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "ok",
				"direct":  true,
				"message": "已成功保存误报抑制规则，消噪引擎已实时更新生效！",
				"rule":    rule,
			})
			return
		}

		// 普通用户无免审直接添加权限：自动转入提案审核流
		proposal := model.AINoiseProposal{
			ID:            fmt.Sprintf("prop_%d", time.Now().UnixNano()),
			Rule:          rule,
			SubmittedBy:   currentUser.Username,
			SubmitterRole: currentUser.Role,
			ArchiveID:     strings.TrimSpace(r.URL.Query().Get("archive_id")),
			SourceLogFile: strings.TrimSpace(req.FilePathPattern),
			Status:        "pending",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := s.store.SaveSingleAINoiseProposal(proposal); err != nil {
			http.Error(w, "提交误报审核工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "noise", "propose", proposal.ID, proposal.Rule.Pattern,
			fmt.Sprintf("提报误报工单: 组件 %s, 归档包 %s", proposal.Rule.StorageType, proposal.ArchiveID),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "pending",
			"direct":   false,
			"pending":  true,
			"message":  "您当前暂无免审直接添加权限，已为您提交误报屏蔽申请，待管理员审核通过后生效！",
			"proposal": proposal,
		})

	case http.MethodDelete:
		if !(currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseDelete)) {
			http.Error(w, "您没有删除误报规则的权限", http.StatusForbidden)
			return
		}

		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			var body struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				id = strings.TrimSpace(body.ID)
			}
		}
		if id == "" {
			http.Error(w, "必须提供规则 ID", http.StatusBadRequest)
			return
		}

		if err := s.store.DeleteAINoiseRule(id); err != nil {
			http.Error(w, "删除误报规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.aiSvc.ReloadKnowledge()

		s.RecordAuditLog(r, currentUser, "noise", "delete", id, "", "删除误报过滤规则", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已成功删除该误报抑制规则！",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAINoiseProposals 误报审核提案管理接口 (GET / POST / DELETE)
func (s *Server) handleAINoiseProposals(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	isReviewer := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseReview)

	switch r.Method {
	case http.MethodGet:
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		proposals, err := s.store.GetAINoiseProposals()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		filtered := make([]model.AINoiseProposal, 0, len(proposals))
		for _, p := range proposals {
			// 普通用户只能查看自己提报的工单
			if !isReviewer && p.SubmittedBy != currentUser.Username {
				continue
			}
			if statusFilter != "" && p.Status != statusFilter {
				continue
			}
			filtered = append(filtered, p)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(filtered)

	case http.MethodPost:
		var proposal model.AINoiseProposal
		if err := json.NewDecoder(r.Body).Decode(&proposal); err != nil || strings.TrimSpace(proposal.Rule.Pattern) == "" {
			http.Error(w, "无效的工单请求体或 Pattern 为空", http.StatusBadRequest)
			return
		}
		proposal.SubmittedBy = currentUser.Username
		proposal.SubmitterRole = currentUser.Role
		proposal.Status = "pending"
		if proposal.ID == "" {
			proposal.ID = fmt.Sprintf("prop_%d", time.Now().UnixNano())
		}
		now := time.Now()
		proposal.CreatedAt = now
		proposal.UpdatedAt = now

		if err := s.store.SaveSingleAINoiseProposal(proposal); err != nil {
			http.Error(w, "保存工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"message":  "误报审核工单已成功提报，等待管理员审批！",
			"proposal": proposal,
		})

	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			var body struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				id = strings.TrimSpace(body.ID)
			}
		}
		if id == "" {
			http.Error(w, "必须提供工单 ID", http.StatusBadRequest)
			return
		}

		prop, err := s.store.GetAINoiseProposal(id)
		if err != nil {
			http.Error(w, "工单不存在: "+err.Error(), http.StatusNotFound)
			return
		}
		// 校验删除权限：管理员、审批人，或本人在 pending 状态下撤回
		canDelete := isReviewer || (prop.SubmittedBy == currentUser.Username && prop.Status == "pending")
		if !canDelete {
			http.Error(w, "您无权撤回或删除此工单", http.StatusForbidden)
			return
		}

		if err := s.store.DeleteAINoiseProposal(id); err != nil {
			http.Error(w, "删除工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "noise", "proposal_delete", id, prop.Rule.Pattern,
			fmt.Sprintf("撤回/删除工单状态: %s", prop.Status), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已成功删除/撤回该误报工单！",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAINoiseProposalReview 管理员审核误报工单 (POST)
func (s *Server) handleAINoiseProposalReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	isReviewer := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseReview)
	if !isReviewer {
		http.Error(w, "您没有审核误报工单的权限，需要管理员或审核员权限", http.StatusForbidden)
		return
	}

	var req struct {
		ID      string `json:"id"`
		Action  string `json:"action"` // approve | reject
		Comment string `json:"comment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		http.Error(w, "缺少必要参数 id", http.StatusBadRequest)
		return
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "approve" && action != "reject" {
		http.Error(w, "无效的审核动作 action，仅支持 approve 或 reject", http.StatusBadRequest)
		return
	}

	approvedRule, err := s.store.ReviewAINoiseProposal(req.ID, action == "approve", currentUser.Username, strings.TrimSpace(req.Comment))
	if err != nil {
		http.Error(w, "审核处理失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if action == "approve" {
		_ = s.aiSvc.ReloadKnowledge()
	}

	s.RecordAuditLog(r, currentUser, "noise", "proposal_review", req.ID, action,
		fmt.Sprintf("动作: %s, 审批意见: %s", action, req.Comment), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"action":  action,
		"message": fmt.Sprintf("工单审核完成: %s", map[bool]string{true: "已批准生效并入库", false: "已驳回"}[action == "approve"]),
		"rule":    approvedRule,
	})
}

// handleAINoiseTemplate 供用户导出误报过滤规则 (CSV 格式，带 UTF-8 BOM 兼容 Excel)
func (s *Server) handleAINoiseTemplate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"noise_rules.csv\"")

	// 写入 UTF-8 BOM 避免 Excel 打开中文乱码
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{"pattern", "match_type", "file_path_pattern", "storage_type", "reason", "enabled"})

	var rules []model.AINoiseRule
	if s.store != nil {
		rules, _ = s.store.GetAINoiseRules()
	}

	// 1. 若当前不存在规则，导出示例数据
	if len(rules) == 0 {
		examples := [][]string{
			{"heartbeat ping timeout, retry succeeded", "exact", "osd.0.log", "CEPH", "心跳瞬时抖动良性重试，非故障", "true"},
			{"DataNode: Received block of size * from /10.*.*.*", "normalized", "hadoop-datanode.log", "HDFS", "正常数据分块汇报", "true"},
			{"Connection reset by peer", "contains", "", "ALL", "客户端正常主动断开连接", "true"},
			{"[DEBUG] Cache hit for key", "prefix", "", "ALL", "调试级良性缓存日志", "true"},
			{`task \d+ finished in \d+ms`, "regex", "", "ALL", "任务正常结束耗时统计正则兜底", "true"},
		}

		for _, ex := range examples {
			_ = writer.Write(ex)
		}
		return
	}

	// 2. 存在规则则导出所有规则
	for _, rule := range rules {
		enabledStr := "true"
		if !rule.Enabled {
			enabledStr = "false"
		}
		_ = writer.Write([]string{
			rule.Pattern,
			rule.MatchType,
			rule.FilePathPattern,
			rule.StorageType,
			rule.Reason,
			enabledStr,
		})
	}
}

// handleAINoiseImport 批量导入误报过滤规则 (支持 CSV 文件、JSON 文件上传及 JSON Payload)
func (s *Server) handleAINoiseImport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可批量导入误报抑制规则", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var importedRules []model.AINoiseRule
	contentType := r.Header.Get("Content-Type")

	if strings.HasPrefix(contentType, "multipart/form-data") {
		// 上传文件方式
		err := r.ParseMultipartForm(10 << 20) // 最大 10MB
		if err != nil {
			http.Error(w, "文件解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "未找到上传的文件(表单字段名需为 file): "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()

		rawBytes, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = decodeToUTF8(rawBytes)

		filename := strings.ToLower(header.Filename)
		if strings.HasSuffix(filename, ".json") || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("[")) || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("{")) {
			// JSON 格式解析 (自适应支持直接数组、包裹对象及包含 settings.unmatched_log_exclude_patterns 的配置)
			var errParse error
			importedRules, errParse = parseAINoiseRulesFromJSON(rawBytes)
			if errParse != nil {
				http.Error(w, "JSON 格式解析失败: "+errParse.Error(), http.StatusBadRequest)
				return
			}
		} else {
			// CSV 格式解析 (默认)
			reader := csv.NewReader(bytes.NewReader(rawBytes))
			reader.FieldsPerRecord = -1 // 允许灵活列数
			reader.LazyQuotes = true

			records, err := reader.ReadAll()
			if err != nil {
				http.Error(w, "CSV 格式读取失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			if len(records) < 2 {
				http.Error(w, "CSV 文件内容为空或仅包含表头", http.StatusBadRequest)
				return
			}

			// 解析表头映射
			cleanStr := func(s string) string {
				s = strings.TrimPrefix(s, "\ufeff")
				return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
			}
			headerRow := records[0]
			colMap := make(map[string]int)
			for i, h := range headerRow {
				colMap[cleanStr(h)] = i
			}

			getCol := func(row []string, names ...string) string {
				for _, name := range names {
					if idx, ok := colMap[cleanStr(name)]; ok && idx < len(row) {
						val := strings.TrimSpace(row[idx])
						if val != "" {
							return val
						}
					}
				}
				return ""
			}

			now := time.Now()
			for lineIdx, row := range records[1:] {
				pattern := getCol(row, "pattern", "特征", "匹配特征", "误报特征")
				if pattern == "" {
					continue
				}
				matchType := strings.ToLower(getCol(row, "match_type", "匹配类型", "类型", "模式"))
				if matchType == "" {
					matchType = "exact"
				}
				switch matchType {
				case "exact", "template", "normalized", "contains", "prefix", "regex":
				default:
					matchType = "exact"
				}

				if matchType == "regex" {
					if _, err := regexp.Compile(pattern); err != nil {
						log.Printf("[NoiseImport] 第 %d 行正则无效，已跳过: %s (%v)", lineIdx+2, pattern, err)
						continue
					}
				} else if matchType == "template" {
					if _, err := ai.CompileDrainTemplateToRegex(pattern); err != nil {
						log.Printf("[NoiseImport] 第 %d 行聚类模板无效，已跳过: %s (%v)", lineIdx+2, pattern, err)
						continue
					}
				}

				enabledStr := strings.ToLower(getCol(row, "enabled", "状态", "启用", "是否启用"))
				enabled := enabledStr != "false" && enabledStr != "0"

				storageType := getCol(row, "storage_type", "服务类型", "服务分类", "服务", "组件类型", "组件", "分类", "组件分类", "category", "component")
				if storageType == "" {
					storageType = "ALL"
				}
				reason := getCol(row, "reason", "原因", "误报原因", "免检说明", "说明")
				if reason == "" {
					reason = fmt.Sprintf("由工程师 %s 批量导入", currentUser.Username)
				}

				importedRules = append(importedRules, model.AINoiseRule{
					ID:              getCol(row, "id"),
					Pattern:         pattern,
					MatchType:       matchType,
					FilePathPattern: getCol(row, "file_path_pattern"),
					Reason:          reason,
					StorageType:     storageType,
					Enabled:         enabled,
					CreatedAt:       now,
					UpdatedAt:       now,
				})
			}
		}
	} else {
		// application/json 格式批量导入
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		var errParse error
		importedRules, errParse = parseAINoiseRulesFromJSON(bodyBytes)
		if errParse != nil {
			http.Error(w, "JSON 请求体解析失败: "+errParse.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(importedRules) == 0 {
		http.Error(w, "未能从文件中解析出有效的规则记录 (请检查 pattern 列是否为空)", http.StatusBadRequest)
		return
	}

	// 调用 store 批量入库 (支持同特征全匹配去重跳过)
	added, updated, skipped, err := s.store.ImportBatchAINoiseRules(importedRules)
	if err != nil {
		http.Error(w, "批量导入入库失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 重新加载 AI 消噪索引引擎
	_ = s.aiSvc.ReloadKnowledge()

	s.RecordAuditLog(r, currentUser, "noise", "import", "batch", "",
		fmt.Sprintf("批量导入误报规则完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", added, updated, skipped),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"added_count":    added,
		"updated_count":  updated,
		"skipped_count":  skipped,
		"total_imported": added + updated,
		"message":        fmt.Sprintf("批量导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条规则，消噪引擎已实时生效！", added, updated, skipped),
	})
}

// inferNoiseStorageTypeFromFilter 从初筛正则中推断所属存储分类
func inferNoiseStorageTypeFromFilter(filterPattern string) string {
	if filterPattern == "" {
		return "ALL"
	}
	filterModuleRegex := regexp.MustCompile(`\\?\[([A-Za-z0-9_]+)\\?\]`)
	matches := filterModuleRegex.FindAllStringSubmatch(filterPattern, -1)
	for _, m := range matches {
		if len(m) > 1 {
			tag := strings.ToUpper(m[1])
			if tag != "WARN" && tag != "WARNING" && tag != "ERR" && tag != "ERROR" && tag != "INFO" && tag != "FATAL" && tag != "DEBUG" {
				return tag
			}
		}
	}
	lower := strings.ToLower(filterPattern)
	switch {
	case strings.Contains(lower, "index"):
		return "INDEX"
	case strings.Contains(lower, "block"):
		return "BLOCK"
	case strings.Contains(lower, "cache"):
		return "CACHE"
	case strings.Contains(lower, "ceph") || strings.Contains(lower, "osd"):
		return "Ceph"
	case strings.Contains(lower, "hdfs"):
		return "HDFS"
	case strings.Contains(lower, "minio"):
		return "MinIO"
	case strings.Contains(lower, "gluster"):
		return "GlusterFS"
	default:
		return "ALL"
	}
}

// parseAINoiseRulesFromJSON 解析 JSON 数据流中的误报规则 (自适应标准列表与 settings 排除模式配置)
func parseAINoiseRulesFromJSON(rawBytes []byte) ([]model.AINoiseRule, error) {
	var rules []model.AINoiseRule
	if err := json.Unmarshal(rawBytes, &rules); err == nil && len(rules) > 0 {
		return rules, nil
	}

	var wrapper struct {
		Settings struct {
			UnmatchedLogFilterPattern   string   `json:"unmatched_log_filter_pattern"`
			UnmatchedLogExcludePatterns []string `json:"unmatched_log_exclude_patterns"`
		} `json:"settings"`
		Config struct {
			UnmatchedLogFilterPattern   string   `json:"unmatched_log_filter_pattern"`
			UnmatchedLogExcludePatterns []string `json:"unmatched_log_exclude_patterns"`
		} `json:"config"`
		UnmatchedLogFilterPattern   string             `json:"unmatched_log_filter_pattern"`
		UnmatchedLogExcludePatterns []string           `json:"unmatched_log_exclude_patterns"`
		Rules                       []model.AINoiseRule `json:"rules"`
		Data                        []model.AINoiseRule `json:"data"`
		Items                       []model.AINoiseRule `json:"items"`
	}

	if err := json.Unmarshal(rawBytes, &wrapper); err != nil {
		return nil, err
	}

	var excludePatterns []string
	filterPat := ""
	if len(wrapper.Settings.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.Settings.UnmatchedLogExcludePatterns
		filterPat = wrapper.Settings.UnmatchedLogFilterPattern
	} else if len(wrapper.Config.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.Config.UnmatchedLogExcludePatterns
		filterPat = wrapper.Config.UnmatchedLogFilterPattern
	} else if len(wrapper.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.UnmatchedLogExcludePatterns
		filterPat = wrapper.UnmatchedLogFilterPattern
	}

	if len(excludePatterns) > 0 {
		storageType := inferNoiseStorageTypeFromFilter(filterPat)
		now := time.Now()
		funcNameRe := regexp.MustCompile(`^([a-zA-Z0-9_]{3,})`)
		for _, p := range excludePatterns {
			cleanP := strings.TrimSpace(p)
			if cleanP == "" {
				continue
			}
			reason := fmt.Sprintf("[%s] 未匹配日志排除模式 (假告警/误报过滤)", storageType)
			if m := funcNameRe.FindStringSubmatch(cleanP); len(m) > 1 {
				reason = fmt.Sprintf("[%s] 过滤已知良性误报与抑制打印日志: %s", storageType, m[1])
			}
			rules = append(rules, model.AINoiseRule{
				Pattern:         cleanP,
				MatchType:       "regex",
				FilePathPattern: "*",
				StorageType:     storageType,
				Reason:          reason,
				Enabled:         true,
				CreatedAt:       now,
				UpdatedAt:       now,
			})
		}
		return rules, nil
	}

	var candidate []model.AINoiseRule
	if len(wrapper.Rules) > 0 {
		candidate = wrapper.Rules
	} else if len(wrapper.Data) > 0 {
		candidate = wrapper.Data
	} else if len(wrapper.Items) > 0 {
		candidate = wrapper.Items
	}

	for _, r := range candidate {
		if strings.TrimSpace(r.Pattern) != "" {
			rules = append(rules, r)
		}
	}

	if len(rules) == 0 {
		return nil, fmt.Errorf("未能从 JSON 中解析出有效的误报过滤规则")
	}
	return rules, nil
}




