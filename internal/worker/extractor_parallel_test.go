package worker

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/klauspost/pgzip"
)

// TestDetermineExtractConcurrency 验证并发度自适应探测及环境变量覆盖能力
func TestDetermineExtractConcurrency(t *testing.T) {
	origEnv := os.Getenv("EXTRACT_WORKERS")
	defer func() {
		if origEnv != "" {
			_ = os.Setenv("EXTRACT_WORKERS", origEnv)
		} else {
			_ = os.Unsetenv("EXTRACT_WORKERS")
		}
	}()

	// 1. 默认自适应模式
	_ = os.Unsetenv("EXTRACT_WORKERS")
	c := determineExtractConcurrency()
	cpus := runtime.GOMAXPROCS(0)
	expected := cpus
	if cpus > 4 {
		expected = cpus - 2
		if expected > 64 {
			expected = 64
		}
	}
	if c != expected {
		t.Fatalf("expected concurrency %d for %d CPUs, got %d", expected, cpus, c)
	}

	// 2. 环境变量显式配置 (例如 48 核生产环境配置 46)
	_ = os.Setenv("EXTRACT_WORKERS", "46")
	c = determineExtractConcurrency()
	if c != 46 {
		t.Fatalf("expected concurrency 46 from env, got %d", c)
	}

	// 3. 环境变量超大值 (允许最高 128)
	_ = os.Setenv("EXTRACT_WORKERS", "96")
	c = determineExtractConcurrency()
	if c != 96 {
		t.Fatalf("expected concurrency 96 from env, got %d", c)
	}

	// 4. 环境变量超过 128 时被截断至 128
	_ = os.Setenv("EXTRACT_WORKERS", "200")
	c = determineExtractConcurrency()
	if c != 128 {
		t.Fatalf("expected concurrency capped at 128, got %d", c)
	}

	// 5. 环境变量无效时优雅回退
	_ = os.Setenv("EXTRACT_WORKERS", "invalid-number")
	c = determineExtractConcurrency()
	if c != expected {
		t.Fatalf("expected fallback concurrency %d, got %d", expected, c)
	}
}

// createParallelSampleTarGz 生成测试用 .tar.gz 字节切片
func createParallelSampleTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := pgzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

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
			t.Fatalf("failed to write tar body: %v", err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}
	return buf.Bytes()
}

// createParallelSampleZip 生成测试用 .zip 字节切片
func createParallelSampleZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("failed to create zip entry: %v", err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("failed to write zip entry: %v", err)
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("failed to close zip writer: %v", err)
	}
	return buf.Bytes()
}

// createParallelSampleZst 生成测试用 .zst 压缩字节
func createParallelSampleZst(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatalf("failed to create zstd writer: %v", err)
	}
	if _, err := zw.Write([]byte(content)); err != nil {
		t.Fatalf("failed to write zstd data: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("failed to close zstd writer: %v", err)
	}
	return buf.Bytes()
}

// TestExtractArchive_ParallelNested_DataIntegrity 验证多层嵌套子压缩包高并发解压的数据完整性与目录晋升正确性
func TestExtractArchive_ParallelNested_DataIntegrity(t *testing.T) {
	tmpDir := t.TempDir()
	topTarPath := filepath.Join(tmpDir, "top_bundle.tar")

	// 构建包含 20 个子压缩包的多层分布式日志树 (覆盖 ceph / hdfs / oceanstor 节点结构)
	tarFiles := make(map[string][]byte)
	expectedLines := make(map[string]int)
	var expectedTotalLines int64

	for i := 0; i < 10; i++ {
		// 生成 10 个 osd 节点的 tar.gz 包
		osdLogName := fmt.Sprintf("ceph-osd.%d.log", i)
		logLines := ""
		for l := 1; l <= 50; l++ {
			logLines += fmt.Sprintf("2024-01-01 12:00:%02d [INF] osd.%d tick=%d status=OK\n", l%60, i, l)
		}
		expectedLines[osdLogName] = 50
		expectedTotalLines += 50

		subTarGz := createParallelSampleTarGz(t, map[string]string{
			osdLogName: logLines,
		})
		tarFiles[fmt.Sprintf("nodes/node-%d/osd_logs.tar.gz", i)] = subTarGz
	}

	for i := 0; i < 5; i++ {
		// 生成 5 个 mon 节点的 zip 包
		monLogName := fmt.Sprintf("ceph-mon.%d.log", i)
		logLines := ""
		for l := 1; l <= 30; l++ {
			logLines += fmt.Sprintf("2024-01-01 12:00:%02d [INF] mon.%d quorum status=ACTIVE seq=%d\n", l%60, i, l)
		}
		expectedLines[monLogName] = 30
		expectedTotalLines += 30

		subZip := createParallelSampleZip(t, map[string]string{
			monLogName: logLines,
		})
		tarFiles[fmt.Sprintf("nodes/node-%d/mon_logs.zip", i)] = subZip
	}

	for i := 0; i < 5; i++ {
		// 生成 5 个 zst 单文件压缩日志
		mgrLogName := fmt.Sprintf("ceph-mgr.%d.log", i)
		logLines := ""
		for l := 1; l <= 40; l++ {
			logLines += fmt.Sprintf("2024-01-01 12:00:%02d [INF] mgr.%d stats collected seq=%d\n", l%60, i, l)
		}
		expectedLines[mgrLogName] = 40
		expectedTotalLines += 40

		subZst := createParallelSampleZst(t, logLines)
		tarFiles[fmt.Sprintf("nodes/node-%d/ceph-mgr.%d.log.zst", i, i)] = subZst
	}

	// 写入顶级顶层 tar 包
	f, err := os.Create(topTarPath)
	if err != nil {
		t.Fatalf("failed to create top tar: %v", err)
	}
	tw := tar.NewWriter(f)
	for name, data := range tarFiles {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write top tar header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("failed to write top tar content: %v", err)
		}
	}
	_ = tw.Close()
	_ = f.Close()

	// 模拟 48 核生产配置
	_ = os.Setenv("EXTRACT_WORKERS", "32")
	defer os.Unsetenv("EXTRACT_WORKERS")

	destDir := filepath.Join(tmpDir, "extracted")
	fileItems, totalLines, err := ExtractArchive(topTarPath, destDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	if totalLines != expectedTotalLines {
		t.Fatalf("expected total lines %d, got %d", expectedTotalLines, totalLines)
	}

	// 校验所有解压出来的日志文件及其行数
	foundLogs := 0
	itemMap := make(map[string]int64)
	for _, item := range fileItems {
		itemMap[filepath.Base(item.RelativePath)] = item.LineCount
	}

	for baseName, exp := range expectedLines {
		count, ok := itemMap[baseName]
		if !ok {
			t.Errorf("missing log file %s in extracted items", baseName)
			continue
		}
		if count != int64(exp) {
			t.Errorf("file %s expected %d lines, got %d", baseName, exp, count)
		}
		foundLogs++
	}

	if foundLogs != len(expectedLines) {
		t.Fatalf("expected to find %d logs, found %d", len(expectedLines), foundLogs)
	}
}

// TestExtractArchive_ParallelConsolidation_OrderIntegrity 验证轮转日志多线程并发整合的时序与完整性
func TestExtractArchive_ParallelConsolidation_OrderIntegrity(t *testing.T) {
	tmpDir := t.TempDir()

	// 构建多个服务的滚动日志 (service-0 到 service-7)
	// 每个服务有 active log, log.1, log.2, log.20231231-100000
	totalServices := 8
	linesPerPart := 10

	for s := 0; s < totalServices; s++ {
		svcDir := filepath.Join(tmpDir, fmt.Sprintf("service-%d", s))
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}

		// 最老的数据: 2023-12-31 (app.log.20231231-100000)
		oldPath := filepath.Join(svcDir, "app.log.20231231-100000")
		var oldContent string
		for l := 0; l < linesPerPart; l++ {
			oldContent += fmt.Sprintf("2023-12-31 10:00:%02d [INF] svc=%d old-archive seq=%d\n", l, s, l)
		}
		if err := os.WriteFile(oldPath, []byte(oldContent), 0644); err != nil {
			t.Fatalf("write old failed: %v", err)
		}

		// 次老的数据: log.2
		part2Path := filepath.Join(svcDir, "app.log.2")
		var part2Content string
		for l := 0; l < linesPerPart; l++ {
			part2Content += fmt.Sprintf("2024-01-01 08:00:%02d [INF] svc=%d part-2 seq=%d\n", l, s, l)
		}
		if err := os.WriteFile(part2Path, []byte(part2Content), 0644); err != nil {
			t.Fatalf("write part2 failed: %v", err)
		}

		// 较新的数据: log.1
		part1Path := filepath.Join(svcDir, "app.log.1")
		var part1Content string
		for l := 0; l < linesPerPart; l++ {
			part1Content += fmt.Sprintf("2024-01-01 09:00:%02d [INF] svc=%d part-1 seq=%d\n", l, s, l)
		}
		if err := os.WriteFile(part1Path, []byte(part1Content), 0644); err != nil {
			t.Fatalf("write part1 failed: %v", err)
		}

		// 活跃日志: app.log
		activePath := filepath.Join(svcDir, "app.log")
		var activeContent string
		for l := 0; l < linesPerPart; l++ {
			activeContent += fmt.Sprintf("2024-01-01 10:00:%02d [INF] svc=%d active seq=%d\n", l, s, l)
		}
		if err := os.WriteFile(activePath, []byte(activeContent), 0644); err != nil {
			t.Fatalf("write active failed: %v", err)
		}
	}

	// 环境变量设置高并发
	_ = os.Setenv("EXTRACT_WORKERS", "16")
	defer os.Unsetenv("EXTRACT_WORKERS")

	lineMap := make(map[string]int64)
	consolidateRotatedLogsRecursivelyWithLogger(tmpDir, lineMap, nil)

	// 验证所有服务合并后的 app.log 严格时序
	for s := 0; s < totalServices; s++ {
		mergedPath := filepath.Join(tmpDir, fmt.Sprintf("service-%d", s), "app.log")
		data, err := os.ReadFile(mergedPath)
		if err != nil {
			t.Fatalf("failed to read merged file %s: %v", mergedPath, err)
		}

		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		expectedTotalLines := linesPerPart * 4
		if len(lines) != expectedTotalLines {
			t.Fatalf("svc=%d expected %d lines, got %d", s, expectedTotalLines, len(lines))
		}

		// 验证严格单调递增时间戳
		var prevTime string
		for idx, line := range lines {
			if len(line) < 19 {
				t.Fatalf("line too short: %q", line)
			}
			currTime := line[:19]
			if prevTime != "" && currTime < prevTime {
				t.Fatalf("svc=%d line %d timestamp disorder: prev=%q, curr=%q, line=%q", s, idx, prevTime, currTime, line)
			}
			prevTime = currTime
		}
	}
}
