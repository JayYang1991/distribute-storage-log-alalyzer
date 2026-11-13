package logdata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ContextReader struct {
	Ctx    context.Context
	Reader io.Reader
}

func (r ContextReader) Read(b []byte) (int, error) {
	if err := r.Ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}
func Quota() int64 {
	if n, e := strconv.ParseInt(os.Getenv("DISTLOG_LOG_CACHE_BYTES"), 10, 64); e == nil && n > 0 {
		return n
	}
	return 20 << 30
}

type cacheEntry struct {
	path      string
	info      os.FileInfo
	evictable bool
}

func cacheEntries(dir string) ([]cacheEntry, error) {
	root := dir
	dirs := []string{dir}
	switch filepath.Base(dir) {
	case "cache-v2", "analysis-results":
		root = filepath.Dir(dir)
		dirs = []string{root, filepath.Join(root, "cache-v2"), filepath.Join(root, "analysis-results")}
	case "materializations":
		dirs = []string{root, filepath.Join(root, "cache-v2"), filepath.Join(root, "analysis-results")}
	case "log-cache-v2", "analysis-cache-v1", "log-index-v1":
		root = filepath.Dir(dir)
		dirs = []string{filepath.Join(root, "log-cache-v2"), filepath.Join(root, "analysis-cache-v1"), filepath.Join(root, "log-index-v1")}
	}
	var out []cacheEntry
	for _, folder := range dirs {
		entries, e := os.ReadDir(folder)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, e := entry.Info()
			if e != nil {
				if os.IsNotExist(e) {
					// Transient .tmp/.part files may be renamed or removed between ReadDir and Stat.
					continue
				}
				return nil, e
			}
			name := entry.Name()
			safe := !strings.HasSuffix(name, ".part") && !strings.HasSuffix(name, ".upload") && time.Since(info.ModTime()) > 2*time.Minute
			// Materialization snapshots are references used by active tasks, not LRU victims.
			if folder == root && filepath.Base(root) == "materializations" && strings.HasPrefix(name, "mat-") {
				safe = time.Since(info.ModTime()) > 2*time.Hour
			}
			out = append(out, cacheEntry{filepath.Join(folder, name), info, safe})
		}
	}
	return out, nil
}
func cacheSize(entries []cacheEntry) int64 {
	var unique []os.FileInfo
	var size int64
	for _, e := range entries {
		duplicate := false
		for _, prior := range unique {
			if os.SameFile(prior, e.info) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			unique = append(unique, e.info)
			size += e.info.Size()
		}
	}
	return size
}
func CacheTTL() time.Duration {
	if n, e := strconv.Atoi(os.Getenv("DISTLOG_LOG_CACHE_TTL_HOURS")); e == nil && n > 0 {
		return time.Duration(n) * time.Hour
	}
	return 24 * time.Hour
}

var cacheAdmissionMu sync.Mutex

// Reserve groups input and derived caches under one budget. Very recent/partial
// files and active materialization snapshots are protected from LRU eviction.
func Reserve(dir string, needed int64) error {
	if needed <= 0 {
		return nil
	}
	cacheAdmissionMu.Lock()
	defer cacheAdmissionMu.Unlock()
	if needed > Quota() {
		return fmt.Errorf("log cache quota exceeded: need %d bytes, quota %d", needed, Quota())
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	entries, e := cacheEntries(dir)
	if e != nil {
		return e
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].info.ModTime().Before(entries[j].info.ModTime()) })
	for _, entry := range entries {
		if !entry.evictable {
			continue
		}
		current, e := cacheEntries(dir)
		if e != nil {
			return e
		}
		if cacheSize(current)+needed <= Quota() && time.Since(entry.info.ModTime()) < CacheTTL() {
			continue
		}
		_ = os.Remove(entry.path)
	}
	entries, e = cacheEntries(dir)
	if e != nil {
		return e
	}
	if used := cacheSize(entries); used+needed > Quota() {
		return fmt.Errorf("cache quota has no evictable space: used %d, requested %d, quota %d; active/recent files are protected", used, needed, Quota())
	}
	free, e := AvailableBytes(dir)
	if e != nil {
		return e
	}
	if uint64(needed)+(256<<20) > free {
		return fmt.Errorf("insufficient disk: need %d bytes plus 256MiB reserve, available %d", needed, free)
	}
	return nil
}

// ReserveBatch reserves quota once for a collection of files, eliminating redundant
// directory scans and mutex contention across parallel downloads.
func ReserveBatch(dir string, totalNeeded int64) error {
	return Reserve(dir, totalNeeded)
}

func ResultBudget(dir string) int64 {
	entries, e := cacheEntries(dir)
	if e != nil {
		return 0
	}
	budget := Quota() - cacheSize(entries)
	if free, e := AvailableBytes(dir); e == nil && free > 256<<20 && int64(free-(256<<20)) < budget {
		budget = int64(free - (256 << 20))
	}
	if budget < 0 {
		return 0
	}
	return budget
}
func Touch(path string) { now := time.Now(); _ = os.Chtimes(path, now, now) }

func VerifyFile(ctx context.Context, path, expected string, size int64) bool {
	if expected == "" {
		return false
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	i, e := f.Stat()
	if e != nil || i.Size() != size {
		return false
	}
	h := sha256.New()
	n, e := io.Copy(h, ContextReader{Ctx: ctx, Reader: f})
	return e == nil && n == size && hex.EncodeToString(h.Sum(nil)) == expected
}
