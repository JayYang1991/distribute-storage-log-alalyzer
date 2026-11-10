package diagnosisclient

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDownloaderBundle(t *testing.T) {
	file1Content := []byte("2026-11-10 12:00:00 [ERROR] disk full\n")
	file2Content := []byte("2026-11-10 12:00:01 [WARN] node rebooting\n")
	h1 := sha256.Sum256(file1Content)
	h2 := sha256.Sum256(file2Content)
	hash1 := hex.EncodeToString(h1[:])
	hash2 := hex.EncodeToString(h2[:])

	mat1 := model.MaterializationManifest{
		SchemaVersion:     2,
		MaterializationID: "mat-bundle-01",
		FileID:            "storage/osd.1.log",
		ContentSHA256:     hash1,
		ContentSize:       int64(len(file1Content)),
		LocalRelativePath: "inputs/mat-bundle-01/osd.1.log",
		Complete:          true,
	}
	mat2 := model.MaterializationManifest{
		SchemaVersion:     2,
		MaterializationID: "mat-bundle-02",
		FileID:            "storage/osd.2.log",
		ContentSHA256:     hash2,
		ContentSize:       int64(len(file2Content)),
		LocalRelativePath: "inputs/mat-bundle-02/osd.2.log",
		Complete:          true,
	}

	bundleManifest := model.MaterializationBundleManifest{
		SchemaVersion: 1,
		JobID:         "job-bundle-test",
		RunID:         "run-bundle-test",
		Component:     "storage",
		TotalFiles:    2,
		TotalBytes:    int64(len(file1Content) + len(file2Content)),
		Entries:       []model.MaterializationManifest{mat1, mat2},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/materializations/bundle" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		gw := gzip.NewWriter(w)
		tw := tar.NewWriter(gw)

		// File 1
		hdr1 := &tar.Header{
			Name:     mat1.LocalRelativePath,
			Mode:     0400,
			Size:     int64(len(file1Content)),
			ModTime:  time.Now(),
			Typeflag: tar.TypeReg,
		}
		_ = tw.WriteHeader(hdr1)
		_, _ = tw.Write(file1Content)

		// File 2
		hdr2 := &tar.Header{
			Name:     mat2.LocalRelativePath,
			Mode:     0400,
			Size:     int64(len(file2Content)),
			ModTime:  time.Now(),
			Typeflag: tar.TypeReg,
		}
		_ = tw.WriteHeader(hdr2)
		_, _ = tw.Write(file2Content)

		// Manifest
		mBytes, _ := json.Marshal(bundleManifest)
		hdrM := &tar.Header{
			Name:     "bundle-manifest.json",
			Mode:     0600,
			Size:     int64(len(mBytes)),
			ModTime:  time.Now(),
			Typeflag: tar.TypeReg,
		}
		_ = tw.WriteHeader(hdrM)
		_, _ = tw.Write(mBytes)

		_ = tw.Close()
		_ = gw.Close()
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
	}

	baseDir := t.TempDir()
	ws, err := NewTaskWorkspace(baseDir, "rt-1", "job-bundle-test", "issue-1", "run-bundle-test")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	downloader := NewDownloader(client)
	req := model.MaterializationBundleRequest{
		JobID:         "job-bundle-test",
		RunID:         "run-bundle-test",
		Component:     "storage",
		Files:         []string{"storage/osd.1.log", "storage/osd.2.log"},
		MaxTotalBytes: 10 << 20,
	}

	manifest, err := downloader.DownloadBundle(context.Background(), ws, req)
	if err != nil {
		t.Fatalf("DownloadBundle failed: %v", err)
	}
	if manifest == nil || len(manifest.Entries) != 2 {
		t.Fatalf("expected 2 entries in manifest, got: %v", manifest)
	}

	// Verify target files exist and content matches
	target1 := filepath.Join(ws.RootDir, mat1.LocalRelativePath)
	b1, err := os.ReadFile(target1)
	if err != nil || string(b1) != string(file1Content) {
		t.Fatalf("target1 mismatch or read error: %v", err)
	}

	target2 := filepath.Join(ws.RootDir, mat2.LocalRelativePath)
	b2, err := os.ReadFile(target2)
	if err != nil || string(b2) != string(file2Content) {
		t.Fatalf("target2 mismatch or read error: %v", err)
	}

	// Verify manifests are written
	m1File := filepath.Join(ws.ManifestsDir, mat1.MaterializationID+".json")
	if _, err := os.Stat(m1File); err != nil {
		t.Fatalf("manifest 1 file missing: %v", err)
	}
	m2File := filepath.Join(ws.ManifestsDir, mat2.MaterializationID+".json")
	if _, err := os.Stat(m2File); err != nil {
		t.Fatalf("manifest 2 file missing: %v", err)
	}
}

func TestDownloaderBundleFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
	}

	baseDir := t.TempDir()
	ws, _ := NewTaskWorkspace(baseDir, "rt-1", "job-1", "issue-1", "run-1")
	downloader := NewDownloader(client)

	_, err := downloader.DownloadBundle(context.Background(), ws, model.MaterializationBundleRequest{
		JobID: "job-1",
		RunID: "run-1",
	})
	if err == nil || err.Error() != "bundle_not_supported" {
		t.Fatalf("expected bundle_not_supported error, got: %v", err)
	}
}
