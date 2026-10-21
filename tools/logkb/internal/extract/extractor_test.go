package extract_test

import (
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
)

func TestGoASTExtractor(t *testing.T) {
	goFile := filepath.Join("..", "..", "testdata", "synthetic_repo", "main.go")
	extractor := &extract.GoASTExtractor{}

	sites, err := extractor.ExtractFile("storage-engine", "abc1234", "main.go", goFile)
	if err != nil {
		t.Fatalf("unexpected error parsing Go AST: %v", err)
	}

	if len(sites) == 0 {
		t.Fatal("expected to extract log sites from synthetic Go repo, got 0")
	}

	foundReplicaLog := false
	for _, s := range sites {
		if s.RawFormat == "replica write failed" {
			foundReplicaLog = true
			if s.Level != "ERROR" {
				t.Errorf("expected level ERROR, got %s", s.Level)
			}
			if s.ParseQuality != "full_ast" {
				t.Errorf("expected full_ast, got %s", s.ParseQuality)
			}
		}
	}

	if !foundReplicaLog {
		t.Errorf("did not find 'replica write failed' log site")
	}
}

func TestCppExtractor(t *testing.T) {
	cppFile := filepath.Join("..", "..", "testdata", "synthetic_repo", "storage", "engine.cpp")
	extractor := &extract.CppExtractor{}

	sites, err := extractor.ExtractFile("storage-engine", "abc1234", "storage/engine.cpp", cppFile)
	if err != nil {
		t.Fatalf("unexpected error parsing C++: %v", err)
	}

	if len(sites) < 2 {
		t.Fatalf("expected at least 2 C++ log sites, got %d", len(sites))
	}
}
