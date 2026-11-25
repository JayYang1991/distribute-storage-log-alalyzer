package extract_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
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

func intPtr(v int) *int { return &v }

func TestCustomLogRules_CppReorderedNestedAndStream(t *testing.T) {
	tmpDir := t.TempDir()
	cppCode := `
int WriteChunk(int node, const char* path, int rc) {
	TRACE_LOG(MOD_IO, 3, get_peer_id(node, "primary"), __LINE__,
		"chunk " "write failed %s err=%d",
		path, rc);
	OLD_WARN_LOG("retry %d", rc);
	MY_STREAM_LOG(WARN) << "slow io detected" << rc;
	LOG(INFO, "builtin ignored in override");
	OLD_ERR_LOG(dynamicErrMsg);
	return rc;
}
`
	cppFile := filepath.Join(tmpDir, "legacy.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}

	rules := []config.LogRule{
		{
			ID:        "trace-log",
			Languages: []string{"cpp"},
			Style:     "call",
			Names:     []string{"TRACE_LOG"},
			Level: config.LevelRule{
				ArgIndex: intPtr(1),
				Map:      map[string]string{"3": "ERROR"},
			},
			Format:     config.FormatRule{ArgIndex: intPtr(4), TemplateStyle: "printf"},
			ParamsFrom: intPtr(5),
		},
		{
			ID:        "old-family",
			Languages: []string{"cpp"},
			Style:     "call",
			NameRegex: `^OLD_(ERR|WARN|INFO)_LOG$`,
			Level: config.LevelRule{
				FromNameGroup: 1,
				Map:           map[string]string{"ERR": "ERROR", "WARN": "WARN", "INFO": "INFO"},
			},
			Format: config.FormatRule{ArgIndex: intPtr(0), TemplateStyle: "printf"},
		},
		{
			ID:        "custom-stream",
			Languages: []string{"cpp"},
			Style:     "stream",
			Names:     []string{"MY_STREAM_LOG"},
			Level:     config.LevelRule{ArgIndex: intPtr(0)},
			Format:    config.FormatRule{TemplateStyle: "literal"},
		},
	}

	rs, err := extract.CompileRules("override", rules)
	if err != nil {
		t.Fatalf("CompileRules failed: %v", err)
	}
	ext := extract.GetExtractorWithRules(cppFile, rs)
	sites, err := ext.ExtractFile("legacy", "c1", "legacy.cpp", cppFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}

	if len(sites) != 4 {
		t.Fatalf("expected 4 custom cpp sites (override should skip builtin LOG), got %d: %+v", len(sites), sites)
	}

	// 1. TRACE_LOG with reordered args, nested call in arg 2, adjacent string concat in arg 4
	if sites[0].Level != "ERROR" || sites[0].RawFormat != "chunk write failed %s err=%d" {
		t.Errorf("unexpected site[0]: level=%s raw=%q", sites[0].Level, sites[0].RawFormat)
	}
	if len(sites[0].Parameters) != 2 || sites[0].Parameters[0] != "path" || sites[0].Parameters[1] != "rc" {
		t.Errorf("unexpected site[0] params: %v", sites[0].Parameters)
	}

	// 2. OLD_WARN_LOG via name_regex + from_name_group
	if sites[1].Level != "WARN" || sites[1].RawFormat != "retry %d" {
		t.Errorf("unexpected site[1]: %+v", sites[1])
	}

	// 3. MY_STREAM_LOG via stream style
	if sites[2].Level != "WARN" || sites[2].RawFormat != "slow io detected" || len(sites[2].Parameters) != 1 {
		t.Errorf("unexpected site[2]: %+v", sites[2])
	}

	// 4. Dynamic non-literal format fallback
	if sites[3].Level != "ERROR" || sites[3].RawFormat != "<dynamic:dynamicErrMsg>" || sites[3].ParseQuality != "lexical_only" {
		t.Errorf("unexpected site[3]: %+v", sites[3])
	}
}

func TestCustomLogRules_GoBareFuncAndReorderedArgs(t *testing.T) {
	tmpDir := t.TempDir()
	goCode := `package storage

import "log"

func SyncPeer(ctx any, peer string) {
	LogError(ctx, "sync failed peer=%s", peer)
	log.Printf("builtin merge still works: %s", peer)
}
`
	goFile := filepath.Join(tmpDir, "sync.go")
	if err := os.WriteFile(goFile, []byte(goCode), 0644); err != nil {
		t.Fatal(err)
	}

	rules := []config.LogRule{
		{
			ID:         "go-bare-ctx",
			Languages:  []string{"go"},
			Names:      []string{"LogError"},
			Level:      config.LevelRule{Fixed: "ERROR"},
			Format:     config.FormatRule{ArgIndex: intPtr(1), TemplateStyle: "printf"},
			ParamsFrom: intPtr(2),
		},
	}

	rs, err := extract.CompileRules("merge", rules)
	if err != nil {
		t.Fatalf("CompileRules failed: %v", err)
	}
	ext := extract.GetExtractorWithRules(goFile, rs)
	sites, err := ext.ExtractFile("legacy", "c1", "sync.go", goFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}

	if len(sites) != 2 {
		t.Fatalf("expected 2 go sites in merge mode, got %d: %+v", len(sites), sites)
	}
	if sites[0].Symbol != "SyncPeer" || sites[0].Level != "ERROR" || sites[0].RawFormat != "sync failed peer=%s" {
		t.Errorf("unexpected site[0]: %+v", sites[0])
	}
	if len(sites[0].Parameters) != 1 || sites[0].Parameters[0] != "peer" {
		t.Errorf("unexpected site[0] params: %v", sites[0].Parameters)
	}
	if sites[1].RawFormat != "builtin merge still works: %s" {
		t.Errorf("expected builtin log.Printf in merge mode, got %+v", sites[1])
	}
}

func TestCppScopeTracker_NamespaceClassMultiline(t *testing.T) {
	cppCode := `#define LOG_ERR(fmt, ...) \
    my_log(LOG_LEVEL_ERR, "[%s:%d][tid:%ld] " fmt, __func__, __LINE__, gettid(), ##__VA_ARGS__)

namespace storage {
class ChunkEngine {
public:
    ChunkEngine(int id)
        : id_(id) {
        // brace inside string "}" or comment { should not break scope
        const char* s = "{not a scope}";
        (void)s;
    }

    int WriteBlock(uint64_t block_id,
                   int rc) const noexcept
    {
        if (rc < 0) {
            LOG_ERR("write block %lu failed, rc=%d", block_id, rc);
        }
        return rc;
    }
private:
    int id_;
};
} // namespace storage
`
	tmpDir := t.TempDir()
	cppFile := filepath.Join(tmpDir, "chunk_engine.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}

	ext := &extract.CppExtractor{}
	sites, err := ext.ExtractFile("repo1", "c1", "chunk_engine.cpp", cppFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}
	if len(sites) != 1 {
		t.Fatalf("expected 1 site from LOG_ERR, got %d: %+v", len(sites), sites)
	}

	s := sites[0]
	if s.Symbol != "storage::ChunkEngine::WriteBlock" {
		t.Errorf("expected symbol 'storage::ChunkEngine::WriteBlock', got %q", s.Symbol)
	}
	if len(s.SymbolAliases) < 3 || s.SymbolAliases[len(s.SymbolAliases)-1] != "WriteBlock" {
		t.Errorf("expected short alias 'WriteBlock' in SymbolAliases, got %+v", s.SymbolAliases)
	}
	if s.Level != "ERROR" {
		t.Errorf("expected inferred level ERROR, got %q", s.Level)
	}
	if s.MacroName != "LOG_ERR" {
		t.Errorf("expected MacroName 'LOG_ERR', got %q", s.MacroName)
	}
	if s.EffectiveFormat != "[%s:%d][tid:%ld] write block %lu failed, rc=%d" {
		t.Errorf("unexpected EffectiveFormat: %q", s.EffectiveFormat)
	}
	if len(s.InjectedFields) != 3 || s.InjectedFields[0] != "func" || s.InjectedFields[1] != "line" || s.InjectedFields[2] != "tid" {
		t.Errorf("unexpected InjectedFields: %+v", s.InjectedFields)
	}
	if s.MacroDef == nil || s.MacroDef.Name != "LOG_ERR" {
		t.Errorf("expected MacroDef to be populated")
	}
}

func TestNestedMacroAndStringConstantAndWrapper(t *testing.T) {
	cppCode := `#define ERR_TAG "[WAL] "
#define LOG_BASE(lvl, fmt, ...) log_write(lvl, "[%s] " fmt, __func__, ##__VA_ARGS__)
#define LOG_ERR(fmt, ...) LOG_BASE(ERR, "[tid:%ld] " fmt, gettid(), ##__VA_ARGS__)

void log_write(int lvl, const char* fmt, ...) {
    char buf[256];
    snprintf(buf, sizeof(buf), "[node=%s] ", node_id);
}

namespace wal {
int AppendEntry(int rc) {
    if (rc < 0) {
        LOG_ERR(ERR_TAG "append failed, rc=%d", ERR_DISK_FULL);
    }
    return rc;
}
}
`
	tmpDir := t.TempDir()
	cppFile := filepath.Join(tmpDir, "wal.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}
	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "wal.cpp", cppFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}
	if len(sites) != 1 {
		t.Fatalf("expected 1 site, got %d: %+v", len(sites), sites)
	}
	s := sites[0]
	if s.Symbol != "wal::AppendEntry" {
		t.Errorf("expected symbol 'wal::AppendEntry', got %q", s.Symbol)
	}
	if s.RawFormat != "[WAL] append failed, rc=%d" {
		t.Errorf("expected resolved ERR_TAG in RawFormat, got %q", s.RawFormat)
	}
	if s.WrapperDef == nil || s.WrapperDef.Name != "log_write" {
		t.Errorf("expected WrapperDef 'log_write', got %+v", s.WrapperDef)
	}
	if len(s.ErrorCodes) == 0 || s.ErrorCodes[0] != "ERR_DISK_FULL" {
		t.Errorf("expected ErrorCodes [ERR_DISK_FULL], got %+v", s.ErrorCodes)
	}
	if len(s.AnchorPhrases) == 0 {
		t.Errorf("expected non-empty AnchorPhrases")
	}
}

func TestGoDynamicFormatAssembly(t *testing.T) {
	goCode := `package storage
import (
	"fmt"
	"log"
)
func WriteSegment(id int, err error) {
	msg := fmt.Sprintf("segment %d write failed", id)
	log.Printf(msg)
	log.Printf("flush error: " + err.Error())
}
`
	tmpDir := t.TempDir()
	goFile := filepath.Join(tmpDir, "seg.go")
	if err := os.WriteFile(goFile, []byte(goCode), 0644); err != nil {
		t.Fatal(err)
	}
	sites, err := (&extract.GoASTExtractor{}).ExtractFile("repo", "c1", "seg.go", goFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}
	if len(sites) != 2 {
		t.Fatalf("expected 2 dynamic Go log sites, got %d: %+v", len(sites), sites)
	}
	if sites[0].RawFormat != "segment %d write failed" {
		t.Errorf("unexpected site[0] RawFormat: %q", sites[0].RawFormat)
	}
	if sites[1].RawFormat != "flush error: %s" {
		t.Errorf("unexpected site[1] RawFormat: %q", sites[1].RawFormat)
	}
}

func TestGoStructuredKVAndPythonDynamic(t *testing.T) {
	tmpDir := t.TempDir()

	goCode := `package storage
func CommitBlock(id string, rc int, err error) {
	zap.L().Error("commit failed", zap.String("block", id), zap.Int("rc", rc), zap.Error(err))
}
`
	goFile := filepath.Join(tmpDir, "commit.go")
	if err := os.WriteFile(goFile, []byte(goCode), 0644); err != nil {
		t.Fatal(err)
	}
	gSites, err := (&extract.GoASTExtractor{}).ExtractFile("repo", "c1", "commit.go", goFile)
	if err != nil || len(gSites) != 1 {
		t.Fatalf("expected 1 Go site, err=%v len=%d", err, len(gSites))
	}
	if gSites[0].StructuredFields["block"] != "id" || gSites[0].StructuredFields["rc"] != "rc" || gSites[0].StructuredFields["error"] != "err" {
		t.Errorf("unexpected StructuredFields: %+v", gSites[0].StructuredFields)
	}

	pyCode := `class Node:
    def sync(self, peer):
        msg = f"sync failed peer={peer} code=ERR_DISK_FULL"
        self.logger.error(msg)
`
	pyFile := filepath.Join(tmpDir, "node.py")
	if err := os.WriteFile(pyFile, []byte(pyCode), 0644); err != nil {
		t.Fatal(err)
	}
	pSites, err := (&extract.PythonExtractor{}).ExtractFile("repo", "c1", "node.py", pyFile)
	if err != nil || len(pSites) != 1 {
		t.Fatalf("expected 1 Python site, err=%v len=%d", err, len(pSites))
	}
	if !strings.Contains(pSites[0].RawFormat, "sync failed") {
		t.Errorf("expected resolved local msg in Python RawFormat, got %q", pSites[0].RawFormat)
	}
	if len(pSites[0].ErrorCodes) == 0 || pSites[0].ErrorCodes[0] != "ERR_DISK_FULL" {
		t.Errorf("expected ERR_DISK_FULL in Python ErrorCodes, got %+v", pSites[0].ErrorCodes)
	}
	if len(pSites[0].SymbolAliases) < 2 || pSites[0].SymbolAliases[1] != "sync" {
		t.Errorf("expected SymbolAliases with 'sync', got %+v", pSites[0].SymbolAliases)
	}
}

func TestCppStreamMultiSegmentAndTernary(t *testing.T) {
	cppCode := `#define LOG_ERR(fmt, ...) my_log(ERR, "[%s] " fmt, __func__, ##__VA_ARGS__)

void Write(int rc, bool retry) {
    LOG_STREAM(ERROR) << "degraded block=" << rc << " state=" << retry;
    LOG_ERR(retry ? "retry fail %d" : "write fail %d", rc);
}
`
	tmpDir := t.TempDir()
	cppFile := filepath.Join(tmpDir, "stream.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}
	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "stream.cpp", cppFile)
	if err != nil || len(sites) != 2 {
		t.Fatalf("expected 2 cpp sites, err=%v len=%d: %+v", err, len(sites), sites)
	}
	if sites[0].RawFormat != "degraded block=%s state=%s" {
		t.Errorf("unexpected multi-segment stream RawFormat: %q", sites[0].RawFormat)
	}
	if !strings.Contains(sites[1].RawFormat, "retry fail %d") || !strings.Contains(sites[1].RawFormat, "write fail %d") {
		t.Errorf("expected both ternary branches in RawFormat, got %q", sites[1].RawFormat)
	}
}

func TestCppDeadCodeIfZeroAndMacroFunc(t *testing.T) {
	cppCode := `#define LOG_ERR(fmt, ...) my_log(ERR, "[%s] " fmt, __func__, ##__VA_ARGS__)

#if 0
void DeadFunc() {
    LOG_ERR("should be skipped");
}
#endif

DEFINE_HANDLER(WriteChunk) {
    LOG_ERR("chunk write failed %d", rc);
}
`
	tmpDir := t.TempDir()
	cppFile := filepath.Join(tmpDir, "handler.cpp")
	if err := os.WriteFile(cppFile, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}
	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "handler.cpp", cppFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}
	if len(sites) != 1 {
		t.Fatalf("expected 1 live site (skipping #if 0), got %d: %+v", len(sites), sites)
	}
	if sites[0].Symbol != "WriteChunk" {
		t.Errorf("expected macro-generated symbol 'WriteChunk', got %q", sites[0].Symbol)
	}
}

func TestParseClangPreprocessedForFile(t *testing.T) {
	preprocessed := `# 1 "include/header.h"
typedef int err_t;
# 40 "storage/writer.cpp"
void WriteData() {
    my_log("expanded log %d", 42);
}
`
	clean, lineMap := extract.ParseClangPreprocessedForFile(preprocessed, "storage/writer.cpp")
	if strings.Contains(clean, "typedef int err_t") {
		t.Errorf("expected header lines to be filtered out, got:\n%s", clean)
	}
	if len(lineMap) < 3 || lineMap[0] != 40 || lineMap[1] != 41 || lineMap[2] != 42 {
		t.Errorf("expected lineMap starting at [40, 41, 42], got %+v", lineMap)
	}
}
