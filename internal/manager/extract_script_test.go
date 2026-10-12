package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupExtractScriptTestServer(t *testing.T) (*Server, *store.Store, func()) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	cleanup := func() {
		_ = s.Close()
	}
	return srv, s, cleanup
}

func TestExtractScriptRules_ManagementAndPermissions(t *testing.T) {
	srv, s, cleanup := setupExtractScriptTestServer(t)
	defer cleanup()

	// 1. 验证内置默认脚本是否正确初始化
	rules, err := s.ListExtractScripts()
	if err != nil || len(rules) == 0 {
		t.Fatalf("内置定制解压脚本未正确初始化: %v", err)
	}
	foundZst := false
	for _, r := range rules {
		if r.ID == "extract_script_zstd_default" {
			foundZst = true
			break
		}
	}
	if !foundZst {
		t.Fatalf("未找到默认预置的 .tar.zst 定制解压脚本")
	}

	// 2. 普通用户试图添加定制解压脚本 -> 预期 403 Forbidden
	userToken := "test_token_normal_user"
	srv.sessions.Store(userToken, "normal_user")
	_ = s.SaveUser(&model.User{
		ID:       "user_normal",
		Username: "normal_user",
		Role:     model.RoleUser,
		Status:   "active",
	})

	newRule := model.ExtractScriptRule{
		Name:             "自定义 XZ 包解压",
		ArchivePattern:   `(?i).*\.tar\.xz$`,
		Priority:         20,
		Interpreter:      "/bin/bash",
		ScriptContent:    "tar -xJf \"$1\" -C \"$2\"",
		AutoUnpackNested: true,
		AutoMergePrefixes: true,
		TimeoutSec:       600,
		Enabled:          true,
	}
	reqBody, _ := json.Marshal(newRule)

	req := httptest.NewRequest(http.MethodPost, "/api/extract-scripts", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleExtractScripts(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("普通用户创建解压脚本应被 403 拦截，实际状态码: %d", w.Code)
	}

	// 3. 管理员提交包含恶意危险命令 (如 rm -rf / 或 sudo) -> 预期 400 Bad Request
	adminToken := "test_token_admin"
	srv.sessions.Store(adminToken, "admin")

	maliciousRule := newRule
	maliciousRule.ScriptContent = `#!/bin/bash
sudo rm -rf /
tar -xf "$1" -C "$2"`
	maliciousBody, _ := json.Marshal(maliciousRule)

	reqMalicious := httptest.NewRequest(http.MethodPost, "/api/extract-scripts", bytes.NewReader(maliciousBody))
	reqMalicious.Header.Set("Authorization", "Bearer "+adminToken)
	reqMalicious.Header.Set("Content-Type", "application/json")
	wMalicious := httptest.NewRecorder()
	srv.handleExtractScripts(wMalicious, reqMalicious)
	if wMalicious.Code != http.StatusBadRequest {
		t.Fatalf("恶意命令脚本应被安全校验 400 拦截，实际状态码: %d, 输出: %s", wMalicious.Code, wMalicious.Body.String())
	}

	// 4. 管理员添加合规脚本 -> 预期 201 Created
	reqAdmin := httptest.NewRequest(http.MethodPost, "/api/extract-scripts", bytes.NewReader(reqBody))
	reqAdmin.Header.Set("Authorization", "Bearer "+adminToken)
	reqAdmin.Header.Set("Content-Type", "application/json")
	wAdmin := httptest.NewRecorder()
	srv.handleExtractScripts(wAdmin, reqAdmin)
	if wAdmin.Code != http.StatusCreated {
		t.Fatalf("管理员创建合规解压脚本失败，状态码: %d, 输出: %s", wAdmin.Code, wAdmin.Body.String())
	}

	var createdRule model.ExtractScriptRule
	if err := json.Unmarshal(wAdmin.Body.Bytes(), &createdRule); err != nil {
		t.Fatalf("解析创建结果失败: %v", err)
	}
	if createdRule.ID == "" || createdRule.Name != newRule.Name {
		t.Fatalf("创建规则属性不符合预期: %+v", createdRule)
	}

	// 5. 在线命中测试接口 /api/extract-scripts/test
	testPayload, _ := json.Marshal(map[string]string{
		"filename": "node01_dump_2026.tar.xz",
	})

	// 5.1 普通用户访问测试接口 -> 403
	reqTestUser := httptest.NewRequest(http.MethodPost, "/api/extract-scripts/test", bytes.NewReader(testPayload))
	reqTestUser.Header.Set("Authorization", "Bearer "+userToken)
	reqTestUser.Header.Set("Content-Type", "application/json")
	wTestUser := httptest.NewRecorder()
	srv.handleExtractScriptTest(wTestUser, reqTestUser)
	if wTestUser.Code != http.StatusForbidden {
		t.Fatalf("普通用户测试解压匹配应被 403 拦截，实际状态码: %d", wTestUser.Code)
	}

	// 5.2 管理员访问测试接口 -> 命中创建的高优先级规则
	reqTestAdmin := httptest.NewRequest(http.MethodPost, "/api/extract-scripts/test", bytes.NewReader(testPayload))
	reqTestAdmin.Header.Set("Authorization", "Bearer "+adminToken)
	reqTestAdmin.Header.Set("Content-Type", "application/json")
	wTestAdmin := httptest.NewRecorder()
	srv.handleExtractScriptTest(wTestAdmin, reqTestAdmin)
	if wTestAdmin.Code != http.StatusOK {
		t.Fatalf("管理员测试解压匹配失败，状态码: %d, 输出: %s", wTestAdmin.Code, wTestAdmin.Body.String())
	}

	var testResp struct {
		Matched bool                    `json:"matched"`
		Rule    *model.ExtractScriptRule `json:"rule"`
	}
	if err := json.Unmarshal(wTestAdmin.Body.Bytes(), &testResp); err != nil {
		t.Fatalf("解析测试输出失败: %v", err)
	}
	if !testResp.Matched || testResp.Rule == nil || testResp.Rule.ID != createdRule.ID {
		t.Fatalf("测试匹配结果不正确，预期命中 %s, 实际: %+v", createdRule.ID, testResp)
	}

	// 5.3 测试未命中文件名
	unmatchedPayload, _ := json.Marshal(map[string]string{
		"filename": "normal_logs.zip",
	})
	reqUnmatched := httptest.NewRequest(http.MethodPost, "/api/extract-scripts/test", bytes.NewReader(unmatchedPayload))
	reqUnmatched.Header.Set("Authorization", "Bearer "+adminToken)
	reqUnmatched.Header.Set("Content-Type", "application/json")
	wUnmatched := httptest.NewRecorder()
	srv.handleExtractScriptTest(wUnmatched, reqUnmatched)
	var unmatchedResp struct {
		Matched bool `json:"matched"`
	}
	_ = json.Unmarshal(wUnmatched.Body.Bytes(), &unmatchedResp)
	if unmatchedResp.Matched {
		t.Fatalf("普通 zip 包不应命中定制解压规则")
	}

	// 6. 管理员更新脚本 PUT /api/extract-scripts/{id}
	updatePayload, _ := json.Marshal(map[string]interface{}{
		"name":     "自定义 XZ 包解压 (已调优)",
		"priority": 50,
	})
	reqUpdate := httptest.NewRequest(http.MethodPut, "/api/extract-scripts/"+createdRule.ID, bytes.NewReader(updatePayload))
	reqUpdate.Header.Set("Authorization", "Bearer "+adminToken)
	reqUpdate.Header.Set("Content-Type", "application/json")
	wUpdate := httptest.NewRecorder()
	srv.handleExtractScriptItem(wUpdate, reqUpdate)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("更新脚本失败，状态码: %d, 输出: %s", wUpdate.Code, wUpdate.Body.String())
	}

	// 7. 管理员删除脚本 DELETE /api/extract-scripts/{id}
	reqDelete := httptest.NewRequest(http.MethodDelete, "/api/extract-scripts/"+createdRule.ID, nil)
	reqDelete.Header.Set("Authorization", "Bearer "+adminToken)
	wDelete := httptest.NewRecorder()
	srv.handleExtractScriptItem(wDelete, reqDelete)
	if wDelete.Code != http.StatusOK {
		t.Fatalf("删除脚本失败，状态码: %d, 输出: %s", wDelete.Code, wDelete.Body.String())
	}

	// 验证确实已删除
	deletedRule, _ := s.GetExtractScript(createdRule.ID)
	if deletedRule != nil {
		t.Fatalf("删除后规则仍然存在")
	}

	// 8. 验证审计日志记录
	logs, _, err := s.GetAuditLogs(model.AuditLogFilter{PageSize: 20, Page: 1})
	if err != nil {
		t.Fatalf("获取审计日志失败: %v", err)
	}
	hasExtractAudit := false
	for _, l := range logs {
		if l.Module == "extract_script" {
			hasExtractAudit = true
			break
		}
	}
	if !hasExtractAudit {
		t.Fatalf("未在审计日志中检测到定制解压脚本操作记录")
	}
}

// TestReDiagnose_LocalFallbackUsesExtractRules 验证当重新诊断或AI单文件分析进行本地降级解包时，
// 必须严格加载系统已配置的 ExtractScriptRule 并执行，绝不可退化走无规则默认解压，
// 杜绝产生原始内部文件与脚本目标产物并存混杂的问题。
func TestReDiagnose_LocalFallbackUsesExtractRules(t *testing.T) {
	srv, s, cleanup := setupExtractScriptTestServer(t)
	defer cleanup()

	adminUser := &model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin}
	_ = s.SaveUser(adminUser)

	// 1. 配置一条针对 .custom 归档包的定制解压脚本规则 (将内部数据转换为 custom_out.log)
	customRule := &model.ExtractScriptRule{
		ID:                "rule_recheck_custom",
		Name:              "专用分析转换器",
		ArchivePattern:    `(?i).*\.custom$`,
		Priority:          100,
		Interpreter:       "/bin/bash",
		ScriptContent:     `echo "custom converted line 1" > "$2/custom_out.log"`,
		TimeoutSec:        30,
		Enabled:           true,
	}
	if err := s.SaveExtractScript(customRule); err != nil {
		t.Fatalf("保存定制解压脚本失败: %v", err)
	}

	// 2. 在本地归档目录写入一个模拟的归档包文件
	userArchiveDir := s.GetUserArchiveDir("admin")
	_ = os.MkdirAll(userArchiveDir, 0755)
	archivePath := filepath.Join(userArchiveDir, "test_device.custom")
	if err := os.WriteFile(archivePath, []byte("fake archive binary content"), 0644); err != nil {
		t.Fatalf("创建测试归档文件失败: %v", err)
	}

	// 3. 构建归档元数据 (ExtractPath 初始不存在，模拟需要本地兜底解包的场景)
	userExtractDir := filepath.Join(s.GetDataDir(), "users", "admin", "extracted", "arc_recheck_1")
	arc := &model.LogArchive{
		ID:             "arc_recheck_1",
		Filename:       "test_device.custom",
		Username:       "admin",
		UserID:         "u_admin",
		Status:         "ready",
		ExtractPath:    userExtractDir, // 此时该物理目录尚未创建
		Category:       "Generic",
		UploadTime:     time.Now(),
	}
	_ = s.SaveArchive(arc)

	// 4. 调用 ReDiagnoseArchive 触发本地兜底解压诊断
	report, err := srv.ReDiagnoseArchive(arc)
	if err != nil {
		t.Fatalf("ReDiagnoseArchive 失败: %v", err)
	}
	if report == nil {
		t.Fatalf("未生成诊断报告")
	}

	// 5. 校验：解压产物必须包含定制脚本生成的 custom_out.log
	targetFile := filepath.Join(userExtractDir, "custom_out.log")
	if _, statErr := os.Stat(targetFile); os.IsNotExist(statErr) {
		t.Fatalf("本地降级解包未能命中定制解压脚本！未找到预期产物 custom_out.log: %s", targetFile)
	}

	// 6. 校验元数据中是否记录了命中的定制脚本信息
	updatedArc, _ := s.GetArchive("arc_recheck_1")
	if updatedArc.AppliedExtractScriptID != "rule_recheck_custom" {
		t.Fatalf("归档包 AppliedExtractScriptID 未正确更新，预期 rule_recheck_custom，实际: %s", updatedArc.AppliedExtractScriptID)
	}
}

