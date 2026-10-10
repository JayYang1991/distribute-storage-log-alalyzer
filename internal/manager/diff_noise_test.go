package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestDiff_NoiseSuppression 验证差分对比过程中对已知误报库规则的主动免疫与统计
func TestDiff_NoiseSuppression(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_noise_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	// 1. 构造基准包 A
	extractA := filepath.Join(tmpDir, "extracted_a")
	_ = os.MkdirAll(extractA, 0755)
	var linesA []string
	for i := 1; i <= 2; i++ {
		linesA = append(linesA, fmt.Sprintf("2026-09-27 10:00:%02d [ERROR] connection timeout to storage-osd-01:6800", i))
	}
	linesA = append(linesA, "2026-09-27 10:00:10 [INFO] cluster heartbeat ok")
	_ = os.WriteFile(filepath.Join(extractA, "service.log"), []byte(strings.Join(linesA, "\n")), 0644)

	arcA := &model.LogArchive{
		ID:          "arc_noise_a",
		Filename:    "cluster-baseline.tar.gz",
		ExtractPath: extractA,
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(arcA)

	// 2. 构造待测包 B (含 80 条 connection timeout 暴增日志以及 5 条 nvme 独有异常日志)
	extractB := filepath.Join(tmpDir, "extracted_b")
	_ = os.MkdirAll(extractB, 0755)
	var linesB []string
	for i := 1; i <= 80; i++ {
		linesB = append(linesB, fmt.Sprintf("2026-09-27 11:00:%02d [ERROR] connection timeout to storage-osd-01:6800", i%60))
	}
	for i := 1; i <= 5; i++ {
		linesB = append(linesB, fmt.Sprintf("2026-09-27 11:05:%02d [FATAL] disk /dev/nvme0n1 I/O failure hardware ecc error", i))
	}
	_ = os.WriteFile(filepath.Join(extractB, "service.log"), []byte(strings.Join(linesB, "\n")), 0644)

	arcB := &model.LogArchive{
		ID:          "arc_noise_b",
		Filename:    "cluster-degraded.tar.gz",
		ExtractPath: extractB,
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(arcB)

	// 3. 首次差分比对 (未配置误报规则)
	repBefore, err := srv.CompareArchiveScopes(arcA.ID, "", arcB.ID, "", nil)
	if err != nil {
		t.Fatalf("CompareArchiveScopes failed: %v", err)
	}

	if len(repBefore.SurgingTemplates) == 0 {
		t.Fatalf("预期检出频次暴增模式，实际为空")
	}
	if len(repBefore.NewTemplates) == 0 {
		t.Fatalf("预期检出独有新增异常模式，实际为空")
	}
	if repBefore.SuppressedNoises != 0 {
		t.Fatalf("未添加误报规则前 SuppressedNoises 应为 0，实际为: %d", repBefore.SuppressedNoises)
	}

	// 4. 将 connection timeout 模式加入误报库
	noiseRule := model.AINoiseRule{
		ID:              "NOISE-TEST-TIMEOUT",
		Pattern:         repBefore.SurgingTemplates[0].Pattern,
		MatchType:       "template",
		FilePathPattern: "service.log",
		Reason:          "业务可容忍网络抖动误报",
		StorageType:     "ALL",
		Enabled:         true,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	if err := s.SaveSingleAINoiseRule(noiseRule); err != nil {
		t.Fatalf("保存误报规则失败: %v", err)
	}

	// 5. 再次执行差分比对 (已添加误报规则)
	repAfter, err := srv.CompareArchiveScopes(arcA.ID, "", arcB.ID, "", nil)
	if err != nil {
		t.Fatalf("CompareArchiveScopes (after noise) failed: %v", err)
	}

	// 验证暴增模式已被成功消噪过滤
	if len(repAfter.SurgingTemplates) != 0 {
		t.Errorf("预期已在误报库中的 connection timeout 模式被免疫过滤，实际仍存在: %v", repAfter.SurgingTemplates)
	}
	// 验证全新独有模式未受影响，依然被正常检出
	if len(repAfter.NewTemplates) == 0 {
		t.Errorf("独有新增模式不应被误过滤")
	}
	// 验证消噪统计数正确累加
	if repAfter.SuppressedNoises != 1 {
		t.Errorf("预期 SuppressedNoises 为 1，实际为: %d", repAfter.SuppressedNoises)
	}
	// 验证摘要中包含误报免疫提示
	if !strings.Contains(repAfter.SummaryText, "误报免疫") {
		t.Errorf("预期 SummaryText 包含误报免疫提示，实际摘要为:\n%s", repAfter.SummaryText)
	}
	t.Logf("✔ 差分比对误报过滤验证通过！SuppressedNoises=%d, 摘要:\n%s", repAfter.SuppressedNoises, repAfter.SummaryText)
}

// TestDiff_OneClickNoiseMarkingAPI 验证从差分结果发起的一键标记误报 API 流转与权限处理
func TestDiff_OneClickNoiseMarkingAPI(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_noise_api_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	// 创建管理员用户与普通用户
	adminUser := &model.User{
		ID:          "uid_admin",
		Username:    "admin",
		Role:        model.RoleAdmin,
		Permissions: []string{model.PermNoiseView, model.PermNoiseAdd, model.PermNoiseDelete},
	}
	_ = s.SaveUser(adminUser)
	adminToken := "tok_admin_123"
	srv.sessions.Store(adminToken, adminUser.Username)

	normalUser := &model.User{
		ID:          "uid_user",
		Username:    "operator",
		Role:        model.RoleUser,
		Permissions: []string{model.PermNoiseView}, // 普通用户无 noise:add
	}
	_ = s.SaveUser(normalUser)
	userToken := "tok_user_123"
	srv.sessions.Store(userToken, normalUser.Username)

	// 1. 管理员一键标记误报 (应直接生效入库)
	adminPayload := map[string]interface{}{
		"pattern":           "[WARN] sync heartbeat delay <*> ms",
		"match_type":        "template",
		"file_path_pattern": "ceph.log",
		"reason":            "基准差分对比一键标记误报: [WARN] sync heartbeat delay",
		"storage_type":      "ALL",
	}
	bodyAdmin, _ := json.Marshal(adminPayload)
	reqAdmin := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(bodyAdmin))
	reqAdmin.Header.Set("Authorization", "Bearer "+adminToken)
	wAdmin := httptest.NewRecorder()
	srv.handleAINoise(wAdmin, reqAdmin)

	if wAdmin.Code != http.StatusOK {
		t.Fatalf("管理员标记误报应返回 200，实际: %d, body: %s", wAdmin.Code, wAdmin.Body.String())
	}
	var resAdmin map[string]interface{}
	_ = json.Unmarshal(wAdmin.Body.Bytes(), &resAdmin)
	if resAdmin["direct"] != true {
		t.Errorf("管理员一键标记应 direct=true 直接生效，实际: %v", resAdmin)
	}

	// 2. 普通用户一键标记误报 (应生成审核提案 pending)
	userPayload := map[string]interface{}{
		"pattern":           "[INFO] osd ping timeout to host-<*>",
		"match_type":        "template",
		"file_path_pattern": "osd.log",
		"reason":            "基准差分对比一键标记误报: [INFO] osd ping timeout",
		"storage_type":      "ALL",
	}
	bodyUser, _ := json.Marshal(userPayload)
	reqUser := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(bodyUser))
	reqUser.Header.Set("Authorization", "Bearer "+userToken)
	wUser := httptest.NewRecorder()
	srv.handleAINoise(wUser, reqUser)

	if wUser.Code != http.StatusOK {
		t.Fatalf("普通用户标记误报应返回 200，实际: %d, body: %s", wUser.Code, wUser.Body.String())
	}
	var resUser map[string]interface{}
	_ = json.Unmarshal(wUser.Body.Bytes(), &resUser)
	if resUser["pending"] != true || resUser["direct"] == true {
		t.Errorf("普通用户一键标记应进入待审核 pending=true，实际: %v", resUser)
	}

	// 3. 重复标记拦截校验
	reqDup := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(bodyAdmin))
	reqDup.Header.Set("Authorization", "Bearer "+adminToken)
	wDup := httptest.NewRecorder()
	srv.handleAINoise(wDup, reqDup)

	if wDup.Code != http.StatusBadRequest {
		t.Errorf("重复标记已存在的相同特征与文件范围应返回 400，实际: %d, body: %s", wDup.Code, wDup.Body.String())
	}

	t.Logf("✔ 一键标记误报 API 与权限分流测试全部通过！")
}
