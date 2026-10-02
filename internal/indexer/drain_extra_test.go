package indexer

import (
	"regexp"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestPreprocessLogWithCompiledRules(t *testing.T) {
	// 1. Empty string
	c1, lvl1, ts1 := PreprocessLogWithCompiledRules("", nil)
	if c1 != "" || lvl1 != "INFO" || ts1 != "" {
		t.Errorf("expected empty for blank log, got c=%s, lvl=%s, ts=%s", c1, lvl1, ts1)
	}

	// 2. Log with compiled mask rules and level mapping rules
	compiledRules := []*CompiledPreprocessRule{
		{
			Rule: &model.PreprocessRule{
				Name:        "Mask Order ID",
				Type:        model.PreprocessTypeMask,
				Replacement: "<ORDER_ID>",
				Enabled:     true,
			},
			Regex: regexp.MustCompile(`order_[0-9]+`),
		},
		{
			Rule: &model.PreprocessRule{
				Name:        "Level Mapping Severe",
				Type:        model.PreprocessTypeLevelMapping,
				Replacement: "CRITICAL",
				Enabled:     true,
			},
			Regex: regexp.MustCompile(`panic_detected`),
		},
	}

	rawLog := "2026-10-01 15:30:00 [WARN] order_12345 panic_detected"
	cleaned, lvl, ts := PreprocessLogWithCompiledRules(rawLog, compiledRules)

	if ts != "2026-10-01 15:30:00" {
		t.Errorf("expected extracted ts, got %s", ts)
	}
	if lvl != "CRITICAL" {
		t.Errorf("expected mapped level CRITICAL, got %s", lvl)
	}
	if cleaned != "[WARN] <ORDER_ID> panic_detected" {
		t.Errorf("expected masked cleaned string, got %s", cleaned)
	}
}

func TestDrainMiner_GetClustersAndMerge(t *testing.T) {
	miner1 := NewDrainMiner(0.5, 4)
	miner1.AddLog("2026-10-01 10:00:00 [ERROR] Connection refused to 10.0.0.1:8080", "node1.log")
	miner1.AddLog("2026-10-01 10:00:01 [ERROR] Connection refused to 10.0.0.2:8080", "node1.log")

	clusters := miner1.GetClusters()
	if len(clusters) == 0 {
		t.Fatalf("expected non-empty clusters from GetClusters")
	}

	miner2 := NewDrainMiner(0.5, 4)
	miner2.AddLog("2026-10-01 10:01:00 [INFO] Heartbeat sent to coordinator", "node2.log")

	// Merge nil miner
	miner1.Merge(nil)

	// Merge miner2 into miner1
	miner1.Merge(miner2)
	mergedClusters := miner1.GetClusters()
	if len(mergedClusters) <= len(clusters) {
		t.Errorf("expected clusters count to increase after merge, before: %d, after: %d", len(clusters), len(mergedClusters))
	}
}
