package extract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
)

type GoldenSiteExpectation struct {
	RepoID       string `json:"repo_id"`
	Commit       string `json:"commit"`
	Path         string `json:"path"`
	Language     string `json:"language"`
	Symbol       string `json:"symbol"`
	Level        string `json:"level"`
	RawFormat    string `json:"raw_format"`
	ParseQuality string `json:"parse_quality"`
}

func TestExtractGoldenCompliance(t *testing.T) {
	goldenPath := filepath.Join("..", "..", "testdata", "golden", "expected_sites.json")
	data, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("failed to read expected_sites.json: %v", err)
	}

	var expected []GoldenSiteExpectation
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatalf("failed to parse golden expectations: %v", err)
	}

	testRepo := filepath.Join("..", "..", "testdata", "synthetic_repo")

	// Scan Go file
	goFile := filepath.Join(testRepo, "main.go")
	goExtractor := &extract.GoASTExtractor{}
	goSites, err := goExtractor.ExtractFile("storage-engine", "test-commit-001", "main.go", goFile)
	if err != nil {
		t.Fatalf("go extract error: %v", err)
	}

	// Scan C++ file
	cppFile := filepath.Join(testRepo, "storage", "engine.cpp")
	cppExtractor := &extract.CppExtractor{}
	cppSites, err := cppExtractor.ExtractFile("storage-engine", "test-commit-001", "storage/engine.cpp", cppFile)
	if err != nil {
		t.Fatalf("cpp extract error: %v", err)
	}

	allSites := append(goSites, cppSites...)

	for _, exp := range expected {
		matched := false
		for _, act := range allSites {
			if act.Path == exp.Path && act.RawFormat == exp.RawFormat {
				matched = true
				if exp.Language == "cpp" && act.Symbol != exp.Symbol {
					t.Errorf("path %s raw %s: expected symbol %s, got %s", exp.Path, exp.RawFormat, exp.Symbol, act.Symbol)
				}
				if act.Level != exp.Level {
					t.Errorf("path %s raw %s: expected level %s, got %s", exp.Path, exp.RawFormat, exp.Level, act.Level)
				}
				if act.ParseQuality != exp.ParseQuality {
					t.Errorf("path %s raw %s: expected parse quality %s, got %s", exp.Path, exp.RawFormat, exp.ParseQuality, act.ParseQuality)
				}
				break
			}
		}
		if !matched {
			t.Errorf("golden expected log site not found in extraction: %+v", exp)
		}
	}
}
