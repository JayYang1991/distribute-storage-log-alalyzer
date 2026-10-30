package worker

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"

	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

func createSampleTarGz(tb testing.TB, archivePath string, fileCount, linesPerFile int) int64 {
	tb.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		tb.Fatalf("创建归档包失败: %v", err)
	}
	defer outFile.Close()

	gw := gzip.NewWriter(outFile)
	defer gw.Close()

	tw := tar.NewWriter(gw)
	defer tw.Close()

	var expectedTotalLines int64

	for i := 0; i < fileCount; i++ {
		fileName := fmt.Sprintf("service-%d/access.log", i)
		content := ""
		for j := 1; j <= linesPerFile; j++ {
			content += fmt.Sprintf("2026-09-09 10:00:%02d [INFO] file=%d line=%d req_id=abcdefg-12345\n", j%60, i, j)
		}
		expectedTotalLines += int64(linesPerFile)

		hdr := &tar.Header{
			Name: fileName,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			tb.Fatalf("写入 tar 头失败: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			tb.Fatalf("写入 tar 内容失败: %v", err)
		}
	}

	return expectedTotalLines
}

func TestExtractArchiveLineCount(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "test_logs.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	expectedLines := createSampleTarGz(t, archivePath, 5, 200)

	fileList, totalLines, err := ExtractArchive(archivePath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive 失败: %v", err)
	}

	if totalLines != expectedLines {
		t.Fatalf("预期总行数 %d，实际为 %d", expectedLines, totalLines)
	}

	for _, item := range fileList {
		if !item.IsDirectory {
			if item.LineCount != 200 {
				t.Errorf("文件 %s 预期行数 200，实际: %d", item.RelativePath, item.LineCount)
			}
		}
	}
	t.Logf("解压与行数流式统计成功，文件项: %d，总行数: %d", len(fileList), totalLines)
}

func TestExtract7zArchive(t *testing.T) {
	sample7z := "../../testdata/sample.7z"
	if _, err := os.Stat(sample7z); os.IsNotExist(err) {
		t.Skip("跳过 7z 测试：未找到 sample.7z")
	}

	tempDir, err := os.MkdirTemp("", "extractor_7z_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	fileList, totalLines, err := ExtractArchive(sample7z, tempDir)
	if err != nil {
		t.Fatalf("ExtractArchive(.7z) 失败: %v", err)
	}

	if len(fileList) == 0 {
		t.Fatalf("预期 7z 内有解压文件，实际为空")
	}
	t.Logf("7z 解压成功，文件数: %d, 总行数: %d", len(fileList), totalLines)
	for _, f := range fileList {
		t.Logf("  - %s (dir=%v, lines=%d, size=%d)", f.RelativePath, f.IsDirectory, f.LineCount, f.Size)
	}
}

func TestExtractNestedArchive(t *testing.T) {
	nestedArchive := "../../testdata/nested_outer.tar.gz"
	if _, err := os.Stat(nestedArchive); os.IsNotExist(err) {
		t.Skip("跳过多层嵌套测试：未找到 nested_outer.tar.gz")
	}

	tempDir, err := os.MkdirTemp("", "extractor_nested_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	fileList, totalLines, err := ExtractArchive(nestedArchive, tempDir)
	if err != nil {
		t.Fatalf("ExtractArchive 多层嵌套解压失败: %v", err)
	}

	fileMap := make(map[string]*model.LogFileItem)
	for _, f := range fileList {
		fileMap[f.RelativePath] = f
		t.Logf("解压结果项: %s (dir=%v, lines=%d)", f.RelativePath, f.IsDirectory, f.LineCount)
	}

	// 1. 验证 outer 文件
	if _, ok := fileMap["info.txt"]; !ok {
		t.Errorf("缺少顶级文件 info.txt")
	}

	// 2. 验证单文件 gzip 自动解开
	if _, ok := fileMap["syslog.1"]; !ok {
		t.Errorf("缺少自动解压后的 syslog.1 (应从 syslog.1.gz 展开)")
	}
	if _, ok := fileMap["syslog.1.gz"]; ok {
		t.Errorf("原始 syslog.1.gz 应已清理，但仍存在")
	}

	// 3. 验证嵌套的 7z 自动解压
	hasNodeA := false
	for rel := range fileMap {
		if strings.Contains(rel, "node_a") || strings.Contains(rel, "syslog.log") {
			hasNodeA = true
			break
		}
	}
	if !hasNodeA {
		t.Errorf("嵌套 node_a.7z 未成功递归解压")
	}
	if _, ok := fileMap["node_a.7z"]; ok {
		t.Errorf("原始 node_a.7z 应已清理，但仍存在")
	}

	// 4. 验证嵌套 zip 及其内部 gz 自动递归解压
	hasDaemon := false
	for rel := range fileMap {
		if strings.Contains(rel, "daemon.log") {
			hasDaemon = true
			break
		}
	}
	if !hasDaemon {
		t.Errorf("嵌套 zip 内的 daemon.log.gz 未能递归解压成 daemon.log")
	}
	if _, ok := fileMap["node_b.zip"]; ok {
		t.Errorf("原始 node_b.zip 应已清理，但仍存在")
	}

	t.Logf("多层嵌套压缩包递归解压验证全部通过！总行数: %d", totalLines)
}

func TestNestedArchiveSameNameDirPolicy(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_policy_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. 创建子包 A：内部本身包含同名文件夹 "sub_with_dir/app.log"
	subWithDirPath := filepath.Join(tempDir, "sub_with_dir.tar.gz")
	{
		f, _ := os.Create(subWithDirPath)
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)
		content := "log line in sub_with_dir"
		_ = tw.WriteHeader(&tar.Header{
			Name: "sub_with_dir/app.log",
			Mode: 0644,
			Size: int64(len(content)),
		})
		_, _ = tw.Write([]byte(content))
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	// 2. 创建子包 B：内部无同名文件夹，仅包含根层文件 "direct.log"
	subWithoutDirPath := filepath.Join(tempDir, "sub_without_dir.tar.gz")
	{
		f, _ := os.Create(subWithoutDirPath)
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)
		content := "log line in sub_without_dir"
		_ = tw.WriteHeader(&tar.Header{
			Name: "direct.log",
			Mode: 0644,
			Size: int64(len(content)),
		})
		_, _ = tw.Write([]byte(content))
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	// 3. 将两个子包打入外层包 outer.tar.gz
	outerTarGz := filepath.Join(tempDir, "outer.tar.gz")
	{
		f, _ := os.Create(outerTarGz)
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)

		dataA, _ := os.ReadFile(subWithDirPath)
		_ = tw.WriteHeader(&tar.Header{
			Name: "sub_with_dir.tar.gz",
			Mode: 0644,
			Size: int64(len(dataA)),
		})
		_, _ = tw.Write(dataA)

		dataB, _ := os.ReadFile(subWithoutDirPath)
		_ = tw.WriteHeader(&tar.Header{
			Name: "sub_without_dir.tar.gz",
			Mode: 0644,
			Size: int64(len(dataB)),
		})
		_, _ = tw.Write(dataB)

		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	// 4. 执行解压
	targetDir := filepath.Join(tempDir, "extracted")
	fileList, _, err := ExtractArchive(outerTarGz, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive 失败: %v", err)
	}

	fileMap := make(map[string]bool)
	for _, item := range fileList {
		fileMap[filepath.ToSlash(item.RelativePath)] = true
		t.Logf("解压文件项: %s (isDir=%v)", filepath.ToSlash(item.RelativePath), item.IsDirectory)
	}

	// 验证规则 A: 内部自带同名目录 -> 不额外生成同名目录 (即仅一层 sub_with_dir/app.log，不可出现 sub_with_dir/sub_with_dir/app.log)
	if !fileMap["sub_with_dir/app.log"] {
		t.Errorf("期望解压出 sub_with_dir/app.log，但未找到")
	}
	if fileMap["sub_with_dir/sub_with_dir/app.log"] {
		t.Errorf("错误：子包内部已有同名文件夹，不应额外嵌套生成同名目录 (出现重复套娃)")
	}

	// 验证规则 B: 内部未包含同名目录 -> 必须生成同名目录收纳 (即必须在 sub_without_dir/direct.log，不可直接散落在根 direct.log)
	if !fileMap["sub_without_dir/direct.log"] {
		t.Errorf("期望解压出 sub_without_dir/direct.log，但未找到")
	}
	if fileMap["direct.log"] {
		t.Errorf("错误：子包内部散列文件未收纳进同名目录，直接散落到了顶级目录")
	}
}

func TestConsolidateSingleGzAndRotatedLogs(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_consolidate_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 构造内嵌 dmesg.1.gz 的 gzip 数据
	var dmesg1GzBuf bytes.Buffer
	{
		gw := gzip.NewWriter(&dmesg1GzBuf)
		_, _ = gw.Write([]byte("[   1.000000] dmesg.1 oldest line\n"))
		_ = gw.Close()
	}

	// 构造内嵌 syslog.1.gz 的 gzip 数据
	var syslog1GzBuf bytes.Buffer
	{
		gw := gzip.NewWriter(&syslog1GzBuf)
		_, _ = gw.Write([]byte("2026-09-13 10:00:00 [INFO] syslog.1 line 1\n2026-09-13 10:00:01 [INFO] syslog.1 line 2\n"))
		_ = gw.Close()
	}

	// 构造 outer.tar.gz
	outerPath := filepath.Join(tempDir, "outer_rotated.tar.gz")
	{
		f, _ := os.Create(outerPath)
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)

		// 写入未归档普通文件 testlog/dmesg (开机较晚)
		dmesgActive := "[ 100.000000] dmesg active newest line\n"
		_ = tw.WriteHeader(&tar.Header{Name: "testlog/dmesg", Mode: 0644, Size: int64(len(dmesgActive))})
		_, _ = tw.Write([]byte(dmesgActive))

		// 写入未归档普通文件 testlog/dmesg.0 (开机中间)
		dmesg0 := "[  50.000000] dmesg.0 middle line\n"
		_ = tw.WriteHeader(&tar.Header{Name: "testlog/dmesg.0", Mode: 0644, Size: int64(len(dmesg0))})
		_, _ = tw.Write([]byte(dmesg0))

		// 写入单文件压缩包 testlog/dmesg.1.gz (开机最早)
		dmesg1Bytes := dmesg1GzBuf.Bytes()
		_ = tw.WriteHeader(&tar.Header{Name: "testlog/dmesg.1.gz", Mode: 0644, Size: int64(len(dmesg1Bytes))})
		_, _ = tw.Write(dmesg1Bytes)

		// 写入未归档普通文件 testlog/syslog (时间较晚)
		syslogActive := "2026-09-13 12:00:00 [INFO] syslog active line\n"
		_ = tw.WriteHeader(&tar.Header{Name: "testlog/syslog", Mode: 0644, Size: int64(len(syslogActive))})
		_, _ = tw.Write([]byte(syslogActive))

		// 写入单文件压缩包 testlog/syslog.1.gz (时间较早)
		syslog1Bytes := syslog1GzBuf.Bytes()
		_ = tw.WriteHeader(&tar.Header{Name: "testlog/syslog.1.gz", Mode: 0644, Size: int64(len(syslog1Bytes))})
		_, _ = tw.Write(syslog1Bytes)

		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	targetDir := filepath.Join(tempDir, "extracted")
	fileList, totalLines, err := ExtractArchive(outerPath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive 失败: %v", err)
	}

	fileMap := make(map[string]*model.LogFileItem)
	for _, item := range fileList {
		rel := filepath.ToSlash(item.RelativePath)
		fileMap[rel] = item
		t.Logf("解压归拢后文件: %s (isDir=%v, lines=%d)", rel, item.IsDirectory, item.LineCount)
	}

	// 1. 验证目标同名前缀目录与单一合并文件创建
	if _, ok := fileMap["testlog/dmesg/dmesg"]; !ok {
		t.Errorf("缺少合并后的单一文件 testlog/dmesg/dmesg")
	}
	if _, ok := fileMap["testlog/syslog/syslog"]; !ok {
		t.Errorf("缺少合并后的单一文件 testlog/syslog/syslog")
	}

	// 2. 验证原始碎片已彻底被归拢或清理，根目录绝无散落文件
	forbiddenFiles := []string{
		"testlog/dmesg.0", "testlog/dmesg.1", "testlog/dmesg.1.gz",
		"testlog/syslog.1", "testlog/syslog.1.gz",
		"testlog/dmesg/dmesg.0", "testlog/dmesg/dmesg.1",
	}
	for _, ff := range forbiddenFiles {
		if _, ok := fileMap[ff]; ok {
			t.Errorf("碎片文件未被清理或残留: %s", ff)
		}
	}

	// 3. 验证合并后内容的严格时间顺序 (读取首行确定时间先后)
	dmesgMergedPath := filepath.Join(targetDir, "testlog", "dmesg", "dmesg")
	dmesgContent, err := os.ReadFile(dmesgMergedPath)
	if err != nil {
		t.Fatalf("读取合并后 dmesg 失败: %v", err)
	}
	dmesgLines := strings.Split(strings.TrimSpace(string(dmesgContent)), "\n")
	if len(dmesgLines) != 3 {
		t.Fatalf("预期 dmesg 合并后 3 行，实际 %d 行: %v", len(dmesgLines), dmesgLines)
	}
	// 校验顺序：dmesg.1 ([ 1.0]) -> dmesg.0 ([ 50.0]) -> dmesg ([ 100.0])
	if !strings.Contains(dmesgLines[0], "dmesg.1") {
		t.Errorf("第一行必须是最早的 dmesg.1，实际为: %s", dmesgLines[0])
	}
	if !strings.Contains(dmesgLines[1], "dmesg.0") {
		t.Errorf("第二行必须是中间的 dmesg.0，实际为: %s", dmesgLines[1])
	}
	if !strings.Contains(dmesgLines[2], "dmesg active") {
		t.Errorf("第三行必须是最新活跃的 dmesg active，实际为: %s", dmesgLines[2])
	}

	// 校验 syslog 顺序：syslog.1 (10:00:00) -> syslog (12:00:00)
	syslogMergedPath := filepath.Join(targetDir, "testlog", "syslog", "syslog")
	syslogContent, err := os.ReadFile(syslogMergedPath)
	if err != nil {
		t.Fatalf("读取合并后 syslog 失败: %v", err)
	}
	syslogLines := strings.Split(strings.TrimSpace(string(syslogContent)), "\n")
	if len(syslogLines) != 3 {
		t.Fatalf("预期 syslog 合并后 3 行，实际 %d 行: %v", len(syslogLines), syslogLines)
	}
	if !strings.Contains(syslogLines[0], "10:00:00") {
		t.Errorf("第一行必须是较早的 10:00:00，实际为: %s", syslogLines[0])
	}
	if !strings.Contains(syslogLines[2], "12:00:00") {
		t.Errorf("最后一行必须是较晚的 12:00:00，实际为: %s", syslogLines[2])
	}

	t.Logf("单文件 .gz 专属同名目录建立、同前缀文件归拢与按时间合并验证全部通过！总行数: %d", totalLines)
}

func TestSubArchivesConsolidationRules(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_subarchives_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. 构造子压缩包 1: osd.part1.tar.gz (时间较早 2026-09-01)
	// 内部包含一级同前缀文件 osd.2026-09-01.log，以及嵌套子目录文件 subnode/mon.0.log (08:00:00)
	var part1Buf bytes.Buffer
	{
		gw := gzip.NewWriter(&part1Buf)
		tw := tar.NewWriter(gw)
		content1 := "2026-09-01 10:00:00 [INFO] osd line 1 from part1\n"
		_ = tw.WriteHeader(&tar.Header{Name: "osd.2026-09-01.log", Mode: 0644, Size: int64(len(content1))})
		_, _ = tw.Write([]byte(content1))

		mon0 := "2026-09-01 08:00:00 [INFO] mon.0 line early\n"
		_ = tw.WriteHeader(&tar.Header{Name: "subnode/mon.0.log", Mode: 0644, Size: int64(len(mon0))})
		_, _ = tw.Write([]byte(mon0))

		_ = tw.Close()
		_ = gw.Close()
	}

	// 2. 构造子压缩包 2: osd.part2.tar.gz (时间较晚 2026-09-02)
	// 内部包含一级同前缀文件 osd.2026-09-02.log，以及嵌套子目录文件 subnode/mon.1.log (09:00:00)
	var part2Buf bytes.Buffer
	{
		gw := gzip.NewWriter(&part2Buf)
		tw := tar.NewWriter(gw)
		content2 := "2026-09-02 10:00:00 [INFO] osd line 2 from part2\n"
		_ = tw.WriteHeader(&tar.Header{Name: "osd.2026-09-02.log", Mode: 0644, Size: int64(len(content2))})
		_, _ = tw.Write([]byte(content2))

		mon1 := "2026-09-01 09:00:00 [INFO] mon.1 line late\n"
		_ = tw.WriteHeader(&tar.Header{Name: "subnode/mon.1.log", Mode: 0644, Size: int64(len(mon1))})
		_, _ = tw.Write([]byte(mon1))

		_ = tw.Close()
		_ = gw.Close()
	}

	// 3. 构造外层主归档 outer.tar.gz，将上述两个同前缀 (点之前为 osd) 的子包放置在同一个子目录 cluster/ 下
	outerPath := filepath.Join(tempDir, "outer_subarchives.tar.gz")
	{
		f, _ := os.Create(outerPath)
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)

		p1Bytes := part1Buf.Bytes()
		_ = tw.WriteHeader(&tar.Header{Name: "cluster/osd.part1.tar.gz", Mode: 0644, Size: int64(len(p1Bytes))})
		_, _ = tw.Write(p1Bytes)

		p2Bytes := part2Buf.Bytes()
		_ = tw.WriteHeader(&tar.Header{Name: "cluster/osd.part2.tar.gz", Mode: 0644, Size: int64(len(p2Bytes))})
		_, _ = tw.Write(p2Bytes)

		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	// 4. 执行解压与自动多级合并
	targetDir := filepath.Join(tempDir, "extracted")
	fileList, totalLines, err := ExtractArchive(outerPath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	fileMap := make(map[string]*model.LogFileItem)
	for _, item := range fileList {
		rel := filepath.ToSlash(item.RelativePath)
		fileMap[rel] = item
		t.Logf("解压归拢后文件: %s (isDir=%v, lines=%d)", rel, item.IsDirectory, item.LineCount)
	}

	// 验证规则 1: 多个同前缀 (osd) 子压缩包必须合并解压到以前缀命名的文件夹 cluster/osd 中，而不是 cluster/osd.part1 与 cluster/osd.part2
	if _, ok := fileMap["cluster/osd"]; !ok {
		t.Errorf("期望生成前缀专属目录 cluster/osd，但未找到")
	}
	if _, ok := fileMap["cluster/osd.part1"]; ok {
		t.Errorf("错误：同前缀子压缩包未合并解压到前缀专属目录，仍生成了 cluster/osd.part1 独立文件夹")
	}
	if _, ok := fileMap["cluster/osd.part2"]; ok {
		t.Errorf("错误：同前缀子压缩包未合并解压到前缀专属目录，仍生成了 cluster/osd.part2 独立文件夹")
	}

	// 验证规则 2: 一级目录下同前缀文件按时间先后顺序合并为单一文件 cluster/osd/osd.log (保留后缀)
	mergedOsdPath := filepath.Join(targetDir, "cluster", "osd", "osd.log")
	osdData, err := os.ReadFile(mergedOsdPath)
	if err != nil {
		t.Fatalf("读取合并后的 osd 文件失败: %v", err)
	}
	osdLines := strings.Split(strings.TrimSpace(string(osdData)), "\n")
	if len(osdLines) != 2 {
		t.Fatalf("预期 osd 合并后 2 行，实际 %d 行: %v", len(osdLines), osdLines)
	}
	if !strings.Contains(osdLines[0], "2026-09-01") {
		t.Errorf("第一行必须是较早的 2026-09-01，实际为: %s", osdLines[0])
	}
	if !strings.Contains(osdLines[1], "2026-09-02") {
		t.Errorf("第二行必须是较晚的 2026-09-02，实际为: %s", osdLines[1])
	}

	// 验证规则 2: 嵌套子目录下 (cluster/osd/subnode/) 同前缀文件 (mon.0.log 与 mon.1.log) 逐级按时间先后顺序合并为 cluster/osd/subnode/mon.log (保留后缀)
	mergedMonPath := filepath.Join(targetDir, "cluster", "osd", "subnode", "mon.log")
	monData, err := os.ReadFile(mergedMonPath)
	if err != nil {
		t.Fatalf("读取嵌套子目录逐级合并后的 mon 文件失败: %v", err)
	}
	monLines := strings.Split(strings.TrimSpace(string(monData)), "\n")
	if len(monLines) != 2 {
		t.Fatalf("预期 mon 合并后 2 行，实际 %d 行: %v", len(monLines), monLines)
	}
	if !strings.Contains(monLines[0], "08:00:00") {
		t.Errorf("第一行必须是较早的 08:00:00，实际为: %s", monLines[0])
	}
	if !strings.Contains(monLines[1], "09:00:00") {
		t.Errorf("第二行必须是较晚的 09:00:00，实际为: %s", monLines[1])
	}

	// 验证碎片文件已被完全清理
	if _, ok := fileMap["cluster/osd/osd.2026-09-01.log"]; ok {
		t.Errorf("错误：原始碎片文件未被清理")
	}
	if _, ok := fileMap["cluster/osd/osd.2026-09-02.log"]; ok {
		t.Errorf("错误：原始碎片文件未被清理")
	}
	if _, ok := fileMap["cluster/osd/subnode/mon.0.log"]; ok {
		t.Errorf("错误：嵌套原始碎片文件未被清理")
	}
	if _, ok := fileMap["cluster/osd/subnode/mon.1.log"]; ok {
		t.Errorf("错误：嵌套原始碎片文件未被清理")
	}

	t.Logf("✔ 子压缩包同前缀合并解压到前缀文件夹 (规则1) 及逐级按时间先后顺序合并同前缀文件 (规则2) 全部验证通过！总行数: %d", totalLines)
}

// 验证 startsWithIP 对各种 IPv4 和 IPv6 格式文件名的识别准确性
func TestStartsWithIP(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"10.191.2.153XXXX.tar.gz", true},
		{"10.191.2.153_sys.tar.gz", true},
		{"10.191.2.153.tar.gz", true},
		{"10.191.2.153", true},
		{"192.168.1.1.log", true},
		{"172.16.0.1-bak.tgz", true},
		{"127.0.0.1:8081.tar.gz", true},
		{"[10.191.2.153].tar.gz", true},
		{"fe80::1.tar.gz", true},
		{"fe80::1_log.tar.gz", true},
		{"2001:db8::1.tar.gz", true},
		{"2001:0db8:85a3::8a2e:0370:7334.tar.gz", true},
		{"::1.log", true},
		{"[2001:db8::1].tar.gz", true},

		// 非 IP 开头的文件
		{"sys.2026-06-03_15-23.tar.gz", false},
		{"mon.0.log", false},
		{"osd.part1.tar.gz", false},
		{"app.10.191.2.153.tar.gz", false},
		{"1.2.3.log", false},
		{"300.1.2.3.log", false},
		{"10.191.2.153999.tar.gz", false},
		{"system.log", false},
	}

	for _, tc := range cases {
		got := startsWithIP(tc.input)
		if got != tc.want {
			t.Errorf("startsWithIP(%q) = %v, 期望 %v", tc.input, got, tc.want)
		}
	}
	t.Logf("✔ startsWithIP 识别测试全部通过！")
}

// 验证同目录下以 IP 开头的压缩包不会被合并为 '10' 文件夹，而普通非 IP 同前缀压缩包仍能正常合并
func TestSubArchivesExcludeIPConsolidation(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_ip_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 辅助函数：构造测试用的简单 gzip tar
	makeTarGz := func(filename, content string) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		_ = tw.WriteHeader(&tar.Header{Name: filename, Mode: 0644, Size: int64(len(content))})
		_, _ = tw.Write([]byte(content))
		_ = tw.Close()
		_ = gw.Close()
		return buf.Bytes()
	}

	ip1Bytes := makeTarGz("sys.log", "2026-06-03 10:00:00 ip1 sys log\n")
	ip2Bytes := makeTarGz("app.log", "2026-06-03 10:00:00 ip2 app log\n")
	ip3Bytes := makeTarGz("sys.log", "2026-06-03 10:00:00 ip3 sys log\n")
	sys1Bytes := makeTarGz("sys.1.log", "2026-06-03 15:23:00 sys1 log\n")
	sys2Bytes := makeTarGz("sys.2.log", "2026-06-03 16:23:00 sys2 log\n")

	// 构造外层主压缩包
	outerPath := filepath.Join(tempDir, "outer.tar.gz")
	{
		f, err := os.Create(outerPath)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)

		files := map[string][]byte{
			"Datacollect/log/10.191.2.153XXXX.tar.gz":      ip1Bytes,
			"Datacollect/log/10.191.2.153YYYY.tar.gz":      ip2Bytes,
			"Datacollect/log/10.191.2.154ZZZZ.tar.gz":      ip3Bytes,
			"Datacollect/log/sys.2026-06-03_15-23.tar.gz": sys1Bytes,
			"Datacollect/log/sys.2026-06-03_16-23.tar.gz": sys2Bytes,
		}

		for name, b := range files {
			_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(b))})
			_, _ = tw.Write(b)
		}

		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	// 解压该外层归档包
	targetDir := filepath.Join(tempDir, "extracted")
	fileList, _, err := ExtractArchive(outerPath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}

	fileMap := make(map[string]*model.LogFileItem)
	for _, item := range fileList {
		rel := filepath.ToSlash(item.RelativePath)
		fileMap[rel] = item
		t.Logf("解压输出: %s (isDir=%v)", rel, item.IsDirectory)
	}

	// 1. 核心断言：绝对不能生成 Datacollect/log/10 目录
	badDir := filepath.Join(targetDir, "Datacollect", "log", "10")
	if fi, err := os.Stat(badDir); err == nil && fi.IsDir() {
		t.Fatalf("【严重缺陷】IP 格式压缩包被错误合并到了 10 目录: %s", badDir)
	}
	if _, ok := fileMap["Datacollect/log/10"]; ok {
		t.Fatalf("【严重缺陷】fileList 中检测到 Datacollect/log/10 目录")
	}

	// 2. 核心断言：IP 格式压缩包必须保留各自独立的解压目录
	if _, ok := fileMap["Datacollect/log/10.191.2.153XXXX"]; !ok {
		t.Errorf("期望生成独立的 Datacollect/log/10.191.2.153XXXX 目录，但未找到")
	}
	if _, ok := fileMap["Datacollect/log/10.191.2.153YYYY"]; !ok {
		t.Errorf("期望生成独立的 Datacollect/log/10.191.2.153YYYY 目录，但未找到")
	}
	if _, ok := fileMap["Datacollect/log/10.191.2.154ZZZZ"]; !ok {
		t.Errorf("期望生成独立的 Datacollect/log/10.191.2.154ZZZZ 目录，但未找到")
	}

	if _, ok := fileMap["Datacollect/log/sys/sys.log"]; !ok {
		t.Errorf("期望非 IP 压缩包合并后保留后缀生成 Datacollect/log/sys/sys.log，但未找到")
	}

	t.Logf("✔ IP 格式压缩包排除合并为 '10' 目录且非 IP 压缩包正常合并测试全部通过！")
}

// 验证 parseLogFirstLineTime 对 [06-04 10:18] 等格式的时间提取与先后顺序比较
func TestParseLogFirstLineTime_BracketTime(t *testing.T) {
	s1, ok1 := parseLogFirstLineTime("[06-04 10:18] [INFO] early task started")
	if !ok1 {
		t.Fatalf("未能识别 [06-04 10:18] 格式时间")
	}

	s2, ok2 := parseLogFirstLineTime("[06-04 10:25] [WARN] middle warning occurred")
	if !ok2 {
		t.Fatalf("未能识别 [06-04 10:25] 格式时间")
	}

	s3, ok3 := parseLogFirstLineTime("[06-04 10:25:30] [ERROR] precise seconds error")
	if !ok3 {
		t.Fatalf("未能识别 [06-04 10:25:30] 格式时间")
	}

	s4, ok4 := parseLogFirstLineTime("[2026-06-04 10:30] [INFO] with year time")
	if !ok4 {
		t.Fatalf("未能识别 [2026-06-04 10:30] 格式时间")
	}

	if !(s1 < s2) {
		t.Errorf("期望 10:18 的时间分值小于 10:25, 实际: s1=%f, s2=%f", s1, s2)
	}
	if !(s2 < s3) {
		t.Errorf("期望 10:25 的时间分值小于 10:25:30, 实际: s2=%f, s3=%f", s2, s3)
	}
	if !(s3 < s4) {
		t.Errorf("期望 10:25:30 的时间分值小于 10:30, 实际: s3=%f, s4=%f", s3, s4)
	}
	t.Logf("✔ [06-04 10:18] 等格式时间提取及先后顺序比较验证通过！")
}

// 验证前缀相同的文件在内容为 [06-04 10:18] 开头的时间格式时，严格按照先后顺序合并
func TestConsolidateRotatedLogs_BracketTimeOrder(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_bracket_order_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 故意以乱序名称创建同前缀 (app) 的三个文件
	// 文件 A (时间居中 10:25)
	fA := filepath.Join(tempDir, "app.log.2")
	_ = os.WriteFile(fA, []byte("[06-04 10:25] mid event line 1\n[06-04 10:26] mid event line 2\n"), 0644)

	// 文件 B (时间最早 10:18)
	fB := filepath.Join(tempDir, "app.log.3")
	_ = os.WriteFile(fB, []byte("[06-04 10:18] early start line 1\n[06-04 10:20] early start line 2\n"), 0644)

	// 文件 C (时间最晚 11:00)
	fC := filepath.Join(tempDir, "app.log.1")
	_ = os.WriteFile(fC, []byte("[06-04 11:00] latest finish line 1\n"), 0644)

	lineMap := make(map[string]int64)
	consolidateRotatedLogsRecursively(tempDir, lineMap)

	// 验证合并后的单一文件 app.log (保留后缀)
	mergedAppFile := filepath.Join(tempDir, "app.log")
	content, err := os.ReadFile(mergedAppFile)
	if err != nil {
		t.Fatalf("读取合并后的 app 文件失败: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != 5 {
		t.Fatalf("期望合并后包含 5 行日志，实际: %d 行\n%s", len(lines), string(content))
	}

	// 验证每行的先后时间顺序
	expectedPrefixes := []string{
		"[06-04 10:18]",
		"[06-04 10:20]",
		"[06-04 10:25]",
		"[06-04 10:26]",
		"[06-04 11:00]",
	}

	for i, exp := range expectedPrefixes {
		if !strings.HasPrefix(lines[i], exp) {
			t.Errorf("第 %d 行顺序错误: 期望以 %s 开头，实际为: %s", i+1, exp, lines[i])
		}
	}

	// 原始碎片文件必须被清理
	for _, f := range []string{fA, fB, fC} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("原始碎片文件 %s 期望被删除，但仍然存在", f)
		}
	}

	t.Logf("✔ [06-04 10:18] 格式按时间先后顺序逐级合并验证全部通过！")
}

func TestExtractArchiveCustomPrefixes(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "custom_prefix_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "test_custom.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	// 创建包含多个自定义前缀文件及无关文件、IP格式文件的 tar.gz
	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	filesData := map[string]string{
		"cluster/my_app_2026-06-01_10-00.log": "[2026-06-01 10:00:00] task A started\n[2026-06-01 10:00:05] task A finished\n",
		"cluster/my_app_2026-06-01_12-00.log": "[2026-06-01 12:00:00] task C started\n",
		"cluster/my_app_2026-06-01_11-00.log": "[2026-06-01 11:00:00] task B started\n",
		"cluster/other_service.log":            "[2026-06-01 09:00:00] other log\n",
		"cluster/10.191.2.1.log":              "[2026-06-01 08:00:00] ip node log\n",
	}

	for name, content := range filesData {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 传入用户自定义前缀 "my_app_"
	fileList, totalLines, err := ExtractArchive(archivePath, targetDir, "my_app_")
	if err != nil {
		t.Fatalf("ExtractArchive 失败: %v", err)
	}

	if totalLines != 6 {
		t.Fatalf("期望总行数为 6, 实际为 %d", totalLines)
	}

	// 验证合并后的单一文件 cluster/my_app_.log (成功保留最后面的后缀名 .log)
	mergedFile := filepath.Join(targetDir, "cluster", "my_app_.log")
	content, err := os.ReadFile(mergedFile)
	if err != nil {
		t.Fatalf("读取合并后的 my_app_.log 失败: %v", err)
	}

	// 验证无后缀文件不存在
	if _, err := os.Stat(filepath.Join(targetDir, "cluster", "my_app_")); err == nil {
		t.Errorf("文件不应为无后缀的 my_app_，应为带后缀的 my_app_.log")
	}

	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != 4 {
		t.Fatalf("期望 my_app_.log 合并后包含 4 行日志，实际: %d 行\n%s", len(lines), string(content))
	}

	// 验证时间升序: 10:00 -> 11:00 -> 12:00
	if !strings.Contains(lines[0], "10:00:00") || !strings.Contains(lines[1], "10:00:05") {
		t.Errorf("第 1-2 行应为 10:00 的任务 A，实际: %s, %s", lines[0], lines[1])
	}
	if !strings.Contains(lines[2], "11:00:00") {
		t.Errorf("第 3 行应为 11:00 的任务 B，实际: %s", lines[2])
	}
	if !strings.Contains(lines[3], "12:00:00") {
		t.Errorf("第 4 行应为 12:00 的任务 C，实际: %s", lines[3])
	}

	// 原始碎片文件必须已被清理
	for _, origName := range []string{
		"cluster/my_app_2026-06-01_10-00.log",
		"cluster/my_app_2026-06-01_11-00.log",
		"cluster/my_app_2026-06-01_12-00.log",
	} {
		p := filepath.Join(targetDir, origName)
		if _, err := os.Stat(p); err == nil {
			t.Errorf("原始分散文件 %s 期望被删除，但仍然存在", origName)
		}
	}

	// 验证 unrelated 文件和 10.191.2.1.log 未被错误合并
	otherFile := filepath.Join(targetDir, "cluster", "other_service.log")
	if _, err := os.Stat(otherFile); err != nil {
		t.Errorf("other_service.log 期望保留，但无法访问: %v", err)
	}

	ipFile := filepath.Join(targetDir, "cluster", "10.191.2.1.log")
	if _, err := os.Stat(ipFile); err != nil {
		t.Errorf("10.191.2.1.log 期望保留，但无法访问: %v", err)
	}

	t.Logf("✔ 自定义前缀按时间升序合并为1个文件测试通过！共找到 %d 个文件项", len(fileList))
}

func TestExtractArchiveCustomPrefixesSuffixCases(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "custom_prefix_suffix_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "test_suffixes.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	filesData := map[string]string{
		// 1. 常见 .csv 扩展名，前缀为 app
		"sub1/app.0.csv": "col1,col2\na,1\n",
		"sub1/app.1.csv": "b,2\n",
		// 2. 常见 .txt 扩展名，前缀为 service_
		"sub2/service_01.txt": "service line 1\n",
		"sub2/service_02.txt": "service line 2\n",
		// 3. 无任何后缀的文件，前缀为 raw_
		"sub3/raw_01": "raw data 1\n",
		"sub3/raw_02": "raw data 2\n",
	}

	for name, content := range filesData {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 传入多个自定义前缀 "app", "service_", "raw_"
	_, _, err = ExtractArchive(archivePath, targetDir, "app, service_, raw_")
	if err != nil {
		t.Fatalf("ExtractArchive 失败: %v", err)
	}

	// 验证 1: sub1/app.csv 存在且保留了 .csv 后缀
	appCsv := filepath.Join(targetDir, "sub1", "app.csv")
	if data, err := os.ReadFile(appCsv); err != nil {
		t.Errorf("期望生成 sub1/app.csv，但读取失败: %v", err)
	} else if !strings.Contains(string(data), "col1,col2") {
		t.Errorf("sub1/app.csv 内容不符合预期: %s", string(data))
	}

	// 验证 2: sub2/service_.txt 存在且保留了 .txt 后缀
	serviceTxt := filepath.Join(targetDir, "sub2", "service_.txt")
	if data, err := os.ReadFile(serviceTxt); err != nil {
		t.Errorf("期望生成 sub2/service_.txt，但读取失败: %v", err)
	} else if !strings.Contains(string(data), "service line 1") {
		t.Errorf("sub2/service_.txt 内容不符合预期: %s", string(data))
	}

	// 验证 3: sub3/raw_ 无后缀文件正常合并
	rawNoExt := filepath.Join(targetDir, "sub3", "raw_")
	if data, err := os.ReadFile(rawNoExt); err != nil {
		t.Errorf("期望生成 sub3/raw_，但读取失败: %v", err)
	} else if !strings.Contains(string(data), "raw data 1") {
		t.Errorf("sub3/raw_ 内容不符合预期: %s", string(data))
	}

	t.Logf("✔ 自定义前缀保留最后后缀名各种场景（.csv, .txt, 无后缀）测试全部通过！")
}

// 验证同一目录下的同前缀文件合并后保留文件类型后缀名（.log, .csv, .txt 等）
func TestConsolidateSamePrefixRetainExtension(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "extractor_retain_ext_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. 构造多组不同后缀的同前缀文件
	// Group 1: mon.0.log 与 mon.1.log 应该合并为 mon.log
	_ = os.WriteFile(filepath.Join(tempDir, "mon.0.log"), []byte("2026-09-15 08:00:00 mon 0 line\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "mon.1.log"), []byte("2026-09-15 09:00:00 mon 1 line\n"), 0644)

	// Group 2: stat.2026-09-01.csv 与 stat.2026-09-02.csv 应该合并为 stat.csv
	_ = os.WriteFile(filepath.Join(tempDir, "stat.2026-09-01.csv"), []byte("time,val\n2026-09-01,10\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "stat.2026-09-02.csv"), []byte("2026-09-02,20\n"), 0644)

	// Group 3: trace.1.txt 与 trace.2.txt 应该合并为 trace.txt
	_ = os.WriteFile(filepath.Join(tempDir, "trace.1.txt"), []byte("2026-09-15 10:00:00 trace 1\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "trace.2.txt"), []byte("2026-09-15 11:00:00 trace 2\n"), 0644)

	// Group 4: kernel.0 与 kernel.1 无后缀应该合并为 kernel
	_ = os.WriteFile(filepath.Join(tempDir, "kernel.0"), []byte("2026-09-15 01:00:00 kernel 0\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "kernel.1"), []byte("2026-09-15 02:00:00 kernel 1\n"), 0644)

	lineMap := make(map[string]int64)
	consolidateRotatedLogsRecursively(tempDir, lineMap)

	// 验证 1: mon.log 存在且内容完整
	monPath := filepath.Join(tempDir, "mon.log")
	if data, err := os.ReadFile(monPath); err != nil {
		t.Fatalf("读取合并后的 mon.log 失败: %v", err)
	} else if !strings.Contains(string(data), "mon 0 line") || !strings.Contains(string(data), "mon 1 line") {
		t.Errorf("mon.log 内容不完整: %s", string(data))
	}

	// 验证 2: stat.csv 存在且内容完整
	statPath := filepath.Join(tempDir, "stat.csv")
	if data, err := os.ReadFile(statPath); err != nil {
		t.Fatalf("读取合并后的 stat.csv 失败: %v", err)
	} else if !strings.Contains(string(data), "2026-09-01,10") || !strings.Contains(string(data), "2026-09-02,20") {
		t.Errorf("stat.csv 内容不完整: %s", string(data))
	}

	// 验证 3: trace.txt 存在且内容完整
	tracePath := filepath.Join(tempDir, "trace.txt")
	if data, err := os.ReadFile(tracePath); err != nil {
		t.Fatalf("读取合并后的 trace.txt 失败: %v", err)
	} else if !strings.Contains(string(data), "trace 1") || !strings.Contains(string(data), "trace 2") {
		t.Errorf("trace.txt 内容不完整: %s", string(data))
	}

	// 验证 4: kernel 存在且无多余后缀
	kernelPath := filepath.Join(tempDir, "kernel")
	if data, err := os.ReadFile(kernelPath); err != nil {
		t.Fatalf("读取合并后的 kernel 失败: %v", err)
	} else if !strings.Contains(string(data), "kernel 0") || !strings.Contains(string(data), "kernel 1") {
		t.Errorf("kernel 内容不完整: %s", string(data))
	}

	// 验证碎片文件均已被清理
	fragments := []string{
		"mon.0.log", "mon.1.log",
		"stat.2026-09-01.csv", "stat.2026-09-02.csv",
		"trace.1.txt", "trace.2.txt",
		"kernel.0", "kernel.1",
	}
	for _, frag := range fragments {
		if _, err := os.Stat(filepath.Join(tempDir, frag)); err == nil {
			t.Errorf("碎片文件未被清理: %s", frag)
		}
	}

	t.Logf("✔ 同前缀合并后保留后缀名功能测试全部通过！")
}

// 验证用户自定义合并规则通用 {} 占位符语法：
// 1. 同目录下 dsware_vbs_12345_20260602233500.ios 和 dsware_vbs_12345_20260603233500.ios 能够合并为 dsware_vbs_12345.ios (保留后缀)；
// 2. 同目录下 dsware_vbs_12345_20260602233500.ios 和 dsware_vbs_23456_20260603233500.ios 不能合并；
// 3. 12345 / 23456 为可变进程ID，支持管理员配置通用正则 {\d+}、内置别名 {int}、命名格式 {pid:\d+} 等；
// 4. 支持非 PID 通用场景 (如 storage_{instance:[a-z0-9]+})。
func TestCustomPrefixGenericPlaceholderRules(t *testing.T) {
	testCases := []struct {
		name       string
		ruleConfig string
	}{
		{name: "直接正则表达式模式 {\\d+}", ruleConfig: `dsware_vbs_{\d+}`},
		{name: "内置类型别名模式 {int}", ruleConfig: `dsware_vbs_{int}`},
		{name: "命名变量格式模式 {pid:\\d+}", ruleConfig: `dsware_vbs_{pid:\d+}`},
		{name: "命名变量别名模式 {pid:int}", ruleConfig: `dsware_vbs_{pid:int}`},
		{name: "通配符占位符模式 {*}", ruleConfig: `dsware_vbs_{*}`},
		{name: "传统静态前缀智能识别", ruleConfig: `dsware_vbs_`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "placeholder_test_*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(tempDir)

			// 构造日志文件
			// PID 12345 的两个时间段轮转文件
			f1 := filepath.Join(tempDir, "dsware_vbs_12345_20260602233500.ios")
			c1 := "2026-06-02 23:35:00 [INFO] pid 12345 log line 1\n"
			_ = os.WriteFile(f1, []byte(c1), 0644)

			f2 := filepath.Join(tempDir, "dsware_vbs_12345_20260603233500.ios")
			c2 := "2026-06-03 23:35:00 [INFO] pid 12345 log line 2\n"
			_ = os.WriteFile(f2, []byte(c2), 0644)

			// PID 23456 的单个文件 (绝不能与 12345 合并)
			f3 := filepath.Join(tempDir, "dsware_vbs_23456_20260603233500.ios")
			c3 := "2026-06-03 23:35:00 [INFO] pid 23456 independent line\n"
			_ = os.WriteFile(f3, []byte(c3), 0644)

			// 执行递归日志合并
			consolidateRotatedLogsRecursively(tempDir, nil, tc.ruleConfig)

			// 验证场景 1: dsware_vbs_12345.ios 成功合并，且保留 .ios 后缀
			merged12345 := filepath.Join(tempDir, "dsware_vbs_12345.ios")
			data12345, err := os.ReadFile(merged12345)
			if err != nil {
				t.Fatalf("[%s] 期望生成合并文件 dsware_vbs_12345.ios，但读取失败: %v", tc.name, err)
			}
			lines12345 := strings.Split(strings.TrimSpace(string(data12345)), "\n")
			if len(lines12345) != 2 {
				t.Fatalf("[%s] 预期 dsware_vbs_12345.ios 包含 2 行日志，实际 %d 行: %v", tc.name, len(lines12345), lines12345)
			}
			if !strings.Contains(lines12345[0], "2026-06-02") {
				t.Errorf("[%s] 第一行应为较早的 2026-06-02 日志，实际为: %s", tc.name, lines12345[0])
			}
			if !strings.Contains(lines12345[1], "2026-06-03") {
				t.Errorf("[%s] 第二行应为较晚的 2026-06-03 日志，实际为: %s", tc.name, lines12345[1])
			}

			// 原始两个 12345 碎片文件应被清理
			if _, err := os.Stat(f1); err == nil {
				t.Errorf("[%s] 碎片文件 %s 期望被删除，但仍然存在", tc.name, f1)
			}
			if _, err := os.Stat(f2); err == nil {
				t.Errorf("[%s] 碎片文件 %s 期望被删除，但仍然存在", tc.name, f2)
			}

			// 验证场景 2: PID 23456 的文件独立保留，未被合并进 12345，也未被意外重命名
			if _, err := os.Stat(f3); err != nil {
				t.Errorf("[%s] 独立文件 dsware_vbs_23456_20260603233500.ios 期望保留原样，但无法访问: %v", tc.name, err)
			}
			// 确保合并后的 12345 文件中没有 23456 的内容
			if strings.Contains(string(data12345), "pid 23456") {
				t.Errorf("[%s] 错误：PID 23456 的日志被错误混入了 PID 12345 的合并文件中！", tc.name)
			}
		})
	}

	// 额外验证通用非 PID 场景：如管理员配置 storage_{instance:[a-z0-9]+}
	t.Run("通用非PID场景 storage_{instance:[a-z0-9]+}", func(t *testing.T) {
		tempDir, err := os.MkdirTemp("", "generic_instance_test_*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tempDir)

		// nodeA 的两个文件
		_ = os.WriteFile(filepath.Join(tempDir, "storage_nodeA_20260601.log"), []byte("2026-06-01 nodeA line 1\n"), 0644)
		_ = os.WriteFile(filepath.Join(tempDir, "storage_nodeA_20260602.log"), []byte("2026-06-02 nodeA line 2\n"), 0644)

		// nodeB 的单文件
		_ = os.WriteFile(filepath.Join(tempDir, "storage_nodeB_20260601.log"), []byte("2026-06-01 nodeB independent\n"), 0644)

		consolidateRotatedLogsRecursively(tempDir, nil, `storage_{instance:[a-z0-9]+}`)

		// nodeA 成功合并为 storage_nodeA.log
		mergedA := filepath.Join(tempDir, "storage_nodeA.log")
		dataA, err := os.ReadFile(mergedA)
		if err != nil {
			t.Fatalf("期望生成 storage_nodeA.log，但失败: %v", err)
		}
		if !strings.Contains(string(dataA), "nodeA line 1") || !strings.Contains(string(dataA), "nodeA line 2") {
			t.Errorf("storage_nodeA.log 内容不完整: %s", string(dataA))
		}

		// nodeB 独立保留
		nodeBFile := filepath.Join(tempDir, "storage_nodeB_20260601.log")
		if _, err := os.Stat(nodeBFile); err != nil {
			t.Errorf("storage_nodeB 文件期望独立保留，但无法访问: %v", err)
		}
	})

	t.Logf("✔ 用户自定义合并规则通用 {} 占位符全部场景验证通过！")
}

func TestExtractArchiveCustomPrefixes_OSDClientRule(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "osd_custom_prefix_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "osd_test.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	filesData := map[string]string{
		"DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios": "[2026-06-03 18:41:30] OSD 1343471 metric part 1\n",
		"DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios": "[2026-06-03 19:42:00] OSD 1343471 metric part 2\n",
	}

	for name, content := range filesData {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 传入用户配置的规则
	customRules := []string{
		`DFV_FTDS_client_dsware-vbs_{pid:\d+}`,
		`DFV_FTDS_client_dsware-eds_{pid:\d+}`,
		`DFV_FTDS_client_dsware-osd_{pid:\d+}`,
	}

	files, totalLines, _, err := ExtractArchiveWithCustomRules(archivePath, targetDir, nil, customRules...)
	if err != nil {
		t.Fatalf("解包失败: %v", err)
	}

	// 验证合并产物：应仅存在 1 个合并后的 .ios 文件
	expectedMergedFile := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471.ios")
	if _, err := os.Stat(expectedMergedFile); err != nil {
		t.Fatalf("预期合并后的文件 %s 不存在: %v", expectedMergedFile, err)
	}

	data, err := os.ReadFile(expectedMergedFile)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "metric part 1") || !strings.Contains(content, "metric part 2") {
		t.Fatalf("合并文件内容不完整: %s", content)
	}

	// 原始带时间戳的碎片文件必须被清理
	file1 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios")
	file2 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios")
	if _, err := os.Stat(file1); err == nil {
		t.Errorf("原始碎片文件 %s 应该已被清理但仍然存在", file1)
	}
	if _, err := os.Stat(file2); err == nil {
		t.Errorf("原始碎片文件 %s 应该已被清理但仍然存在", file2)
	}

	t.Logf("✔ 两个不同时间戳的 OSD 日志成功依据 {pid:\\d+} 规则合并为 1 个文件！总行数: %d, 文件数: %d", totalLines, len(files))
}

// TestExtractArchiveCustomPrefixes_TargetNamingTemplates 测试使用 -> 或 => 指定生成合并文件命名及特定后缀（如 show.ios）
func TestExtractArchiveCustomPrefixes_TargetNamingTemplates(t *testing.T) {
	testCases := []struct {
		name         string
		rule         string
		expectedName string
	}{
		{
			name:         "完整模板语法 {prefix}_show.ios",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios`,
			expectedName: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
		{
			name:         "点号开头快捷后缀 .show.ios",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} -> .show.ios`,
			expectedName: "DFV_FTDS_client_dsware-osd_1343471.show.ios",
		},
		{
			name:         "下划线开头快捷后缀 _show.ios",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} -> _show.ios`,
			expectedName: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
		{
			name:         "纯后缀快捷语法 => show.ios",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} => show.ios`,
			expectedName: "DFV_FTDS_client_dsware-osd_1343471.show.ios",
		},
		{
			name:         "捕获变量模板 {pid}_custom_show.ios",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {pid}_custom_show.ios`,
			expectedName: "1343471_custom_show.ios",
		},
		{
			name:         "扩展名占位符 {prefix}_show{ext}",
			rule:         `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show{ext}`,
			expectedName: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "osd_target_test_*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(tempDir)

			archivePath := filepath.Join(tempDir, "osd_test.tar.gz")
			targetDir := filepath.Join(tempDir, "extracted")

			outFile, err := os.Create(archivePath)
			if err != nil {
				t.Fatal(err)
			}
			gw := gzip.NewWriter(outFile)
			tw := tar.NewWriter(gw)

			filesData := map[string]string{
				"DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios": "[2026-06-03 18:41:30] OSD 1343471 metric part 1\n",
				"DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios": "[2026-06-03 19:42:00] OSD 1343471 metric part 2\n",
			}

			for name, content := range filesData {
				hdr := &tar.Header{
					Name: name,
					Mode: 0644,
					Size: int64(len(content)),
				}
				if err := tw.WriteHeader(hdr); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write([]byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			_ = tw.Close()
			_ = gw.Close()
			_ = outFile.Close()

			files, totalLines, _, err := ExtractArchiveWithCustomRules(archivePath, targetDir, nil, tc.rule)
			if err != nil {
				t.Fatalf("解包失败: %v", err)
			}

			expectedFile := filepath.Join(targetDir, tc.expectedName)
			if _, err := os.Stat(expectedFile); err != nil {
				t.Fatalf("[%s] 预期合并生成的文件 %s 不存在: %v", tc.name, tc.expectedName, err)
			}

			data, err := os.ReadFile(expectedFile)
			if err != nil {
				t.Fatal(err)
			}
			content := string(data)
			if !strings.Contains(content, "metric part 1") || !strings.Contains(content, "metric part 2") {
				t.Fatalf("[%s] 文件内容不完整: %s", tc.name, content)
			}

			// 验证原始文件已被清理
			f1 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios")
			f2 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios")
			if _, err := os.Stat(f1); err == nil {
				t.Errorf("[%s] 碎片文件 %s 应已被删除", tc.name, f1)
			}
			if _, err := os.Stat(f2); err == nil {
				t.Errorf("[%s] 碎片文件 %s 应已被删除", tc.name, f2)
			}

			t.Logf("✔ [%s] 成功合并生成指定文件: %s, 行数: %d, 总项数: %d", tc.name, tc.expectedName, totalLines, len(files))
		})
	}
}

// TestExtractArchiveCustomPrefixes_StaticPrefixTargetTemplate 测试静态前缀规则搭配目标命名模板
func TestExtractArchiveCustomPrefixes_StaticPrefixTargetTemplate(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "static_target_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "static_test.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	filesData := map[string]string{
		"cluster/app_2026-06-01_10-00.log": "[2026-06-01 10:00:00] task A\n",
		"cluster/app_2026-06-01_11-00.log": "[2026-06-01 11:00:00] task B\n",
	}

	for name, content := range filesData {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 传入静态前缀规则 app_ -> {prefix}_show.ios
	_, totalLines, _, err := ExtractArchiveWithCustomRules(archivePath, targetDir, nil, `app_ -> {prefix}_show.ios`)
	if err != nil {
		t.Fatalf("解包失败: %v", err)
	}

	expectedFile := filepath.Join(targetDir, "cluster", "app__show.ios")
	if _, err := os.Stat(expectedFile); err != nil {
		t.Fatalf("预期合并文件 %s 不存在: %v", expectedFile, err)
	}

	data, err := os.ReadFile(expectedFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "task A") || !strings.Contains(string(data), "task B") {
		t.Fatalf("合并内容不符合预期: %s", string(data))
	}

	t.Logf("✔ 静态前缀自定义命名模板测试通过！总行数: %d", totalLines)
}

// TestExtractArchiveCustomPrefixes_QuotedRules 测试用户配置规则带外层引号（如从文档复制粘贴时误带引号）的容错能力
func TestExtractArchiveCustomPrefixes_QuotedRules(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "quoted_rule_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, "quoted_test.tar.gz")
	targetDir := filepath.Join(tempDir, "extracted")

	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	filesData := map[string]string{
		"DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios": "line 1\n",
		"DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios": "line 2\n",
	}

	for name, content := range filesData {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 传入用户带双引号配置的规则："DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios"
	quotedRule := `"DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios"`
	_, totalLines, _, err := ExtractArchiveWithCustomRules(archivePath, targetDir, nil, quotedRule)
	if err != nil {
		t.Fatalf("解包失败: %v", err)
	}

	expectedFile := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_show.ios")
	if _, err := os.Stat(expectedFile); err != nil {
		t.Fatalf("带引号规则合并后预期文件 %s 不存在: %v", expectedFile, err)
	}

	t.Logf("✔ 带引号规则容错合并测试通过！行数: %d", totalLines)
}

// TestExtractArchiveCustomPrefixes_ChineseArrowAndFullWidth 测试中文全角字符、全角括号与中文输入法各种箭头变体
func TestExtractArchiveCustomPrefixes_ChineseArrowAndFullWidth(t *testing.T) {
	rules := []string{
		`DFV_FTDS_client_dsware-osd_{pid:\d+} → {prefix}_show.ios`,
		`DFV_FTDS_client_dsware-osd_{pid:\d+} —> {prefix}_show.ios`,
		`DFV_FTDS_client_dsware-osd_{pid:\d+} －> {prefix}_show.ios`,
		`DFV_FTDS_client_dsware-osd_{pid:\d+} ＝> {prefix}_show.ios`,
		`DFV_FTDS_client_dsware-osd_{pid:\d+} ⇒ {prefix}_show.ios`,
		`DFV_FTDS_client_dsware-osd_｛pid：\d+｝ → ｛prefix｝_show.ios`,
	}

	for _, rule := range rules {
		t.Run(rule, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "osd_cn_arrow_*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(tempDir)

			targetDir := filepath.Join(tempDir, "extracted")
			_ = os.MkdirAll(targetDir, 0755)

			f1 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603184130_show.ios")
			f2 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603194200_show.ios")
			_ = os.WriteFile(f1, []byte("[2026-06-03 18:41:30] part 1\n"), 0644)
			_ = os.WriteFile(f2, []byte("[2026-06-03 19:42:00] part 2\n"), 0644)

			consolidateRotatedLogsRecursively(targetDir, nil, rule)

			expected := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_show.ios")
			if _, statErr := os.Stat(expected); statErr != nil {
				t.Fatalf("使用规则 %s 未生成预期文件 %s", rule, expected)
			}
		})
	}
}

// TestExtractArchiveCustomPrefixes_SingleFileRename 测试只有单个文件命中目标命名规则时也能自动规范命名为目标格式
func TestExtractArchiveCustomPrefixes_SingleFileRename(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "osd_single_rename_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	targetDir := filepath.Join(tempDir, "extracted")
	_ = os.MkdirAll(targetDir, 0755)

	singleFile := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_part1.ios")
	_ = os.WriteFile(singleFile, []byte("[2026-06-03 18:41:30] single part\n"), 0644)

	rule := `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios`
	consolidateRotatedLogsRecursively(targetDir, nil, rule)

	expected := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_show.ios")
	if _, statErr := os.Stat(expected); statErr != nil {
		t.Fatalf("单文件命中目标规则未自动规范命名为 %s: %v", expected, statErr)
	}
}

// TestExtractArchiveCustomPrefixes_LoggerAuditOutput 测试合并流程中的流水线审计日志输出
func TestExtractArchiveCustomPrefixes_LoggerAuditOutput(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "osd_logger_audit_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	logger := NewExtractProcessLogger(tempDir, "testuser", "arc_001")
	targetDir := filepath.Join(tempDir, "extracted")
	_ = os.MkdirAll(targetDir, 0755)

	f1 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603184130.ios")
	f2 := filepath.Join(targetDir, "DFV_FTDS_client_dsware-osd_1343471_20260603194200.ios")
	_ = os.WriteFile(f1, []byte("[2026-06-03 18:41:30] line 1\n"), 0644)
	_ = os.WriteFile(f2, []byte("[2026-06-03 19:42:00] line 2\n"), 0644)

	rule := `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios`
	consolidateRotatedLogsRecursivelyWithLogger(targetDir, nil, logger, rule)

	logContent, _, err := logger.GetLogs()
	if err != nil || logContent == "" {
		t.Fatalf("预期产生审计日志，实际为空或失败: %v", err)
	}

	if !strings.Contains(logContent, "[PREFIX-RULES]") {
		t.Errorf("未能记录 [PREFIX-RULES] 规则加载日志: %s", logContent)
	}
	if !strings.Contains(logContent, "[RULE-MATCH]") || !strings.Contains(logContent, "规则 #1") {
		t.Errorf("未能记录 [RULE-MATCH] 规则编号日志: %s", logContent)
	}
	if !strings.Contains(logContent, "[MERGE-EXEC]") || !strings.Contains(logContent, "DFV_FTDS_client_dsware-osd_1343471_show.ios") {
		t.Errorf("未能记录 [MERGE-EXEC] 合并命中日志: %s", logContent)
	}
}

// TestExtractArchiveCustomPrefixes_VariousFileFormats 测试真实环境下不同的文件轮转后缀形态
func TestExtractArchiveCustomPrefixes_VariousFileFormats(t *testing.T) {
	testScenarios := []struct {
		name     string
		files    []string
		expected string
	}{
		{
			name:     "后缀为 .ios.1 轮转",
			files:    []string{"DFV_FTDS_client_dsware-osd_1343471.ios", "DFV_FTDS_client_dsware-osd_1343471.ios.1"},
			expected: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
		{
			name:     "后缀为 .1.ios 轮转",
			files:    []string{"DFV_FTDS_client_dsware-osd_1343471.ios", "DFV_FTDS_client_dsware-osd_1343471.1.ios"},
			expected: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
		{
			name:     "单文件 .ios",
			files:    []string{"DFV_FTDS_client_dsware-osd_1343471.ios"},
			expected: "DFV_FTDS_client_dsware-osd_1343471_show.ios",
		},
	}

	rule := `DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios`

	for _, sc := range testScenarios {
		t.Run(sc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			for _, fn := range sc.files {
				_ = os.WriteFile(filepath.Join(tempDir, fn), []byte("content line\n"), 0644)
			}

			consolidateRotatedLogsRecursively(tempDir, nil, rule)

			expPath := filepath.Join(tempDir, sc.expected)
			if _, err := os.Stat(expPath); err != nil {
				entries, _ := os.ReadDir(tempDir)
				var actual []string
				for _, e := range entries {
					actual = append(actual, e.Name())
				}
				t.Fatalf("[%s] 预期生成 %s 不存在！实际目录中的文件为: %v", sc.name, sc.expected, actual)
			}
		})
	}
}

// createSampleRar4 creates a valid uncompressed RAR 4 archive on disk with the given file and line count
func createSampleRar4(tb testing.TB, archivePath, innerFileName string, lines int) int64 {
	tb.Helper()
	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 12:00:%02d [INFO] item=%d status=OK\n", i%60, i))
	}
	content := []byte(contentBuilder.String())

	buf := new(bytes.Buffer)
	// 1. Marker block
	buf.Write([]byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00})

	// 2. Main Archive Header (blockArc = 0x73)
	mainBody := new(bytes.Buffer)
	mainBody.WriteByte(0x73)
	binary.Write(mainBody, binary.LittleEndian, uint16(0x0000))     // Flags
	binary.Write(mainBody, binary.LittleEndian, uint16(7+2+4))      // HeadSize = 13 bytes
	binary.Write(mainBody, binary.LittleEndian, uint16(0x0000))     // Reserved1
	binary.Write(mainBody, binary.LittleEndian, uint32(0x00000000)) // Reserved2
	mainCRC := uint16(crc32.ChecksumIEEE(mainBody.Bytes()))
	binary.Write(buf, binary.LittleEndian, mainCRC)
	buf.Write(mainBody.Bytes())

	// 3. File Header (blockFile = 0x74)
	fileBody := new(bytes.Buffer)
	fileBody.WriteByte(0x74)
	binary.Write(fileBody, binary.LittleEndian, uint16(0x8000)) // Flags: blockHasData
	headSize := uint16(7 + 4 + 4 + 1 + 4 + 4 + 1 + 1 + 2 + 4 + len(innerFileName))
	binary.Write(fileBody, binary.LittleEndian, headSize)
	binary.Write(fileBody, binary.LittleEndian, uint32(len(content))) // PackSize
	binary.Write(fileBody, binary.LittleEndian, uint32(len(content))) // UnpSize
	fileBody.WriteByte(3)                                             // HostOS = Unix
	fileCRC := crc32.ChecksumIEEE(content)
	binary.Write(fileBody, binary.LittleEndian, fileCRC)
	binary.Write(fileBody, binary.LittleEndian, uint32(0x50000000)) // FileTime
	fileBody.WriteByte(0x14)                                        // UnpVer = 20 (2.0)
	fileBody.WriteByte(0x30)                                        // Method = 0x30 ('0' stored)
	binary.Write(fileBody, binary.LittleEndian, uint16(len(innerFileName)))
	binary.Write(fileBody, binary.LittleEndian, uint32(0x81a40000)) // Attributes: regular file 0644
	fileBody.WriteString(innerFileName)

	fileHeadCRC := uint16(crc32.ChecksumIEEE(fileBody.Bytes()))
	binary.Write(buf, binary.LittleEndian, fileHeadCRC)
	buf.Write(fileBody.Bytes())

	// 4. File Data
	buf.Write(content)

	// 5. End Archive Header (blockEnd = 0x7b)
	endBody := new(bytes.Buffer)
	endBody.WriteByte(0x7b)
	binary.Write(endBody, binary.LittleEndian, uint16(0x4000)) // Flags
	binary.Write(endBody, binary.LittleEndian, uint16(7))      // HeadSize
	endCRC := uint16(crc32.ChecksumIEEE(endBody.Bytes()))
	binary.Write(buf, binary.LittleEndian, endCRC)
	buf.Write(endBody.Bytes())

	if err := os.WriteFile(archivePath, buf.Bytes(), 0644); err != nil {
		tb.Fatalf("写入测试 RAR 归档失败: %v", err)
	}
	return int64(lines)
}

func TestDetectArchiveTypeByMagic(t *testing.T) {
	tempDir := t.TempDir()

	tests := []struct {
		name     string
		header   []byte
		expected archiveType
	}{
		{
			name:     "RAR 4.x Magic",
			header:   []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00, 0x01, 0x02},
			expected: archRar,
		},
		{
			name:     "RAR 5.x Magic",
			header:   []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00, 0x00},
			expected: archRar,
		},
		{
			name:     "7z Magic",
			header:   []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C, 0x00},
			expected: arch7z,
		},
		{
			name:     "ZIP Magic",
			header:   []byte{0x50, 0x4B, 0x03, 0x04, 0x0A, 0x00},
			expected: archZip,
		},
		{
			name:     "XZ Magic",
			header:   []byte{0xFD, 0x37, 0x7A, 0x58, 0x5A, 0x00, 0x00},
			expected: archSingleXz,
		},
		{
			name:     "Zstd Magic",
			header:   []byte{0x28, 0xB5, 0x2F, 0xFD, 0x00, 0x00},
			expected: archSingleZst,
		},
		{
			name:     "LZ4 Magic",
			header:   []byte{0x04, 0x22, 0x4D, 0x18, 0x00, 0x00},
			expected: archSingleLz4,
		},
		{
			name:     "GZIP Magic",
			header:   []byte{0x1F, 0x8B, 0x08, 0x00},
			expected: archSingleGz,
		},
		{
			name:     "BZIP2 Magic",
			header:   []byte{0x42, 0x5A, 0x68, 0x39},
			expected: archSingleBz2,
		},
		{
			name: "POSIX_TAR_ustar_Magic",
			header: func() []byte {
				buf := make([]byte, 512)
				copy(buf[257:], []byte("ustar\x00"))
				return buf
			}(),
			expected: archTar,
		},
		{
			name:     "Plain_Text_Log_File",
			header:   []byte("2026-10-15 10:00:00 [INFO] log line\n"),
			expected: archNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filePath := filepath.Join(tempDir, "magic_test_"+tt.name+".dat")
			if err := os.WriteFile(filePath, tt.header, 0644); err != nil {
				t.Fatal(err)
			}
			got := detectArchiveTypeByMagic(filePath)
			if got != tt.expected {
				t.Errorf("[%s] detectArchiveTypeByMagic got %v, expected %v", tt.name, got, tt.expected)
			}
		})
	}
}

func TestGetArchiveType_AllFormats(t *testing.T) {
	tempDir := t.TempDir()

	testCases := []struct {
		filename string
		expected archiveType
		baseName string
	}{
		{"cluster.tar.gz", archTarGz, "cluster"},
		{"cluster.tgz", archTarGz, "cluster"},
		{"cluster.tar.bz2", archTarBz2, "cluster"},
		{"cluster.tbz2", archTarBz2, "cluster"},
		{"cluster.tar.xz", archTarXz, "cluster"},
		{"cluster.txz", archTarXz, "cluster"},
		{"cluster.tar.zst", archTarZst, "cluster"},
		{"cluster.tzst", archTarZst, "cluster"},
		{"cluster.tar.lz4", archTarLz4, "cluster"},
		{"cluster.tlz4", archTarLz4, "cluster"},
		{"cluster.tar", archTar, "cluster"},
		{"cluster.zip", archZip, "cluster"},
		{"cluster.7z", arch7z, "cluster"},
		{"cluster.rar", archRar, "cluster"},
		{"syslog.gz", archSingleGz, "syslog"},
		{"syslog.bz2", archSingleBz2, "syslog"},
		{"syslog.xz", archSingleXz, "syslog"},
		{"syslog.zst", archSingleZst, "syslog"},
		{"syslog.lz4", archSingleLz4, "syslog"},
	}

	for _, tc := range testCases {
		filePath := filepath.Join(tempDir, tc.filename)
		_ = os.WriteFile(filePath, []byte("dummy"), 0644)
		if got := getArchiveType(filePath); got != tc.expected {
			t.Errorf("getArchiveType(%s) = %v, expected %v", tc.filename, got, tc.expected)
		}
		if base := getCleanArchiveBase(tc.filename, tc.expected); base != tc.baseName {
			t.Errorf("getCleanArchiveBase(%s) = %s, expected %s", tc.filename, base, tc.baseName)
		}
	}
}

func createSampleTar(tb testing.TB, archivePath, innerFileName string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		tb.Fatalf("创建 tar 失败: %v", err)
	}
	defer outFile.Close()

	tw := tar.NewWriter(outFile)
	defer tw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	content := []byte(contentBuilder.String())
	hdr := &tar.Header{
		Name: innerFileName,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		tb.Fatalf("写入 tar 头失败: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		tb.Fatalf("写入 tar 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleTarXz(tb testing.TB, archivePath, innerFileName string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		tb.Fatalf("创建 tar.xz 失败: %v", err)
	}
	defer outFile.Close()

	xw, err := xz.NewWriter(outFile)
	if err != nil {
		tb.Fatalf("创建 xz writer 失败: %v", err)
	}
	defer xw.Close()

	tw := tar.NewWriter(xw)
	defer tw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	content := []byte(contentBuilder.String())
	hdr := &tar.Header{
		Name: innerFileName,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		tb.Fatalf("写入 tar 头失败: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		tb.Fatalf("写入 tar 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleSingleXz(tb testing.TB, filePath string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(filePath)
	if err != nil {
		tb.Fatalf("创建 xz 失败: %v", err)
	}
	defer outFile.Close()

	xw, err := xz.NewWriter(outFile)
	if err != nil {
		tb.Fatalf("创建 xz writer 失败: %v", err)
	}
	defer xw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	if _, err := xw.Write([]byte(contentBuilder.String())); err != nil {
		tb.Fatalf("写入 xz 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleTarZst(tb testing.TB, archivePath, innerFileName string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		tb.Fatalf("创建 tar.zst 失败: %v", err)
	}
	defer outFile.Close()

	zw, err := zstd.NewWriter(outFile)
	if err != nil {
		tb.Fatalf("创建 zstd writer 失败: %v", err)
	}
	defer zw.Close()

	tw := tar.NewWriter(zw)
	defer tw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	content := []byte(contentBuilder.String())
	hdr := &tar.Header{
		Name: innerFileName,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		tb.Fatalf("写入 tar 头失败: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		tb.Fatalf("写入 tar 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleSingleZst(tb testing.TB, filePath string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(filePath)
	if err != nil {
		tb.Fatalf("创建 zst 失败: %v", err)
	}
	defer outFile.Close()

	zw, err := zstd.NewWriter(outFile)
	if err != nil {
		tb.Fatalf("创建 zstd writer 失败: %v", err)
	}
	defer zw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	if _, err := zw.Write([]byte(contentBuilder.String())); err != nil {
		tb.Fatalf("写入 zst 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleTarLz4(tb testing.TB, archivePath, innerFileName string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		tb.Fatalf("创建 tar.lz4 失败: %v", err)
	}
	defer outFile.Close()

	lw := lz4.NewWriter(outFile)
	defer lw.Close()

	tw := tar.NewWriter(lw)
	defer tw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	content := []byte(contentBuilder.String())
	hdr := &tar.Header{
		Name: innerFileName,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		tb.Fatalf("写入 tar 头失败: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		tb.Fatalf("写入 tar 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleSingleLz4(tb testing.TB, filePath string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(filePath)
	if err != nil {
		tb.Fatalf("创建 lz4 失败: %v", err)
	}
	defer outFile.Close()

	lw := lz4.NewWriter(outFile)
	defer lw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	if _, err := lw.Write([]byte(contentBuilder.String())); err != nil {
		tb.Fatalf("写入 lz4 内容失败: %v", err)
	}
	return int64(lines)
}

func createSampleSingleGz(tb testing.TB, filePath string, lines int) int64 {
	tb.Helper()
	outFile, err := os.Create(filePath)
	if err != nil {
		tb.Fatalf("创建 gz 失败: %v", err)
	}
	defer outFile.Close()

	gw := gzip.NewWriter(outFile)
	defer gw.Close()

	var contentBuilder strings.Builder
	for i := 1; i <= lines; i++ {
		contentBuilder.WriteString(fmt.Sprintf("2026-10-15 14:00:%02d [INFO] line=%d status=OK\n", i%60, i))
	}
	if _, err := gw.Write([]byte(contentBuilder.String())); err != nil {
		tb.Fatalf("写入 gz 内容失败: %v", err)
	}
	return int64(lines)
}

func TestExtractArchive_Rar(t *testing.T) {
	tempDir := t.TempDir()
	archivePath := filepath.Join(tempDir, "cluster_dump.rar")
	targetDir := filepath.Join(tempDir, "extracted")

	expectedLines := createSampleRar4(t, archivePath, "node1_osd.log", 150)

	fileList, totalLines, err := ExtractArchive(archivePath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive(.rar) 失败: %v", err)
	}

	if totalLines != expectedLines {
		t.Errorf("预期总行数 %d，实际得到: %d", expectedLines, totalLines)
	}

	var foundFile bool
	for _, f := range fileList {
		if strings.HasSuffix(f.RelativePath, "node1_osd.log") {
			foundFile = true
			if f.LineCount != expectedLines {
				t.Errorf("文件 node1_osd.log 行数统计异常: 预期 %d, 实际 %d", expectedLines, f.LineCount)
			}
		}
	}
	if !foundFile {
		t.Errorf("解压产物中未找到 node1_osd.log, 实际文件列表: %+v", fileList)
	}

	extractedPath := filepath.Join(targetDir, "node1_osd.log")
	data, err := os.ReadFile(extractedPath)
	if err != nil {
		t.Fatalf("读取解压后文件失败: %v", err)
	}
	if !strings.Contains(string(data), "[INFO] item=1 status=OK") {
		t.Errorf("解压后文件内容不匹配: %s", string(data[:100]))
	}
}

func TestExtractArchive_Rar_MagicFallback(t *testing.T) {
	tempDir := t.TempDir()
	archivePath := filepath.Join(tempDir, "cluster_backup.log")
	targetDir := filepath.Join(tempDir, "extracted")

	expectedLines := createSampleRar4(t, archivePath, "inner_service.log", 80)

	fileList, totalLines, err := ExtractArchive(archivePath, targetDir)
	if err != nil {
		t.Fatalf("ExtractArchive(cluster_backup.log with RAR magic) 失败: %v", err)
	}

	if totalLines != expectedLines {
		t.Errorf("基于魔数兜底解压预期总行数 %d，实际得到: %d", expectedLines, totalLines)
	}

	extractedPath := filepath.Join(targetDir, "inner_service.log")
	if _, err := os.Stat(extractedPath); os.IsNotExist(err) {
		t.Fatalf("解压目录下未生成 inner_service.log, 说明魔数兜底解压未能正常生效！实际产物: %+v", fileList)
	}
}

func TestExtractArchive_XZ(t *testing.T) {
	tempDir := t.TempDir()

	// 1. .tar.xz
	tarXzPath := filepath.Join(tempDir, "sosreport_ceph.tar.xz")
	extractDir1 := filepath.Join(tempDir, "extracted_tarxz")
	expLines1 := createSampleTarXz(t, tarXzPath, "var/log/ceph/ceph.log", 120)

	files1, lines1, err := ExtractArchive(tarXzPath, extractDir1)
	if err != nil {
		t.Fatalf("ExtractArchive(.tar.xz) 失败: %v", err)
	}
	if lines1 != expLines1 {
		t.Errorf("tar.xz 总行数预期 %d, 实际: %d", expLines1, lines1)
	}
	if len(files1) == 0 {
		t.Errorf("tar.xz 未解压出任何文件")
	}

	// 2. single .xz
	singleXzPath := filepath.Join(tempDir, "messages.xz")
	extractDir2 := filepath.Join(tempDir, "extracted_xz")
	expLines2 := createSampleSingleXz(t, singleXzPath, 90)

	files2, lines2, err := ExtractArchive(singleXzPath, extractDir2)
	if err != nil {
		t.Fatalf("ExtractArchive(.xz) 失败: %v", err)
	}
	if lines2 != expLines2 {
		t.Errorf("single xz 总行数预期 %d, 实际: %d", expLines2, lines2)
	}
	if len(files2) == 0 {
		t.Errorf("single xz 未解压出任何文件")
	}
}

func TestExtractArchive_Zstandard(t *testing.T) {
	tempDir := t.TempDir()

	// 1. .tar.zst
	tarZstPath := filepath.Join(tempDir, "k8s_audit.tar.zst")
	extractDir1 := filepath.Join(tempDir, "extracted_tarzst")
	expLines1 := createSampleTarZst(t, tarZstPath, "audit/audit.log", 110)

	files1, lines1, err := ExtractArchive(tarZstPath, extractDir1)
	if err != nil {
		t.Fatalf("ExtractArchive(.tar.zst) 失败: %v", err)
	}
	if lines1 != expLines1 {
		t.Errorf("tar.zst 总行数预期 %d, 实际: %d", expLines1, lines1)
	}
	if len(files1) == 0 {
		t.Errorf("tar.zst 未解压出任何文件")
	}

	// 2. single .zst
	singleZstPath := filepath.Join(tempDir, "journal.zst")
	extractDir2 := filepath.Join(tempDir, "extracted_zst")
	expLines2 := createSampleSingleZst(t, singleZstPath, 75)

	files2, lines2, err := ExtractArchive(singleZstPath, extractDir2)
	if err != nil {
		t.Fatalf("ExtractArchive(.zst) 失败: %v", err)
	}
	if lines2 != expLines2 {
		t.Errorf("single zst 总行数预期 %d, 实际: %d", expLines2, lines2)
	}
	if len(files2) == 0 {
		t.Errorf("single zst 未解压出任何文件")
	}
}

func TestExtractArchive_LZ4(t *testing.T) {
	tempDir := t.TempDir()

	// 1. .tar.lz4
	tarLz4Path := filepath.Join(tempDir, "kafka_broker.tar.lz4")
	extractDir1 := filepath.Join(tempDir, "extracted_tarlz4")
	expLines1 := createSampleTarLz4(t, tarLz4Path, "broker.log", 65)

	files1, lines1, err := ExtractArchive(tarLz4Path, extractDir1)
	if err != nil {
		t.Fatalf("ExtractArchive(.tar.lz4) 失败: %v", err)
	}
	if lines1 != expLines1 {
		t.Errorf("tar.lz4 总行数预期 %d, 实际: %d", expLines1, lines1)
	}
	if len(files1) == 0 {
		t.Errorf("tar.lz4 未解压出任何文件")
	}

	// 2. single .lz4
	singleLz4Path := filepath.Join(tempDir, "clickhouse.lz4")
	extractDir2 := filepath.Join(tempDir, "extracted_lz4")
	expLines2 := createSampleSingleLz4(t, singleLz4Path, 50)

	files2, lines2, err := ExtractArchive(singleLz4Path, extractDir2)
	if err != nil {
		t.Fatalf("ExtractArchive(.lz4) 失败: %v", err)
	}
	if lines2 != expLines2 {
		t.Errorf("single lz4 总行数预期 %d, 实际: %d", expLines2, lines2)
	}
	if len(files2) == 0 {
		t.Errorf("single lz4 未解压出任何文件")
	}
}

func TestExtractArchive_PlainTar_MagicFallback(t *testing.T) {
	tempDir := t.TempDir()
	// 用户上传了一个未经压缩的 tar 包，但文件被命名为 cluster_dump.dat (无 .tar 后缀)
	tarPath := filepath.Join(tempDir, "cluster_dump.dat")
	extractDir := filepath.Join(tempDir, "extracted")
	expLines := createSampleTar(t, tarPath, "service_osd.log", 85)

	files, lines, err := ExtractArchive(tarPath, extractDir)
	if err != nil {
		t.Fatalf("基于 ustar 魔数提取纯 tar 失败: %v", err)
	}
	if lines != expLines {
		t.Errorf("纯 tar 解包总行数预期 %d, 实际: %d", expLines, lines)
	}
	if len(files) == 0 {
		t.Errorf("未解压出任何文件")
	}
	if _, err := os.Stat(filepath.Join(extractDir, "service_osd.log")); os.IsNotExist(err) {
		t.Errorf("目标文件 service_osd.log 未生成")
	}
}

func TestExtractArchive_StreamSniffing_NoExtension(t *testing.T) {
	tempDir := t.TempDir()

	// 1. Zstandard 压缩的 Tar 归档，但无任何扩展名 (文件名为 "zst_tar_no_ext")
	zstTarPath := filepath.Join(tempDir, "zst_tar_no_ext")
	extractDir1 := filepath.Join(tempDir, "extracted_zst_tar")
	expLines1 := createSampleTarZst(t, zstTarPath, "daemon.log", 100)

	files1, lines1, err := ExtractArchive(zstTarPath, extractDir1)
	if err != nil {
		t.Fatalf("流嗅探解包无后缀 zstd tar 归档失败: %v", err)
	}
	if lines1 != expLines1 {
		t.Errorf("无后缀 zstd tar 行数预期 %d, 实际: %d", expLines1, lines1)
	}
	if _, err := os.Stat(filepath.Join(extractDir1, "daemon.log")); os.IsNotExist(err) {
		t.Errorf("嗅探解包产物 daemon.log 不存在！文件列表: %+v", files1)
	}

	// 2. GZIP 压缩的单个日志文件，被命名为 "plain_gz_no_ext.log" (扩展名为 .log，带 GZIP 魔数，但非 Tarball)
	gzSinglePath := filepath.Join(tempDir, "plain_gz_no_ext.log")
	extractDir2 := filepath.Join(tempDir, "extracted_gz_single")
	expLines2 := createSampleSingleGz(t, gzSinglePath, 60)

	files2, lines2, err := ExtractArchive(gzSinglePath, extractDir2)
	if err != nil {
		t.Fatalf("流嗅探提取伪装成 .log 的 gzip 单文件日志失败: %v", err)
	}
	if lines2 != expLines2 {
		t.Errorf("单文件 gzip 伪装包行数预期 %d, 实际: %d", expLines2, lines2)
	}
	if len(files2) == 0 {
		t.Errorf("未能生成单文件解压产物！实际: %+v", files2)
	}
}

func TestExtractArchive_Nested_MixedFormats(t *testing.T) {
	tempDir := t.TempDir()
	outerPath := filepath.Join(tempDir, "outer_bundle.tar.gz")
	extractDir := filepath.Join(tempDir, "extracted_nested")

	// 构建内层子压缩包：
	// 1. node1_logs.tar.xz (内含 node1.log)
	// 2. node2_journal.zst (单个 zst 日志)
	subDir := filepath.Join(tempDir, "sub_archives")
	_ = os.MkdirAll(subDir, 0755)
	innerTarXz := filepath.Join(subDir, "node1_logs.tar.xz")
	lines1 := createSampleTarXz(t, innerTarXz, "node1.log", 50)
	innerZst := filepath.Join(subDir, "node2_journal.zst")
	lines2 := createSampleSingleZst(t, innerZst, 40)

	// 打包外层 outer_bundle.tar.gz
	outFile, err := os.Create(outerPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	for _, p := range []string{innerTarXz, innerZst} {
		data, _ := os.ReadFile(p)
		hdr := &tar.Header{
			Name: filepath.Base(p),
			Mode: 0644,
			Size: int64(len(data)),
		}
		_ = tw.WriteHeader(hdr)
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outFile.Close()

	// 执行全量解包与嵌套解包
	files, totalLines, err := ExtractArchive(outerPath, extractDir)
	if err != nil {
		t.Fatalf("多层混合格式嵌套解包失败: %v", err)
	}

	expectedTotal := lines1 + lines2
	if totalLines != expectedTotal {
		t.Errorf("多层嵌套解压总行数预期 %d, 实际得到: %d", expectedTotal, totalLines)
	}
	if len(files) < 2 {
		t.Errorf("预期解压出至少 2 个文件，实际文件列表: %+v", files)
	}
}

func TestExtractZip_GBKChineseFilenames(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "gbk_zip_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	zipPath := filepath.Join(tempDir, "gbk_test.zip")
	destDir := filepath.Join(tempDir, "extracted")

	// 构建一个使用 GBK 编码内部文件/目录名且未置位 bit 11 的 Zip 包 (模拟 Windows 压缩包)
	outFile, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(outFile)

	gbkEncoder := simplifiedchinese.GBK.NewEncoder()
	entry1, _, _ := transform.Bytes(gbkEncoder, []byte("故障日志目录/存储异常.log"))
	entry2, _, _ := transform.Bytes(gbkEncoder, []byte("服务配置.csv"))

	h1 := &zip.FileHeader{
		Name:   string(entry1),
		Method: zip.Deflate,
		Flags:  0, // NonUTF8
	}
	w1, err := zw.CreateHeader(h1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w1.Write([]byte("line 1: osd timeout\nline 2: slow request\n"))

	h2 := &zip.FileHeader{
		Name:   string(entry2),
		Method: zip.Deflate,
		Flags:  0, // NonUTF8
	}
	w2, err := zw.CreateHeader(h2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("key,val\nport,8080\n"))

	_ = zw.Close()
	_ = outFile.Close()

	// 解压
	files, totalLines, appliedRule, err := ExtractArchiveWithCustomRulesAndLogger(zipPath, destDir, nil, nil)
	if err != nil {
		t.Fatalf("解压 GBK Zip 失败: %v", err)
	}
	if appliedRule != nil {
		t.Errorf("不应匹配定制规则")
	}
	if totalLines != 4 {
		t.Errorf("总行数预期 4，实际: %d", totalLines)
	}

	var foundDir, foundCsv bool
	for _, f := range files {
		if strings.Contains(f.RelativePath, "故障日志目录/存储异常.log") {
			foundDir = true
		}
		if f.RelativePath == "服务配置.csv" {
			foundCsv = true
		}
		if strings.Contains(f.RelativePath, "\\") {
			t.Errorf("相对路径包含 Windows 反斜杠: %s", f.RelativePath)
		}
	}

	if !foundDir {
		t.Errorf("未在解压结果中找到还原为 UTF-8 的 '故障日志目录/存储异常.log'，得到: %+v", files)
	}
	if !foundCsv {
		t.Errorf("未在解压结果中找到还原为 UTF-8 的 '服务配置.csv'，得到: %+v", files)
	}

	// 验证磁盘上的真实文件可由 UTF-8 路径直接打开
	realFile := filepath.Join(destDir, "故障日志目录", "存储异常.log")
	if _, err := os.Stat(realFile); err != nil {
		t.Errorf("磁盘上对应 UTF-8 文件不存在: %v", err)
	}
}

func TestExtractTar_GBKChineseFilenames(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "gbk_tar_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	tarPath := filepath.Join(tempDir, "gbk_test.tar")
	destDir := filepath.Join(tempDir, "extracted")

	outFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(outFile)

	gbkEncoder := simplifiedchinese.GBK.NewEncoder()
	entry1, _, _ := transform.Bytes(gbkEncoder, []byte("中文归档目录/节点状态.log"))
	content := []byte("2026-10-30 node healthy\n")

	hdr := &tar.Header{
		Name: string(entry1),
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(content)

	_ = tw.Close()
	_ = outFile.Close()

	files, totalLines, _, err := ExtractArchiveWithCustomRulesAndLogger(tarPath, destDir, nil, nil)
	if err != nil {
		t.Fatalf("解压 GBK Tar 失败: %v", err)
	}
	if totalLines != 1 {
		t.Errorf("总行数预期 1，实际: %d", totalLines)
	}

	var foundLog bool
	for _, f := range files {
		if strings.Contains(f.RelativePath, "中文归档目录/节点状态.log") {
			foundLog = true
		}
	}
	if !foundLog {
		t.Errorf("未在解压结果中找到 '中文归档目录/节点状态.log'，得到: %+v", files)
	}
}








