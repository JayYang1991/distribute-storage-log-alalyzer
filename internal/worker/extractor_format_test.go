package worker

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractArchive_PlainTar(t *testing.T) {
	tmpDir := t.TempDir()
	tarPath := filepath.Join(tmpDir, "sample.tar")
	extractDir := filepath.Join(tmpDir, "extracted_tar")

	// 1. 创建 sample.tar
	tarFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatalf("failed to create tar file: %v", err)
	}
	tw := tar.NewWriter(tarFile)

	fileData := []byte("2026-09-27 10:00:00 line 1\n2026-09-27 10:00:01 line 2\n2026-09-27 10:00:02 line 3\n")
	hdr := &tar.Header{
		Name: "test.log",
		Mode: 0644,
		Size: int64(len(fileData)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("failed to write tar header: %v", err)
	}
	if _, err := tw.Write(fileData); err != nil {
		t.Fatalf("failed to write tar content: %v", err)
	}
	tw.Close()
	tarFile.Close()

	// 2. 解包
	items, totalLines, err := ExtractArchive(tarPath, extractDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed on .tar: %v", err)
	}
	if totalLines != 3 {
		t.Errorf("expected 3 total lines, got %d", totalLines)
	}
	if len(items) == 0 {
		t.Fatalf("expected items > 0")
	}

	// 验证解出的文件
	extractedFile := filepath.Join(extractDir, "test.log")
	if _, err := os.Stat(extractedFile); os.IsNotExist(err) {
		t.Errorf("extracted file %s does not exist", extractedFile)
	}
}

func TestExtractArchive_ZipFormat(t *testing.T) {
	tmpDir := t.TempDir()
	zipPath := filepath.Join(tmpDir, "sample.zip")
	extractDir := filepath.Join(tmpDir, "extracted_zip")

	// 1. 创建 sample.zip
	zipFile, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("failed to create zip file: %v", err)
	}
	zw := zip.NewWriter(zipFile)

	fileData := []byte("log entry 1\nlog entry 2\n")
	w, err := zw.Create("app/server.log")
	if err != nil {
		t.Fatalf("failed to create entry in zip: %v", err)
	}
	if _, err := w.Write(fileData); err != nil {
		t.Fatalf("failed to write zip entry content: %v", err)
	}
	zw.Close()
	zipFile.Close()

	// 2. 解包
	items, totalLines, err := ExtractArchive(zipPath, extractDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed on .zip: %v", err)
	}
	if totalLines != 2 {
		t.Errorf("expected 2 total lines, got %d", totalLines)
	}
	if len(items) == 0 {
		t.Fatalf("expected items > 0")
	}

	// 验证解出的文件
	extractedFile := filepath.Join(extractDir, "app", "server.log")
	if _, err := os.Stat(extractedFile); os.IsNotExist(err) {
		t.Errorf("extracted file %s does not exist", extractedFile)
	}
}

func TestExtractArchive_SingleTextCopy(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "plain.log")
	extractDir := filepath.Join(tmpDir, "extracted_plain")

	logData := []byte("line A\nline B\nline C\nline D\n")
	if err := os.WriteFile(logPath, logData, 0644); err != nil {
		t.Fatalf("failed to write plain log: %v", err)
	}

	// 解压（纯文本直接拷贝）
	items, totalLines, err := ExtractArchive(logPath, extractDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed on plain file: %v", err)
	}
	if totalLines != 4 {
		t.Errorf("expected 4 total lines, got %d", totalLines)
	}
	if len(items) == 0 {
		t.Fatalf("expected items > 0")
	}

	extractedFile := filepath.Join(extractDir, "plain.log")
	if _, err := os.Stat(extractedFile); os.IsNotExist(err) {
		t.Errorf("extracted file %s does not exist", extractedFile)
	}
}

// 确保 bzip2 基础库可用性
func TestBzip2ReaderAvailability(t *testing.T) {
	// 验证 bzip2.NewReader 接口可用
	var _ = bzip2.NewReader
}
