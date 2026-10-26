package logdata

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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

// Reserve is called under the caller's cache lock. Workspaces use independent copies.
func Reserve(dir string, needed int64) error {
	if needed < 0 || needed > Quota() {
		return fmt.Errorf("log cache quota exceeded: need %d bytes, quota %d", needed, Quota())
	}
	_ = os.MkdirAll(dir, 0700)
	entries, _ := os.ReadDir(dir)
	type entry struct {
		p string
		i os.FileInfo
	}
	var all []entry
	var size int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		i, err := e.Info()
		if err == nil {
			size += i.Size()
			if !strings.HasSuffix(e.Name(), ".part") && !strings.HasSuffix(e.Name(), ".upload") {
				all = append(all, entry{filepath.Join(dir, e.Name()), i})
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].i.ModTime().Before(all[j].i.ModTime()) })
	for _, e := range all {
		if size+needed <= Quota() {
			break
		}
		if err := os.Remove(e.p); err == nil {
			size -= e.i.Size()
		}
	}
	if size+needed > Quota() {
		return fmt.Errorf("cache quota has no evictable space")
	}
	free, err := AvailableBytes(dir)
	if err != nil {
		return err
	}
	if uint64(needed)+(256<<20) > free {
		return fmt.Errorf("insufficient disk: need %d bytes plus 256MiB reserve, available %d", needed, free)
	}
	return nil
}
