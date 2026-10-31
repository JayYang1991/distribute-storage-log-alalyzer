package diagnosis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestBatchD_CategorizedBudgetAndWarnings(t *testing.T) {
	j := fixture(t)
	issueID := j.Issues[0].ID

	// 1. Initialize budget
	b := InitOrGetToolBudget(j, issueID)
	if b.MetadataMax != DefaultMetadataMax || b.ScanningMax != DefaultScanningMax || b.CollaborationMax != DefaultCollaborationMax {
		t.Fatalf("unexpected initial budget values: %+v", b)
	}

	// 2. Consume metadata calls up to low budget warning (remaining <= 2)
	b.MetadataUsed = b.MetadataMax - 2
	_, warn, err := ConsumeToolBudget(j, issueID, "list_tools")
	if err != nil {
		t.Fatalf("unexpected error consuming metadata budget: %v", err)
	}
	if warn == "" || !strings.Contains(warn, "metadata") {
		t.Errorf("expected metadata low budget warning, got: %q", warn)
	}

	// 3. Exhaust metadata budget: Used reaches limit
	_, _, err = ConsumeToolBudget(j, issueID, "list_tools")
	if err != nil {
		t.Fatalf("call at limit should succeed: %v", err)
	}
	// Next call must be blocked
	_, _, err = ConsumeToolBudget(j, issueID, "list_tools")
	if err == nil || !strings.Contains(err.Error(), "budget exhausted for category 'metadata'") {
		t.Fatalf("expected metadata budget exhausted error, got: %v", err)
	}

	// 4. Verify scanning category is separate and has its own budget
	bScan, _, err := ConsumeToolBudget(j, issueID, "search_logs")
	if err != nil {
		t.Fatalf("scanning call should not be blocked by metadata exhaustion: %v", err)
	}
	if bScan.ScanningUsed != 1 {
		t.Errorf("expected ScanningUsed=1, got %d", bScan.ScanningUsed)
	}

	// 5. Exhaust collaboration category
	b.CollaborationUsed = b.CollaborationMax
	_, _, err = ConsumeToolBudget(j, issueID, "request_verification")
	if err == nil || !strings.Contains(err.Error(), "budget exhausted for category 'collaboration'") {
		t.Fatalf("expected collaboration budget exhausted error, got: %v", err)
	}
}

func TestBatchD_ScopedCacheKeyGeneration(t *testing.T) {
	k1 := GenerateScopedCacheKey("arch-1", "f-v1", "r-v1", "scope-storage", "query-timeout", "p-v1")
	k2 := GenerateScopedCacheKey("arch-1", "f-v1", "r-v1", "scope-storage", "query-timeout", "p-v1")
	if k1 != k2 {
		t.Errorf("expected deterministic cache keys, got %s != %s", k1, k2)
	}

	// Changing scope must change cache key to prevent cross-permission leak
	kScopeDiff := GenerateScopedCacheKey("arch-1", "f-v1", "r-v1", "scope-network", "query-timeout", "p-v1")
	if k1 == kScopeDiff {
		t.Errorf("cache key must differ when scope differs")
	}

	// Changing parser version must change cache key
	kParserDiff := GenerateScopedCacheKey("arch-1", "f-v1", "r-v1", "scope-storage", "query-timeout", "p-v2")
	if k1 == kParserDiff {
		t.Errorf("cache key must differ when parser version differs")
	}
}

func TestBatchD_SearchDiagnosticKnowledge(t *testing.T) {
	now := time.Now()
	rules := []*model.Rule{
		{
			ID:          "rule_io_timeout",
			Name:        "磁盘 I/O 阻塞超时",
			StorageType: "storage",
			Description: "底层物理驱动器在执行请求时由于固件或介质故障发生长时间阻塞挂起",
			Suggestion:  "检查 smartctl 坏道并隔离该磁盘",
			Enabled:     true,
			UpdatedAt:   now,
		},
		{
			ID:          "rule_net_drop",
			Name:        "网卡丢包",
			StorageType: "network",
			Description: "网络链路存在拥塞或网卡环形缓冲区溢出",
			Suggestion:  "调整 ethtool ring buffer",
			Enabled:     true,
			UpdatedAt:   now,
		},
	}

	glossary := []model.AIGlossaryTerm{
		{
			Term:          "OSD_SLOW_OP",
			FullName:      "Ceph OSD 慢操作请求超时",
			StorageType:   "storage,Ceph",
			Definition:    "OSD 处理操作延迟超过 30 秒超时时记录的事件",
			FailureImpact: "导致客户端读写挂起",
		},
	}

	noiseRules := []model.AINoiseRule{
		{
			ID:        "noise_cron_run",
			Pattern:   "CRON Job executed successfully",
			Reason:    "常规定时任务正常执行，无需报告",
			Enabled:   true,
			UpdatedAt: now,
		},
	}

	manual := "Storage component architecture guidelines: keep replication healthy before restarting daemons."

	// 1. Search by component and keyword
	items, err := SearchDiagnosticKnowledge(rules, glossary, noiseRules, manual, "超时", "storage", "", "", "", 10)
	if err != nil {
		t.Fatalf("SearchDiagnosticKnowledge failed: %v", err)
	}
	if len(items) == 0 {
		t.Fatalf("expected knowledge items, got 0")
	}

	var foundRule, foundGlossary bool
	for _, item := range items {
		if item.Source == "fault_rule" && item.Key == "rule_io_timeout" {
			foundRule = true
		}
		if item.Source == "glossary" && item.Key == "OSD_SLOW_OP" {
			foundGlossary = true
		}
	}
	if !foundRule {
		t.Errorf("expected to find rule_io_timeout in knowledge results")
	}
	if !foundGlossary {
		t.Errorf("expected to find OSD_SLOW_OP in knowledge results")
	}

	// 2. Search by error code
	itemsCode, err := SearchDiagnosticKnowledge(rules, glossary, noiseRules, "", "", "", "", "rule_io_timeout", "", 10)
	if err != nil {
		t.Fatalf("Search by code failed: %v", err)
	}
	if len(itemsCode) != 1 || itemsCode[0].Key != "rule_io_timeout" {
		t.Errorf("expected exactly 1 match for error_code rule_io_timeout, got %+v", itemsCode)
	}
}

func TestBatchD_DiscoverBaselines(t *testing.T) {
	tmpDir := t.TempDir()
	extractedDir := filepath.Join(tmpDir, "extracted_baseline")
	_ = os.MkdirAll(extractedDir, 0755)

	curArchive := &model.LogArchive{
		ID:          "arch-current",
		Filename:    "incident_cluster.tar.gz",
		Category:    "Ceph",
		FileCount:   50,
		ExtractPath: tmpDir,
	}

	allArchives := []*model.LogArchive{
		curArchive, // Should be ignored (same as current)
		{
			ID:          "arch-baseline-ok",
			Filename:    "healthy_baseline.tar.gz",
			Category:    "Ceph",
			FileCount:   50,
			Status:      "ready",
			ExtractPath: extractedDir,
			UploadTime:  time.Now().Add(-24 * time.Hour),
			FinishTime:  time.Now().Add(-23 * time.Hour),
		},
		{
			ID:          "arch-baseline-incomparable-cat",
			Filename:    "k8s_cluster.tar.gz",
			Category:    "Kubernetes", // Mismatch category
			FileCount:   20,
			Status:      "ready",
			ExtractPath: extractedDir,
		},
		{
			ID:          "arch-baseline-empty",
			Filename:    "corrupted.tar.gz",
			Category:    "Ceph",
			FileCount:   0, // Empty
			Status:      "ready",
			ExtractPath: extractedDir,
		},
	}

	candidates, err := DiscoverBaselines(curArchive, allArchives, []string{"arch-baseline-ok", "arch-baseline-incomparable-cat", "arch-baseline-empty"})
	if err != nil {
		t.Fatalf("DiscoverBaselines failed: %v", err)
	}

	if len(candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(candidates))
	}

	for _, c := range candidates {
		if c.IsComparable || c.ClusterVersion != "" || !strings.Contains(c.TimeWindow, "unknown") {
			t.Fatalf("metadata must not imply verified comparability: %+v", c)
		}
		if c.HealthNotice == "" {
			t.Fatal("missing health notice")
		}
	}

	// Incomparable candidates must flag reasons
	var foundCatMismatch bool
	for _, c := range candidates {
		if c.ArchiveID == "arch-baseline-incomparable-cat" {
			if c.IsComparable {
				t.Errorf("arch-baseline-incomparable-cat should not be comparable")
			}
			foundCatMismatch = len(c.IncomparableReasons) > 0
		}
	}
	if !foundCatMismatch {
		t.Errorf("expected incomparable reasons on mismatched category archive")
	}
}

func TestBatchD_CompareBaselineFiles(t *testing.T) {
	curDir := t.TempDir()
	baseDir := t.TempDir()

	_ = os.WriteFile(filepath.Join(curDir, "storage.conf"), []byte("debug_osd = 20\nosd_max_backfills = 1\n"), 0644)
	_ = os.WriteFile(filepath.Join(baseDir, "storage.conf"), []byte("debug_osd = 0\nosd_max_backfills = 1\n"), 0644)

	j := fixture(t)
	var storageIssue *model.DiagnosisIssue
	for idx := range j.Issues {
		if j.Issues[idx].Component == "storage" {
			storageIssue = &j.Issues[idx]
			break
		}
	}
	if storageIssue == nil {
		t.Fatal("storage issue not found")
	}

	// 1. Authorized compare
	res, err := CompareBaselineFiles(curDir, baseDir, "storage.conf", "storage.conf", j, storageIssue)
	if err != nil {
		t.Fatalf("CompareBaselineFiles failed: %v", err)
	}
	if res["distinct_added_count"].(int) == 0 {
		t.Errorf("expected added lines in current file compared to baseline")
	}
	if res["baseline_disclaimer"] == "" {
		t.Errorf("expected baseline disclaimer in comparison result")
	}

	// 2. Unauthorized file must be rejected
	_, err = CompareBaselineFiles(curDir, baseDir, "secret.key", "storage.conf", j, storageIssue)
	if err == nil {
		t.Fatalf("expected error for unauthorized file comparison")
	}
}

func TestBatchD_RecordAdditionalEvidenceRequest(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	req, err := RecordAdditionalEvidenceRequest(j, j.Issues[0].ID, "storage-expert", "metric", "node-01", "iostat %util", "10:00 to 10:05", "verify disk saturation", "hyp-1", "iostat -xz 1 10", now)
	if err != nil {
		t.Fatalf("RecordAdditionalEvidenceRequest failed: %v", err)
	}

	if req.ID == "" || req.Status != "pending" {
		t.Errorf("unexpected request state: %+v", req)
	}
	if len(j.AdditionalEvidenceRequests) != 1 {
		t.Fatalf("expected 1 additional evidence request stored on job, got %d", len(j.AdditionalEvidenceRequests))
	}

	// Empty required field should fail
	_, err = RecordAdditionalEvidenceRequest(j, j.Issues[0].ID, "storage-expert", "", "node-01", "file.log", "", "", "", "", now)
	if err == nil {
		t.Fatalf("expected error for missing required fields")
	}
}

func TestBatchD_ConfigurableToolBudgetsAndLimits(t *testing.T) {
	// 1. Validation tests
	invalidConfigs := []model.DiagnosisConfig{
		{ToolBudgetScanningMax: 3},
		{ToolBudgetScanningMax: 501},
		{ToolBudgetMetadataMax: 4},
		{ToolBudgetMetadataMax: 501},
		{ToolBudgetCollaborationMax: -1},
		{ToolBudgetCollaborationMax: 101},
		{MaxEvidencePerJob: 49},
		{MaxEvidencePerJob: 10001},
	}
	for i, cfg := range invalidConfigs {
		if err := ValidateConfig(cfg); err == nil {
			t.Fatalf("[%d] expected validation error for config %+v", i, cfg)
		}
	}

	validCfg := model.DiagnosisConfig{
		ToolBudgetScanningMax:      10,
		ToolBudgetMetadataMax:      12,
		ToolBudgetCollaborationMax: 5,
		MaxEvidencePerJob:          150,
	}
	if err := ValidateConfig(validCfg); err != nil {
		t.Fatalf("expected valid config, got: %v", err)
	}

	// 2. Budget initialization with custom config
	j := fixture(t)
	j.Config = validCfg
	issueID := j.Issues[0].ID

	b := InitOrGetToolBudget(j, issueID)
	if b.ScanningMax != 10 || b.MetadataMax != 12 || b.CollaborationMax != 5 {
		t.Fatalf("expected custom budget [scan=10, meta=12, collab=5], got %+v", b)
	}

	// 3. Consume scanning up to custom limit
	for i := 0; i < 10; i++ {
		_, _, err := ConsumeToolBudget(j, issueID, "search_logs")
		if err != nil {
			t.Fatalf("call %d failed unexpectedly: %v", i+1, err)
		}
	}
	// 11th call must fail
	_, _, err := ConsumeToolBudget(j, issueID, "search_logs")
	if err == nil || !strings.Contains(err.Error(), "budget exhausted for category 'scanning'") {
		t.Fatalf("expected scanning budget exhaustion error, got: %v", err)
	}

	// 4. Verify MaxEvidencePerJob getter
	if j.Config.GetMaxEvidencePerJob() != 150 {
		t.Fatalf("expected MaxEvidencePerJob=150, got %d", j.Config.GetMaxEvidencePerJob())
	}
}
