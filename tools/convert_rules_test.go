package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeSeverity(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"FATAL", "FATAL"},
		{"panic", "FATAL"},
		{"emergency", "FATAL"},
		{"ERROR", "CRITICAL"},
		{"err", "CRITICAL"},
		{"critical", "CRITICAL"},
		{"WARN", "WARNING"},
		{"warning", "WARNING"},
		{"INFO", "INFO"},
		{"notice", "INFO"},
		{"debug", "INFO"},
		{"unknown", "CRITICAL"},
		{"", "CRITICAL"},
	}

	for _, tt := range tests {
		got := normalizeSeverity(tt.input)
		if got != tt.expected {
			t.Errorf("normalizeSeverity(%q) = %q, expected %q", tt.input, got, tt.expected)
		}
	}
}

func TestInferStorageType(t *testing.T) {
	// 1. Default override
	if got := inferStorageType("rule_1", "name", "MyCustom"); got != "MyCustom" {
		t.Errorf("expected MyCustom with default, got %s", got)
	}

	// 2. Keyword inferences
	cases := []struct {
		id       string
		name     string
		expected string
	}{
		{"block_device_error", "timeout", "BLOCK"},
		{"ceph_osd", "crash", "Ceph"},
		{"hdfs_nn", "datanode dead", "HDFS"},
		{"minio_s3", "bucket err", "MinIO"},
		{"gluster_brick", "offline", "GlusterFS"},
		{"cache_evict", "full", "CACHE"},
		{"index_corrupt", "repair", "INDEX"},
		{"linux_kernel", "oom", "Linux"},
		{"other_rule", "general error", "Generic"},
	}

	for _, c := range cases {
		got := inferStorageType(c.id, c.name, "")
		if got != c.expected {
			t.Errorf("inferStorageType(%q, %q, '') = %q, expected %q", c.id, c.name, got, c.expected)
		}
	}
}

func TestInferStorageTypeFromFilter(t *testing.T) {
	// 1. Default override
	if got := inferStorageTypeFromFilter("pattern", "CustomType"); got != "CustomType" {
		t.Errorf("expected CustomType, got %s", got)
	}

	// 2. Empty pattern returns ALL
	if got := inferStorageTypeFromFilter("", ""); got != "ALL" {
		t.Errorf("expected ALL for empty filter, got %s", got)
	}

	// 3. Module tag extraction
	tagFilter := `\[(WARN|ERR|ERROR)\]\s*\[INDEX\]`
	if got := inferStorageTypeFromFilter(tagFilter, ""); got != "INDEX" {
		t.Errorf("expected INDEX from tag filter, got %s", got)
	}

	// 4. Keyword fallback
	cases := []struct {
		pattern  string
		expected string
	}{
		{"some index pattern", "INDEX"},
		{"block dev error", "BLOCK"},
		{"cache miss limit", "CACHE"},
		{"ceph osd failed", "Ceph"},
		{"hdfs datanode", "HDFS"},
		{"minio s3 api", "MinIO"},
		{"glusterfs mount", "GlusterFS"},
		{"random pattern", "ALL"},
	}

	for _, c := range cases {
		got := inferStorageTypeFromFilter(c.pattern, "")
		if got != c.expected {
			t.Errorf("inferStorageTypeFromFilter(%q, '') = %q, expected %q", c.pattern, got, c.expected)
		}
	}
}

func TestExtractNoiseReason(t *testing.T) {
	// Function name extracted
	reason1 := extractNoiseReason("do_sync_read failed benign", "BLOCK")
	expected1 := "[BLOCK] 过滤已知良性误报与抑制打印日志: do_sync_read"
	if reason1 != expected1 {
		t.Errorf("extractNoiseReason with func failed: got %q, expected %q", reason1, expected1)
	}

	// Generic pattern without func name
	reason2 := extractNoiseReason("... some log", "ALL")
	expected2 := "未匹配日志排除模式 (假告警/误报过滤)"
	if reason2 != expected2 {
		t.Errorf("extractNoiseReason generic failed: got %q, expected %q", reason2, expected2)
	}
}

func TestConvertConclusionPlaceholders(t *testing.T) {
	mappings := map[string]interface{}{
		"status": map[string]interface{}{"0": "OK"},
	}

	// 1. Empty conclusion
	if got := convertConclusionPlaceholders("", mappings); got != "" {
		t.Errorf("expected empty string, got %s", got)
	}

	// 2. Already prefixed ${var}
	input1 := "Error ${code} occurred"
	if got := convertConclusionPlaceholders(input1, mappings); got != input1 {
		t.Errorf("expected unchanged %q, got %q", input1, got)
	}

	// 3. {var_raw} -> ${var}
	input2 := "Drive {disk_raw} failed"
	expected2 := "Drive ${disk} failed"
	if got := convertConclusionPlaceholders(input2, mappings); got != expected2 {
		t.Errorf("got %q, expected %q", got, expected2)
	}

	// 4. {var} in mappings -> ${map:var}
	input3 := "Status {status} found"
	expected3 := "Status ${map:status} found"
	if got := convertConclusionPlaceholders(input3, mappings); got != expected3 {
		t.Errorf("got %q, expected %q", got, expected3)
	}

	// 5. Normal {var} not in mappings -> ${var}
	input4 := "Value {val} test"
	expected4 := "Value ${val} test"
	if got := convertConclusionPlaceholders(input4, mappings); got != expected4 {
		t.Errorf("got %q, expected %q", got, expected4)
	}
}

func TestExtractSuggestion(t *testing.T) {
	// 1. Explicit suggestion
	if s := extractSuggestion("something", "手动重启服务", nil); s != "手动重启服务" {
		t.Errorf("expected explicit suggestion, got %s", s)
	}

	// 2. Advice extracted from conclusion
	conclusion := "检测到IO超时，需要沿IO流排查网络延迟"
	s := extractSuggestion(conclusion, "", nil)
	if s != "需要沿IO流排查网络延迟" {
		t.Errorf("expected regex extracted suggestion, got %s", s)
	}

	// 3. Fallback advice
	defaultSug := extractSuggestion("发生未知异常", "", nil)
	if defaultSug != "请根据诊断结论排查对应组件与节点链路状态" {
		t.Errorf("expected default suggestion, got %s", defaultSug)
	}

	// 4. Suggestion from mappings
	mappings := map[string]interface{}{
		"action": map[string]interface{}{
			"1": "需要检查节点物理硬件",
		},
	}
	sFromMap := extractSuggestion("常规日志", "", mappings)
	if sFromMap != "检查节点物理硬件" {
		t.Errorf("expected suggestion from mappings, got %s", sFromMap)
	}
}

func TestMin(t *testing.T) {
	if min(3, 5) != 3 {
		t.Error("min(3, 5) should be 3")
	}
	if min(10, 2) != 2 {
		t.Error("min(10, 2) should be 2")
	}
}

func TestConvertRules_ParseRuleJSON(t *testing.T) {
	tmpDir := t.TempDir()
	jsonFile := filepath.Join(tmpDir, "rules.json")

	rawRules := []RawDiagnoseRule{
		{
			ID:          "test_rule_1",
			Name:        "Test Rule 1",
			Pattern:     "error_code_001",
			Severity:    "ERROR",
			Conclusion:  "发现严重错误",
			Description: "描述",
		},
	}
	data, _ := json.Marshal(rawRules)
	if err := os.WriteFile(jsonFile, data, 0644); err != nil {
		t.Fatalf("failed to write test rules.json: %v", err)
	}

	content, err := os.ReadFile(jsonFile)
	if err != nil {
		t.Fatalf("failed to read test rules.json: %v", err)
	}

	var parsed []RawDiagnoseRule
	if err := json.Unmarshal(content, &parsed); err != nil {
		t.Fatalf("failed to unmarshal rules: %v", err)
	}
	if len(parsed) != 1 || parsed[0].ID != "test_rule_1" {
		t.Errorf("unexpected parsed result: %+v", parsed)
	}
}

func TestRunConvertRules_E2E(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. All rules to CSV (diagnose + noise)
	outCSV := filepath.Join(tmpDir, "output.csv")
	err := run([]string{
		"-i", "../testdata/test_diagnose_and_noise_rules.json",
		"-o", outCSV,
		"--format=csv",
		"-t", "all",
		"-s", "Ceph",
	})
	if err != nil {
		t.Fatalf("run failed for CSV export: %v", err)
	}
	if _, err := os.Stat(outCSV); err != nil {
		t.Errorf("expected output.csv to exist: %v", err)
	}
	noiseCSV := filepath.Join(tmpDir, "output_noise.csv")
	if _, err := os.Stat(noiseCSV); err != nil {
		t.Errorf("expected output_noise.csv to exist: %v", err)
	}

	// 2. All rules to JSON
	outJSON := filepath.Join(tmpDir, "output.json")
	err = run([]string{
		"-input", "../testdata/test_diagnose_and_noise_rules.json",
		"-output", outJSON,
		"--format=json",
		"-type", "all",
	})
	if err != nil {
		t.Fatalf("run failed for JSON export: %v", err)
	}
	if _, err := os.Stat(outJSON); err != nil {
		t.Errorf("expected output.json to exist: %v", err)
	}

	// 3. Diagnose-only conversion
	diagOnlyCSV := filepath.Join(tmpDir, "diag_only.csv")
	err = run([]string{
		"-i", "../testdata/test_diagnose_rules.json",
		"-o", diagOnlyCSV,
		"-t", "diagnose",
	})
	if err != nil {
		t.Fatalf("run failed for diagnose-only: %v", err)
	}

	// 4. Noise-only conversion
	noiseOnlyCSV := filepath.Join(tmpDir, "noise_only.csv")
	err = run([]string{
		"-i", "../testdata/test_diagnose_and_noise_rules.json",
		"-o", noiseOnlyCSV,
		"-t", "noise",
	})
	if err != nil {
		t.Fatalf("run failed for noise-only: %v", err)
	}
}

func TestRunConvertRules_Errors(t *testing.T) {
	// Missing input file flag
	if err := run([]string{}); err == nil {
		t.Error("expected error for missing input flag")
	}

	// Non-existent input file
	if err := run([]string{"-i", "non_existent_file.json"}); err == nil {
		t.Error("expected error for non-existent file")
	}

	// Empty / invalid json file
	tmpDir := t.TempDir()
	emptyFile := filepath.Join(tmpDir, "empty.json")
	_ = os.WriteFile(emptyFile, []byte("{}"), 0644)
	if err := run([]string{"-i", emptyFile}); err == nil {
		t.Error("expected error for empty json without rules")
	}
}

