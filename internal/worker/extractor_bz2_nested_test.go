package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dist-log-analyzer/internal/model"
)

// writeTarBytes 在内存中构建一个 tar 包
func writeTarBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatalf("tar WriteHeader failed: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar Write failed: %v", err)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

func writeTarGzBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatalf("tar WriteHeader failed: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar Write failed: %v", err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	return buf.Bytes()
}

// compressWithBzip2 调用系统 bzip2 工具压缩数据到 outPath (无 bzip2 时跳过测试)
func compressWithBzip2(t *testing.T, data []byte, outPath string) {
	t.Helper()
	if _, err := exec.LookPath("bzip2"); err != nil {
		t.Skip("系统未安装 bzip2 工具，跳过 bz2 解压用例")
	}
	tmpSrc := outPath + ".rawtar"
	if err := os.WriteFile(tmpSrc, data, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	defer os.Remove(tmpSrc)
	cmd := exec.Command("bzip2", "-z", "-f", tmpSrc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bzip2 压缩失败: %v, output: %s", err, string(out))
	}
	bz2Path := tmpSrc + ".bz2"
	defer os.Remove(bz2Path)
	compressed, err := os.ReadFile(bz2Path)
	if err != nil {
		t.Fatalf("读取压缩产物失败: %v", err)
	}
	if err := os.WriteFile(outPath, compressed, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
}

func TestExtractTarBz2_UnpackAndLineCount(t *testing.T) {
	src := filepath.Join(t.TempDir(), "cluster.tar.bz2")
	compressWithBzip2(t, writeTarBytes(t, map[string]string{
		"logs/osd.log": "line-one\nline-two\nline-three\n",
	}), src)

	dest := t.TempDir()
	lineMap := make(map[string]int64)
	if err := extractTarBz2(src, dest, lineMap); err != nil {
		t.Fatalf("extractTarBz2 失败: %v", err)
	}

	out := filepath.Join(dest, "logs", "osd.log")
	content, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("解压目标文件不存在: %v", err)
	}
	if string(content) != "line-one\nline-two\nline-three\n" {
		t.Errorf("解压内容不符: %q", string(content))
	}
	if lines := lineMap[out]; lines != 3 {
		t.Errorf("预期统计 3 行，实际: %d", lines)
	}
}

func TestExtractTarBz2_BadInputReturnsError(t *testing.T) {
	src := filepath.Join(t.TempDir(), "bad.tar.bz2")
	// 用随机非 bzip2 数据伪装 .tar.bz2 文件
	junk := bytes.Repeat([]byte("not-bz2-magic"), 64)
	if err := os.WriteFile(src, junk, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	dest := t.TempDir()
	err := extractTarBz2(src, dest, make(map[string]int64))
	if err == nil {
		t.Fatal("对非 bzip2 数据解压预期返回错误")
	}
}

func TestExtractSingleBz2_PlainLogFallback(t *testing.T) {
	src := filepath.Join(t.TempDir(), "system.log.bz2")
	compressWithBzip2(t, []byte("plain line 1\nplain line 2\n"), src)

	dest := t.TempDir()
	lineMap := make(map[string]int64)
	if err := extractSingleBz2(src, dest, lineMap); err != nil {
		t.Fatalf("extractSingleBz2 失败: %v", err)
	}

	// 非 tar 数据应回落为按 base 名输出的单文件
	out := filepath.Join(dest, "system.log")
	content, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("回落单文件不存在: %v", err)
	}
	if string(content) != "plain line 1\nplain line 2\n" {
		t.Errorf("内容不符: %q", string(content))
	}
	if lines := lineMap[out]; lines != 2 {
		t.Errorf("预期统计 2 行，实际: %d", lines)
	}
}

func TestExtractSingleBz2_TarPayloadDetectedAndUnpacked(t *testing.T) {
	src := filepath.Join(t.TempDir(), "bundle.log.bz2")
	compressWithBzip2(t, writeTarBytes(t, map[string]string{
		"osd.log": "tar-in-bz2 line\n",
	}), src)

	dest := t.TempDir()
	lineMap := make(map[string]int64)
	if err := extractSingleBz2(src, dest, lineMap); err != nil {
		t.Fatalf("extractSingleBz2 失败: %v", err)
	}

	out := filepath.Join(dest, "osd.log")
	content, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("tar 载荷未按 tar 解出 osd.log: %v", err)
	}
	if string(content) != "tar-in-bz2 line\n" {
		t.Errorf("内容不符: %q", string(content))
	}
	if lines := lineMap[out]; lines != 1 {
		t.Errorf("预期统计 1 行，实际: %d", lines)
	}
}

// walkFilesOfCtx 遍历目录，返回相对路径映射
func walkFilesOfCtx(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if model.IsInternalIndexFile(info.Name()) || strings.HasPrefix(info.Name(), ".") {
			return nil
		}
		data, rErr := os.ReadFile(p)
		if rErr == nil {
			files[p] = string(data)
		}
		return nil
	})
	return files
}

func TestUnpackNestedArchives_RecursiveExtractsInnerArchive(t *testing.T) {
	targetDir := t.TempDir()

	// 外层包内嵌套一个子压缩包: mid.tar.gz -> inner.tar.gz -> app.log
	innerTarGz := writeTarGzBytes(t, map[string]string{"app.log": "nested nested content\n"})
	midTarGz := writeTarGzBytes(t, map[string]string{"inner.tar.gz": string(innerTarGz)})

	lineMap := make(map[string]int64)
	if err := os.WriteFile(filepath.Join(targetDir, "mid.tar.gz"), midTarGz, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	unpackNestedArchives(targetDir, lineMap)

	// 两层递归最终应解出最内层 app.log
	found := false
	for p, content := range walkFilesOfCtx(t, targetDir) {
		if filepath.Base(p) == "app.log" {
			found = true
			if string(content) != "nested nested content\n" {
				t.Errorf("内层日志内容不符: %q", string(content))
			}
		}
	}
	if !found {
		t.Fatalf("嵌套解包后未发现最内层 app.log, 目录结构: %v", walkFilesOfCtx(t, targetDir))
	}
}

func TestUnpackNestedArchives_MergesSamePrefixArchives(t *testing.T) {
	targetDir := t.TempDir()

	// 同前缀 svc_ 的两个分卷压缩包，应合并解压到 svc 目录下
	if err := os.WriteFile(filepath.Join(targetDir, "svc_1.tar.gz"),
		writeTarGzBytes(t, map[string]string{"svc_part1.log": "part one\n"}), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "svc_2.tar.gz"),
		writeTarGzBytes(t, map[string]string{"svc_part2.log": "part two\n"}), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	lineMap := make(map[string]int64)
	unpackNestedArchives(targetDir, lineMap)

	files := walkFilesOfCtx(t, targetDir)
	var part1, part2 bool
	for p, content := range files {
		switch filepath.Base(p) {
		case "svc_part1.log":
			part1 = content == "part one\n"
		case "svc_part2.log":
			part2 = content == "part two\n"
		}
	}
	if !part1 || !part2 {
		t.Fatalf("同前缀分卷合并解压结果不符: %v", files)
	}

	total := int64(0)
	for _, v := range lineMap {
		total += v
	}
	if total != 2 {
		t.Errorf("lineMap 预期合计 2 行，实际: %d", total)
	}
}

func TestUnpackNestedArchives_CustomPrefixes(t *testing.T) {
	targetDir := t.TempDir()

	// 自定义前缀规则: osd_{pid:<n>} 按自定义前缀合并
	if err := os.WriteFile(filepath.Join(targetDir, "custom_osd_100.tar.gz"),
		writeTarGzBytes(t, map[string]string{"osd_100.log": "osd 100 log\n"}), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "custom_osd_200.tar.gz"),
		writeTarGzBytes(t, map[string]string{"osd_200.log": "osd 200 log\n"}), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	lineMap := make(map[string]int64)
	// 通过 WithRules 包装入口传入 nil 规则，覆盖 unpackNestedArchivesWithRules wrapper
	unpackNestedArchivesWithRules(targetDir, lineMap, nil, `((.+))_osd_(\d+) -> {prefix}_osd.txt`)

	files := walkFilesOfCtx(t, targetDir)
	var log100, log200 bool
	for p, content := range files {
		switch filepath.Base(p) {
		case "osd_100.log":
			log100 = content == "osd 100 log\n"
		case "osd_200.log":
			log200 = content == "osd 200 log\n"
		}
	}
	if !log100 || !log200 {
		t.Fatalf("自定义前缀合并解压结果不符: %v", files)
	}
}

func TestConcurrentLineMap_SnapshotIsolation(t *testing.T) {
	// 1. 普通快照：快照后继续修改不影响副本
	lm := newConcurrentLineMap(map[string]int64{"a": 1})
	lm.Set("b", 2)
	snap := lm.Snapshot()
	if snap["a"] != 1 || snap["b"] != 2 || len(snap) != 2 {
		t.Fatalf("快照内容不符: %v", snap)
	}
	lm.Set("a", 100)
	lm.Delete("b")
	if snap["a"] != 1 || snap["b"] != 2 {
		t.Errorf("快照不应随源 map 变化: %v", snap)
	}

	// 2. 并发安全（配合 -race 验证）
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			lm.Set(fmt.Sprintf("k%d", i), int64(i))
			_ = lm.Snapshot()
		}(i)
	}
	wg.Wait()

	// 3. nil 接收者与空 map
	var nilMap *concurrentLineMap
	if s := nilMap.Snapshot(); s == nil || len(s) != 0 {
		t.Errorf("nil 接收者应返回空 map，实际: %v", s)
	}
	empty := newConcurrentLineMap(nil)
	if s := empty.Snapshot(); s == nil || len(s) != 0 {
		t.Errorf("初始 nil 构造应返回空 map，实际: %v", s)
	}
}
