package diagnosisclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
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

func TestVerifiedLogCacheStatFastPathAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "osd.log")
	data := []byte("2026-12-28T00:00:00Z INFO ok\n")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	m := model.MaterializationManifest{
		ContentSize:   int64(len(data)),
		ContentSHA256: hex.EncodeToString(sum[:]),
	}

	// First call populates verified cache.
	if !verifiedLogCache(p, m) {
		t.Fatal("expected initial verifiedLogCache to succeed")
	}
	// Second call hits stat fast path.
	if !verifiedLogCache(p, m) {
		t.Fatal("expected cached verifiedLogCache to succeed")
	}

	// Overwrite with same size but different content AND bump mtime -> must invalidate!
	tampered := []byte("2026-12-28T00:00:00Z ERRO XX\n")
	if len(tampered) != len(data) {
		t.Fatal("test bug: tampered length mismatch")
	}
	if err := os.WriteFile(p, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(p, future, future)
	if verifiedLogCache(p, m) {
		t.Fatal("expected tampered file with updated mtime to fail verifiedLogCache")
	}
}

func BenchmarkVerifiedLogCacheFullSHA10MB(b *testing.B) {
	dir := b.TempDir()
	p := filepath.Join(dir, "big.log")
	data := bytes.Repeat([]byte("0123456789abcdef"), 64*1024*10) // 10 MiB
	if err := os.WriteFile(p, data, 0600); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(data)
	m := model.MaterializationManifest{
		ContentSize:   int64(len(data)),
		ContentSHA256: hex.EncodeToString(sum[:]),
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _, _ := verifiedLogCacheFullSHA(p, m)
		if !ok {
			b.Fatal("expected valid")
		}
	}
}

func BenchmarkVerifiedLogCacheFastPath10MB(b *testing.B) {
	dir := b.TempDir()
	p := filepath.Join(dir, "big.log")
	data := bytes.Repeat([]byte("0123456789abcdef"), 64*1024*10) // 10 MiB
	if err := os.WriteFile(p, data, 0600); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(data)
	m := model.MaterializationManifest{
		ContentSize:   int64(len(data)),
		ContentSHA256: hex.EncodeToString(sum[:]),
	}
	// Warm up verified cache.
	if !verifiedLogCache(p, m) {
		b.Fatal("expected valid")
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !verifiedLogCache(p, m) {
			b.Fatal("expected valid")
		}
	}
}
