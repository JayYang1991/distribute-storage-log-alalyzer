package manager

import (
	"context"
	"dist-log-analyzer/internal/model"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestLargeLogSnapshotsBeyond500MiB(t *testing.T) {
	s, _ := diagnosisServer(t)
	root := t.TempDir()
	source := filepath.Join(root, "large.log")
	f, e := os.Create(source)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Truncate((512 << 20) + 20); e != nil {
		t.Fatal(e)
	}
	_, _ = f.WriteAt([]byte("critical tail event\n"), 512<<20)
	f.Close()
	a := &model.LogArchive{ID: "large-archive", ExtractPath: root}
	snapshot, hash, size, version, e := s.stageLargeLog(context.Background(), a, "large.log", "alice")
	if e != nil {
		t.Fatal(e)
	}
	if size != 512<<20+20 || len(hash) != 64 || version == "" {
		t.Fatalf("invalid snapshot %d %s", size, hash)
	}
	in, e := os.Open(snapshot)
	if e != nil {
		t.Fatal(e)
	}
	_, _ = in.Seek(512<<20, io.SeekStart)
	b, _ := io.ReadAll(in)
	in.Close()
	if string(b) != "critical tail event\n" {
		t.Fatalf("missing tail %q", b)
	}
	repeat, h, _, _, e := s.stageLargeLog(context.Background(), a, "large.log", "alice")
	if e != nil || repeat != snapshot || h != hash {
		t.Fatal("snapshot cache not reused", e)
	}
	if _, _, _, _, e = s.stageLargeLog(context.Background(), a, "../outside.log", "alice"); e == nil {
		t.Fatal("unsafe path accepted")
	}
}
