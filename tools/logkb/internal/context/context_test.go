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
