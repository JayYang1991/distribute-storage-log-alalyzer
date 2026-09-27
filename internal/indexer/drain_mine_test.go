package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDrainMiner_MineFile(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sample_service.log")

	sampleContent := `2026-09-27 10:00:01.100 [INFO] Client 10.0.0.1 connected to worker session_101
2026-09-27 10:00:02.200 [INFO] Client 10.0.0.2 connected to worker session_102
2026-09-27 10:00:03.300 [WARN] Disk write latency high: 450ms for partition /dev/sda1
2026-09-27 10:00:04.400 [WARN] Disk write latency high: 620ms for partition /dev/sdb1
2026-09-27 10:00:05.500 [ERROR] Connection timeout to peer node 192.168.1.50 after 5000ms
2026-09-27 10:00:06.600 [ERROR] Connection timeout to peer node 192.168.1.51 after 5000ms
`
	if err := os.WriteFile(logPath, []byte(sampleContent), 0644); err != nil {
		t.Fatalf("failed to write test log file: %v", err)
	}

	miner := NewDrainMiner(0.5, 4)

	// 1. Mine non-existent file
	if err := miner.MineFile(filepath.Join(tmpDir, "non_existent.log"), 100); err == nil {
		t.Errorf("expected error for non-existent file, got nil")
	}

	// 2. Mine with maxLines limit = 2
	minerLimited := NewDrainMiner(0.5, 4)
	if err := minerLimited.MineFile(logPath, 2); err != nil {
		t.Fatalf("MineFile with limit failed: %v", err)
	}
	limitedTemplates := minerLimited.GetTemplates()
	var totalCount int64
	for _, tmpl := range limitedTemplates {
		totalCount += tmpl.Count
	}
	if totalCount != 2 {
		t.Errorf("expected exactly 2 logs parsed with maxLines=2, got %d", totalCount)
	}

	// 3. Mine complete file
	if err := miner.MineFile(logPath, 0); err != nil {
		t.Fatalf("MineFile failed: %v", err)
	}

	templates := miner.GetTemplates()
	if len(templates) != 3 {
		t.Fatalf("expected 3 template clusters, got %d", len(templates))
	}

	// Verify counts and levels
	for _, tmpl := range templates {
		if tmpl.Count != 2 {
			t.Errorf("expected template count 2, got %d for %s", tmpl.Count, tmpl.Pattern)
		}
		if tmpl.SampleFile != logPath {
			t.Errorf("expected SampleFile %s, got %s", logPath, tmpl.SampleFile)
		}
		if tmpl.SampleLine <= 0 {
			t.Errorf("expected positive SampleLine, got %d", tmpl.SampleLine)
		}
	}
}

func TestDrainMiner_Merge(t *testing.T) {
	// Worker 1 miner
	miner1 := NewDrainMiner(0.5, 4)
	miner1.AddLog("Task started on worker-1 status: warning", "worker1.log")
	miner1.AddLog("Slow query executed in 1200ms", "worker1.log")

	// Worker 2 miner
	miner2 := NewDrainMiner(0.5, 4)
	// Similar template with different variable and higher severity (critical -> FATAL)
	miner2.AddLog("Task started on worker-2 status: critical", "worker2.log")
	// Distinct template
	miner2.AddLog("Node out of memory panic", "worker2.log")

	// Test Merge with nil
	miner1.Merge(nil)

	// Merge miner2 into miner1
	miner1.Merge(miner2)

	mergedTemplates := miner1.GetTemplates()
	// Should have:
	// 1) "Task started on <*> status: <*>" (count=2, level upgraded from WARN to FATAL)
	// 2) Slow query (count=1)
	// 3) Node out of memory panic (count=1)
	if len(mergedTemplates) != 3 {
		t.Fatalf("expected 3 clusters after merge, got %d", len(mergedTemplates))
	}

	// Top template should be the combined task template with count 2
	top := mergedTemplates[0]
	if top.Count != 2 {
		t.Errorf("expected top count 2, got %d", top.Count)
	}
	if top.Level != "FATAL" {
		t.Errorf("expected level upgraded to FATAL, got %s", top.Level)
	}

	// Check files map merged
	foundWorker1 := false
	foundWorker2 := false
	for _, f := range top.Files {
		if f == "worker1.log" {
			foundWorker1 = true
		}
		if f == "worker2.log" {
			foundWorker2 = true
		}
	}
	if !foundWorker1 || !foundWorker2 {
		t.Errorf("expected both worker1.log and worker2.log in files, got %+v", top.Files)
	}
}

func TestDrainMiner_PreprocessRulesAndCache(t *testing.T) {
	miner := NewDrainMiner(0.5, 4)

	rules := []*model.PreprocessRule{
		{
			ID:          "rule_order_id",
			Name:        "Mask Order ID",
			Type:        model.PreprocessTypeMask,
			Pattern:     `ord_\d+`,
			Replacement: "<*>",
			Enabled:     true,
		},
		{
			ID:          "rule_disabled",
			Name:        "Disabled Rule",
			Type:        model.PreprocessTypeMask,
			Pattern:     `ignored_\d+`,
			Replacement: "<*>",
			Enabled:     false,
		},
		{
			ID:          "rule_invalid_regex",
			Name:        "Invalid Regex",
			Type:        model.PreprocessTypeMask,
			Pattern:     `[a-z`, // Syntax error
			Replacement: "<*>",
			Enabled:     true,
		},
	}

	miner.SetPreprocessRules(rules)
	storedRules := miner.GetCustomRules()
	if len(storedRules) != 3 {
		t.Errorf("expected 3 custom rules, got %d", len(storedRules))
	}

	// Test cache hit in getOrCompileRegex
	reg1, err1 := getOrCompileRegex(`ord_\d+`)
	if err1 != nil || reg1 == nil {
		t.Fatalf("failed to compile valid regex: %v", err1)
	}
	reg2, err2 := getOrCompileRegex(`ord_\d+`)
	if err2 != nil || reg2 != reg1 {
		t.Errorf("expected cache hit returning identical regex pointer")
	}

	_, errInvalid := getOrCompileRegex(`[invalid`)
	if errInvalid == nil {
		t.Errorf("expected error for invalid pattern")
	}
}
