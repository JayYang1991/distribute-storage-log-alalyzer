package logdata

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSharedCacheQuotaProtectsPartialsAndCountsHardlinksOnce(t *testing.T) {
	t.Setenv("DISTLOG_LOG_CACHE_BYTES", "100")
	root := filepath.Join(t.TempDir(), "materializations")
	dir := filepath.Join(root, "cache-v2")
	_ = os.MkdirAll(dir, 0700)
	source := filepath.Join(dir, "source.data")
	_ = os.WriteFile(source, make([]byte, 70), 0600)
	if e := os.Link(source, filepath.Join(root, "mat-active.data")); e != nil {
		t.Skip(e)
	}
	if e := Reserve(dir, 20); e != nil {
		t.Fatal("hardlink counted twice", e)
	}
	if e := Reserve(dir, 40); e == nil {
		t.Fatal("active cache overcommit accepted")
	}
	if _, e := os.Stat(source); e != nil {
		t.Fatal("recent input evicted")
	}
}
func TestCacheTTLAndPartialProtection(t *testing.T) {
	t.Setenv("DISTLOG_LOG_CACHE_BYTES", "100")
	root := t.TempDir()
	input := filepath.Join(root, "log-cache-v2")
	derived := filepath.Join(root, "analysis-cache-v1")
	_ = os.MkdirAll(input, 0700)
	_ = os.MkdirAll(derived, 0700)
	old := filepath.Join(input, "old.data")
	_ = os.WriteFile(old, make([]byte, 70), 0600)
	stale := time.Now().Add(-25 * time.Hour)
	_ = os.Chtimes(old, stale, stale)
	partial := filepath.Join(derived, "active.part")
	_ = os.WriteFile(partial, make([]byte, 40), 0600)
	if e := Reserve(derived, 30); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(old); !os.IsNotExist(e) {
		t.Fatal("expired cache not evicted")
	}
	if _, e := os.Stat(partial); e != nil {
		t.Fatal("incomplete download evicted")
	}
}

func TestReserveBatchAndZeroBytes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "batch-cache")
	_ = os.MkdirAll(dir, 0700)

	// Zero or negative bytes fast path
	if err := Reserve(dir, 0); err != nil {
		t.Fatalf("expected nil for 0 bytes reserve, got: %v", err)
	}
	if err := Reserve(dir, -10); err != nil {
		t.Fatalf("expected nil for negative bytes reserve, got: %v", err)
	}

	// ReserveBatch single-pass check
	if err := ReserveBatch(dir, 1024); err != nil {
		t.Fatalf("ReserveBatch failed: %v", err)
	}
}

func TestCacheEntriesIgnoresConcurrentTempFileRenames(t *testing.T) {
	t.Setenv("DISTLOG_LOG_CACHE_BYTES", "1048576")
	dir := filepath.Join(t.TempDir(), "log-cache-v2")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			target := filepath.Join(dir, fmt.Sprintf("refs-%d.json", id))
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				tmp := fmt.Sprintf("%s.%d.tmp", target, n)
				if err := os.WriteFile(tmp, []byte(`{"ok":true}`), 0600); err == nil {
					_ = os.Rename(tmp, target)
				}
			}
		}(w)
	}

	for i := 0; i < 100; i++ {
		if err := Reserve(dir, 64); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("Reserve failed under concurrent temp file renames: %v", err)
		}
		if budget := ResultBudget(dir); budget <= 0 {
			close(stop)
			wg.Wait()
			t.Fatalf("ResultBudget returned %d under concurrent temp file renames", budget)
		}
	}
	close(stop)
	wg.Wait()
}
