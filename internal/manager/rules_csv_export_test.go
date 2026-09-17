package manager

import (
	"encoding/csv"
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

func TestRulesAndNoiseCSVExport(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "csv_export_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminUser := &model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
	}
	_ = st.SaveUser(adminUser)
	token := "token_test_csv_123"
	srv.sessions.Store(token, adminUser.Username)

	// 清空默认自带规则以测试空规则场景
	defaults, _ := st.ListRules()
	for _, r := range defaults {
		_ = st.DeleteRule(r.ID)
	}

	// ================= 1. 测试故障规则在空库时导出表头与示例 =================
	reqEmptyRules := httptest.NewRequest(http.MethodGet, "/api/rules/export", nil)
	reqEmptyRules.Header.Set("Authorization", "Bearer "+token)
	wEmptyRules := httptest.NewRecorder()
	srv.handleExportRules(wEmptyRules, reqEmptyRules)

	if wEmptyRules.Code != http.StatusOK {
		t.Fatalf("Export empty rules failed: code=%d, body=%s", wEmptyRules.Code, wEmptyRules.Body.String())
	}
	contentType := wEmptyRules.Header().Get("Content-Type")
	if !strings.Contains(contentType, "text/csv") {
		t.Errorf("Expected text/csv content type, got: %s", contentType)
	}
	bodyEmptyRules := wEmptyRules.Body.String()
	rCsv := csv.NewReader(strings.NewReader(bodyEmptyRules))
	records, err := rCsv.ReadAll()
	if err != nil {
		t.Fatalf("Failed to parse CSV of empty rules: %v", err)
	}
	if len(records) < 2 {
		t.Fatalf("Expected header and examples when empty, got %d rows", len(records))
	}
	header := records[0]
	// 校验表头（剥离可能的 UTF-8 BOM）
	firstCol := strings.TrimPrefix(header[0], "\uFEFF")
	if firstCol != "name" || header[3] != "pattern" || header[8] != "enabled" || header[9] != "value_mapping" {
		t.Errorf("Unexpected header columns: %v", header)
	}

	// ================= 2. 插入故障规则后测试导出全部规则 =================
	r1 := &model.Rule{
		ID:              "rule_osd_crash",
		Name:            "OSD进程异常崩溃",
		StorageType:     "Ceph",
		Severity:        "CRITICAL",
		Pattern:         "osd killed by SIGSEGV",
		IsRegex:         true,
		FilePathPattern: "osd.*.log",
		Description:     "OSD段错误异常退出",
		Suggestion:      "排查内存故障与物理磁盘",
		Enabled:         true,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	r2 := &model.Rule{
		ID:              "rule_hdfs_safemode",
		Name:            "HDFS安全模式",
		StorageType:     "HDFS",
		Severity:        "WARNING",
		Pattern:         "NameSystem is in safe mode",
		IsRegex:         false,
		FilePathPattern: "hadoop-*.log",
		Description:     "集群进入安全模式",
		Suggestion:      "等待副本汇报或手动离开安全模式",
		Enabled:         false,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	_ = st.SaveRule(r1)
	_ = st.SaveRule(r2)

	reqRules := httptest.NewRequest(http.MethodGet, "/api/rules/export", nil)
	reqRules.Header.Set("Authorization", "Bearer "+token)
	wRules := httptest.NewRecorder()
	srv.handleExportRules(wRules, reqRules)

	if wRules.Code != http.StatusOK {
		t.Fatalf("Export existing rules failed: code=%d", wRules.Code)
	}
	rCsv2 := csv.NewReader(strings.NewReader(wRules.Body.String()))
	records2, err := rCsv2.ReadAll()
	if err != nil {
		t.Fatalf("Failed to parse CSV of existing rules: %v", err)
	}
	// 应该有 1 个表头 + 2 条规则 = 3 行
	if len(records2) != 3 {
		t.Fatalf("Expected 3 rows for 2 existing rules, got %d rows", len(records2))
	}
	foundR1 := false
	foundR2 := false
	for _, row := range records2[1:] {
		if row[0] == "OSD进程异常崩溃" && row[4] == "true" && row[8] == "true" {
			foundR1 = true
		}
		if row[0] == "HDFS安全模式" && row[4] == "false" && row[8] == "false" {
			foundR2 = true
		}
	}
	if !foundR1 || !foundR2 {
		t.Errorf("Exported rules missing saved rules: %v", records2)
	}

	// ================= 3. 测试误报过滤日志库在空库时导出表头与示例 =================
	_ = st.SaveAINoiseRules([]model.AINoiseRule{})

	reqEmptyNoise := httptest.NewRequest(http.MethodGet, "/api/ai/noise/export", nil)
	wEmptyNoise := httptest.NewRecorder()
	srv.handleAINoiseTemplate(wEmptyNoise, reqEmptyNoise)

	if wEmptyNoise.Code != http.StatusOK {
		t.Fatalf("Export empty noise rules failed: code=%d", wEmptyNoise.Code)
	}
	rCsvNoiseEmpty := csv.NewReader(strings.NewReader(wEmptyNoise.Body.String()))
	noiseRecordsEmpty, err := rCsvNoiseEmpty.ReadAll()
	if err != nil {
		t.Fatalf("Failed to parse CSV of empty noise rules: %v", err)
	}
	if len(noiseRecordsEmpty) < 2 {
		t.Fatalf("Expected header and examples when noise rules empty, got %d rows", len(noiseRecordsEmpty))
	}
	noiseFirstCol := strings.TrimPrefix(noiseRecordsEmpty[0][0], "\uFEFF")
	if noiseFirstCol != "pattern" || noiseRecordsEmpty[0][1] != "match_type" {
		t.Errorf("Unexpected noise header: %v", noiseRecordsEmpty[0])
	}

	// ================= 4. 插入误报规则后测试导出全部规则 =================
	noise1 := model.AINoiseRule{
		ID:              "noise_test_1",
		Pattern:         "client normal disconnect",
		MatchType:       "exact",
		FilePathPattern: "client.log",
		Reason:          "客户端正常下线",
		StorageType:     "ALL",
		Enabled:         true,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	noise2 := model.AINoiseRule{
		ID:              "noise_test_2",
		Pattern:         `stat \d+ completed`,
		MatchType:       "regex",
		FilePathPattern: "",
		Reason:          "日常统计日志",
		StorageType:     "Ceph",
		Enabled:         false,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	_ = st.SaveSingleAINoiseRule(noise1)
	_ = st.SaveSingleAINoiseRule(noise2)

	reqNoise := httptest.NewRequest(http.MethodGet, "/api/ai/noise/export", nil)
	wNoise := httptest.NewRecorder()
	srv.handleAINoiseTemplate(wNoise, reqNoise)

	if wNoise.Code != http.StatusOK {
		t.Fatalf("Export existing noise rules failed: code=%d", wNoise.Code)
	}
	rCsvNoise := csv.NewReader(strings.NewReader(wNoise.Body.String()))
	noiseRecords, err := rCsvNoise.ReadAll()
	if err != nil {
		t.Fatalf("Failed to parse CSV of existing noise rules: %v", err)
	}
	// 应该有 1 个表头 + 2 条规则 = 3 行
	if len(noiseRecords) != 3 {
		t.Fatalf("Expected 3 rows for 2 existing noise rules, got %d rows", len(noiseRecords))
	}
	foundN1 := false
	foundN2 := false
	for _, row := range noiseRecords[1:] {
		if row[0] == "client normal disconnect" && row[1] == "exact" && row[5] == "true" {
			foundN1 = true
		}
		if row[0] == `stat \d+ completed` && row[1] == "regex" && row[5] == "false" {
			foundN2 = true
		}
	}
	if !foundN1 || !foundN2 {
		t.Errorf("Exported noise rules missing saved rules: %v", noiseRecords)
	}
}
