package worker

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createAppendTestTarGz(t *testing.T, dest string, files map[string]string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatalf("create tar.gz failed: %v", err)
	}
	defer f.Close()
	gw := gzip.NewWriter(f)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()

	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body %s: %v", name, err)
		}
	}
}

func TestAppendArchivesToExtracted_DisambiguationAndIndexCleanup(t *testing.T) {
	tmp := t.TempDir()
	origArc := filepath.Join(tmp, "node1.tar.gz")
	appendArc := filepath.Join(tmp, "node2.tar.gz")
	extractDir := filepath.Join(tmp, "extracted")

	createAppendTestTarGz(t, origArc, map[string]string{
		"osd.log":   "line1\nline2\n",
		"untouch.log": "keep me\n",
	})
	if _, _, _, err := ExtractArchiveWithCustomRulesAndLogger(origArc, extractDir, nil, nil); err != nil {
		t.Fatalf("initial extract failed: %v", err)
	}

	// 模拟已存在伴生索引文件 .lidx / .bidx
	untouchIdx := filepath.Join(extractDir, "untouch.log.lidx")
	if err := os.WriteFile(untouchIdx, []byte("cached-lidx"), 0644); err != nil {
		t.Fatalf("write untouch idx: %v", err)
	}

	createAppendTestTarGz(t, appendArc, map[string]string{
		"osd.log":     "node2-osd-line\n",
		"mon.log":     "mon-line-1\nmon-line-2\n",
	})

	res, err := AppendArchivesToExtracted(extractDir, []string{appendArc}, nil, nil)
	if err != nil {
		t.Fatalf("AppendArchivesToExtracted failed: %v", err)
	}

	// 未修改文件的 .lidx 应保留，且不应出现在 AllFiles 文件树中
	if _, err := os.Stat(untouchIdx); err != nil {
		t.Errorf("expected untouched file .lidx to remain intact: %v", err)
	}

	foundPaths := make(map[string]bool)
	for _, f := range res.AllFiles {
		if strings.HasSuffix(f.RelativePath, ".lidx") || strings.HasSuffix(f.RelativePath, ".bidx") {
			t.Errorf("internal index file leaked into AllFiles: %s", f.RelativePath)
		}
		if !f.IsDirectory {
			foundPaths[f.RelativePath] = true
		}
	}

	if !foundPaths["osd.log"] || !foundPaths["untouch.log"] || !foundPaths["mon.log"] {
		t.Fatalf("missing expected files in AllFiles: %v", foundPaths)
	}
	if res.AddedFiles < 2 {
		t.Fatalf("expected at least 2 added files (mon.log + disambiguated osd.log), got %d", res.AddedFiles)
	}
	if res.TotalLines < 6 {
		t.Fatalf("expected total lines >= 6, got %d", res.TotalLines)
	}
}

func TestRepackRawArchive_MergesIntoOriginal(t *testing.T) {
	tmp := t.TempDir()
	origArc := filepath.Join(tmp, "cluster.tar.gz")
	appendArc := filepath.Join(tmp, "extra.tar.gz")

	createAppendTestTarGz(t, origArc, map[string]string{"a.log": "hello a\n"})
	createAppendTestTarGz(t, appendArc, map[string]string{"b.log": "hello b\n"})

	newSize, err := RepackRawArchive(origArc, []string{appendArc})
	if err != nil {
		t.Fatalf("RepackRawArchive failed: %v", err)
	}
	if newSize <= 0 {
		t.Fatalf("expected positive repacked archive size, got %d", newSize)
	}

	verifyDir := filepath.Join(tmp, "verify")
	files, _, _, err := ExtractArchiveWithCustomRulesAndLogger(origArc, verifyDir, nil, nil)
	if err != nil {
		t.Fatalf("extract repacked archive failed: %v", err)
	}
	names := make(map[string]bool)
	for _, f := range files {
		if !f.IsDirectory {
			names[f.RelativePath] = true
		}
	}
	if !names["a.log"] || !names["b.log"] {
		t.Fatalf("repacked archive missing expected entries, got %v", names)
	}
}

func TestAppendArchivesToExtracted_RotatedMergeInvalidatesStaleIndex(t *testing.T) {
	tmp := t.TempDir()
	origArc := filepath.Join(tmp, "osd_part1.tar.gz")
	appendArc := filepath.Join(tmp, "osd_part2.tar.gz")
	extractDir := filepath.Join(tmp, "extracted")

	createAppendTestTarGz(t, origArc, map[string]string{
		"osd.log": "2026-11-26 10:00:02 [INFO] latest\n",
	})
	if _, _, _, err := ExtractArchiveWithCustomRulesAndLogger(origArc, extractDir, nil, nil); err != nil {
		t.Fatalf("initial extract failed: %v", err)
	}

	targetLog := filepath.Join(extractDir, "osd.log")
	staleLidx := targetLog + ".lidx"
	staleBidx := targetLog + ".bidx"
	_ = os.WriteFile(staleLidx, []byte("stale-lidx"), 0644)
	_ = os.WriteFile(staleBidx, []byte("stale-bidx"), 0644)

	createAppendTestTarGz(t, appendArc, map[string]string{
		"osd.log.1": "2026-11-26 10:00:01 [INFO] older\n",
	})

	res, err := AppendArchivesToExtracted(extractDir, []string{appendArc}, nil, nil)
	if err != nil {
		t.Fatalf("AppendArchivesToExtracted rotated failed: %v", err)
	}

	if _, err := os.Stat(staleLidx); !os.IsNotExist(err) {
		t.Errorf("expected stale .lidx to be removed after rotated merge, stat err=%v", err)
	}
	if _, err := os.Stat(staleBidx); !os.IsNotExist(err) {
		t.Errorf("expected stale .bidx to be removed after rotated merge, stat err=%v", err)
	}

	foundChanged := false
	for _, p := range res.ChangedPaths {
		if p == targetLog {
			foundChanged = true
			break
		}
	}
	if !foundChanged {
		t.Errorf("expected %s in ChangedPaths for index warmup, got %v", targetLog, res.ChangedPaths)
	}
}
