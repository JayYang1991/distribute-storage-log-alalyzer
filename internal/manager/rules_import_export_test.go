package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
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
	if !strings.Contains(csvBody, "name,storage_type,severity,pattern") || !strings.Contains(csvBody, "value_mapping") {
		t.Errorf("Exported CSV missing headers: %s", csvBody)
	}
	if !strings.Contains(csvBody, "自定义磁盘慢警告") || !strings.Contains(csvBody, "SCSI链路超时重置") {
		t.Errorf("Exported CSV missing rule name or value mapping: %s", csvBody)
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

	// 5. 测试通过 CSV 文件上传导入包含正则表达式捕获映射字典的规则
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	part, err := w.CreateFormFile("file", "test_fault_rules.csv")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	csvContent := "name,storage_type,severity,pattern,is_regex,file_path_pattern,description,suggestion,enabled,value_mapping\n" +
		"CephPGPeering故障,Ceph,CRITICAL,peering state change (\\w+),true,ceph.log,PG进入异常状态: $map1 ($1),检查OSD心跳,true,\"{\"\"active+clean\"\":\"\"正常恢复\"\",\"\"peering_wait\"\":\"\"等待协商对齐\"\"}\"\n" +
		"通用内核设备报错,Generic,FATAL,dev (\\w+) err (\\d+),true,kern.log,设备 $1 发生错误: $map2,检查磁盘,true,\"0x01=>介质坏块; 0x02=>超时断开\"\n"
	_, _ = part.Write([]byte(csvContent))
	_ = w.Close()

	reqCSVImp := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b)
	reqCSVImp.Header.Set("Authorization", "Bearer "+token)
	reqCSVImp.Header.Set("Content-Type", w.FormDataContentType())
	wCSVImp := httptest.NewRecorder()
	srv.handleImportRules(wCSVImp, reqCSVImp)

	if wCSVImp.Code != http.StatusOK {
		t.Fatalf("Import CSV rules failed: code=%d, body=%s", wCSVImp.Code, wCSVImp.Body.String())
	}

	// 验证导入结果
	rulesAfterCSV, _ := st.ListRules()
	var rPG, rDev *model.Rule
	for _, r := range rulesAfterCSV {
		if r.Name == "CephPGPeering故障" {
			rPG = r
		}
		if r.Name == "通用内核设备报错" {
			rDev = r
		}
	}
	if rPG == nil || rPG.ValueMapping["peering_wait"] != "等待协商对齐" {
		t.Errorf("CephPGPeering故障 ValueMapping JSON import failed: %+v", rPG)
	}
	if rDev == nil || rDev.ValueMapping["0x01"] != "介质坏块" || rDev.ValueMapping["0x02"] != "超时断开" {
		t.Errorf("通用内核设备报错 ValueMapping text import failed: %+v", rDev)
	}

	t.Logf("✔ 规则导出与批量导入合并测试通过！")
}

func TestRuleDeduplicationAndInterception(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_dedup_test_*")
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
	testToken := "test-admin-token-dedup"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
	})
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:     "cat-ceph",
		Name:   "Ceph",
		Remark: "Ceph 分布式存储",
	})

	// 1. 新建规则拦截测试
	r1 := model.Rule{
		Name:            "CEPH_OSD_DOWN",
		StorageType:     "Ceph",
		Severity:        model.SeverityCritical,
		Pattern:         "osd down",
		FilePathPattern: "ceph.log",
	}
	data1, _ := json.Marshal(r1)
	req1 := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(data1))
	req1.Header.Set("Authorization", "Bearer "+testToken)
	w1 := httptest.NewRecorder()
	srv.handleRules(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("Failed to create r1: code=%d body=%s", w1.Code, w1.Body.String())
	}

	// 1.1 同名新建拦截
	r1DupName := model.Rule{
		Name:        "CEPH_OSD_DOWN",
		StorageType: "Ceph",
		Pattern:     "different pattern",
	}
	dataDupName, _ := json.Marshal(r1DupName)
	reqDupName := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(dataDupName))
	reqDupName.Header.Set("Authorization", "Bearer "+testToken)
	wDupName := httptest.NewRecorder()
	srv.handleRules(wDupName, reqDupName)
	if wDupName.Code != http.StatusBadRequest || !strings.Contains(wDupName.Body.String(), "已存在相同名称") {
		t.Fatalf("Expected 400 duplicate name rejection, got: code=%d, body=%s", wDupName.Code, wDupName.Body.String())
	}

	// 1.2 相同特征与作用域新建拦截
	r1DupSig := model.Rule{
		Name:            "ANOTHER_RULE_NAME",
		StorageType:     "Ceph",
		Pattern:         "osd down",
		FilePathPattern: "ceph.log",
	}
	dataDupSig, _ := json.Marshal(r1DupSig)
	reqDupSig := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(dataDupSig))
	reqDupSig.Header.Set("Authorization", "Bearer "+testToken)
	wDupSig := httptest.NewRecorder()
	srv.handleRules(wDupSig, reqDupSig)
	if wDupSig.Code != http.StatusBadRequest || !strings.Contains(wDupSig.Body.String(), "已存在相同匹配特征") {
		t.Fatalf("Expected 400 duplicate signature rejection, got: code=%d, body=%s", wDupSig.Code, wDupSig.Body.String())
	}

	// 2. 规则导入去重测试
	importRules := []model.Rule{
		// 完全相同规则，应去重跳过
		{
			Name:            "CEPH_OSD_DOWN",
			StorageType:     "Ceph",
			Severity:        model.SeverityCritical,
			Pattern:         "osd down",
			FilePathPattern: "ceph.log",
			Enabled:         false, // r1 default is false if not specified in struct
		},
		// 存在属性变更的同特征规则，应更新合并
		{
			Name:            "CEPH_OSD_DOWN_V2",
			StorageType:     "Ceph",
			Severity:        model.SeverityFatal,
			Pattern:         "osd down",
			FilePathPattern: "ceph.log",
			Description:     "更新后的描述",
			Enabled:         true,
		},
		// 全新规则，应新增
		{
			Name:        "NEW_HDFS_RULE",
			StorageType: "HDFS",
			Severity:    model.SeverityWarning,
			Pattern:     "datanode dead",
			Enabled:     true,
		},
	}
	impData, _ := json.Marshal(importRules)
	reqImp := httptest.NewRequest(http.MethodPost, "/api/rules/import", bytes.NewReader(impData))
	reqImp.Header.Set("Authorization", "Bearer "+testToken)
	wImp := httptest.NewRecorder()
	srv.handleImportRules(wImp, reqImp)
	if wImp.Code != http.StatusOK {
		t.Fatalf("handleImportRules failed: code=%d, body=%s", wImp.Code, wImp.Body.String())
	}

	var impResp struct {
		Added   int `json:"added"`
		Updated int `json:"updated"`
		Skipped int `json:"skipped"`
	}
	if err := json.NewDecoder(wImp.Body).Decode(&impResp); err != nil {
		t.Fatalf("Failed to decode import response: %v", err)
	}
	if impResp.Skipped < 1 || impResp.Added != 1 {
		t.Errorf("Expected skipped >= 1 and added == 1, got: %+v", impResp)
	}

	// 3. 误报过滤规则重复拦截与去重测试
	noiseRuleReq := `{"pattern":"probe error ignore","storage_type":"ALL","file_path_pattern":"","reason":"已知心跳探测抖动"}`
	reqNoise := httptest.NewRequest(http.MethodPost, "/api/ai/noise", strings.NewReader(noiseRuleReq))
	reqNoise.Header.Set("Authorization", "Bearer "+testToken)
	wNoise := httptest.NewRecorder()
	srv.handleAINoise(wNoise, reqNoise)
	if wNoise.Code != http.StatusOK {
		t.Fatalf("Failed to create noise rule: code=%d, body=%s", wNoise.Code, wNoise.Body.String())
	}

	// 3.1 重复添加相同误报规则拦截
	reqNoiseDup := httptest.NewRequest(http.MethodPost, "/api/ai/noise", strings.NewReader(noiseRuleReq))
	reqNoiseDup.Header.Set("Authorization", "Bearer "+testToken)
	wNoiseDup := httptest.NewRecorder()
	srv.handleAINoise(wNoiseDup, reqNoiseDup)
	if wNoiseDup.Code != http.StatusBadRequest || !strings.Contains(wNoiseDup.Body.String(), "已存在相同匹配特征") {
		t.Fatalf("Expected 400 rejection for duplicate noise rule, got: code=%d, body=%s", wNoiseDup.Code, wNoiseDup.Body.String())
	}

	// 3.2 批量导入误报规则去重 (完全相同去重跳过)
	addedN, updatedN, skippedN, err := st.ImportBatchAINoiseRules([]model.AINoiseRule{
		{
			Pattern:         "probe error ignore",
			StorageType:     "ALL",
			FilePathPattern: "",
			Reason:          "已知心跳探测抖动",
			MatchType:       "exact",
			Enabled:         true,
		},
		{
			Pattern:         "new noise log",
			StorageType:     "Ceph",
			FilePathPattern: "ceph-osd*.log",
			Reason:          "全新误报",
			MatchType:       "contains",
			Enabled:         true,
		},
	})
	if err != nil {
		t.Fatalf("ImportBatchAINoiseRules failed: %v", err)
	}
	if skippedN != 1 || addedN != 1 {
		t.Errorf("Expected skippedN==1 and addedN==1, got: added=%d, updated=%d, skipped=%d", addedN, updatedN, skippedN)
	}

	t.Logf("✔ 规则重复拦截与导入去重测试全部通过！")
}
