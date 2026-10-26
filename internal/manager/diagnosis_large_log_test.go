package manager

import (
	"context"
	"dist-log-analyzer/internal/logdata"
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

func TestTimeWindowSnapshotRestoresPhysicalMap(t *testing.T) {
	s, _ := diagnosisServer(t)
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "log"), []byte("2026-10-26 10:00:00 first\n2026-10-26 11:00:00 outside\n2026-10-26 10:00:01 last\n"), 0600)
	a := &model.LogArchive{ID: "slice-archive", ExtractPath: root}
	if e := s.store.SaveArchive(a); e != nil {
		t.Fatal(e)
	}
	src, _, _, version, e := s.stageLargeLog(context.Background(), a, "log", "alice")
	if e != nil {
		t.Fatal(e)
	}
	dst := s.materializationDataPath("mat-slice")
	sel := model.MaterializationSelection{Kind: "time_window", StartTime: "2026-10-26T10:00:00Z", EndTime: "2026-10-26T10:00:01Z"}
	_, hash, size, e := logdata.MaterializeTimeWindow(context.Background(), src, dst+".matches", dst, logdata.ScanOptions{StartTime: sel.StartTime, EndTime: sel.EndTime})
	if e != nil {
		t.Fatal(e)
	}
	original, _ := os.ReadFile(dst + ".map")
	_ = os.Remove(dst + ".map")
	rec := &model.MaterializationRecord{Manifest: model.MaterializationManifest{MaterializationID: "mat-slice", SourceRelativePath: "log", SourceVersion: version, ContentSHA256: hash, ContentSize: size, Selection: sel}}
	_, e = s.ensureMaterializationSnapshot(context.Background(), &model.DiagnosisJob{ArchiveID: a.ID, Owner: "alice"}, rec)
	if e != nil {
		t.Fatal(e)
	}
	restored, e := os.ReadFile(dst + ".map")
	if e != nil || string(restored) != string(original) {
		t.Fatalf("physical map not restored %v", e)
	}
}
