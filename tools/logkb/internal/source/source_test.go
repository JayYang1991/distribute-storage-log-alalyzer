package source_test

import (
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
)

func TestScanSourceRepository(t *testing.T) {
	testRepo := filepath.Join("..", "..", "testdata", "synthetic_repo")

	snap, err := source.ScanSourceRepository(
		"storage-engine",
		testRepo,
		"1234567890abcdef1234567890abcdef12345678",
		[]string{"go", "cpp"},
		[]string{"vendor/**"},
		[]string{"1.0.0"},
	)
	if err != nil {
		t.Fatalf("unexpected error scanning source: %v", err)
	}

	if snap.TotalFiles < 3 {
		t.Errorf("expected at least 3 files (main.go, engine.cpp, engine.h), got %d", snap.TotalFiles)
	}
	if snap.ResolvedCommit == "" {
		t.Errorf("expected non-empty resolved commit")
	}
	if snap.TotalLines <= 0 {
		t.Errorf("expected positive total lines count, got %d", snap.TotalLines)
	}
}
