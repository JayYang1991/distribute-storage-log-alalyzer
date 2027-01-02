package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestFileSHA256AndCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "nested", "dir", "dst.bin")
	payload := []byte("dist-log-analyzer-fsutil-test")
	if err := os.WriteFile(src, payload, 0644); err != nil {
		t.Fatal(err)
	}
	if err := CopyFile(src, dst, 0755); err != nil {
		t.Fatalf("CopyFile failed: %v", err)
	}
	gotHash, err := FileSHA256(dst)
	if err != nil {
		t.Fatalf("FileSHA256 failed: %v", err)
	}
	sum := sha256.Sum256(payload)
	if want := hex.EncodeToString(sum[:]); gotHash != want {
		t.Fatalf("hash mismatch: got %s, want %s", gotHash, want)
	}
}

func TestSwapBinaryAtomicSuccessAndRollback(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "app")
	bak := cur + ".bak"
	tmp := filepath.Join(dir, "app.new")

	if err := os.WriteFile(cur, []byte("v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := SwapBinaryAtomic(tmp, cur, bak); err != nil {
		t.Fatalf("SwapBinaryAtomic failed: %v", err)
	}
	gotCur, err := os.ReadFile(cur)
	if err != nil || string(gotCur) != "v2" {
		t.Fatalf("expected current=v2, got %q err=%v", gotCur, err)
	}
	gotBak, err := os.ReadFile(bak)
	if err != nil || string(gotBak) != "v1" {
		t.Fatalf("expected backup=v1, got %q err=%v", gotBak, err)
	}
	info, err := os.Stat(cur)
	if err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("expected executable permissions on %s, got %v err=%v", cur, info.Mode(), err)
	}

	// Missing temp binary must return an error and keep current binary intact.
	if err := SwapBinaryAtomic(filepath.Join(dir, "missing"), cur, bak); err == nil {
		t.Fatal("expected error for missing tmpBin")
	}
	stillCur, err := os.ReadFile(cur)
	if err != nil || string(stillCur) != "v2" {
		t.Fatalf("current binary should remain v2, got %q err=%v", stillCur, err)
	}
}

func TestKeyedMutexExclusionAndCleanup(t *testing.T) {
	var km KeyedMutex
	var wg sync.WaitGroup
	counter := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := km.Lock("same-key")
			counter++
			unlock()
		}()
	}
	wg.Wait()
	if counter != 20 {
		t.Fatalf("expected counter=20, got %d", counter)
	}
	km.mu.Lock()
	remaining := len(km.locks)
	km.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected lock map cleaned up, got %d entries", remaining)
	}
}
