package worker

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractTarAndZipEnsureWorldReadableFiles(t *testing.T) {
	dir := t.TempDir()

	// 1. Build a .tar containing a file with mode 0600.
	tarPath := filepath.Join(dir, "restricted.tar")
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	content := []byte("2026-12-31 ERROR restricted tar log\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "logs/secret.log",
		Mode:     0600,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tarPath, tarBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	tarDest := filepath.Join(dir, "tar_out")
	if err := extractTar(tarPath, tarDest, nil); err != nil {
		t.Fatalf("extractTar failed: %v", err)
	}
	tarFile := filepath.Join(tarDest, "logs", "secret.log")
	if fi, err := os.Stat(tarFile); err != nil {
		t.Fatalf("stat tar extracted file failed: %v", err)
	} else if fi.Mode().Perm()&0444 != 0444 {
		t.Fatalf("expected tar extracted file world-readable (0444), got %#o", fi.Mode().Perm())
	}

	// 2. Build a .zip containing a file with mode 0600.
	zipPath := filepath.Join(dir, "restricted.zip")
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	hdr := &zip.FileHeader{Name: "logs/secret_zip.log", Method: zip.Deflate}
	hdr.SetMode(0600)
	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("2026-12-31 ERROR restricted zip log\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, zipBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	zipDest := filepath.Join(dir, "zip_out")
	if err := extractZip(zipPath, zipDest, nil); err != nil {
		t.Fatalf("extractZip failed: %v", err)
	}
	zipFile := filepath.Join(zipDest, "logs", "secret_zip.log")
	if fi, err := os.Stat(zipFile); err != nil {
		t.Fatalf("stat zip extracted file failed: %v", err)
	} else if fi.Mode().Perm()&0444 != 0444 {
		t.Fatalf("expected zip extracted file world-readable (0444), got %#o", fi.Mode().Perm())
	}
}

func buildTarGzBytes(t *testing.T, files map[string]struct {
	mode int64
	body []byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, f := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     f.mode,
			Size:     int64(len(f.body)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNestedArchiveRenameDirectoryIsWorldTraversable(t *testing.T) {
	dir := t.TempDir()

	// Inner archive has files under a directory name that does NOT match "collect_log-20261231154948",
	// triggering os.MkdirTemp + os.Rename(tmpDir, finalDest) in unpackNestedArchives.
	inner := buildTarGzBytes(t, map[string]struct {
		mode int64
		body []byte
	}{
		"inner_misc/mdc.log": {mode: 0600, body: []byte("mdc error line\n")},
	})

	outer := buildTarGzBytes(t, map[string]struct {
		mode int64
		body []byte
	}{
		"10.194.126.145/collect_log-20261231154948.tar.gz": {mode: 0600, body: inner},
	})
	outerPath := filepath.Join(dir, "outer.tar.gz")
	if err := os.WriteFile(outerPath, outer, 0644); err != nil {
		t.Fatal(err)
	}

	targetDir := filepath.Join(dir, "extracted")
	if _, _, err := ExtractArchive(outerPath, targetDir); err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	nestedDir := filepath.Join(targetDir, "10.194.126.145", "collect_log-20261231154948")
	fiDir, err := os.Stat(nestedDir)
	if err != nil {
		t.Fatalf("expected renamed nested directory %s to exist: %v", nestedDir, err)
	}
	if fiDir.Mode().Perm()&0555 != 0555 {
		t.Fatalf("expected nested dir world-traversable (0555), got %#o", fiDir.Mode().Perm())
	}

	nestedFile := filepath.Join(nestedDir, "inner_misc", "mdc.log")
	fiFile, err := os.Stat(nestedFile)
	if err != nil {
		t.Fatalf("expected nested file %s to exist: %v", nestedFile, err)
	}
	if fiFile.Mode().Perm()&0444 != 0444 {
		t.Fatalf("expected nested file world-readable (0444), got %#o", fiFile.Mode().Perm())
	}
}
