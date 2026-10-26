package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func setupUserImportTestServer(t *testing.T) (*Server, *store.Store, string, string, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "user_import_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("Failed to init store: %v", err)
	}

	server := NewServer(cfg, st, nil)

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
		ID:           "usr_normal",
		Username:     "normal_user",
		PasswordHash: string(userHash),
		Role:         model.RoleUser,
		Status:       "active",
	})

	adminToken := "tok_admin_import"
	userToken := "tok_normal_import"
	server.sessions.Store(adminToken, "admin")
	server.sessions.Store(userToken, "normal_user")

	cleanup := func() {
		st.Close()
		os.RemoveAll(tmpDir)
	}

	return server, st, adminToken, userToken, cleanup
}

func TestUserImport_AuthAndPermissions(t *testing.T) {
	server, _, adminToken, userToken, cleanup := setupUserImportTestServer(t)
	defer cleanup()

	// 1. 未登录访问 -> 401 Unauthorized
	req1 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte("[]")))
	w1 := httptest.NewRecorder()
	server.handleImportUsers(w1, req1)
	if w1.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized for anonymous request, got %d", w1.Code)
	}

	// 2. 普通用户访问 -> 403 Forbidden
	req2 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte("[]")))
	req2.Header.Set("Authorization", "Bearer "+userToken)
	w2 := httptest.NewRecorder()
	server.handleImportUsers(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for normal user, got %d", w2.Code)
	}

	// 3. 非 POST 请求 -> 405 MethodNotAllowed
	req3 := httptest.NewRequest(http.MethodGet, "/api/users/import", nil)
	req3.Header.Set("Authorization", "Bearer "+adminToken)
	w3 := httptest.NewRecorder()
	server.handleImportUsers(w3, req3)
	if w3.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 MethodNotAllowed for GET, got %d", w3.Code)
	}

	// 4. 空请求体 -> 400 BadRequest
	req4 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte("")))
	req4.Header.Set("Authorization", "Bearer "+adminToken)
	w4 := httptest.NewRecorder()
	server.handleImportUsers(w4, req4)
	if w4.Code != http.StatusBadRequest {
		t.Errorf("expected 400 BadRequest for empty body, got %d", w4.Code)
	}
}

func TestUserImport_JSONDirect(t *testing.T) {
	server, st, adminToken, _, cleanup := setupUserImportTestServer(t)
	defer cleanup()

	// 1. 单个用户 JSON 对象导入
	singleUserJSON := `{
		"username": "developer_alice",
		"password": "Password123!",
		"role": "user",
		"space_quota_bytes": 10737418240,
		"display_name": "爱丽丝",
		"email": "alice@corp.com",
		"remark": "存储开发工程师",
		"permissions": ["archive:view", "archive:upload", "search:query"]
	}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte(singleUserJSON)))
	req1.Header.Set("Authorization", "Bearer "+adminToken)
	req1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	server.handleImportUsers(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for single user import, got %d: %s", w1.Code, w1.Body.String())
	}

	u1, err := st.GetUserByUsername("developer_alice")
	if err != nil {
		t.Fatalf("failed to query created user: %v", err)
	}
	if u1.DisplayName != "爱丽丝" || u1.Role != model.RoleUser || u1.SpaceQuotaBytes != 10737418240 {
		t.Errorf("user properties mismatch: %+v", u1)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u1.PasswordHash), []byte("Password123!")); err != nil {
		t.Errorf("password verification failed: %v", err)
	}
	if !u1.HasPermission("search:query") || u1.HasPermission("rule:delete") {
		t.Errorf("unexpected permissions: %v", u1.Permissions)
	}

	// 2. 批量用户 JSON 数组导入 (包含管理员、普通用户、以及空密码错误用例)
	batchUsersJSON := `[
		{
			"username": "operator_bob",
			"password": "BobPassword999",
			"role": "user",
			"space_quota_bytes": 5368709120,
			"display_name": "鲍勃",
			"permissions": ["archive:view"]
		},
		{
			"username": "sub_admin",
			"password": "AdminSecuredPass!",
			"role": "admin",
			"display_name": "二级管理员"
		},
		{
			"username": "invalid_no_pwd",
			"role": "user"
		}
	]`
	req2 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte(batchUsersJSON)))
	req2.Header.Set("Authorization", "Bearer "+adminToken)
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	server.handleImportUsers(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for batch user import, got %d: %s", w2.Code, w2.Body.String())
	}

	var resp2 map[string]interface{}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if int(resp2["created"].(float64)) != 2 || int(resp2["skipped"].(float64)) != 1 {
		t.Errorf("expected 2 created and 1 skipped, got %+v", resp2)
	}

	bob, err := st.GetUserByUsername("operator_bob")
	if err != nil || bob.DisplayName != "鲍勃" {
		t.Errorf("operator_bob was not created properly: %v", err)
	}

	subAdmin, err := st.GetUserByUsername("sub_admin")
	if err != nil || subAdmin.Role != model.RoleAdmin {
		t.Errorf("sub_admin was not created properly: %v", err)
	}

	_, errInvalid := st.GetUserByUsername("invalid_no_pwd")
	if errInvalid == nil {
		t.Error("user without password should not have been created")
	}

	// 3. 包裹对象 {"users": [...]} 导入
	wrappedJSON := `{
		"users": [
			{
				"username": "wrapped_user",
				"password": "WrappedUserPass1",
				"role": "user"
			}
		]
	}`
	req3 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte(wrappedJSON)))
	req3.Header.Set("Authorization", "Bearer "+adminToken)
	w3 := httptest.NewRecorder()
	server.handleImportUsers(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for wrapped JSON import, got %d: %s", w3.Code, w3.Body.String())
	}
	if _, err := st.GetUserByUsername("wrapped_user"); err != nil {
		t.Errorf("wrapped_user was not created: %v", err)
	}
}

func TestUserImport_MultipartForm(t *testing.T) {
	server, st, adminToken, _, cleanup := setupUserImportTestServer(t)
	defer cleanup()

	jsonContent := `[
		{
			"username": "form_user_1",
			"password": "FormPassword123",
			"role": "user",
			"display_name": "表单用户1"
		}
	]`

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "users.json")
	if err != nil {
		t.Fatalf("failed to create form file: %v", err)
	}
	if _, err := part.Write([]byte(jsonContent)); err != nil {
		t.Fatalf("failed to write part: %v", err)
	}
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/users/import", &body)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	server.handleImportUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for multipart import, got %d: %s", w.Code, w.Body.String())
	}

	u, err := st.GetUserByUsername("form_user_1")
	if err != nil || u.DisplayName != "表单用户1" {
		t.Errorf("form_user_1 was not created correctly: %v", err)
	}
}

func TestUserImport_ExistingUserUpdateAndAdminProtection(t *testing.T) {
	server, st, adminToken, _, cleanup := setupUserImportTestServer(t)
	defer cleanup()

	// 1. 更新已存在用户 normal_user（不提供密码时应保留原密码）
	updateJSON := `[
		{
			"username": "normal_user",
			"role": "user",
			"space_quota_bytes": 21474836480,
			"display_name": "普通用户已更新",
			"email": "updated@corp.com",
			"remark": "已调配新配额"
		}
	]`
	req1 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte(updateJSON)))
	req1.Header.Set("Authorization", "Bearer "+adminToken)
	w1 := httptest.NewRecorder()
	server.handleImportUsers(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for update, got %d: %s", w1.Code, w1.Body.String())
	}

	u1, err := st.GetUserByUsername("normal_user")
	if err != nil {
		t.Fatalf("failed to query updated user: %v", err)
	}
	if u1.DisplayName != "普通用户已更新" || u1.SpaceQuotaBytes != 21474836480 {
		t.Errorf("user update failed: %+v", u1)
	}
	// 原密码依然有效
	if err := bcrypt.CompareHashAndPassword([]byte(u1.PasswordHash), []byte("user123")); err != nil {
		t.Errorf("existing password was unexpectedly lost: %v", err)
	}

	// 2. 超级管理员 admin 安全防护验证：禁止降级角色为 user，禁止禁用
	hackAdminJSON := `[
		{
			"username": "admin",
			"role": "user",
			"status": "disabled",
			"display_name": "超级管理员被篡改"
		}
	]`
	req2 := httptest.NewRequest(http.MethodPost, "/api/users/import", bytes.NewReader([]byte(hackAdminJSON)))
	req2.Header.Set("Authorization", "Bearer "+adminToken)
	w2 := httptest.NewRecorder()
	server.handleImportUsers(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for admin update attempt, got %d: %s", w2.Code, w2.Body.String())
	}

	admin, err := st.GetUserByUsername("admin")
	if err != nil {
		t.Fatalf("failed to query admin: %v", err)
	}
	if admin.Role != model.RoleAdmin {
		t.Errorf("admin role should stay admin, got %s", admin.Role)
	}
	if admin.Status != "active" {
		t.Errorf("admin status should stay active, got %s", admin.Status)
	}
}

func TestUserCreation_DelegatePostUsers(t *testing.T) {
	server, st, adminToken, _, cleanup := setupUserImportTestServer(t)
	defer cleanup()

	// 1. 向 /api/users 提交 JSON 数组，应自动委托给导入逻辑处理
	batchJSON := `[
		{
			"username": "delegated_user",
			"password": "DelegatedPass123!",
			"role": "user",
			"display_name": "委托导入用户"
		}
	]`
	req := httptest.NewRequest(http.MethodPost, "/api/users", bytes.NewReader([]byte(batchJSON)))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.handleUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for delegated POST /api/users, got %d: %s", w.Code, w.Body.String())
	}

	u, err := st.GetUserByUsername("delegated_user")
	if err != nil || u.DisplayName != "委托导入用户" {
		t.Errorf("delegated_user was not created properly: %v", err)
	}
}
