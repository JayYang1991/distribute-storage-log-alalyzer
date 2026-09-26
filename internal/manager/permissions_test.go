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
)

// TestFineGrainedPermissions 测试管理员设置用户细分权限以及普通用户的细粒度权限管控
func TestFineGrainedPermissions(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "perm_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. 验证登录认证接口：直接基于用户名密码认证，无须提供任何账户类型
	adminLoginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(adminLoginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("Admin login failed: %d, body: %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string     `json:"token"`
		User  model.User `json:"user"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	if loginResp.User.Role != model.RoleAdmin {
		t.Fatalf("Expected admin role, got %s", loginResp.User.Role)
	}
	adminToken := loginResp.Token
	adminAuth := "Bearer " + adminToken

	// 2. 管理员创建一个全新的普通用户 op_user，初始赋予基础日志分析权限，无任何规则权限
	createUserBody, _ := json.Marshal(map[string]interface{}{
		"username": "op_user",
		"password": "op_password",
		"role":     model.RoleUser,
		"permissions": []string{
			model.PermArchiveView,
			model.PermArchiveUpload,
		},
	})
	createReq := httptest.NewRequest(http.MethodPost, "/api/users", bytes.NewReader(createUserBody))
	createReq.Header.Set("Authorization", adminAuth)
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	server.handleUsers(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("Create user failed: %d, body: %s", createRec.Code, createRec.Body.String())
	}

	// 模拟 op_user 登录
	userLoginBody, _ := json.Marshal(map[string]string{
		"username": "op_user",
		"password": "op_password",
	})
	userLoginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(userLoginBody))
	userLoginReq.Header.Set("Content-Type", "application/json")
	userLoginRec := httptest.NewRecorder()
	server.handleLogin(userLoginRec, userLoginReq)
	if userLoginRec.Code != http.StatusOK {
		t.Fatalf("User login failed: %d, body: %s", userLoginRec.Code, userLoginRec.Body.String())
	}
	var userLoginResp struct {
		Token string     `json:"token"`
		User  model.User `json:"user"`
	}
	_ = json.Unmarshal(userLoginRec.Body.Bytes(), &userLoginResp)
	userAuth := "Bearer " + userLoginResp.Token

	// 3. 验证此时 op_user 没有规则权限
	// 3.1 查询规则 -> 应该 403 Forbidden
	getRulesReq := httptest.NewRequest(http.MethodGet, "/api/rules", nil)
	getRulesReq.Header.Set("Authorization", userAuth)
	getRulesRec := httptest.NewRecorder()
	server.handleRules(getRulesRec, getRulesReq)
	if getRulesRec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 when op_user lacks rule:view, got %d", getRulesRec.Code)
	}

	// 3.2 增加规则 -> 应该 403 Forbidden
	rulePayload, _ := json.Marshal(model.Rule{
		Name:        "Test Forbidden Rule",
		Pattern:     "test.*",
		StorageType: "Generic",
	})
	addRuleReq := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(rulePayload))
	addRuleReq.Header.Set("Authorization", userAuth)
	addRuleReq.Header.Set("Content-Type", "application/json")
	addRuleRec := httptest.NewRecorder()
	server.handleRules(addRuleRec, addRuleReq)
	if addRuleRec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 when op_user lacks rule:add, got %d", addRuleRec.Code)
	}

	// 4. 管理员通过编辑接口给 op_user 授予：查询规则 (rule:view) 与 增加规则 (rule:add)
	permsToGrant := []string{
		model.PermArchiveView,
		model.PermArchiveUpload,
		model.PermRuleView,
		model.PermRuleAdd,
	}
	editUserBody, _ := json.Marshal(map[string]interface{}{
		"permissions": permsToGrant,
	})
	editReq := httptest.NewRequest(http.MethodPut, "/api/users/op_user", bytes.NewReader(editUserBody))
	editReq.Header.Set("Authorization", adminAuth)
	editReq.Header.Set("Content-Type", "application/json")
	editRec := httptest.NewRecorder()
	server.handleUserItem(editRec, editReq)
	if editRec.Code != http.StatusOK {
		t.Fatalf("Admin edit user permissions failed: %d, body: %s", editRec.Code, editRec.Body.String())
	}

	// 5. 验证授予权限后：
	// 5.1 查询规则 -> 成功 200 OK
	getRulesReq2 := httptest.NewRequest(http.MethodGet, "/api/rules", nil)
	getRulesReq2.Header.Set("Authorization", userAuth)
	getRulesRec2 := httptest.NewRecorder()
	server.handleRules(getRulesRec2, getRulesReq2)
	if getRulesRec2.Code != http.StatusOK {
		t.Fatalf("Expected 200 when op_user has rule:view, got %d, body: %s", getRulesRec2.Code, getRulesRec2.Body.String())
	}

	// 5.2 增加规则 -> 成功 200 OK
	validRulePayload, _ := json.Marshal(model.Rule{
		Name:        "Generic Network Timeout Custom",
		Pattern:     "heartbeat_check: timeout",
		StorageType: "Generic",
	})
	addRuleReq2 := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(validRulePayload))
	addRuleReq2.Header.Set("Authorization", userAuth)
	addRuleReq2.Header.Set("Content-Type", "application/json")
	addRuleRec2 := httptest.NewRecorder()
	server.handleRules(addRuleRec2, addRuleReq2)
	if addRuleRec2.Code != http.StatusOK {
		t.Fatalf("Expected 200 when op_user has rule:add, got %d, body: %s", addRuleRec2.Code, addRuleRec2.Body.String())
	}
	var createdRule model.Rule
	_ = json.Unmarshal(addRuleRec2.Body.Bytes(), &createdRule)

	// 5.3 尝试修改刚创建的规则 (op_user 尚未拥有 rule:edit) -> 应该 403 Forbidden
	modifyPayload, _ := json.Marshal(model.Rule{
		Name:        "Generic Network Timeout Custom Modified",
		Pattern:     "heartbeat_check: timeout modified",
		StorageType: "Generic",
	})
	modReq := httptest.NewRequest(http.MethodPut, "/api/rules/"+createdRule.ID, bytes.NewReader(modifyPayload))
	modReq.Header.Set("Authorization", userAuth)
	modReq.Header.Set("Content-Type", "application/json")
	modRec := httptest.NewRecorder()
	server.handleRuleItem(modRec, modReq)
	if modRec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 when op_user lacks rule:edit, got %d", modRec.Code)
	}

	// 5.4 尝试删除规则 (op_user 尚未拥有 rule:delete) -> 应该 403 Forbidden
	delReq := httptest.NewRequest(http.MethodDelete, "/api/rules/"+createdRule.ID, nil)
	delReq.Header.Set("Authorization", userAuth)
	delRec := httptest.NewRecorder()
	server.handleRuleItem(delRec, delReq)
	if delRec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 when op_user lacks rule:delete, got %d", delRec.Code)
	}

	// 6. 管理员进一步为 op_user 追加修改规则 (rule:edit) 与删除规则 (rule:delete) 权限
	allRulePerms := []string{
		model.PermRuleView,
		model.PermRuleAdd,
		model.PermRuleEdit,
		model.PermRuleDelete,
	}
	editUserBody2, _ := json.Marshal(map[string]interface{}{
		"permissions": allRulePerms,
	})
	editReq2 := httptest.NewRequest(http.MethodPut, "/api/users/op_user", bytes.NewReader(editUserBody2))
	editReq2.Header.Set("Authorization", adminAuth)
	editReq2.Header.Set("Content-Type", "application/json")
	editRec2 := httptest.NewRecorder()
	server.handleUserItem(editRec2, editReq2)
	if editRec2.Code != http.StatusOK {
		t.Fatalf("Admin edit user permissions failed: %d", editRec2.Code)
	}

	// 7. 验证修改规则与删除规则现在成功执行
	// 7.1 修改规则 -> 成功 200 OK
	modReq2 := httptest.NewRequest(http.MethodPut, "/api/rules/"+createdRule.ID, bytes.NewReader(modifyPayload))
	modReq2.Header.Set("Authorization", userAuth)
	modReq2.Header.Set("Content-Type", "application/json")
	modRec2 := httptest.NewRecorder()
	server.handleRuleItem(modRec2, modReq2)
	if modRec2.Code != http.StatusOK {
		t.Fatalf("Expected 200 when op_user has rule:edit, got %d, body: %s", modRec2.Code, modRec2.Body.String())
	}

	// 7.2 切换启停状态 (PATCH) -> 成功 200 OK
	enableFalse := false
	patchPayload, _ := json.Marshal(map[string]interface{}{
		"enabled": &enableFalse,
	})
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/rules/"+createdRule.ID, bytes.NewReader(patchPayload))
	patchReq.Header.Set("Authorization", userAuth)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	server.handleRuleItem(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("Expected 200 when op_user patches rule with rule:edit, got %d, body: %s", patchRec.Code, patchRec.Body.String())
	}

	// 7.3 删除规则 -> 成功 200 OK
	delReq2 := httptest.NewRequest(http.MethodDelete, "/api/rules/"+createdRule.ID, nil)
	delReq2.Header.Set("Authorization", userAuth)
	delRec2 := httptest.NewRecorder()
	server.handleRuleItem(delRec2, delReq2)
	if delRec2.Code != http.StatusOK {
		t.Fatalf("Expected 200 when op_user has rule:delete, got %d, body: %s", delRec2.Code, delRec2.Body.String())
	}

	// 确认数据库中该规则已被彻底删除
	_, err = st.GetRule(createdRule.ID)
	if err == nil {
		t.Fatalf("Expected rule to be deleted from store, but still found")
	}

	// 8. 验证系统细分权限列表元数据查询接口 GET /api/permissions
	permMetaReq := httptest.NewRequest(http.MethodGet, "/api/permissions", nil)
	permMetaReq.Header.Set("Authorization", adminAuth)
	permMetaRec := httptest.NewRecorder()
	server.handlePermissions(permMetaRec, permMetaReq)
	if permMetaRec.Code != http.StatusOK {
		t.Fatalf("Expected 200 for GET /api/permissions, got %d", permMetaRec.Code)
	}
	var metas []model.PermissionMeta
	if err := json.Unmarshal(permMetaRec.Body.Bytes(), &metas); err != nil || len(metas) == 0 {
		t.Fatalf("Failed to parse permission metas: %v", err)
	}
	foundRuleAdd := false
	for _, m := range metas {
		if m.Key == model.PermRuleAdd {
			foundRuleAdd = true
			break
		}
	}
	if !foundRuleAdd {
		t.Fatalf("Expected rule:add in permission metas")
	}

	t.Log("✔ 用户细分权限控制（增、删、改、查规则）单元测试全量验证通过！")
}
