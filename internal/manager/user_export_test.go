package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func setupUserExportTestServer(t *testing.T) (*Server, *store.Store, string, string, string, string, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "user_export_test_*")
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

	// 1. 初始化管理员
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:           "usr_admin",
		Username:     "admin",
		PasswordHash: string(adminHash),
		Role:         model.RoleAdmin,
		Status:       "active",
	})
	adminToken := "tok_admin_test_session"
	server.sessions.Store(adminToken, "admin")

	// 2. 初始化普通用户
	userHash, _ := bcrypt.GenerateFromPassword([]byte("user123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:              "usr_normal",
		Username:        "normal_user",
		PasswordHash:    string(userHash),
		Role:            model.RoleUser,
		SpaceQuotaBytes: 10737418240,
		Status:          "active",
		DisplayName:     "研发小明",
		Email:           "xiaoming@example.com",
		Remark:          "核心存储组",
		Permissions:     []string{"archive:view", "archive:upload"},
	})
	userToken := "tok_normal_test_session"
	server.sessions.Store(userToken, "normal_user")

	// 为普通用户配置专属 AI 模型
	_ = st.SaveUserAIConfig("normal_user", &model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    "http://10.10.1.5:11434/v1",
		Model:      "qwen2.5:72b",
		APIKey:     "secret-ai-token-xiaoming-9988",
		TimeoutSec: 90,
	})

	// 3. 初始化自动化 API Token (未授予 user:export)
	rawTokNoPerm := "dlat_token_unauthorized_9999"
	_ = server.store.SaveAPIToken(&model.APIToken{
		ID:          "tok_no_perm",
		Name:        "ci_uploader",
		TokenHash:   server.hashToken(rawTokNoPerm),
		TokenPrefix: "dlat_unauth...",
		Permissions: []string{"archive:upload"},
		Status:      "active",
		CreatedAt:   time.Now(),
	})

	// 4. 初始化自动化 API Token (授予 user:export 备份权限)
	rawTokWithPerm := "dlat_token_authorized_backup_robot_8888"
	_ = server.store.SaveAPIToken(&model.APIToken{
		ID:          "tok_with_perm",
		Name:        "backup_robot",
		TokenHash:   server.hashToken(rawTokWithPerm),
		TokenPrefix: "dlat_backup...",
		Permissions: []string{model.PermUserExport},
		Status:      "active",
		CreatedAt:   time.Now(),
	})

	cleanup := func() {
		st.Close()
		os.RemoveAll(tmpDir)
	}

	return server, st, adminToken, userToken, rawTokNoPerm, rawTokWithPerm, cleanup
}

func (s *Server) hashToken(raw string) string {
	h := serverTokenHash(raw)
	return h
}

// 模拟计算哈希
func serverTokenHash(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// TestCryptoBackup_EncryptDecrypt 验证核心 AES-256-GCM + PBKDF2 加解密算法与防篡改逻辑
func TestCryptoBackup_EncryptDecrypt(t *testing.T) {
	origPayload := []byte(`[{"username":"test_user","email":"test@example.com"}]`)
	password := "SecurePass@2026"

	// 1. 口令少于 6 位应拒绝
	_, err := EncryptBackupPayload(origPayload, "12345", 1)
	if err == nil {
		t.Fatalf("expected error for password < 6 chars, got nil")
	}

	// 2. 正常加密
	envelope, err := EncryptBackupPayload(origPayload, password, 1)
	if err != nil {
		t.Fatalf("EncryptBackupPayload failed: %v", err)
	}
	if envelope.Magic != BackupMagic || envelope.Algorithm != BackupAlgorithm {
		t.Fatalf("unexpected envelope header: %+v", envelope)
	}

	// 3. 验证预检函数 IsEncryptedBackup
	envBytes, _ := json.Marshal(envelope)
	if !IsEncryptedBackup(envBytes) {
		t.Fatalf("IsEncryptedBackup returned false for valid envelope")
	}
	if IsEncryptedBackup(origPayload) {
		t.Fatalf("IsEncryptedBackup returned true for plaintext json")
	}

	// 4. 正确密码解密
	decrypted, err := DecryptBackupPayload(envelope, password)
	if err != nil {
		t.Fatalf("DecryptBackupPayload with correct password failed: %v", err)
	}
	if !bytes.Equal(decrypted, origPayload) {
		t.Fatalf("decrypted payload mismatch: got %s, want %s", string(decrypted), string(origPayload))
	}

	// 5. 错误密码解密应失败
	_, err = DecryptBackupPayload(envelope, "WrongPassword@999")
	if err == nil {
		t.Fatalf("expected decryption failure with wrong password, got nil")
	}

	// 6. 防篡改测试：修改密文任意字符
	tampered := *envelope
	tampered.Ciphertext = "AAAA" + tampered.Ciphertext[4:]
	_, err = DecryptBackupPayload(&tampered, password)
	if err == nil {
		t.Fatalf("expected authentication failure for tampered ciphertext, got nil")
	}
}

// TestUserExport_AuthAndPermissions 测试导出接口的权限矩阵 (未登录 / 普通用户 / Token 无权限 / Token 有权限 / 管理员)
func TestUserExport_AuthAndPermissions(t *testing.T) {
	server, _, adminToken, userToken, rawTokNoPerm, rawTokWithPerm, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	// 1. 未登录匿名请求 -> 401 Unauthorized
	req1 := httptest.NewRequest(http.MethodGet, "/api/users/export", nil)
	w1 := httptest.NewRecorder()
	server.handleExportUsers(w1, req1)
	if w1.Code != http.StatusUnauthorized {
		t.Errorf("anonymous request expected 401, got %d", w1.Code)
	}

	// 2. 普通业务用户请求 -> 403 Forbidden
	req2 := httptest.NewRequest(http.MethodGet, "/api/users/export", nil)
	req2.Header.Set("Authorization", "Bearer "+userToken)
	w2 := httptest.NewRecorder()
	server.handleExportUsers(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("normal user expected 403, got %d", w2.Code)
	}

	// 3. API Token 未授予 user:export -> 403 Forbidden
	req3 := httptest.NewRequest(http.MethodGet, "/api/users/export", nil)
	req3.Header.Set("X-API-Token", rawTokNoPerm)
	w3 := httptest.NewRecorder()
	server.handleExportUsers(w3, req3)
	if w3.Code != http.StatusForbidden {
		t.Errorf("api token without user:export expected 403, got %d", w3.Code)
	}

	// 4. API Token 授予 user:export -> 200 OK (测试加密模式)
	req4 := httptest.NewRequest(http.MethodGet, "/api/users/export?mode=encrypted&password=TokenBackup@2026", nil)
	req4.Header.Set("X-API-Token", rawTokWithPerm)
	w4 := httptest.NewRecorder()
	server.handleExportUsers(w4, req4)
	if w4.Code != http.StatusOK {
		t.Errorf("api token with user:export expected 200, got %d: %s", w4.Code, w4.Body.String())
	}
	var env4 EncryptedBackupEnvelope
	if err := json.NewDecoder(w4.Body).Decode(&env4); err != nil {
		t.Fatalf("failed to parse envelope from token export: %v", err)
	}
	if env4.Magic != BackupMagic {
		t.Errorf("envelope magic mismatch: %s", env4.Magic)
	}

	// 5. 管理员 POST 请求导出 -> 200 OK
	postBody, _ := json.Marshal(map[string]string{
		"mode":     "encrypted",
		"password": "AdminBackup@2026",
	})
	req5 := httptest.NewRequest(http.MethodPost, "/api/users/export", bytes.NewReader(postBody))
	req5.Header.Set("Authorization", "Bearer "+adminToken)
	w5 := httptest.NewRecorder()
	server.handleExportUsers(w5, req5)
	if w5.Code != http.StatusOK {
		t.Errorf("admin post export expected 200, got %d", w5.Code)
	}

	// 6. 不支持的 HTTP Method (如 DELETE) -> 405 MethodNotAllowed
	req6 := httptest.NewRequest(http.MethodDelete, "/api/users/export", nil)
	req6.Header.Set("Authorization", "Bearer "+adminToken)
	w6 := httptest.NewRecorder()
	server.handleExportUsers(w6, req6)
	if w6.Code != http.StatusMethodNotAllowed {
		t.Errorf("delete export expected 405, got %d", w6.Code)
	}

	// 7. 加密模式下密码少于 6 位 -> 400 BadRequest
	req7 := httptest.NewRequest(http.MethodGet, "/api/users/export?mode=encrypted&password=123", nil)
	req7.Header.Set("Authorization", "Bearer "+adminToken)
	w7 := httptest.NewRecorder()
	server.handleExportUsers(w7, req7)
	if w7.Code != http.StatusBadRequest {
		t.Errorf("short password expected 400, got %d", w7.Code)
	}
}

// TestUserExport_EncryptedMode_DataIntegrity 验证加密模式下导出的数据完整性 (密码哈希、AI配置等)
func TestUserExport_EncryptedMode_DataIntegrity(t *testing.T) {
	server, _, adminToken, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	pwd := "CompleteBackup@2026"
	req := httptest.NewRequest(http.MethodGet, "/api/users/export?scope=users&mode=encrypted&password="+pwd, nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleExportUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("export failed: %d, body: %s", w.Code, w.Body.String())
	}

	// 验证 Content-Disposition
	disp := w.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "attachment; filename=\"users-backup-encrypted-") {
		t.Errorf("unexpected Content-Disposition: %s", disp)
	}

	var envelope EncryptedBackupEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("failed to decode envelope: %v", err)
	}

	// 解密密文
	plainBytes, err := DecryptBackupPayload(&envelope, pwd)
	if err != nil {
		t.Fatalf("failed to decrypt exported envelope: %v", err)
	}

	var users []map[string]interface{}
	if err := json.Unmarshal(plainBytes, &users); err != nil {
		t.Fatalf("failed to decode decrypted json array: %v", err)
	}

	if len(users) < 2 {
		t.Fatalf("expected at least 2 users, got %d", len(users))
	}

	var foundNormal bool
	for _, u := range users {
		uname := u["username"].(string)
		if uname == "normal_user" {
			foundNormal = true
			// 验证保留密码哈希
			pwdHash, ok := u["password_hash"].(string)
			if !ok || !strings.HasPrefix(pwdHash, "$2a$") {
				t.Errorf("expected valid bcrypt password_hash in encrypted backup, got %v", u["password_hash"])
			}
			// 验证配额与信息
			if u["display_name"] != "研发小明" {
				t.Errorf("display_name mismatch: %v", u["display_name"])
			}
			if u["email"] != "xiaoming@example.com" {
				t.Errorf("email mismatch: %v", u["email"])
			}
			// 验证专属 AI 配置
			aiCfg, ok := u["ai_config"].(map[string]interface{})
			if !ok || aiCfg == nil {
				t.Fatalf("expected ai_config for normal_user, got nil")
			}
			if aiCfg["provider"] != "ollama" || aiCfg["model"] != "qwen2.5:72b" {
				t.Errorf("ai_config content mismatch: %+v", aiCfg)
			}
			if aiCfg["api_key"] != "secret-ai-token-xiaoming-9988" {
				t.Errorf("ai_config api_key in encrypted backup should not be masked, got: %v", aiCfg["api_key"])
			}
		}
	}

	if !foundNormal {
		t.Errorf("normal_user not found in exported users")
	}
}

// TestUserExport_MaskedMode_Security 验证脱敏模式下密码哈希彻底剥离，AI 配置 API Key 严格掩码
func TestUserExport_MaskedMode_Security(t *testing.T) {
	server, _, adminToken, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/users/export?scope=users&mode=masked", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleExportUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("masked export failed: %d, body: %s", w.Code, w.Body.String())
	}

	disp := w.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "attachment; filename=\"users-backup-masked-") {
		t.Errorf("unexpected Content-Disposition: %s", disp)
	}

	var users []map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &users); err != nil {
		t.Fatalf("failed to decode masked export JSON: %v", err)
	}

	for _, u := range users {
		uname := u["username"].(string)
		// 验证绝对不包含 password_hash
		if hashVal, exists := u["password_hash"]; exists && hashVal != "" {
			t.Errorf("user %s should not have password_hash in masked export, got %v", uname, hashVal)
		}

		if uname == "normal_user" {
			aiCfg, ok := u["ai_config"].(map[string]interface{})
			if !ok || aiCfg == nil {
				t.Fatalf("normal_user ai_config missing in masked export")
			}
			apiKey, _ := aiCfg["api_key"].(string)
			if !strings.Contains(apiKey, "****") {
				t.Errorf("ai_config api_key in masked mode must be masked, got: %s", apiKey)
			}
		}
	}
}

// TestUserExportImport_RoundTrip 测试导出备份后导入还原的完整端到端闭环
func TestUserExportImport_RoundTrip(t *testing.T) {
	server, st, adminToken, _, _, rawTokWithPerm, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	backupPass := "RoundTripPass@888"

	// 1. 使用带有权限的 API Token 导出加密备份包
	reqExp := httptest.NewRequest(http.MethodGet, "/api/users/export?mode=encrypted&password="+backupPass, nil)
	reqExp.Header.Set("Authorization", "Bearer "+rawTokWithPerm)
	wExp := httptest.NewRecorder()
	server.handleExportUsers(wExp, reqExp)
	if wExp.Code != http.StatusOK {
		t.Fatalf("export failed: %d, body: %s", wExp.Code, wExp.Body.String())
	}
	backupBytes := wExp.Body.Bytes()

	// 2. 模拟灾难或配置被意外修改：将 normal_user 修改或删除
	_ = st.DeleteUser("normal_user")
	_ = st.DeleteUserAIConfig("normal_user")

	if _, err := st.GetUserByUsername("normal_user"); err == nil {
		t.Fatalf("normal_user should have been deleted")
	}

	// 3. 测试导入时未提供密码，应返回 need_password
	bodyBuf := &bytes.Buffer{}
	mw := multipart.NewWriter(bodyBuf)
	part, _ := mw.CreateFormFile("file", "users-backup.json")
	_, _ = part.Write(backupBytes)
	_ = mw.Close()

	reqImpNoPwd := httptest.NewRequest(http.MethodPost, "/api/users/import", bodyBuf)
	reqImpNoPwd.Header.Set("Content-Type", mw.FormDataContentType())
	reqImpNoPwd.Header.Set("Authorization", "Bearer "+adminToken)
	wImpNoPwd := httptest.NewRecorder()
	server.handleImportUsers(wImpNoPwd, reqImpNoPwd)

	if wImpNoPwd.Code != http.StatusBadRequest {
		t.Errorf("expected 400 when missing password for encrypted backup, got %d", wImpNoPwd.Code)
	}
	var resNoPwd map[string]interface{}
	_ = json.Unmarshal(wImpNoPwd.Body.Bytes(), &resNoPwd)
	if resNoPwd["need_password"] != true {
		t.Errorf("expected need_password=true, got: %v", resNoPwd)
	}

	// 4. 测试提供正确解密密码，执行还原
	bodyBuf2 := &bytes.Buffer{}
	mw2 := multipart.NewWriter(bodyBuf2)
	part2, _ := mw2.CreateFormFile("file", "users-backup.json")
	_, _ = part2.Write(backupBytes)
	_ = mw2.WriteField("password", backupPass)
	_ = mw2.Close()

	reqImp := httptest.NewRequest(http.MethodPost, "/api/users/import", bodyBuf2)
	reqImp.Header.Set("Content-Type", mw2.FormDataContentType())
	reqImp.Header.Set("Authorization", "Bearer "+adminToken)
	wImp := httptest.NewRecorder()
	server.handleImportUsers(wImp, reqImp)

	if wImp.Code != http.StatusOK {
		t.Fatalf("import failed: %d, body: %s", wImp.Code, wImp.Body.String())
	}

	// 5. 验证 normal_user 100% 还原
	restoredUser, err := st.GetUserByUsername("normal_user")
	if err != nil {
		t.Fatalf("failed to get restored normal_user: %v", err)
	}
	if restoredUser.DisplayName != "研发小明" || restoredUser.Email != "xiaoming@example.com" {
		t.Errorf("restored user profile mismatch: %+v", restoredUser)
	}
	// 验证原密码依然有效 (bcrypt 对比原始密码 "user123")
	if err := bcrypt.CompareHashAndPassword([]byte(restoredUser.PasswordHash), []byte("user123")); err != nil {
		t.Errorf("restored user password hash verification failed: %v", err)
	}

	// 6. 验证 normal_user 的个性化 AI 配置成功还原
	restoredAICfg, err := st.GetUserAIConfig("normal_user")
	if err != nil || restoredAICfg == nil {
		t.Fatalf("failed to get restored AI config: %v", err)
	}
	if restoredAICfg.Provider != "ollama" || restoredAICfg.Model != "qwen2.5:72b" || restoredAICfg.APIKey != "secret-ai-token-xiaoming-9988" {
		t.Errorf("restored AI config mismatch: %+v", restoredAICfg)
	}
}

// TestUserExport_HeaderAndQueryPassword 测试自动化调用中支持通过 Header 或 Query 传密码
func TestUserExport_HeaderAndQueryPassword(t *testing.T) {
	server, _, _, _, _, rawTokWithPerm, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	// 1. 通过 X-Backup-Password Header 传递加密口令
	reqHeader := httptest.NewRequest(http.MethodGet, "/api/users/export?mode=encrypted", nil)
	reqHeader.Header.Set("X-API-Token", rawTokWithPerm)
	reqHeader.Header.Set("X-Backup-Password", "HeaderPassword@2026")
	wHeader := httptest.NewRecorder()
	server.handleExportUsers(wHeader, reqHeader)

	if wHeader.Code != http.StatusOK {
		t.Fatalf("header password export failed: %d, body: %s", wHeader.Code, wHeader.Body.String())
	}
	var envHeader EncryptedBackupEnvelope
	if err := json.NewDecoder(wHeader.Body).Decode(&envHeader); err != nil {
		t.Fatalf("failed to decode header envelope: %v", err)
	}
	if _, err := DecryptBackupPayload(&envHeader, "HeaderPassword@2026"); err != nil {
		t.Fatalf("failed to decrypt envelope encrypted via header password: %v", err)
	}

	// 2. 通过 URL Query 传递 token 和 password
	reqQuery := httptest.NewRequest(http.MethodGet, "/api/users/export?token="+rawTokWithPerm+"&mode=encrypted&password=QueryPassword@2026", nil)
	wQuery := httptest.NewRecorder()
	server.handleExportUsers(wQuery, reqQuery)

	if wQuery.Code != http.StatusOK {
		t.Fatalf("query password export failed: %d, body: %s", wQuery.Code, wQuery.Body.String())
	}
	var envQuery EncryptedBackupEnvelope
	if err := json.NewDecoder(wQuery.Body).Decode(&envQuery); err != nil {
		t.Fatalf("failed to decode query envelope: %v", err)
	}
	if _, err := DecryptBackupPayload(&envQuery, "QueryPassword@2026"); err != nil {
		t.Fatalf("failed to decrypt envelope encrypted via query password: %v", err)
	}
}
