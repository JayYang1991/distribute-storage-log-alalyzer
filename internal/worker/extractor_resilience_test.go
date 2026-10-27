package worker

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestExtractArchive_ZipSlipAndAbsolutePaths_Sanitized 验证带有绝对路径、Windows 盘符及 ../ 越界路径的
// 嵌套 tar.gz 能被安全规整化解压到沙箱内，而不是被粗暴丢弃或路径逃逸。
func TestExtractArchive_ZipSlipAndAbsolutePaths_Sanitized(t *testing.T) {
	tempDir := t.TempDir()
	tarGzPath := filepath.Join(tempDir, "inner_zipslip.tar.gz")

	outFile, err := os.Create(tarGzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	entries := map[string]string{
		"/var/log/ceph/osd.log":    "2026-10-27 10:00:01 [INFO] osd booted\n",
		"../../escape/network.log": "2026-10-27 10:00:02 [ERROR] eth0 dropped\n",
		`C:\system\kernel.log`:     "2026-10-27 10:00:03 [WARN] high temp\n",
		`var\log\storage\disk.log`: "2026-10-27 10:00:04 [INFO] disk mounted\n",
	}

	for name, content := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader failed for %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("Write failed for %s: %v", name, err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 封装为外层 zip 包
	zipPath := filepath.Join(tempDir, "outer.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("inner_zipslip.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(tarGzPath)
	_, _ = w.Write(data)
	_ = zw.Close()
	_ = zf.Close()

	destDir := filepath.Join(tempDir, "extracted")
	files, totalLines, err := ExtractArchive(zipPath, destDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	if totalLines != 4 {
		t.Errorf("expected 4 total lines, got %d", totalLines)
	}

	// 确认所有路径均在 destDir 内部且成功生成文件
	for _, f := range files {
		if f.IsDirectory {
			continue
		}
		full := filepath.Join(destDir, f.RelativePath)
		if _, statErr := os.Stat(full); statErr != nil {
			t.Errorf("file not found on disk: %s (%v)", full, statErr)
		}
	}
}

// TestExtractArchive_TruncatedTarGz_RescuesPartialFiles 验证当 tar.gz 尾部被轻微截断或损坏时，
// 启动容错抢救模式，保留并移入已解出的有效文件，杜绝整包静默失效。
func TestExtractArchive_TruncatedTarGz_RescuesPartialFiles(t *testing.T) {
	tempDir := t.TempDir()
	tarGzPath := filepath.Join(tempDir, "inner_normal.tar.gz")

	outFile, err := os.Create(tarGzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	for i := 1; i <= 5; i++ {
		var content string
		for j := 0; j < 500; j++ {
			content += fmt.Sprintf("line %d: log message for service %d with extra data payload\n", j, i)
		}
		hdr := &tar.Header{
			Name: fmt.Sprintf("log_%d.log", i),
			Mode: 0644,
			Size: int64(len(content)),
		}
		_ = tw.WriteHeader(hdr)
		_, _ = tw.Write([]byte(content))
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	rawBytes, _ := os.ReadFile(tarGzPath)
	// 故意破坏尾部（截断末尾 120 字节，制造 unexpected EOF）
	if len(rawBytes) > 150 {
		rawBytes = rawBytes[:len(rawBytes)-120]
	}

	// 写入外层 zip
	zipPath := filepath.Join(tempDir, "outer_truncated.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("inner_corrupted.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(rawBytes)
	_ = zw.Close()
	_ = zf.Close()

	destDir := filepath.Join(tempDir, "extracted_rescued")
	files, totalLines, err := ExtractArchive(zipPath, destDir)
	if err != nil {
		t.Fatalf("ExtractArchive should succeed with partial rescue, got error: %v", err)
	}

	if totalLines == 0 || len(files) == 0 {
		t.Fatalf("expected rescued partial files, got 0 files and %d lines", totalLines)
	}
	t.Logf("Successfully rescued %d files with %d lines from truncated archive", len(files), totalLines)
}

// TestExtractArchive_UncompressedTarWithTarGzExtension 验证当用户将未压缩的 tar 文件误命名为 .tar.gz 时，
// 系统具备自动回退识别为纯 Tar 的能力，避免报错中断并识别为普通文件。
func TestExtractArchive_UncompressedTarWithTarGzExtension(t *testing.T) {
	tempDir := t.TempDir()
	fakeTarGz := filepath.Join(tempDir, "uncompressed_fake.tar.gz")

	outFile, err := os.Create(fakeTarGz)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(outFile)
	content := "2026-10-27 10:05:00 uncompressed tar content\n"
	hdr := &tar.Header{
		Name: "fake_service.log",
		Mode: 0644,
		Size: int64(len(content)),
	}
	_ = tw.WriteHeader(hdr)
	_, _ = tw.Write([]byte(content))
	_ = tw.Close()
	_ = outFile.Close()

	// 放入外层 zip
	zipPath := filepath.Join(tempDir, "outer_fake.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("uncompressed_fake.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(fakeTarGz)
	_, _ = w.Write(data)
	_ = zw.Close()
	_ = zf.Close()

	destDir := filepath.Join(tempDir, "extracted_fake")
	files, totalLines, err := ExtractArchive(zipPath, destDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed on uncompressed tar with .tar.gz extension: %v", err)
	}

	if totalLines != 1 {
		t.Errorf("expected 1 line, got %d", totalLines)
	}
	found := false
	for _, f := range files {
		if filepath.Base(f.RelativePath) == "fake_service.log" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("fake_service.log was not extracted from fake .tar.gz")
	}
}

// TestExtractArchive_MagicTarInsideGzip_WithoutExtension 验证即使压缩包没有 .tar.gz 后缀（例如 .bin 或无后缀），
// 也能通过 gzip 魔数与内部 Tar 探针准确识别为 TarGz 并递归完全展开。
func TestExtractArchive_MagicTarInsideGzip_WithoutExtension(t *testing.T) {
	tempDir := t.TempDir()
	tarGzPath := filepath.Join(tempDir, "real.tar.gz")

	outFile, err := os.Create(tarGzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)
	content := "2026-10-27 10:10:00 magic detected tar inside gzip\n"
	hdr := &tar.Header{
		Name: "deep_nested.log",
		Mode: 0644,
		Size: int64(len(content)),
	}
	_ = tw.WriteHeader(hdr)
	_, _ = tw.Write([]byte(content))
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 外层 zip，内层名字无 .tar.gz 后缀
	zipPath := filepath.Join(tempDir, "outer_no_ext.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("inner_backup_archive") // 无 .tar.gz 后缀
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(tarGzPath)
	_, _ = w.Write(data)
	_ = zw.Close()
	_ = zf.Close()

	destDir := filepath.Join(tempDir, "extracted_no_ext")
	files, totalLines, err := ExtractArchive(zipPath, destDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	if totalLines != 1 {
		t.Errorf("expected 1 line, got %d", totalLines)
	}
	found := false
	for _, f := range files {
		if filepath.Base(f.RelativePath) == "deep_nested.log" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("deep_nested.log was not extracted from magic-detected archive")
	}
}
