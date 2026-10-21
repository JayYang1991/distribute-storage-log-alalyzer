package pipeline_test

import (
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/pipeline"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
)

func TestComputeIncrementalInvalidation(t *testing.T) {
	baseFiles := map[string]source.SourceFile{
		"main.go": {RelativePath: "main.go", SHA256: "sha_base_main"},
		"util.go": {RelativePath: "util.go", SHA256: "sha_base_util"},
	}

	targetFiles := map[string]source.SourceFile{
		"main.go":  {RelativePath: "main.go", SHA256: "sha_new_main"},  // Modified
		"util.go":  {RelativePath: "util.go", SHA256: "sha_base_util"}, // Unchanged
		"extra.go": {RelativePath: "extra.go", SHA256: "sha_extra"},    // Added
	}

	targetSites := []extract.LogSite{
		{Path: "main.go", RawFormat: "log from main"},
		{Path: "util.go", RawFormat: "log from util"},
		{Path: "extra.go", RawFormat: "log from extra"},
	}

	plan := pipeline.ComputeIncrementalInvalidation(baseFiles, targetFiles, targetSites)
	if plan.TotalSites != 3 {
		t.Errorf("expected 3 total sites, got %d", plan.TotalSites)
	}

	if len(plan.InvalidatedSites) != 2 {
		t.Errorf("expected 2 invalidated sites (main.go and extra.go), got %d: %v", len(plan.InvalidatedSites), plan.InvalidatedSites)
	}

	if len(plan.ReusedSites) != 1 {
		t.Errorf("expected 1 reused site (util.go), got %d: %v", len(plan.ReusedSites), plan.ReusedSites)
	}
}

func TestSemanticAnalysisCacheKey_Deterministic(t *testing.T) {
	k1 := pipeline.SemanticAnalysisCacheKey("ev_hash_1", "1.0.0", "gpt-4o")
	k2 := pipeline.SemanticAnalysisCacheKey("ev_hash_1", "1.0.0", "gpt-4o")
	k3 := pipeline.SemanticAnalysisCacheKey("ev_hash_2", "1.0.0", "gpt-4o")

	if k1 != k2 {
		t.Errorf("expected identical keys for identical inputs, got %s vs %s", k1, k2)
	}
	if k1 == k3 {
		t.Errorf("expected different keys for different evidence hashes")
	}
}
