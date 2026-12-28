package diagnosisclient

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveExecutableCachedHitAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "mock-agent-bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Clear cache for deterministic test.
	execCacheMu.Lock()
	delete(execCache, "mock-agent-bin")
	execCacheMu.Unlock()

	p1, err := resolveExecutableCached("mock-agent-bin")
	if err != nil || p1 != bin {
		t.Fatalf("expected %q, got %q err=%v", bin, p1, err)
	}

	// Second call hits cache.
	p2, err := resolveExecutableCached("mock-agent-bin")
	if err != nil || p2 != bin {
		t.Fatalf("expected cached %q, got %q err=%v", bin, p2, err)
	}

	// Removing binary invalidates cache via os.Stat check.
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExecutableCached("mock-agent-bin"); err == nil {
		t.Fatal("expected error after removing cached binary")
	}
}

func BenchmarkResolveExecutableUncached(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = resolveExecutable("sh")
	}
}

func BenchmarkResolveExecutableCached(b *testing.B) {
	_, _ = resolveExecutableCached("sh")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = resolveExecutableCached("sh")
	}
}
