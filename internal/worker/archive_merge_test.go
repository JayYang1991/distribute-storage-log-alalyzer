package worker

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createMergeTestTarGz(t *testing.T, targetPath string, files map[string]string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(targetPath), 0755)
	f, err := os.Create(targetPath)
	if err != nil {
		t.Fatalf("failed to create tar.gz: %v", err)
	}
	defer f.Close()

	gw := gzip.NewWriter(f)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()

	for name, content := range files {
		data := []byte(content)
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write tar header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("failed to write tar data: %v", err)
		}
	}
}

func createMergeTestZip(t *testing.T, targetPath string, files map[string]string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(targetPath), 0755)
	f, err := os.Create(targetPath)
	if err != nil {
		t.Fatalf("failed to create zip: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	defer zw.Close()

	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("failed to create zip entry: %v", err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("failed to write zip content: %v", err)
		}
	}
}

func TestMergeArchives_TarGz(t *testing.T) {
	tempDir := t.TempDir()

	arc1 := filepath.Join(tempDir, "archive1.tar.gz")
	createMergeTestTarGz(t, arc1, map[string]string{
		"node1/app.log": "node1 log content\n",
		"common.conf":   "setting=1\n",
	})

	arc2 := filepath.Join(tempDir, "archive2.tar.gz")
	createMergeTestTarGz(t, arc2, map[string]string{
		"node2/app.log": "node2 log content\n",
		"common.conf":   "setting=2\n", // Conflict with arc1
	})

	merged := filepath.Join(tempDir, "merged_output.tar.gz")
	err := MergeArchives([]string{arc1, arc2}, merged)
	if err != nil {
		t.Fatalf("MergeArchives failed: %v", err)
	}

	// Verify merged archive by extracting it
	extractDir := filepath.Join(tempDir, "extracted")
	err = ExtractOneArchive(merged, extractDir)
	if err != nil {
		t.Fatalf("ExtractOneArchive failed on merged archive: %v", err)
	}

	// node1/app.log should exist
	node1Log := filepath.Join(extractDir, "node1", "app.log")
	if data, err := os.ReadFile(node1Log); err != nil || string(data) != "node1 log content\n" {
		t.Errorf("node1/app.log missing or content mismatch: %v, content=%s", err, string(data))
	}

	// node2/app.log should exist
	node2Log := filepath.Join(extractDir, "node2", "app.log")
	if data, err := os.ReadFile(node2Log); err != nil || string(data) != "node2 log content\n" {
		t.Errorf("node2/app.log missing or content mismatch: %v, content=%s", err, string(data))
	}

	// common.conf and disambiguated common_archive2.conf should both exist!
	common1 := filepath.Join(extractDir, "common.conf")
	if data, err := os.ReadFile(common1); err != nil || string(data) != "setting=1\n" {
		t.Errorf("common.conf missing or mismatch: %v, content=%s", err, string(data))
	}

	common2 := filepath.Join(extractDir, "common_archive2.conf")
	if data, err := os.ReadFile(common2); err != nil || string(data) != "setting=2\n" {
		t.Errorf("disambiguated common_archive2.conf missing or mismatch: %v, content=%s", err, string(data))
	}
}

func TestMergeArchives_Zip(t *testing.T) {
	tempDir := t.TempDir()

	arc1 := filepath.Join(tempDir, "bundle1.zip")
	createMergeTestZip(t, arc1, map[string]string{
		"syslog.log": "syslog line 1\n",
	})

	arc2 := filepath.Join(tempDir, "bundle2.zip")
	createMergeTestZip(t, arc2, map[string]string{
		"dmesg.log": "dmesg line 1\n",
	})

	merged := filepath.Join(tempDir, "bundle1.zip")
	err := MergeArchives([]string{arc1, arc2}, merged)
	if err != nil {
		t.Fatalf("MergeArchives failed: %v", err)
	}

	extractDir := filepath.Join(tempDir, "extracted_zip")
	err = ExtractOneArchive(merged, extractDir)
	if err != nil {
		t.Fatalf("ExtractOneArchive failed on merged zip: %v", err)
	}

	if data, err := os.ReadFile(filepath.Join(extractDir, "syslog.log")); err != nil || !strings.Contains(string(data), "syslog line 1") {
		t.Errorf("syslog.log missing or content mismatch: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(extractDir, "dmesg.log")); err != nil || !strings.Contains(string(data), "dmesg line 1") {
		t.Errorf("dmesg.log missing or content mismatch: %v", err)
	}
}

func TestMergeArchives_MixedFormats(t *testing.T) {
	tempDir := t.TempDir()

	arcTarGz := filepath.Join(tempDir, "part1.tar.gz")
	createMergeTestTarGz(t, arcTarGz, map[string]string{
		"kernel.log": "kernel panic info\n",
	})

	arcZip := filepath.Join(tempDir, "part2.zip")
	createMergeTestZip(t, arcZip, map[string]string{
		"user.log": "user service info\n",
	})

	// Name merged archive after the first file (part1.tar.gz)
	merged := filepath.Join(tempDir, "part1.tar.gz")
	err := MergeArchives([]string{arcTarGz, arcZip}, merged)
	if err != nil {
		t.Fatalf("MergeArchives failed for mixed formats: %v", err)
	}

	extractDir := filepath.Join(tempDir, "extracted_mixed")
	err = ExtractOneArchive(merged, extractDir)
	if err != nil {
		t.Fatalf("ExtractOneArchive failed on merged mixed archive: %v", err)
	}

	if _, err := os.Stat(filepath.Join(extractDir, "kernel.log")); err != nil {
		t.Errorf("kernel.log not found in extracted output: %v", err)
	}
	if _, err := os.Stat(filepath.Join(extractDir, "user.log")); err != nil {
		t.Errorf("user.log not found in extracted output: %v", err)
	}
}
