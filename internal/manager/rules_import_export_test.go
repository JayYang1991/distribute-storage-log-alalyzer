package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"strings"
)

func TestRulesExportAndImport(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_io_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	testToken := "test-admin-rule-token"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
	})
	token := testToken

	// 1. 初始化预设规则
	initialRule := &model.Rule{
		ID:              "rule_custom_100",
		Name:            "自定义磁盘慢警告",
		StorageType:     "Ceph",
		Severity:        model.SeverityCritical,
		Pattern:         `disk\s+(\w+)\s+io timeout,\s+code\s+(0x\w+)`,
		IsRegex:         true,
		FilePathPattern: "*.log",
		Description:     "磁盘 $1 发生超时，原因: $map2 ($2)",
		Suggestion:      "排查慢盘",
		ValueMapping: map[string]string{
			"0x15": "SCSI链路超时重置",
		},
		Enabled:   true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	_ = st.SaveRule(initialRule)

	// 2. 测试导出接口 GET /api/rules/export (默认 CSV 格式)
	reqExpCSV := httptest.NewRequest(http.MethodGet, "/api/rules/export", nil)
	reqExpCSV.Header.Set("Authorization", "Bearer "+token)
	wExpCSV := httptest.NewRecorder()
	srv.handleExportRules(wExpCSV, reqExpCSV)

	if wExpCSV.Code != http.StatusOK {
		t.Fatalf("Export rules failed: code=%d, body=%s", wExpCSV.Code, wExpCSV.Body.String())
	}
	csvBody := wExpCSV.Body.String()
	if !strings.Contains(csvBody, "name,storage_type,severity,pattern") {
		t.Errorf("Exported CSV missing headers: %s", csvBody)
	}
	if !strings.Contains(csvBody, "自定义磁盘慢警告") {
		t.Errorf("Exported CSV missing rule name: %s", csvBody)
	}

	// 2.1 测试导出接口 GET /api/rules/export?format=json (JSON 格式兼容)
	reqExp := httptest.NewRequest(http.MethodGet, "/api/rules/export?format=json", nil)
	reqExp.Header.Set("Authorization", "Bearer "+token)
	wExp := httptest.NewRecorder()
	srv.handleExportRules(wExp, reqExp)

	if wExp.Code != http.StatusOK {
		t.Fatalf("Export rules JSON failed: code=%d, body=%s", wExp.Code, wExp.Body.String())
	}

	var exportedRules []model.Rule
	if err := json.NewDecoder(wExp.Body).Decode(&exportedRules); err != nil {
		t.Fatalf("Failed to parse exported rules JSON: %v", err)
	}

	if len(exportedRules) == 0 {
		t.Fatalf("Exported rules should not be empty")
	}

	foundCustom := false
	for _, r := range exportedRules {
		if r.ID == "rule_custom_100" {
			foundCustom = true
			if r.ValueMapping["0x15"] != "SCSI链路超时重置" {
				t.Errorf("ValueMapping export mismatch: %v", r.ValueMapping)
			}
		}
	}
	if !foundCustom {
		t.Fatalf("Exported rules missing rule_custom_100")
	}

	// 3. 测试导入接口 POST /api/rules/import (导入带映射转换的新规则与更新规则)
	importPayload := []model.Rule{
		{
			ID:              "rule_custom_100",
			Name:            "自定义磁盘慢警告-已更新",
			StorageType:     "Ceph",
			Severity:        model.SeverityFatal,
			Pattern:         `disk\s+(\w+)\s+io timeout,\s+code\s+(0x\w+)`,
			IsRegex:         true,
			FilePathPattern: "*.log",
			Description:     "磁盘 $1 超时严重，原因: $map2 ($2)",
			Suggestion:      "立即更换故障盘",
			ValueMapping: map[string]string{
				"0x15": "SCSI链路超时重置",
				"0x20": "坏道ECC无法恢复",
			},
			Enabled: true,
		},
		{
			ID:              "rule_custom_200",
			Name:            "MinIO 存储桶配额越界",
			StorageType:     "MinIO",
			Severity:        model.SeverityWarning,
			Pattern:         `BucketQuotaExceeded`,
			IsRegex:         false,
			FilePathPattern: "*minio*.log",
			Description:     "MinIO 租户存储桶达到上限",
			Suggestion:      "扩充配额或清理过期对象",
			Enabled:         true,
		},
	}

	importData, _ := json.Marshal(importPayload)
	reqImp := httptest.NewRequest(http.MethodPost, "/api/rules/import", bytes.NewReader(importData))
	reqImp.Header.Set("Authorization", "Bearer "+token)
	reqImp.Header.Set("Content-Type", "application/json")
	wImp := httptest.NewRecorder()
	srv.handleImportRules(wImp, reqImp)

	if wImp.Code != http.StatusOK {
		t.Fatalf("Import rules failed: code=%d, body=%s", wImp.Code, wImp.Body.String())
	}

	// 4. 验证数据库中数据已被更新并新增
	updatedRule, err := st.GetRule("rule_custom_100")
	if err != nil || updatedRule == nil {
		t.Fatalf("Failed to retrieve updated rule: %v", err)
	}
	if updatedRule.Name != "自定义磁盘慢警告-已更新" || updatedRule.Severity != model.SeverityFatal {
		t.Errorf("Updated rule properties mismatch: %+v", updatedRule)
	}
	if updatedRule.ValueMapping["0x20"] != "坏道ECC无法恢复" {
		t.Errorf("Updated ValueMapping missing 0x20: %+v", updatedRule.ValueMapping)
	}

	newRule, err := st.GetRule("rule_custom_200")
	if err != nil || newRule == nil {
		t.Fatalf("Failed to retrieve imported new rule: %v", err)
	}
	if newRule.Name != "MinIO 存储桶配额越界" {
		t.Errorf("New rule name mismatch: %s", newRule.Name)
	}

	t.Logf("✔ 规则导出与批量导入合并测试通过！")
}
