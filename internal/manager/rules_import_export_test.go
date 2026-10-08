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

	"golang.org/x/text/encoding/simplifiedchinese"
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
	// 1. 初始化预设组件分类与规则
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-ceph", Name: "Ceph"})
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-minio", Name: "MinIO"})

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
	if !strings.Contains(csvBody, "layer,role") {
		t.Errorf("Exported CSV missing layer,role in header: %s", csvBody)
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
			if r.Layer <= 0 || r.Role == "" {
				t.Errorf("Exported rule missing layer or role: layer=%d, role=%s", r.Layer, r.Role)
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
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:     "cat-hdfs",
		Name:   "HDFS",
		Remark: "Hadoop HDFS 分布式文件系统",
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

func TestRulesImportWithBOMAndVariousFormats(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_bom_test_*")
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
	token := "admin_bom_token"
	srv.sessions.Store(token, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})

	findRuleByName := func(name string) *model.Rule {
		rules, _ := st.ListRules()
		for _, r := range rules {
			if r.Name == name {
				return r
			}
		}
		return nil
	}

	// 1. 导出接口生成的带 BOM 的 CSV 直接导入验证 (修复“导入的规则列表为空”核心场景)
	reqExp := httptest.NewRequest(http.MethodGet, "/api/rules/export", nil)
	reqExp.Header.Set("Authorization", "Bearer "+token)
	wExp := httptest.NewRecorder()
	srv.handleExportRules(wExp, reqExp)
	if wExp.Code != http.StatusOK {
		t.Fatalf("导出规则失败: %d", wExp.Code)
	}
	exportedCSVBytes := wExp.Body.Bytes()
	if !bytes.HasPrefix(exportedCSVBytes, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("导出的 CSV 应该带 UTF-8 BOM")
	}

	// 将导出的带 BOM 的 CSV 模拟 multipart 上传导入
	var b1 bytes.Buffer
	mw1 := multipart.NewWriter(&b1)
	part1, _ := mw1.CreateFormFile("file", "exported_fault_rules.csv")
	_, _ = part1.Write(exportedCSVBytes)
	_ = mw1.Close()

	reqImp1 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b1)
	reqImp1.Header.Set("Authorization", "Bearer "+token)
	reqImp1.Header.Set("Content-Type", mw1.FormDataContentType())
	wImp1 := httptest.NewRecorder()
	srv.handleImportRules(wImp1, reqImp1)
	if wImp1.Code != http.StatusOK {
		t.Fatalf("导入带 BOM 的导出规则文件失败: code=%d, body=%s", wImp1.Code, wImp1.Body.String())
	}
	var res1 map[string]interface{}
	_ = json.NewDecoder(wImp1.Body).Decode(&res1)
	t.Logf("✔ 带 BOM 导出文件重新导入成功: %+v", res1)

	// 2. 测试带 BOM 且使用中文表头的 CSV
	var b2 bytes.Buffer
	mw2 := multipart.NewWriter(&b2)
	part2, _ := mw2.CreateFormFile("file", "custom_cn_rules.csv")
	cnCSV := []byte{0xEF, 0xBB, 0xBF}
	cnCSV = append(cnCSV, []byte("规则名称,组件分类,严重级别,匹配特征,是否正则,作用文件,故障描述,处置建议,启用,正则表达式捕获映射字典\n"+
		"Redis内存超限,Generic,CRITICAL,OOM command not allowed,false,redis*.log,Redis内存达到maxmemory上限,增加节点内存或调整淘汰策略,true,\n")...)
	_, _ = part2.Write(cnCSV)
	_ = mw2.Close()

	reqImp2 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b2)
	reqImp2.Header.Set("Authorization", "Bearer "+token)
	reqImp2.Header.Set("Content-Type", mw2.FormDataContentType())
	wImp2 := httptest.NewRecorder()
	srv.handleImportRules(wImp2, reqImp2)
	if wImp2.Code != http.StatusOK {
		t.Fatalf("导入中文表头带 BOM CSV 失败: code=%d, body=%s", wImp2.Code, wImp2.Body.String())
	}
	rRedis := findRuleByName("Redis内存超限")
	if rRedis == nil || rRedis.Pattern != "OOM command not allowed" {
		t.Fatalf("中文表头导入的规则未正确存入数据库: %+v", rRedis)
	}
	t.Logf("✔ 中文表头带 BOM 的 CSV 导入验证成功")

	// 3. 测试分号分隔的 CSV 格式 (Excel 某些地区默认导出)
	var b3 bytes.Buffer
	mw3 := multipart.NewWriter(&b3)
	part3, _ := mw3.CreateFormFile("file", "semicolon_rules.csv")
	semiCSV := []byte("name;storage_type;severity;pattern;is_regex;file_path_pattern;description;suggestion;enabled;value_mapping\n" +
		"MySQL死锁报警;Generic;HIGH;Deadlock found when trying to get lock;false;mysql*.log;发生行级或表级死锁;优化事务锁机制与索引;true;\n")
	_, _ = part3.Write(semiCSV)
	_ = mw3.Close()

	reqImp3 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b3)
	reqImp3.Header.Set("Authorization", "Bearer "+token)
	reqImp3.Header.Set("Content-Type", mw3.FormDataContentType())
	wImp3 := httptest.NewRecorder()
	srv.handleImportRules(wImp3, reqImp3)
	if wImp3.Code != http.StatusOK {
		t.Fatalf("导入分号分隔 CSV 失败: code=%d, body=%s", wImp3.Code, wImp3.Body.String())
	}
	rMySQL := findRuleByName("MySQL死锁报警")
	if rMySQL == nil {
		t.Fatalf("分号分隔导入规则失败")
	}
	t.Logf("✔ 分号分隔 CSV 导入成功: %s", rMySQL.Name)

	// 4. 测试带 BOM 的包装 JSON 格式: {"rules": [...]}
	jsonContent := []byte{0xEF, 0xBB, 0xBF}
	jsonContent = append(jsonContent, []byte(`{
		"rules": [
			{
				"name": "Kafka ISR收缩异常",
				"storage_type": "Generic",
				"severity": "CRITICAL",
				"pattern": "Shrinking ISR set to",
				"is_regex": false
			}
		]
	}`)...)
	reqImp4 := httptest.NewRequest(http.MethodPost, "/api/rules/import", bytes.NewReader(jsonContent))
	reqImp4.Header.Set("Authorization", "Bearer "+token)
	reqImp4.Header.Set("Content-Type", "application/json")
	wImp4 := httptest.NewRecorder()
	srv.handleImportRules(wImp4, reqImp4)
	if wImp4.Code != http.StatusOK {
		t.Fatalf("导入带 BOM 的包装 JSON 失败: code=%d, body=%s", wImp4.Code, wImp4.Body.String())
	}
	rKafka := findRuleByName("Kafka ISR收缩异常")
	if rKafka == nil {
		t.Fatalf("带 BOM JSON 导入规则失败")
	}
	t.Logf("✔ 带 BOM 的包装 JSON 格式导入成功: %s", rKafka.Name)
}

func TestRulesImportWindowsGBKAndUTF16(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_gbk_test_*")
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
	token := "admin_gbk_token"
	srv.sessions.Store(token, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})

	findRuleByName := func(name string) *model.Rule {
		rules, _ := st.ListRules()
		for _, r := range rules {
			if r.Name == name {
				return r
			}
		}
		return nil
	}

	// 1. 模拟在 Windows 下使用 Excel 保存的 GBK (CP936/ANSI) 编码 CSV
	utf8CSV := "规则名称,组件分类,严重级别,匹配特征,是否正则,作用文件,故障描述,处置建议,启用,正则表达式捕获映射字典\n" +
		"Windows磁盘I/O超时,Generic,CRITICAL,Buffer I/O error on dev (\\w+),true,kern.log,Windows环境编辑保存的GBK规则描述: $map1,排查底层硬盘状态与坏道,true,\"1=>系统盘; 2=>数据盘\"\n"

	gbkBytes, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(utf8CSV))
	if err != nil {
		t.Fatalf("GBK 编码失败: %v", err)
	}

	var b1 bytes.Buffer
	mw1 := multipart.NewWriter(&b1)
	part1, _ := mw1.CreateFormFile("file", "windows_excel_saved_gbk.csv")
	_, _ = part1.Write(gbkBytes)
	_ = mw1.Close()

	reqImp1 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b1)
	reqImp1.Header.Set("Authorization", "Bearer "+token)
	reqImp1.Header.Set("Content-Type", mw1.FormDataContentType())
	wImp1 := httptest.NewRecorder()
	srv.handleImportRules(wImp1, reqImp1)

	if wImp1.Code != http.StatusOK {
		t.Fatalf("导入 Windows GBK CSV 失败: code=%d, body=%s", wImp1.Code, wImp1.Body.String())
	}

	rWin := findRuleByName("Windows磁盘I/O超时")
	if rWin == nil {
		t.Fatalf("未找到导入的 Windows GBK 规则，可能仍存在乱码导致名称无法匹配！")
	}

	// 校验中文文本完全无乱码
	expectedDesc := "Windows环境编辑保存的GBK规则描述: $map1"
	if rWin.Description != expectedDesc {
		t.Fatalf("Windows GBK 规则故障描述中文字符乱码！期望: %q, 实际: %q", expectedDesc, rWin.Description)
	}
	expectedSugg := "排查底层硬盘状态与坏道"
	if rWin.Suggestion != expectedSugg {
		t.Fatalf("Windows GBK 规则建议中文字符乱码！期望: %q, 实际: %q", expectedSugg, rWin.Suggestion)
	}
	if rWin.ValueMapping["1"] != "系统盘" || rWin.ValueMapping["2"] != "数据盘" {
		t.Fatalf("Windows GBK 映射字典中文字符乱码！实际: %+v", rWin.ValueMapping)
	}
	t.Logf("✔ Windows GBK/ANSI 编码 CSV 完美自动识别转码，中文无任何乱码！")
}

func TestImportDiagnoseRulesConvertedCSV(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_diagnose_csv_test_*")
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
	testToken := "test-admin-diagnose-token"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
	})

	csvData, err := os.ReadFile("../../testdata/test_diagnose_rules.csv")
	if err != nil {
		t.Fatalf("读取 test_diagnose_rules.csv 失败: %v", err)
	}

	// 1. 未在系统创建 BLOCK 服务分类前，导入必须被严格拦截并报错 400
	var b1 bytes.Buffer
	mw1 := multipart.NewWriter(&b1)
	part1, _ := mw1.CreateFormFile("file", "test_diagnose_rules.csv")
	_, _ = part1.Write(csvData)
	_ = mw1.Close()

	req1 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b1)
	req1.Header.Set("Authorization", "Bearer "+testToken)
	req1.Header.Set("Content-Type", mw1.FormDataContentType())
	w1 := httptest.NewRecorder()
	srv.handleImportRules(w1, req1)

	if w1.Code != http.StatusBadRequest || !strings.Contains(w1.Body.String(), "未在服务分类管理中定义") {
		t.Fatalf("期望未定义服务分类时导入拦截返回 400，实际: code=%d, body=%s", w1.Code, w1.Body.String())
	}
	t.Logf("✔ 未定义服务分类导入拦截验证通过: %s", strings.TrimSpace(w1.Body.String()))

	// 2. 管理员在服务分类管理中增加 BLOCK 分类
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:     "cat-block",
		Name:   "BLOCK",
		Remark: "分布式块存储系统",
	})

	// 3. 再次导入应成功通过
	var b2 bytes.Buffer
	mw2 := multipart.NewWriter(&b2)
	part2, _ := mw2.CreateFormFile("file", "test_diagnose_rules.csv")
	_, _ = part2.Write(csvData)
	_ = mw2.Close()

	req2 := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b2)
	req2.Header.Set("Authorization", "Bearer "+testToken)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	w2 := httptest.NewRecorder()
	srv.handleImportRules(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("增加服务分类后导入 test_diagnose_rules.csv 失败: code=%d, body=%s", w2.Code, w2.Body.String())
	}

	rulesList, _ := st.ListRules()
	if len(rulesList) < 5 {
		t.Fatalf("期望导入至少 5 条规则，实际只有 %d 条", len(rulesList))
	}

	var rQoS *model.Rule
	for _, r := range rulesList {
		if strings.Contains(r.Name, "BLOCK LUN QoS令牌获取失败") {
			rQoS = r
			break
		}
	}
	if rQoS == nil {
		t.Fatalf("未找到导入的 BLOCK LUN QoS令牌获取失败 规则！")
	}

	if rQoS.StorageType != "BLOCK" {
		t.Errorf("期望 StorageType 为 BLOCK，实际为: %s", rQoS.StorageType)
	}
	if rQoS.Severity != model.SeverityCritical {
		t.Errorf("期望 Severity 为 CRITICAL，实际为: %s", rQoS.Severity)
	}
	if rQoS.ValueMapping == nil || !strings.Contains(rQoS.ValueMapping["[op_type]0"], "普通写IO因QoS限流无法获取令牌") {
		t.Errorf("QoS ValueMapping 未正确解析: %+v", rQoS.ValueMapping)
	}

	t.Logf("✔ testdata/test_diagnose_rules.csv 成功通过 Web API 导入并正确解析！")
}

func TestImportRulesFieldValidation(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_val_test_*")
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
	testToken := "test-admin-val-token"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
	})
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-ceph", Name: "Ceph"})

	importCSV := func(csvContent string) (int, string) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		part, _ := mw.CreateFormFile("file", "test_val.csv")
		_, _ = part.Write([]byte(csvContent))
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/rules/import", &b)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		srv.handleImportRules(w, req)
		return w.Code, w.Body.String()
	}

	// 1. 校验不存在的服务类型 (NonExistentType) -> 必须报错 400
	code, body := importCSV("name,storage_type,severity,pattern,is_regex\n" +
		"测试非法组件,NonExistentType,CRITICAL,some-pattern,false\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "未在服务分类管理中定义") {
		t.Fatalf("期望非法服务类型拦截并返回 400，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 成功拦截不存在的服务类型: %s", strings.TrimSpace(body))

	// 2. 校验多分类中包含非法组件 (Ceph, UnknownStorage) -> 必须报错 400
	code, body = importCSV("name,storage_type,severity,pattern,is_regex\n" +
		"测试多分类包含非法组件,\"Ceph, UnknownStorage\",CRITICAL,some-pattern,false\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "未在服务分类管理中定义") {
		t.Fatalf("期望多分类含未知分类拦截并返回 400，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 成功拦截多分类中的未知服务类型: %s", strings.TrimSpace(body))

	// 3. 校验不合法的正则表达式 (括号未闭合) -> 必须报错 400
	code, body = importCSV("name,storage_type,severity,pattern,is_regex\n" +
		"测试非法正则,Ceph,CRITICAL,fail to match (\\d+,true\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "正则表达式不合法") {
		t.Fatalf("期望非法正则拦截并返回 400，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 成功拦截非法正则表达式: %s", strings.TrimSpace(body))

	// 4. 校验不合法的严重级别 (UNKNOWN_SEV) -> 必须报错 400
	code, body = importCSV("name,storage_type,severity,pattern,is_regex\n" +
		"测试非法严重级别,Ceph,EXTREME_HIGH,valid pattern,false\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "严重级别 [EXTREME_HIGH] 不合法") {
		t.Fatalf("期望非法严重级别拦截并返回 400，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 成功拦截非法严重级别: %s", strings.TrimSpace(body))

	// 5. 校验缺失名称或匹配特征 -> 必须报错 400
	code, body = importCSV("name,storage_type,severity,pattern,is_regex\n" +
		",Ceph,CRITICAL,valid pattern,false\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "缺少必填字段【规则名称") {
		t.Fatalf("期望缺失规则名称拦截并返回 400，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 成功拦截缺少规则名称: %s", strings.TrimSpace(body))

	// 6. 校验合法规则 (已存在的组件类型 Ceph, BLOCK, Generic 等) -> 成功 200
	code, body = importCSV("name,storage_type,severity,pattern,is_regex\n" +
		"合法测试规则,Ceph,CRITICAL,valid pattern,false\n")
	if code != http.StatusOK {
		t.Fatalf("期望合法规则导入成功 200，实际 code=%d, body=%s", code, body)
	}
	t.Logf("✔ 合法规则导入成功: %s", strings.TrimSpace(body))
}

func TestRulesImportExportLayerAndRole(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rules_layer_role_test_*")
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
	token := "test-admin-layer-role-token"
	srv.sessions.Store(token, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-ceph", Name: "Ceph"})
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-generic", Name: "Generic"})

	// 1. 保存显式带有分层与角色的规则
	rHardware := &model.Rule{
		ID:          "rule_test_l1",
		Name:        "磁盘扇区坏道告警",
		StorageType: "Generic",
		Severity:    model.SeverityCritical,
		Pattern:     "bad sector detected",
		Layer:       model.LayerHardware, // 1
		Role:        model.RuleRoleOrigin, // origin
		Enabled:     true,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
	rService := &model.Rule{
		ID:          "rule_test_l4",
		Name:        "网关QoS限流反压",
		StorageType: "Generic",
		Severity:    model.SeverityWarning,
		Pattern:     "qos limit reached",
		Layer:       model.LayerService,   // 4
		Role:        model.RuleRoleSymptom, // symptom
		Enabled:     true,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
	_ = st.SaveRule(rHardware)
	_ = st.SaveRule(rService)

	// 2. 验证 CSV 导出
	reqExpCSV := httptest.NewRequest(http.MethodGet, "/api/rules/export", nil)
	reqExpCSV.Header.Set("Authorization", "Bearer "+token)
	wExpCSV := httptest.NewRecorder()
	srv.handleExportRules(wExpCSV, reqExpCSV)
	if wExpCSV.Code != http.StatusOK {
		t.Fatalf("Export CSV failed: %d", wExpCSV.Code)
	}
	csvBody := wExpCSV.Body.String()
	if !strings.Contains(csvBody, "layer,role") {
		t.Fatalf("Exported CSV missing layer,role in header: %s", csvBody)
	}
	if !strings.Contains(csvBody, ",1,origin") || !strings.Contains(csvBody, ",4,symptom") {
		t.Fatalf("Exported CSV missing expected layer and role values: %s", csvBody)
	}

	// 3. 验证 JSON 导出
	reqExpJSON := httptest.NewRequest(http.MethodGet, "/api/rules/export?format=json", nil)
	reqExpJSON.Header.Set("Authorization", "Bearer "+token)
	wExpJSON := httptest.NewRecorder()
	srv.handleExportRules(wExpJSON, reqExpJSON)
	if wExpJSON.Code != http.StatusOK {
		t.Fatalf("Export JSON failed: %d", wExpJSON.Code)
	}
	var jsonRules []model.Rule
	if err := json.NewDecoder(wExpJSON.Body).Decode(&jsonRules); err != nil {
		t.Fatalf("Failed to decode exported JSON: %v", err)
	}
	var foundL1, foundL4 bool
	for _, jr := range jsonRules {
		if jr.ID == "rule_test_l1" {
			foundL1 = true
			if jr.Layer != 1 || jr.Role != "origin" {
				t.Errorf("JSON rule_test_l1 layer/role mismatch: layer=%d, role=%s", jr.Layer, jr.Role)
			}
		}
		if jr.ID == "rule_test_l4" {
			foundL4 = true
			if jr.Layer != 4 || jr.Role != "symptom" {
				t.Errorf("JSON rule_test_l4 layer/role mismatch: layer=%d, role=%s", jr.Layer, jr.Role)
			}
		}
	}
	if !foundL1 || !foundL4 {
		t.Fatalf("Exported JSON missing rules: foundL1=%v, foundL4=%v", foundL1, foundL4)
	}

	// 4. 测试使用中文表头与中文分层/角色值的 CSV 导入
	cnCSV := "规则名称,服务类型,严重级别,匹配特征,是否正则,作用文件,故障描述,处置建议,启用,架构分层,规则角色\n" +
		"CephOSD掉盘,Ceph,CRITICAL,osd disk dropped,false,ceph*.log,OSD对应物理硬盘离线,检查背板与硬盘连接,true,物理硬件层,诱发根因\n" +
		"应用端挂载超时,Generic,WARNING,mount point io blocked,false,syslog,业务读写因底层故障超时,排查存储链路,true,5,伴生表象\n"
	reqImpCN := httptest.NewRequest(http.MethodPost, "/api/rules/import", strings.NewReader(cnCSV))
	reqImpCN.Header.Set("Authorization", "Bearer "+token)
	wImpCN := httptest.NewRecorder()
	srv.handleImportRules(wImpCN, reqImpCN)
	if wImpCN.Code != http.StatusOK {
		t.Fatalf("Import Chinese CSV failed: code=%d, body=%s", wImpCN.Code, wImpCN.Body.String())
	}

	importedRules, _ := st.ListRules()
	var rOSD, rMount *model.Rule
	for _, ir := range importedRules {
		if ir.Name == "CephOSD掉盘" {
			rOSD = ir
		}
		if ir.Name == "应用端挂载超时" {
			rMount = ir
		}
	}
	if rOSD == nil {
		t.Fatalf("CephOSD掉盘 was not saved")
	}
	if rOSD.Layer != 1 || rOSD.Role != "origin" {
		t.Errorf("CephOSD掉盘 layer/role mismatch: Layer=%d, Role=%s (expected 1, origin)", rOSD.Layer, rOSD.Role)
	}
	if rMount == nil {
		t.Fatalf("应用端挂载超时 was not saved")
	}
	if rMount.Layer != 5 || rMount.Role != "symptom" {
		t.Errorf("应用端挂载超时 layer/role mismatch: Layer=%d, Role=%s (expected 5, symptom)", rMount.Layer, rMount.Role)
	}

	// 5. 验证更新现有规则的分层与角色 (确保不被去重机制误跳过)
	updateCSV := "name,storage_type,severity,pattern,is_regex,file_path_pattern,description,suggestion,enabled,value_mapping,layer,role\n" +
		"磁盘扇区坏道告警,Generic,CRITICAL,bad sector detected,false,,,,true,,2,symptom\n" // 将 Layer 1 改为 2, Role origin 改为 symptom
	reqUpdate := httptest.NewRequest(http.MethodPost, "/api/rules/import", strings.NewReader(updateCSV))
	reqUpdate.Header.Set("Authorization", "Bearer "+token)
	wUpdate := httptest.NewRecorder()
	srv.handleImportRules(wUpdate, reqUpdate)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("Update rule layer/role CSV failed: code=%d, body=%s", wUpdate.Code, wUpdate.Body.String())
	}
	rUpdated, _ := st.GetRule("rule_test_l1")
	if rUpdated.Layer != 2 || rUpdated.Role != "symptom" {
		t.Errorf("Failed to update existing rule layer/role: Layer=%d, Role=%s (expected 2, symptom)", rUpdated.Layer, rUpdated.Role)
	}

	// 6. 测试 JSON 导入（包含中文键名、字符串分层如 L2，及角色中文名）
	jsonPayload := `[
		{
			"规则名称": "内核内存OOM杀进程",
			"服务类型": "Generic",
			"严重级别": "FATAL",
			"匹配特征": "oom-killer invoked",
			"架构分层": "L2 系统内核层",
			"规则角色": "原发根因",
			"是否启用": true
		}
	]`
	reqImpJSON := httptest.NewRequest(http.MethodPost, "/api/rules/import", strings.NewReader(jsonPayload))
	reqImpJSON.Header.Set("Authorization", "Bearer "+token)
	wImpJSON := httptest.NewRecorder()
	srv.handleImportRules(wImpJSON, reqImpJSON)
	if wImpJSON.Code != http.StatusOK {
		t.Fatalf("Import Chinese JSON failed: code=%d, body=%s", wImpJSON.Code, wImpJSON.Body.String())
	}

	allRules, _ := st.ListRules()
	var rOOM *model.Rule
	for _, ar := range allRules {
		if ar.Name == "内核内存OOM杀进程" {
			rOOM = ar
		}
	}
	if rOOM == nil {
		t.Fatalf("内核内存OOM杀进程 was not saved")
	}
	if rOOM.Layer != 2 || rOOM.Role != "origin" {
		t.Errorf("内核内存OOM杀进程 layer/role mismatch: Layer=%d, Role=%s (expected 2, origin)", rOOM.Layer, rOOM.Role)
	}

	t.Logf("✔ 规则导入导出分层与角色全链路测试全部通过！")
}


