package context_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/context"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
)

func TestBuildContextBundle_Go(t *testing.T) {
	testRepo := filepath.Join("..", "..", "testdata", "synthetic_repo")
	mainGo := filepath.Join(testRepo, "main.go")

	extractor := &extract.GoASTExtractor{}
	sites, err := extractor.ExtractFile("storage-engine", "abc1234", "main.go", mainGo)
	if err != nil {
		t.Fatalf("unexpected extract error: %v", err)
	}

	var targetSite *extract.LogSite
	for _, s := range sites {
		if s.RawFormat == "replica write failed" {
			targetSite = &s
			break
		}
	}

	if targetSite == nil {
		t.Fatal("target site not found")
	}

	bundle, err := context.BuildContextBundle(*targetSite, testRepo, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatalf("unexpected context build error: %v", err)
	}

	if len(bundle.Evidence) == 0 {
		t.Fatal("expected evidence items in bundle")
	}

	foundBranch := false
	for _, ev := range bundle.Evidence {
		if ev.EvidenceType == "branch_condition" {
			foundBranch = true
		}
	}
	if !foundBranch {
		t.Error("expected to find branch_condition evidence for error check in replicaChunk")
	}
}

func TestBuildContextBundle_MultiLangFuncBounds(t *testing.T) {
	tmpDir := t.TempDir()

	// Python function bounds
	pyCode := `def helper():
    pass

def sync_replica(peer):
    # comment
    if not peer:
        logging.error("missing peer")
    return False

def other():
    pass
`
	pyPath := filepath.Join(tmpDir, "sync.py")
	if err := os.WriteFile(pyPath, []byte(pyCode), 0644); err != nil {
		t.Fatal(err)
	}
	pySites, err := (&extract.PythonExtractor{}).ExtractFile("repo", "c1", "sync.py", pyPath)
	if err != nil || len(pySites) != 1 {
		t.Fatalf("expected 1 py site, err=%v, len=%d", err, len(pySites))
	}
	pyBundle, err := context.BuildContextBundle(pySites[0], tmpDir, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(pyBundle.Evidence) == 0 || !strings.Contains(pyBundle.Evidence[0].Snippet, "def sync_replica") || strings.Contains(pyBundle.Evidence[0].Snippet, "def other") {
		t.Errorf("unexpected python enclosing function snippet: %+v", pyBundle.Evidence)
	}

	// Rust function bounds
	rsCode := `fn before() {}
fn write_wal() {
    tracing::error!("wal io error");
}
fn after() {}
`
	rsPath := filepath.Join(tmpDir, "wal.rs")
	if err := os.WriteFile(rsPath, []byte(rsCode), 0644); err != nil {
		t.Fatal(err)
	}
	rsSites, err := (&extract.RustExtractor{}).ExtractFile("repo", "c1", "wal.rs", rsPath)
	if err != nil || len(rsSites) != 1 {
		t.Fatalf("expected 1 rs site, err=%v, len=%d", err, len(rsSites))
	}
	rsBundle, err := context.BuildContextBundle(rsSites[0], tmpDir, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(rsBundle.Evidence) == 0 || !strings.Contains(rsBundle.Evidence[0].Snippet, "fn write_wal") || strings.Contains(rsBundle.Evidence[0].Snippet, "fn after") {
		t.Errorf("unexpected rust enclosing function snippet: %+v", rsBundle.Evidence)
	}
}

func TestBuildContextBundle_MacroDefinitionAndMultilineSig(t *testing.T) {
	tmpDir := t.TempDir()
	cppCode := `#define LOG_ERR(fmt, ...) my_log(ERR, "[%s][tid:%ld] " fmt, __func__, gettid(), ##__VA_ARGS__)

int WriteChunk(
    int chunk_id,
    int err)
{
    if (err != 0) {
        LOG_ERR("chunk %d failed err=%d", chunk_id, err);
    }
    return err;
}
`
	cppPath := filepath.Join(tmpDir, "chunk.cpp")
	if err := os.WriteFile(cppPath, []byte(cppCode), 0644); err != nil {
		t.Fatal(err)
	}
	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "chunk.cpp", cppPath)
	if err != nil || len(sites) != 1 {
		t.Fatalf("expected 1 cpp site, err=%v, len=%d", err, len(sites))
	}
	b, err := context.BuildContextBundle(sites[0], tmpDir, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatalf("BuildContextBundle failed: %v", err)
	}
	if len(b.Evidence) < 2 {
		t.Fatalf("expected enclosing_function and macro_definition evidence, got %d", len(b.Evidence))
	}
	if !strings.Contains(b.Evidence[0].Snippet, "int WriteChunk(") {
		t.Errorf("expected multi-line signature in enclosing_function snippet, got:\n%s", b.Evidence[0].Snippet)
	}
	foundMacro := false
	for _, ev := range b.Evidence {
		if ev.EvidenceType == "macro_definition" && strings.Contains(ev.Snippet, "#define LOG_ERR") {
			foundMacro = true
		}
	}
	if !foundMacro {
		t.Errorf("expected macro_definition evidence item in bundle: %+v", b.Evidence)
	}
}

func TestBuildContextBundle_CppBranchAndCrossFileErrorCode(t *testing.T) {
	testRepo := filepath.Join("..", "..", "testdata", "synthetic_repo")
	cppFile := filepath.Join(testRepo, "storage", "engine.cpp")

	sites, err := (&extract.CppExtractor{}).ExtractFile("storage-engine", "c1", "storage/engine.cpp", cppFile)
	if err != nil {
		t.Fatalf("ExtractFile failed: %v", err)
	}
	var diskFullSite *extract.LogSite
	for i := range sites {
		if strings.Contains(sites[i].RawFormat, "disk full") {
			diskFullSite = &sites[i]
			break
		}
	}
	if diskFullSite == nil {
		t.Fatal("disk full log site not found in engine.cpp")
	}

	b, err := context.BuildContextBundle(*diskFullSite, testRepo, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatalf("BuildContextBundle failed: %v", err)
	}

	foundBranch := false
	foundErrCode := false
	for _, ev := range b.Evidence {
		if ev.EvidenceType == "branch_condition" && strings.Contains(ev.Snippet, "disk_free_bytes_") {
			foundBranch = true
		}
		if ev.EvidenceType == "error_code_definition" && ev.Symbol == "ERR_DISK_FULL" && strings.Contains(ev.Path, "engine.h") {
			foundErrCode = true
		}
	}
	if !foundBranch {
		t.Errorf("expected C++ branch_condition evidence, got %+v", b.Evidence)
	}
	if !foundErrCode {
		t.Errorf("expected cross-file error_code_definition evidence for ERR_DISK_FULL from engine.h, got %+v", b.Evidence)
	}
}

func TestBuildContextBundle_NonGoCalleeLookup(t *testing.T) {
	tmpDir := t.TempDir()
	helperCode := `int validate_block(int sz) {
    return sz > 0 ? 0 : -1;
}
`
	callerCode := `int WriteBlock(int sz) {
    if (validate_block(sz) < 0) {
        STORAGE_LOG(ERROR, "invalid block size %d", sz);
    }
    return 0;
}
`
	if err := os.WriteFile(filepath.Join(tmpDir, "helper.cpp"), []byte(helperCode), 0644); err != nil {
		t.Fatal(err)
	}
	callerPath := filepath.Join(tmpDir, "writer.cpp")
	if err := os.WriteFile(callerPath, []byte(callerCode), 0644); err != nil {
		t.Fatal(err)
	}

	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "writer.cpp", callerPath)
	if err != nil || len(sites) != 1 {
		t.Fatalf("expected 1 site, err=%v len=%d", err, len(sites))
	}
	b, err := context.BuildContextBundle(sites[0], tmpDir, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatalf("BuildContextBundle failed: %v", err)
	}
	foundCallee := false
	for _, ev := range b.Evidence {
		if ev.EvidenceType == "callee_function" && ev.Symbol == "validate_block" {
			foundCallee = true
		}
	}
	if !foundCallee {
		t.Errorf("expected non-Go callee_function 'validate_block' in Evidence, got %+v", b.Evidence)
	}
}

func TestBuildContextBundle_CrossDirErrorCodeAndCallee(t *testing.T) {
	tmpDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmpDir, "include"), 0755)
	_ = os.MkdirAll(filepath.Join(tmpDir, "common"), 0755)
	_ = os.MkdirAll(filepath.Join(tmpDir, "storage"), 0755)

	_ = os.WriteFile(filepath.Join(tmpDir, "include", "errcodes.h"), []byte("#define ERR_IO_TIMEOUT 5001\n"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "common", "io_helper.cpp"), []byte("int flush_io(int fd) {\n    return fd >= 0 ? 0 : -1;\n}\n"), 0644)
	writerPath := filepath.Join(tmpDir, "storage", "writer.cpp")
	_ = os.WriteFile(writerPath, []byte("int WriteData(int fd) {\n    if (flush_io(fd) < 0) {\n        STORAGE_LOG(ERROR, \"io timeout rc=%d\", ERR_IO_TIMEOUT);\n    }\n    return 0;\n}\n"), 0644)

	sites, err := (&extract.CppExtractor{}).ExtractFile("repo", "c1", "storage/writer.cpp", writerPath)
	if err != nil || len(sites) != 1 {
		t.Fatalf("expected 1 site, err=%v len=%d", err, len(sites))
	}
	b, err := context.BuildContextBundle(sites[0], tmpDir, context.DefaultBuilderOptions())
	if err != nil {
		t.Fatalf("BuildContextBundle failed: %v", err)
	}
	var gotErrCode, gotCallee bool
	for _, ev := range b.Evidence {
		if ev.EvidenceType == "error_code_definition" && ev.Symbol == "ERR_IO_TIMEOUT" && ev.Path == "include/errcodes.h" {
			gotErrCode = true
		}
		if ev.EvidenceType == "callee_function" && ev.Symbol == "flush_io" && ev.Path == "common/io_helper.cpp" {
			gotCallee = true
		}
	}
	if !gotErrCode || !gotCallee {
		t.Errorf("expected cross-dir error_code and callee, gotErrCode=%v gotCallee=%v evidence=%+v", gotErrCode, gotCallee, b.Evidence)
	}

	// Verify RepoSymbolIndex pre-scan path
	opts := context.DefaultBuilderOptions()
	opts.SymbolIndex = context.BuildRepoSymbolIndex(tmpDir)
	b2, err := context.BuildContextBundle(sites[0], tmpDir, opts)
	if err != nil || len(b2.Evidence) != len(b.Evidence) {
		t.Errorf("expected identical evidence count with prebuilt RepoSymbolIndex: err=%v len=%d vs %d", err, len(b2.Evidence), len(b.Evidence))
	}
}
