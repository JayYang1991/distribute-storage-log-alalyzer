package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestAdminEditUserAttributes(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "user_edit_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 初始化 admin 和 testuser
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:           "usr_admin",
		Username:     "admin",
		PasswordHash: string(adminHash),
		Role:         model.RoleAdmin,
		Status:       "active",
	})

	userHash, _ := bcrypt.GenerateFromPassword([]byte("user123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:              "usr_user01",
		Username:        "user01",
		PasswordHash:    string(userHash),
		Role:            model.RoleUser,
		Status:          "active",
		SpaceQuotaBytes: 1073741824, // 1GB
		DisplayName:     "张三",
		Email:           "zhangsan@example.com",
		Remark:          "测试用户",
	})

	// 模拟登录生成 Token
	adminToken := "token_admin_test"
	userToken := "token_user_test"
	server.sessions.Store(adminToken, "admin")
	server.sessions.Store(userToken, "user01")

	adminAuthHeader := "Bearer " + adminToken
	userAuthHeader := "Bearer " + userToken

	// 1. 普通用户尝试编辑自身或他人属性 -> 应返回 403 Forbidden
	hackBody, _ := json.Marshal(map[string]interface{}{
		"role": "admin",
	})
	reqHack := httptest.NewRequest(http.MethodPut, "/api/users/user01", bytes.NewReader(hackBody))
	reqHack.Header.Set("Authorization", userAuthHeader)
	wHack := httptest.NewRecorder()
	server.handleUserItem(wHack, reqHack)
	if wHack.Code != http.StatusForbidden {
		t.Fatalf("预期普通用户无权编辑用户返回 403，实际: %d", wHack.Code)
	}

	// 2. 管理员编辑用户 user01 的各项属性：角色、配额、显示名、邮箱、备注
	newQuota := int64(10737418240) // 10GB
	editBody, _ := json.Marshal(map[string]interface{}{
		"role":              "admin",
		"status":            "disabled",
		"space_quota_bytes": &newQuota,
		"display_name":      "张工 (运维主管)",
		"email":             "zhang@corp.internal",
		"remark":            "升级为运维管理员",
	})
	reqEdit := httptest.NewRequest(http.MethodPut, "/api/users/user01", bytes.NewReader(editBody))
	reqEdit.Header.Set("Authorization", adminAuthHeader)
	wEdit := httptest.NewRecorder()
	server.handleUserItem(wEdit, reqEdit)
	if wEdit.Code != http.StatusOK {
		t.Fatalf("预期管理员编辑成功返回 200，实际: %d, body: %s", wEdit.Code, wEdit.Body.String())
	}

	// 校验数据库中字段已正确持久化
	updatedUser, err := st.GetUserByUsername("user01")
	if err != nil {
		t.Fatalf("获取更新后用户失败: %v", err)
	}
	if updatedUser.Role != "admin" {
		t.Errorf("Role 预期 admin，实际: %s", updatedUser.Role)
	}
	if updatedUser.Status != "disabled" {
		t.Errorf("Status 预期 disabled，实际: %s", updatedUser.Status)
	}
	if updatedUser.SpaceQuotaBytes != newQuota {
		t.Errorf("SpaceQuotaBytes 预期 %d，实际: %d", newQuota, updatedUser.SpaceQuotaBytes)
	}
	if updatedUser.DisplayName != "张工 (运维主管)" {
		t.Errorf("DisplayName 预期 '张工 (运维主管)'，实际: %s", updatedUser.DisplayName)
	}
	if updatedUser.Email != "zhang@corp.internal" {
		t.Errorf("Email 预期 'zhang@corp.internal'，实际: %s", updatedUser.Email)
	}
	if updatedUser.Remark != "升级为运维管理员" {
		t.Errorf("Remark 预期 '升级为运维管理员'，实际: %s", updatedUser.Remark)
	}

	// 3. 验证已被禁用的用户登录被拒绝 (403 该用户已被禁用)
	loginBody, _ := json.Marshal(map[string]string{
		"username": "user01",
		"password": "user123",
	})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	wLogin := httptest.NewRecorder()
	server.handleLogin(wLogin, reqLogin)
	if wLogin.Code != http.StatusForbidden {
		t.Fatalf("预期禁用用户登录返回 403，实际: %d, body: %s", wLogin.Code, wLogin.Body.String())
	}

	// 4. 安全防护测试：尝试将 admin 降级为普通用户 -> 应返回 400 错误
	adminDowngradeBody, _ := json.Marshal(map[string]interface{}{
		"role": "user",
	})
	reqDowngrade := httptest.NewRequest(http.MethodPut, "/api/users/admin", bytes.NewReader(adminDowngradeBody))
	reqDowngrade.Header.Set("Authorization", adminAuthHeader)
	wDowngrade := httptest.NewRecorder()
	server.handleUserItem(wDowngrade, reqDowngrade)
	if wDowngrade.Code != http.StatusBadRequest {
		t.Fatalf("预期降级 admin 账号被阻止返回 400，实际: %d", wDowngrade.Code)
	}

	// 5. 安全防护测试：尝试禁用 admin 账号 -> 应返回 400 错误
	adminDisableBody, _ := json.Marshal(map[string]interface{}{
		"status": "disabled",
	})
	reqDisable := httptest.NewRequest(http.MethodPut, "/api/users/admin", bytes.NewReader(adminDisableBody))
	reqDisable.Header.Set("Authorization", adminAuthHeader)
	wDisable := httptest.NewRecorder()
	server.handleUserItem(wDisable, reqDisable)
	if wDisable.Code != http.StatusBadRequest {
		t.Fatalf("预期禁用 admin 账号被阻止返回 400，实际: %d", wDisable.Code)
	}

	t.Log("✔ 管理员编辑管理用户属性及安全防呆测试全量通过！")
}
