package logdata

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestResultCacheRejectsSameSizeCorruption(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "source")
	_ = os.WriteFile(input, []byte("[INFO] original\n"), 0600)
	r, path, e := RunCached(context.Background(), input, filepath.Join(dir, "cache"), "version", ScanOptions{})
	if e != nil {
		t.Fatal(e)
	}
	_ = os.WriteFile(path, make([]byte, r.ResultBytes), 0600)
	restored, _, e := RunCached(context.Background(), input, filepath.Join(dir, "cache"), "version", ScanOptions{})
	if e != nil || restored.CacheHit || restored.ResultSHA256 != r.ResultSHA256 {
		t.Fatalf("corrupt cache accepted %+v %v", restored, e)
	}
}
