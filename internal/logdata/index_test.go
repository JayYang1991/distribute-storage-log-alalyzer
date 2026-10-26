package logdata

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndexedContextTailReuseAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "log")
	var b strings.Builder
	for n := 1; n <= 10001; n++ {
		fmt.Fprintf(&b, "line %d\r\n", n)
	}
	if e := os.WriteFile(file, []byte(b.String()), 0600); e != nil {
		t.Fatal(e)
	}
	cache := filepath.Join(dir, "index")
	for n := 0; n < 2; n++ {
		r, e := ReadIndexedContext(context.Background(), file, cache, "alice/archive1", 9999, 3)
		if e != nil || len(r.Lines) != 3 || r.Lines[2].Content != "line 10001" || r.Lines[2].Line != 10001 || r.IndexCacheHit != (n == 1) {
			t.Fatalf("bad context %+v %v", r, e)
		}
	}
	r, e := ReadIndexedContext(context.Background(), file, cache, "bob/archive1", 10001, 1)
	if e != nil || r.IndexCacheHit {
		t.Fatalf("cross-domain reuse %+v %v", r, e)
	}
	if e = os.WriteFile(file, []byte("changed\n"), 0600); e != nil {
		t.Fatal(e)
	}
	r, e = ReadIndexedContext(context.Background(), file, cache, "alice/archive1", 1, 1)
	if e != nil || r.IndexCacheHit || r.Lines[0].Content != "changed" {
		t.Fatalf("stale context %+v %v", r, e)
	}
}
func TestIndexedContextBoundedAndCanceled(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "log")
	_ = os.WriteFile(file, []byte(strings.Repeat("x", 128<<10)+"\n"), 0600)
	r, e := ReadIndexedContext(context.Background(), file, filepath.Join(dir, "idx"), "scope", 1, 1)
	if e != nil || !r.Truncated || len(r.Lines[0].Content) != 64<<10 {
		t.Fatalf("unbounded context %+v %v", r, e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = ReadIndexedContext(ctx, file, filepath.Join(dir, "idx"), "another", 1, 1); e == nil {
		t.Fatal("canceled indexing accepted")
	}
}
