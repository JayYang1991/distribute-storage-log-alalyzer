package pipeline_test

import (
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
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

func TestComputeSiteInvalidationPlan_DuplicateRawFormatAndDeletes(t *testing.T) {
	baseFiles := map[string]source.SourceFile{
		"a.go":       {RelativePath: "a.go", SHA256: "sha_a"},
		"deleted.go": {RelativePath: "deleted.go", SHA256: "sha_del"},
	}
	targetFiles := map[string]source.SourceFile{
		"a.go":   {RelativePath: "a.go", SHA256: "sha_a"},     // unchanged
		"new.py": {RelativePath: "new.py", SHA256: "sha_new"}, // added
	}

	deletedKey := card.ComputeSiteKey("repo1", "deleted.go", "Del", "old log", 0)
	baseKeys := []string{
		card.ComputeSiteKey("repo1", "a.go", "Fn", "dup log", 0),
		card.ComputeSiteKey("repo1", "a.go", "Fn", "dup log", 1),
		deletedKey,
	}

	targetSites := []extract.LogSite{
		{RepoID: "repo1", Path: "a.go", Symbol: "Fn", RawFormat: "dup log"},
		{RepoID: "repo1", Path: "a.go", Symbol: "Fn", RawFormat: "dup log"},
		{RepoID: "repo1", Path: "new.py", Symbol: "py_fn", RawFormat: "py err"},
	}

	plan := pipeline.ComputeSiteInvalidationPlan(baseFiles, targetFiles, baseKeys, targetSites)
	if len(plan.ReusedSites) != 2 {
		t.Fatalf("expected 2 distinct reused sites in a.go, got %d", len(plan.ReusedSites))
	}
	if plan.ReusedSites[0] == plan.ReusedSites[1] {
		t.Errorf("expected distinct SiteKeys for duplicate raw_format in same file")
	}
	if len(plan.InvalidatedSites) != 1 {
		t.Errorf("expected 1 invalidated site (new.py), got %d", len(plan.InvalidatedSites))
	}
	if len(plan.DeletedSites) != 1 || plan.DeletedSites[0] != deletedKey {
		t.Errorf("expected deletedKey %s in DeletedSites, got %v", deletedKey, plan.DeletedSites)
	}
}

func TestComputeSiteInvalidationPlan_HeaderDependency(t *testing.T) {
	baseFiles := map[string]source.SourceFile{
		"storage/engine.h":   {RelativePath: "storage/engine.h", SHA256: "sha_h_v1"},
		"storage/engine.cpp": {RelativePath: "storage/engine.cpp", SHA256: "sha_cpp_same"},
	}
	targetFiles := map[string]source.SourceFile{
		"storage/engine.h":   {RelativePath: "storage/engine.h", SHA256: "sha_h_v2"},       // header changed
		"storage/engine.cpp": {RelativePath: "storage/engine.cpp", SHA256: "sha_cpp_same"}, // cpp unchanged
	}

	siteKey := card.ComputeSiteKey("repo1", "storage/engine.cpp", "WriteBlock", "disk full", 0)
	targetSites := []extract.LogSite{
		{
			RepoID:    "repo1",
			Path:      "storage/engine.cpp",
			Language:  "cpp",
			Symbol:    "WriteBlock",
			RawFormat: "disk full",
			MacroDef:  &extract.MacroDef{Name: "LOG_ERR", File: "storage/engine.h"},
		},
	}

	plan := pipeline.ComputeSiteInvalidationPlan(baseFiles, targetFiles, []string{siteKey}, targetSites)
	if len(plan.InvalidatedSites) != 1 || plan.InvalidatedSites[0] != siteKey {
		t.Fatalf("expected engine.cpp site to be invalidated when engine.h changed, got %+v", plan)
	}
}
