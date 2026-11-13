package extract_test

import (
	"os"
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
			if s.Symbol != "replicateChunk" {
				t.Errorf("expected enclosing symbol 'replicateChunk', got %s", s.Symbol)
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

func TestCustomLoggersAndMultiLineCpp(t *testing.T) {
	// 1. Test Go custom logger recognition
	goCode := `package storage
type Controller struct {
	logger CustomLogger
}
func (c *Controller) Sync(blockID string) error {
	c.logger.Errorf("failed to sync block %s: timeout", blockID)
	return nil
}
`
	tmpDir := t.TempDir()
	goFile := filepath.Join(tmpDir, "ctrl.go")
	if err := os.WriteFile(goFile, []byte(goCode), 0644); err != nil {
		t.Fatal(err)
	}

	goExtractor := &extract.GoASTExtractor{}
	gSites, err := goExtractor.ExtractFile("repo1", "c1", "ctrl.go", goFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(gSites) != 1 {
		t.Fatalf("expected 1 log site from custom logger, got %d", len(gSites))
	}
	if gSites[0].Symbol != "*Controller.Sync" {
		t.Errorf("expected symbol '*Controller.Sync', got '%s'", gSites[0].Symbol)
	}
	if gSites[0].Level != "ERROR" {
		t.Errorf("expected level 'ERROR', got '%s'", gSites[0].Level)
	}

	// 2. Test C++ multi-line macro
	cppCode := `
void StorageManager::FlushBuffer() {
	STORAGE_LOG(
		ERROR,
		"buffer flush failed for id=%s, ret=%d"
	);
}
`
	cppFile := filepath.Join(tmpDir, "mgr.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}
	cppExtractor := &extract.CppExtractor{}
	cSites, err := cppExtractor.ExtractFile("repo1", "c1", "mgr.cpp", cppFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(cSites) != 1 {
		t.Fatalf("expected 1 C++ log site from multi-line macro, got %d", len(cSites))
	}
	if cSites[0].Symbol != "StorageManager::FlushBuffer" {
		t.Errorf("expected symbol 'StorageManager::FlushBuffer', got '%s'", cSites[0].Symbol)
	}
	if cSites[0].RawFormat != "buffer flush failed for id=%s, ret=%d" {
		t.Errorf("unexpected raw format: %s", cSites[0].RawFormat)
	}
}

func TestMultiLangExtractors_PythonRustJava(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Python
	pyCode := `import logging

class ReplicaClient:
    def write_chunk(self, peer, err):
        if err != 0:
            self.logger.error(
                f"replica write failed peer={peer} err={err}"
            )
        logging.warning("retry scheduled for %s", peer)
`
	pyFile := filepath.Join(tmpDir, "client.py")
	if err := os.WriteFile(pyFile, []byte(pyCode), 0644); err != nil {
		t.Fatal(err)
	}
	pyExt := extract.GetExtractor(pyFile)
	if pyExt == nil {
		t.Fatal("expected Python extractor for .py")
	}
	pySites, err := pyExt.ExtractFile("repo", "c1", "client.py", pyFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(pySites) != 2 {
		t.Fatalf("expected 2 Python log sites, got %d", len(pySites))
	}
	if pySites[0].Symbol != "ReplicaClient.write_chunk" || pySites[0].Level != "ERROR" {
		t.Errorf("unexpected first python site: %+v", pySites[0])
	}
	if pySites[1].Level != "WARN" || len(pySites[1].Parameters) != 1 {
		t.Errorf("unexpected second python site: %+v", pySites[1])
	}

	// 2. Rust
	rsCode := `impl ChunkStore {
    pub fn flush(&self, id: &str, err: i32) {
        tracing::error!(chunk_id = %id, "chunk flush failed code={}", err);
    }
}
`
	rsFile := filepath.Join(tmpDir, "store.rs")
	if err := os.WriteFile(rsFile, []byte(rsCode), 0644); err != nil {
		t.Fatal(err)
	}
	rsExt := extract.GetExtractor(rsFile)
	if rsExt == nil {
		t.Fatal("expected Rust extractor for .rs")
	}
	rsSites, err := rsExt.ExtractFile("repo", "c1", "store.rs", rsFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(rsSites) != 1 {
		t.Fatalf("expected 1 Rust log site, got %d", len(rsSites))
	}
	if rsSites[0].Symbol != "ChunkStore::flush" || rsSites[0].Level != "ERROR" {
		t.Errorf("unexpected rust site: %+v", rsSites[0])
	}
	if rsSites[0].StructuredFields["chunk_id"] != "%id" {
		t.Errorf("expected structured field chunk_id=%%id, got %+v", rsSites[0].StructuredFields)
	}

	// 3. Java
	javaCode := `public class StorageNode {
    public void appendLog(String segment, int code) {
        logger.error("segment append failed id={} code={}", segment, code);
    }
}
`
	javaFile := filepath.Join(tmpDir, "StorageNode.java")
	if err := os.WriteFile(javaFile, []byte(javaCode), 0644); err != nil {
		t.Fatal(err)
	}
	javaExt := extract.GetExtractor(javaFile)
	if javaExt == nil {
		t.Fatal("expected Java extractor for .java")
	}
	jSites, err := javaExt.ExtractFile("repo", "c1", "StorageNode.java", javaFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(jSites) != 1 {
		t.Fatalf("expected 1 Java log site, got %d", len(jSites))
	}
	if jSites[0].Symbol != "StorageNode.appendLog" || jSites[0].Level != "ERROR" {
		t.Errorf("unexpected java site: %+v", jSites[0])
	}
	if len(jSites[0].Parameters) != 2 {
		t.Errorf("expected 2 java params, got %v", jSites[0].Parameters)
	}
}
