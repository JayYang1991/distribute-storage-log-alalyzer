package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

func TestSparseLineIndex(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "line_idx_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 创建一个约 5MB、含 60,000 行的测试文件
	filePath := filepath.Join(tempDir, "test_indexed.log")
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}

	totalLines := 60000
	payload := "2026-09-10 10:00:00 [INFO] log payload line data for testing sparse index\n"
	for i := 1; i <= totalLines; i++ {
		_, _ = f.WriteString(fmt.Sprintf("%06d: %s", i, payload))
	}
	_ = f.Close()

	// 1. 构建索引
	idx, err := GetOrBuildLineIndex(filePath)
	if err != nil {
		t.Fatalf("构建稀疏行号索引失败: %v", err)
	}
	if idx == nil {
		t.Fatal("期望返回稀疏索引，实际为 nil")
	}
	if idx.TotalLines != int64(totalLines) {
		t.Errorf("总行数不匹配: 期望 %d，实际 %d", totalLines, idx.TotalLines)
	}
	t.Logf("稀疏索引建立成功，总行数: %d，记录检查点数: %d", idx.TotalLines, len(idx.Offsets))

	// 2. 测试任意行秒级直达读取
	targetLines := []int{1, 5001, 12345, 30000, 59990}
	for _, target := range targetLines {
		start := time.Now()
		lines, _, _, err := ReadFileLinesWithIndex(filePath, target, 5)
		cost := time.Since(start)
		if err != nil {
			t.Fatalf("读取行 %d 失败: %v", target, err)
		}
		if len(lines) == 0 {
			t.Fatalf("行 %d 返回内容为空", target)
		}
		expectedPrefix := fmt.Sprintf("%06d:", target)
		if len(lines[0]) < len(expectedPrefix) || lines[0][:len(expectedPrefix)] != expectedPrefix {
			t.Errorf("行 %d 内容错误: 期望前缀 %s，实际 %s", target, expectedPrefix, lines[0])
		}
		t.Logf("跳转读取行 %d 耗时: %v (首行: %s)", target, cost, lines[0][:20])
	}

	// 3. 测试从持久化文件 (.lidx) 加载
	time.Sleep(50 * time.Millisecond) // 等待异步写入磁盘
	idxPath := filePath + ".lidx"
	loadedIdx, err := loadLineIndexFromDisk(idxPath, idx.FileSize, idx.ModTimeNano)
	if err != nil {
		t.Fatalf("从磁盘加载 .lidx 失败: %v", err)
	}
	if loadedIdx.TotalLines != idx.TotalLines || len(loadedIdx.Offsets) != len(idx.Offsets) {
		t.Fatalf("从磁盘恢复的索引数据不一致: %d vs %d", loadedIdx.TotalLines, idx.TotalLines)
	}
	t.Log("磁盘持久化 .lidx 校验成功")
}

func TestSingleflightPanicRecovery(t *testing.T) {
	var g singleflightGroup
	key := "test_panic_key"

	// 1. 验证回调函数发生 panic 时能够被平稳捕获并不死锁
	_, err := g.Do(key, func() (interface{}, error) {
		panic("simulated panic in singleflight")
	})
	if err == nil {
		t.Fatalf("期望发生 panic 并捕获为 error，但返回 err 为 nil")
	}
	t.Logf("成功捕获 panic 为错误: %v", err)

	// 2. 验证同一个 key 在 panic 后可以正常被再次调用，且不再残留死锁
	val, err2 := g.Do(key, func() (interface{}, error) {
		return "recovered_ok", nil
	})
	if err2 != nil {
		t.Fatalf("后续调用失败: %v", err2)
	}
	if val != "recovered_ok" {
		t.Fatalf("后续调用返回值不匹配: %v", val)
	}
	t.Log("panic 恢复后后续重入测试通过")
}

func TestReadFileLinesWithIndex_EncodingSupport(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "encoding_line_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. GBK 编码 CSV 文件 (模拟 Windows Excel 导出 CSV)
	gbkCsvPath := filepath.Join(tempDir, "excel_gbk.csv")
	gbkContent, _, _ := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte("序号,姓名,部门,状态\n1,张三,研发部,在职\n2,李四,运维部,离线\n"))
	if err := os.WriteFile(gbkCsvPath, gbkContent, 0644); err != nil {
		t.Fatal(err)
	}

	linesGbk, _, _, err := ReadFileLinesWithIndex(gbkCsvPath, 1, 10)
	if err != nil {
		t.Fatalf("读取 GBK CSV 失败: %v", err)
	}
	if len(linesGbk) != 3 {
		t.Fatalf("预期 3 行，实际: %d", len(linesGbk))
	}
	for i, line := range linesGbk {
		if !utf8.ValidString(line) {
			t.Errorf("第 %d 行不是有效 UTF-8: %s", i+1, line)
		}
	}
	if !strings.Contains(linesGbk[0], "序号,姓名") {
		t.Errorf("第 1 行表头解码失败: %s", linesGbk[0])
	}
	if !strings.Contains(linesGbk[1], "张三,研发部") {
		t.Errorf("第 2 行内容解码失败: %s", linesGbk[1])
	}

	// 2. 带 UTF-8 BOM 的 CSV 文件
	bomCsvPath := filepath.Join(tempDir, "utf8_bom.csv")
	bomContent := append([]byte{0xEF, 0xBB, 0xBF}, []byte("ID,告警级别,描述\n1,CRITICAL,磁盘心跳超时\n")...)
	if err := os.WriteFile(bomCsvPath, bomContent, 0644); err != nil {
		t.Fatal(err)
	}

	linesBom, _, _, err := ReadFileLinesWithIndex(bomCsvPath, 1, 10)
	if err != nil {
		t.Fatalf("读取 UTF-8 BOM CSV 失败: %v", err)
	}
	if len(linesBom) != 2 {
		t.Fatalf("预期 2 行，实际: %d", len(linesBom))
	}
	if strings.HasPrefix(linesBom[0], "\ufeff") {
		t.Errorf("首行 BOM 未被成功剥离: %s", linesBom[0])
	}
	if !strings.HasPrefix(linesBom[0], "ID,告警级别") {
		t.Errorf("首行内容错误: %s", linesBom[0])
	}

	// 3. UTF-16 LE 编码日志文件 (模拟 PowerShell 输出)
	utf16Path := filepath.Join(tempDir, "powershell_utf16.log")
	utf16Content, _, _ := transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), []byte("时间戳 [错误] 存储集群节点无法连通\n第二行正常日志\n"))
	if err := os.WriteFile(utf16Path, utf16Content, 0644); err != nil {
		t.Fatal(err)
	}

	linesUtf16, _, _, err := ReadFileLinesWithIndex(utf16Path, 1, 10)
	if err != nil {
		t.Fatalf("读取 UTF-16 LE 失败: %v", err)
	}
	if len(linesUtf16) != 2 {
		t.Fatalf("预期 2 行，实际: %d", len(linesUtf16))
	}
	if strings.Contains(linesUtf16[0], "\x00") {
		t.Errorf("UTF-16 包含残留 null 字节: %s", linesUtf16[0])
	}
	if !strings.Contains(linesUtf16[0], "存储集群节点无法连通") {
		t.Errorf("UTF-16 内容未正确解析: %s", linesUtf16[0])
	}
}

func TestReadFileLinesWithIndexAndStart_StartLine1SkipsSynchronousIndexBuild(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "large_initial_read.log")
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}

	const totalLines = 60000
	payload := "2026-12-17 12:00:00 [INFO] large file initial read without blocking on sparse index build\n"
	for i := 1; i <= totalLines; i++ {
		_, _ = fmt.Fprintf(f, "%06d: %s", i, payload)
	}
	_ = f.Close()

	// 1. startLine=1 从头打开 >4MB 大文件：不得同步扫描全文件生成 .lidx 阻塞首屏读取
	lines, hasMore, actualStart, _, err := ReadFileLinesWithIndexAndStart(filePath, 1, 50)
	if err != nil {
		t.Fatalf("ReadFileLinesWithIndexAndStart(start=1) 失败: %v", err)
	}
	if len(lines) != 50 || !hasMore || actualStart != 1 {
		t.Fatalf("预期返回 50 行且 hasMore=true, actualStart=1，实际 len=%d hasMore=%v actualStart=%d", len(lines), hasMore, actualStart)
	}
	if !strings.HasPrefix(lines[0], "000001:") {
		t.Fatalf("首行内容不匹配: %s", lines[0])
	}
	if _, statErr := os.Stat(filePath + ".lidx"); !os.IsNotExist(statErr) {
		t.Fatalf("startLine=1 不应同步生成 .lidx 索引文件，但检测到 statErr=%v", statErr)
	}

	// 2. startLine > 1 跳转读取：按需构建 .lidx 并利用索引秒级跳转
	jumpLines, jumpHasMore, jumpActualStart, jumpTotalLines, err := ReadFileLinesWithIndexAndStart(filePath, 5001, 5)
	if err != nil {
		t.Fatalf("ReadFileLinesWithIndexAndStart(start=5001) 失败: %v", err)
	}
	if len(jumpLines) != 5 || !jumpHasMore || jumpActualStart != 5001 || jumpTotalLines != totalLines {
		t.Fatalf("跳转读取返回值异常: len=%d hasMore=%v actualStart=%d totalLines=%d", len(jumpLines), jumpHasMore, jumpActualStart, jumpTotalLines)
	}
	if !strings.HasPrefix(jumpLines[0], "005001:") {
		t.Fatalf("跳转首行内容不匹配: %s", jumpLines[0])
	}
	if _, statErr := os.Stat(filePath + ".lidx"); statErr != nil {
		t.Fatalf("startLine=5001 后预期已生成 .lidx 索引文件，实际错误: %v", statErr)
	}
}
