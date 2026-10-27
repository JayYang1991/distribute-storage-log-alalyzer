package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupTestServerForTokens(t *testing.T) (*Server, *store.Store, string, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "token_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin_password"

	st, err := store.NewStore(cfg)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("创建 store 失败: %v", err)
	}

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 模拟 admin 登录生成 session token
	adminToken := "session_admin_token"
	srv.sessions.Store(adminToken, SessionInfo{
		Username:  "admin",
		Role:      model.RoleAdmin,
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})

	cleanup := func() {
		_ = st.Close()
		_ = os.RemoveAll(tmpDir)
	}

	return srv, st, adminToken, cleanup
}

// TestAPIToken_Lifecycle 测试 API Token 的创建、查询、冲突检查、吊销与删除
func TestAPIToken_Lifecycle(t *testing.T) {
	srv, st, adminToken, cleanup := setupTestServerForTokens(t)
	defer cleanup()

	// 1. 创建普通用户 user1，用于非管理员权限检查与名字冲突测试
	u := &model.User{
		ID:          "usr_01",
		Username:    "user1",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(u)
	srv.sessions.Store("session_user1", SessionInfo{
		Username:  "user1",
		Role:      model.RoleUser,
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})

	// 非管理员尝试创建 Token 应该返回 403
	body, _ := json.Marshal(map[string]interface{}{
		"name":        "ci-agent",
		"permissions": []string{model.PermArchiveUpload},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer session_user1")
	w := httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("非管理员创建 Token 期望 403，实际得到 %d", w.Code)
	}

	// 2. 名称冲突检查：尝试创建与已有用户同名的 Token
	bodyConflictUser, _ := json.Marshal(map[string]interface{}{
		"name":        "user1",
		"permissions": []string{model.PermArchiveUpload},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(bodyConflictUser))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("与用户同名应返回 409 Conflict，实际得到 %d", w.Code)
	}

	// 3. 管理员成功创建独立 Token
	bodyCreate, _ := json.Marshal(map[string]interface{}{
		"name":              "ci-pipeline-uploader",
		"permissions":       []string{model.PermArchiveUpload, model.PermArchiveView},
		"space_quota_bytes": 1024 * 1024 * 500,
		"description":       "Jenkins CI/CD 日志自动上传专用凭证",
		"expires_in_days":   30,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(bodyCreate))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("管理员创建 Token 失败: %d, %s", w.Code, w.Body.String())
	}

	var createdToken model.APIToken
	if err := json.Unmarshal(w.Body.Bytes(), &createdToken); err != nil {
		t.Fatalf("解析创建响应失败: %v", err)
	}
	if createdToken.Name != "ci-pipeline-uploader" {
		t.Errorf("Token 名称不匹配: %s", createdToken.Name)
	}
	if !strings.HasPrefix(createdToken.Token, "dlat_") {
		t.Errorf("返回的明文 Token 应包含 dlat_ 前缀: %s", createdToken.Token)
	}
	if createdToken.TokenHash == "" {
		t.Errorf("TokenHash 不能为空")
	}
	if createdToken.ExpiresAt == nil {
		t.Errorf("过期时间应不为空")
	}

	// 4. 重复 Token 名称冲突检查
	req = httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(bodyCreate))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("重复 Token 名称应返回 409 Conflict，实际得到 %d", w.Code)
	}

	// 5. 管理员获取 Token 列表
	req = httptest.NewRequest(http.MethodGet, "/api/tokens", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("获取 Token 列表失败: %d", w.Code)
	}
	var tokenList []*model.APIToken
	_ = json.Unmarshal(w.Body.Bytes(), &tokenList)
	if len(tokenList) != 1 {
		t.Fatalf("Token 列表应有 1 个，实际: %d", len(tokenList))
	}
	if tokenList[0].Token != "" {
		t.Errorf("列表接口严禁泄露明文 Token！实际: %s", tokenList[0].Token)
	}
	if tokenList[0].TokenPrefix == "" {
		t.Errorf("列表接口应展示安全脱敏前缀")
	}

	// 6. 吊销 Token
	revokeReq := httptest.NewRequest(http.MethodPost, "/api/tokens/"+createdToken.ID+"/revoke", nil)
	revokeReq.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokenItem(w, revokeReq)
	if w.Code != http.StatusOK {
		t.Fatalf("吊销 Token 失败: %d, %s", w.Code, w.Body.String())
	}

	// 验证吊销后鉴权失败
	authReq := httptest.NewRequest(http.MethodGet, "/api/archives", nil)
	authReq.Header.Set("Authorization", "Bearer "+createdToken.Token)
	user, err := srv.authenticate(authReq)
	if err == nil || user != nil {
		t.Fatalf("吊销后的 Token 不应通过鉴权")
	}
	if !strings.Contains(err.Error(), "吊销") {
		t.Errorf("期望返回吊销提示，实际: %v", err)
	}

	// 7. 重新启用 Token
	enableReq := httptest.NewRequest(http.MethodPost, "/api/tokens/"+createdToken.ID+"/enable", nil)
	enableReq.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokenItem(w, enableReq)
	if w.Code != http.StatusOK {
		t.Fatalf("启用 Token 失败: %d, %s", w.Code, w.Body.String())
	}

	// 验证启用后鉴权成功
	user, err = srv.authenticate(authReq)
	if err != nil || user == nil {
		t.Fatalf("启用后的 Token 应通过鉴权: %v", err)
	}
	if user.Username != "ci-pipeline-uploader" {
		t.Errorf("鉴权主体应为 Token 独立名称，实际: %s", user.Username)
	}

	// 8. 删除 Token
	delReq := httptest.NewRequest(http.MethodDelete, "/api/tokens/"+createdToken.ID, nil)
	delReq.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokenItem(w, delReq)
	if w.Code != http.StatusOK {
		t.Fatalf("删除 Token 失败: %d, %s", w.Code, w.Body.String())
	}

	// 验证删除后鉴权失败
	_, err = srv.authenticate(authReq)
	if err == nil {
		t.Fatalf("删除后的 Token 不应通过鉴权")
	}
}

// TestAPIToken_IndependentAuditAndFineGrainedPermissions 测试 Token 独立身份记录与细粒度权限控制
func TestAPIToken_IndependentAuditAndFineGrainedPermissions(t *testing.T) {
	srv, st, adminToken, cleanup := setupTestServerForTokens(t)
	defer cleanup()

	// 1. 创建一个仅拥有上传权限的 Token
	uploadOnlyBody, _ := json.Marshal(map[string]interface{}{
		"name":        "uploader-bot",
		"permissions": []string{model.PermArchiveUpload},
		"description": "专用于自动化上传日志包",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(uploadOnlyBody))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建 uploader-bot 失败: %d, %s", w.Code, w.Body.String())
	}
	var uploaderToken model.APIToken
	_ = json.Unmarshal(w.Body.Bytes(), &uploaderToken)

	// 2. 创建一个仅拥有查看权限的 Token
	viewOnlyBody, _ := json.Marshal(map[string]interface{}{
		"name":        "viewer-bot",
		"permissions": []string{model.PermArchiveView},
		"description": "专用于报表系统查看日志列表",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(viewOnlyBody))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建 viewer-bot 失败: %d, %s", w.Code, w.Body.String())
	}
	var viewerToken model.APIToken
	_ = json.Unmarshal(w.Body.Bytes(), &viewerToken)

	// 3. 校验权限边界：
	// uploader-bot 尝试访问 /api/archives (需要 archive:view) 应被拒 403
	reqArchives := httptest.NewRequest(http.MethodGet, "/api/archives", nil)
	reqArchives.Header.Set("Authorization", "Bearer "+uploaderToken.Token)
	w = httptest.NewRecorder()
	srv.handleArchives(w, reqArchives)
	if w.Code != http.StatusForbidden {
		t.Fatalf("uploader-bot 无 archive:view 权限期望 403，实际得到 %d", w.Code)
	}

	// viewer-bot 访问 /api/archives 应该允许 200
	reqArchives = httptest.NewRequest(http.MethodGet, "/api/archives", nil)
	reqArchives.Header.Set("Authorization", "Bearer "+viewerToken.Token)
	w = httptest.NewRecorder()
	srv.handleArchives(w, reqArchives)
	if w.Code != http.StatusOK {
		t.Fatalf("viewer-bot 拥有 archive:view 权限期望 200，实际得到 %d", w.Code)
	}

	// 4. 验证鉴权支持 X-API-Token 请求头和 ?token= 查询参数
	reqHeader := httptest.NewRequest(http.MethodGet, "/api/archives", nil)
	reqHeader.Header.Set("X-API-Token", viewerToken.Token)
	w = httptest.NewRecorder()
	srv.handleArchives(w, reqHeader)
	if w.Code != http.StatusOK {
		t.Fatalf("X-API-Token 鉴权期望 200，实际: %d", w.Code)
	}

	reqQuery := httptest.NewRequest(http.MethodGet, "/api/archives?token="+viewerToken.Token, nil)
	w = httptest.NewRecorder()
	srv.handleArchives(w, reqQuery)
	if w.Code != http.StatusOK {
		t.Fatalf("?token= 鉴权期望 200，实际: %d", w.Code)
	}

	// 5. 验证操作审计日志记录以 Token 自己的名字和角色记录
	// 模拟一次 Token 执行的变更操作并写入审计日志
	uploaderUser, err := srv.authenticate(httptest.NewRequest(http.MethodGet, "/", nil))
	authReqWithToken := httptest.NewRequest(http.MethodGet, "/", nil)
	authReqWithToken.Header.Set("Authorization", "Bearer "+uploaderToken.Token)
	uploaderUser, err = srv.authenticate(authReqWithToken)
	if err != nil || uploaderUser == nil {
		t.Fatalf("Token 鉴权失败: %v", err)
	}

	srv.RecordAuditLog(authReqWithToken, uploaderUser, "日志归档", "上传日志包", "arc_test_001", "测试日志包", "Token自动化归档", "success", "", 12)

	auditLogs, _, err := st.GetAuditLogs(model.AuditLogFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询审计日志失败: %v", err)
	}
	var matchedAudit *model.AuditLog
	for i := range auditLogs {
		if auditLogs[i].TargetID == "arc_test_001" {
			matchedAudit = &auditLogs[i]
			break
		}
	}
	if matchedAudit == nil {
		t.Fatalf("未找到刚才记录的审计日志")
	}

	// 核心验证：审计日志中的用户名必须为 Token 的独立名字，角色必须为 token
	if matchedAudit.Username != "uploader-bot" {
		t.Errorf("审计日志记录的操作人期望为 uploader-bot，实际为: %s", matchedAudit.Username)
	}
	if matchedAudit.UserRole != "token" {
		t.Errorf("审计日志记录的角色期望为 token，实际为: %s", matchedAudit.UserRole)
	}
}

// TestAPIToken_QuotaEnforcement 测试 Token 独立存储配额限制
func TestAPIToken_QuotaEnforcement(t *testing.T) {
	srv, st, adminToken, cleanup := setupTestServerForTokens(t)
	defer cleanup()

	// 创建一个仅有 500 字节存储配额的 Token
	quotaBody, _ := json.Marshal(map[string]interface{}{
		"name":              "limited-token",
		"permissions":       []string{model.PermArchiveUpload},
		"space_quota_bytes": 500,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(quotaBody))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleAPITokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建 limited-token 失败: %d", w.Code)
	}

	// 校验配额：尝试上传 300 字节 -> 应成功
	if err := st.CheckUserQuota("limited-token", 300); err != nil {
		t.Fatalf("300 字节未超 500 字节配额，应通过: %v", err)
	}

	// 调整使用量增加 300 字节
	_ = st.AdjustUserStorageUsage("limited-token", 300)

	// 校验配额：再次尝试上传 250 字节 -> 超出配额，应拒绝
	if err := st.CheckUserQuota("limited-token", 250); err == nil {
		t.Fatalf("300 + 250 > 500 应触发配额超出报错，但没有报错")
	}

	// 释放存储 200 字节
	_ = st.AdjustUserStorageUsage("limited-token", -200)

	// 再次校验 150 字节 (100 + 150 = 250 <= 500) -> 应通过
	if err := st.CheckUserQuota("limited-token", 150); err != nil {
		t.Fatalf("释放后 250 <= 500 应通过: %v", err)
	}
}
