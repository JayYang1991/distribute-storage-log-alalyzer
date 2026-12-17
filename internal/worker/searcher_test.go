package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func generateSearchBenchmarkFiles(tb testing.TB, dir string, fileCount, linesPerFile int) {
	tb.Helper()
	for i := 0; i < fileCount; i++ {
		filePath := filepath.Join(dir, fmt.Sprintf("service_%d.log", i))
		f, err := os.Create(filePath)
		if err != nil {
			tb.Fatalf("创建文件失败: %v", err)
		}
		for j := 1; j <= linesPerFile; j++ {
			if j%400 == 0 {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [ERROR] connection reset by peer in storage pool node-%d req=%d\n", j%60, i, j))
			} else if j%100 == 0 {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [WARN] high latency detected partition=%d\n", j%60, i))
			} else {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [INFO] heartbeat ack received from cluster member-%d\n", j%60, i))
			}
		}
		_ = f.Close()
	}
}

func TestSearchLogsStreamingAndContext(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	generateSearchBenchmarkFiles(t, tempDir, 4, 1000)

	// 测试带上下文的关键词检索
	query := &model.SearchQuery{
		Keyword:      "connection reset",
		Level:        "ERROR",
		ContextLines: 2,
		Page:         1,
		PageSize:     10,
	}

	resp, err := SearchLogs(tempDir, query)
	if err != nil {
		t.Fatalf("SearchLogs 失败: %v", err)
	}

	if resp.TotalHits == 0 {
		t.Fatal("期望匹配到日志，实际 TotalHits 为 0")
	}
	if len(resp.Hits) == 0 {
		t.Fatal("期望返回 Hits，实际为 0")
	}

	for _, hit := range resp.Hits {
		if hit.Level != "ERROR" {
			t.Errorf("期望日志级别为 ERROR，实际为 %s", hit.Level)
		}
		if len(hit.ContextBefore) > 2 {
			t.Errorf("前置上下文行数超出预期: %d", len(hit.ContextBefore))
		}
	}
	if len(resp.FileSummaries) == 0 {
		t.Fatal("期望返回 FileSummaries，实际为空")
	}
	t.Logf("搜索成功，总命中数: %d，涉及文件数: %d (首项: %s, 命中: %d)，耗时: %d ms",
		resp.TotalHits, len(resp.FileSummaries), resp.FileSummaries[0].FilePath, resp.FileSummaries[0].TotalHits, resp.CostMS)
}

func BenchmarkSearchLogs(b *testing.B) {
	tempDir, err := os.MkdirTemp("", "search_bench_*")
	if err != nil {
		b.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 创建 8 个文件，每个 5000 行，共 40,000 行日志
	generateSearchBenchmarkFiles(b, tempDir, 8, 5000)

	query := &model.SearchQuery{
		Keyword:      "connection reset",
		ContextLines: 3,
		Page:         1,
		PageSize:     20,
	}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := SearchLogs(tempDir, query)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestSearchLogsChunkParallelAndCancellation(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_parallel_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 生成一个超过 33MB 的单文件日志，验证分块并行检索
	largeFilePath := filepath.Join(tempDir, "large_service.log")
	f, err := os.Create(largeFilePath)
	if err != nil {
		t.Fatal(err)
	}

	targetHits := map[int64]bool{
		100:    true,
		50000:  true,
		150000: true,
		250000: true,
		320000: true,
	}

	totalLines := 420000
	linePayload := "2026-09-09 12:00:00 [INFO] standard log event payload with padding text for sizing\n"
	for i := 1; i <= totalLines; i++ {
		if targetHits[int64(i)] {
			_, _ = f.WriteString(fmt.Sprintf("2026-09-09 12:00:00 [ERROR] specific_needle_for_parallel_test at line=%d\n", i))
		} else {
			_, _ = f.WriteString(linePayload)
		}
	}
	_ = f.Close()

	fi, err := os.Stat(largeFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() < largeFileParallelThreshold {
		t.Fatalf("测试文件大小为 %d 字节，未达到大文件分块阈值 %d", fi.Size(), largeFileParallelThreshold)
	}

	// 1. 验证多核分块并行检索准确性
	query := &model.SearchQuery{
		Keyword:  "specific_needle_for_parallel_test",
		Page:     1,
		PageSize: 10,
	}

	resp, err := SearchLogs(tempDir, query)
	if err != nil {
		t.Fatalf("SearchLogs 并行分块失败: %v", err)
	}

	if resp.TotalHits != int64(len(targetHits)) {
		t.Fatalf("期望命中 %d 条，实际命中 %d 条", len(targetHits), resp.TotalHits)
	}

	for _, hit := range resp.Hits {
		if !targetHits[hit.LineNumber] {
			t.Errorf("行号计算错误: 未知命中行号 %d", hit.LineNumber)
		}
	}
	t.Logf("大文件 (%d 字节) 分块并行检索验证成功，耗时: %d ms, 命中数: %d", fi.Size(), resp.CostMS, resp.TotalHits)

	// 2. 验证短期 LRU 缓存命中
	respCached, err := SearchLogs(tempDir, query)
	if err != nil {
		t.Fatalf("获取缓存结果失败: %v", err)
	}
	if respCached.TotalHits != resp.TotalHits {
		t.Fatalf("缓存结果不匹配: %d vs %d", respCached.TotalHits, resp.TotalHits)
	}
	t.Logf("缓存检索成功，耗时: %d ms (预期近乎 0ms)", respCached.CostMS)

	// 3. 验证级联取消机制
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消
	_, errCanceled := SearchLogsContext(ctx, tempDir, &model.SearchQuery{Keyword: "needle_canceled"})
	if errCanceled == nil {
		t.Fatal("期望被取消的 context 报错或中断，实际成功返回")
	}
	t.Logf("级联取消验证成功: %v", errCanceled)
}

func TestSearchWithBloomSkip(t *testing.T) {
	tempDir := t.TempDir()
	logPath := filepath.Join(tempDir, "large_sparse.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}

	// 构造 80,000 行日志 (大于 4MB 门槛，跨 5 个 Chunk)
	// 仅在第 68,200 行写入罕见关键短语 "disk_sector_corrupt"
	totalLines := 80000
	rareLine := 68200
	for i := 1; i <= totalLines; i++ {
		if i == rareLine {
			_, _ = f.WriteString(fmt.Sprintf("%06d: 2026-09-10 CRITICAL kernel: disk_sector_corrupt at lba 0x9900\n", i))
		} else {
			_, _ = f.WriteString(fmt.Sprintf("%06d: 2026-09-10 INFO heartbeat healthy node_%d\n", i, i%10))
		}
	}
	_ = f.Close()

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("获取文件状态失败: %v", err)
	}

	// 预先建立 Bloom 索引
	bloomIdx, err := GetOrBuildBloomIndex(logPath)
	if err != nil || bloomIdx == nil {
		t.Fatalf("构建布隆索引失败: %v", err)
	}

	// 执行并行检索
	hits, err := searchInSingleFileParallel(context.Background(), logPath, "large_sparse.log", fi.Size(), nil, []byte("disk_sector_corrupt"), false, false, false, "", 1, 100)
	if err != nil {
		t.Fatalf("searchInSingleFileParallel 失败: %v", err)
	}

	if len(hits) != 1 {
		t.Fatalf("检索命中数预期 1，实际: %d", len(hits))
	}

	if hits[0].LineNumber != int64(rareLine) {
		t.Fatalf("绝对行号对齐失败: 预期 %d, 实际 %d", rareLine, hits[0].LineNumber)
	}

	t.Logf("✔ 布隆过滤跳过 + 绝对行号对齐测试通过！命中行: %d, 内容: %s", hits[0].LineNumber, hits[0].Content)
}

// 模拟优化前的旧版本单文件扫描 (每行强制 string 转换与切片搬移，命中时走全量正则)
func searchInSingleFileLegacy(fullPath, relPath string, literalKw []byte, levelFilter string, contextLines int, maxHits int) []model.SearchHit {
	f, _ := os.Open(fullPath)
	defer f.Close()
	scanner := bufio.NewScanner(f)
	bufPtr := searchBufPool.Get().(*[]byte)
	defer searchBufPool.Put(bufPtr)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	var hits []model.SearchHit
	var ring []string
	var pending []*pendingSearchHit
	var lineNum int64

	for scanner.Scan() {
		lineNum++
		lineBytes := scanner.Bytes()
		if len(pending) > 0 {
			lineText := string(lineBytes)
			var active []*pendingSearchHit
			for _, p := range pending {
				p.hit.ContextAfter = append(p.hit.ContextAfter, lineText)
				p.remaining--
				if p.remaining <= 0 {
					hits = append(hits, p.hit)
				} else {
					active = append(active, p)
				}
			}
			pending = active
			if len(hits) >= maxHits {
				break
			}
		}

		lineLevel := detectLogLevelBytes(lineBytes)
		if levelFilter != "" && levelFilter != "ALL" {
			if !matchLogLevel(lineLevel, levelFilter) {
				if contextLines > 0 {
					pushToRing(&ring, string(lineBytes), contextLines)
				}
				continue
			}
		}

		matched := bytes.Contains(lineBytes, literalKw)
		if !matched {
			if contextLines > 0 {
				pushToRing(&ring, string(lineBytes), contextLines)
			}
			continue
		}

		lineText := string(lineBytes)
		contextBefore := make([]string, len(ring))
		copy(contextBefore, ring)

		newHit := model.SearchHit{
			FilePath:      relPath,
			LineNumber:    lineNum,
			Content:       lineText,
			Level:         lineLevel,
			Timestamp:     timeRegexList[0].FindString(lineText),
			ContextBefore: contextBefore,
			ContextAfter:  make([]string, 0, contextLines),
		}
		if contextLines == 0 {
			hits = append(hits, newHit)
			if len(hits) >= maxHits {
				break
			}
		} else {
			pending = append(pending, &pendingSearchHit{hit: newHit, remaining: contextLines})
		}
		if contextLines > 0 {
			pushToRing(&ring, lineText, contextLines)
		}
	}
	for _, p := range pending {
		hits = append(hits, p.hit)
	}
	return hits
}

func BenchmarkSearch_1_Legacy(b *testing.B) {
	tempDir, err := os.MkdirTemp("", "search_bench_leg_*")
	if err != nil {
		b.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	generateSearchBenchmarkFiles(b, tempDir, 1, 10000)
	testFile := filepath.Join(tempDir, "service_0.log")

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		hits := searchInSingleFileLegacy(testFile, "service_0.log", []byte("connection reset"), "ERROR", 2, 50)
		if len(hits) == 0 {
			b.Fatal("未命中")
		}
	}
}

func BenchmarkSearch_2_Optimized(b *testing.B) {
	tempDir, err := os.MkdirTemp("", "search_bench_opt_*")
	if err != nil {
		b.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	generateSearchBenchmarkFiles(b, tempDir, 1, 10000)
	testFile := filepath.Join(tempDir, "service_0.log")

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		hits := searchInSingleFile(context.Background(), testFile, "service_0.log", nil, []byte("connection reset"), true, false, false, "ERROR", 2, 50)
		if len(hits) == 0 {
			b.Fatal("未命中")
		}
	}
}

func TestSearchWholeWordMatching(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_ww_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir) // 清理临时文件

	logPath := filepath.Join(tempDir, "test.log")
	content := `line 1: this is a plain error message
line 2: system error_code=500 encountered
line 3: prefixmyerror happens here
line 4: error. at end of sentence
line 5: an Error with capital E
line 6: no matching word here
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. 常规子串匹配 (WholeWord: false, Keyword: "error") -> 应命中 line 1, 2, 3, 4, 5
	resSub, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:   "error",
		WholeWord: false,
	})
	if err != nil {
		t.Fatalf("SearchLogs sub failed: %v", err)
	}
	if resSub.TotalHits != 5 {
		t.Fatalf("expected 5 substring hits, got %d", resSub.TotalHits)
	}

	// 2. 全词匹配 (WholeWord: true, Keyword: "error") -> 仅应命中 line 1, 4, 5 (排除 line 2 的 error_code 与 line 3 的 prefixmyerror)
	resWW, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:   "error",
		WholeWord: true,
	})
	if err != nil {
		t.Fatalf("SearchLogs WW failed: %v", err)
	}
	if resWW.TotalHits != 3 {
		t.Fatalf("expected 3 whole word hits (lines 1, 4, 5), got %d: %+v", resWW.TotalHits, resWW.Hits)
	}

	// 3. 全词匹配 + 大小写敏感 (WholeWord: true, CaseSensitive: true, Keyword: "error") -> 仅命中 line 1, 4
	resWWCase, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:       "error",
		WholeWord:     true,
		CaseSensitive: true,
	})
	if err != nil {
		t.Fatalf("SearchLogs WW Case failed: %v", err)
	}
	if resWWCase.TotalHits != 2 {
		t.Fatalf("expected 2 case-sensitive whole word hits (lines 1, 4), got %d", resWWCase.TotalHits)
	}

	// 4. 全词匹配 + 正则模式 (WholeWord: true, IsRegex: true, Keyword: "error") -> 同样精准支持全词边界
	resWWRegex, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:   "error",
		IsRegex:   true,
		WholeWord: true,
	})
	if err != nil {
		t.Fatalf("SearchLogs WW Regex failed: %v", err)
	}
	if resWWRegex.TotalHits != 3 {
		t.Fatalf("expected 3 regex whole word hits, got %d", resWWRegex.TotalHits)
	}
}

func TestSearchHistogramAndTraceExtraction(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "hist_trace_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	content := "2026-09-12 10:00:00 [INFO] trace_id=trace-001 Gateway received request\n" +
		"2026-09-12 10:05:00 [WARN] trace_id=trace-001 slow response from upstream 850ms\n" +
		"2026-09-12 10:10:00 [ERROR] trace_id=trace-002 connection refused host=10.0.1.2\n" +
		"2026-09-12 10:15:00 [FATAL] trace_id=trace-002 panic: nil pointer dereference\n"

	filePath := filepath.Join(tempDir, "app.log")
	if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	resp, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword: "trace_id",
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}

	if resp.TotalHits != 4 {
		t.Fatalf("expected 4 hits, got %d", resp.TotalHits)
	}

	// 验证 TraceID 提取
	if len(resp.ExtractedTraces) != 2 {
		t.Errorf("expected 2 unique traces, got %d: %v", len(resp.ExtractedTraces), resp.ExtractedTraces)
	}

	// 验证时序直方图
	if len(resp.Histogram) == 0 {
		t.Errorf("expected histogram buckets, got empty")
	}

	// 验证 Facets
	if resp.Facets == nil || resp.Facets["level"] == nil {
		t.Fatalf("expected facets level map, got nil")
	}
	if resp.Facets["level"]["FATAL"] != 1 || resp.Facets["level"]["ERROR"] != 1 {
		t.Errorf("facets level count mismatch: %+v", resp.Facets["level"])
	}
}

func TestSearchSubstringNoFalseNegativeAndStableSort(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_sub_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 创建包含复合 token 的日志文件，例如 device_error_code
	log1 := filepath.Join(tempDir, "b_file.log")
	log2 := filepath.Join(tempDir, "a_file.log")
	content1 := "line 1: healthy\nline 2: dev_error_detected\nline 3: end\n"
	content2 := "line 1: other error happened\nline 2: normal\n"
	_ = os.WriteFile(log1, []byte(content1), 0644)
	_ = os.WriteFile(log2, []byte(content2), 0644)

	// 1. 普通子串检索 "error"：必须命中包含 "dev_error_detected" 和 "other error happened"
	resp, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:   "error",
		WholeWord: false,
	})
	if err != nil {
		t.Fatalf("SearchLogs failed: %v", err)
	}
	if resp.TotalHits != 2 {
		t.Fatalf("子串搜索未整词匹配期望命中 2 条，实际: %d", resp.TotalHits)
	}

	// 2. 验证稳定排序：a_file.log 应排在 b_file.log 之前
	if len(resp.Hits) >= 2 {
		if resp.Hits[0].FilePath != "a_file.log" || resp.Hits[1].FilePath != "b_file.log" {
			t.Fatalf("排序稳定性不符合预期: [%s, %s]", resp.Hits[0].FilePath, resp.Hits[1].FilePath)
		}
	}

	// 3. 整词检索 "error"：仅命中 "other error happened"，不命中 "dev_error_detected"
	respWW, err := SearchLogs(tempDir, &model.SearchQuery{
		Keyword:   "error",
		WholeWord: true,
	})
	if err != nil {
		t.Fatalf("SearchLogs wholeword failed: %v", err)
	}
	if respWW.TotalHits != 1 {
		t.Fatalf("整词搜索期望命中 1 条，实际: %d", respWW.TotalHits)
	}
	if respWW.Hits[0].FilePath != "a_file.log" {
		t.Fatalf("整词命中文件应为 a_file.log，实际: %s", respWW.Hits[0].FilePath)
	}
}

func TestDetectLogLevelAccuracy(t *testing.T) {
	cases := []struct {
		line     string
		expected string
	}{
		{
			line:     "[2026-06-03 00:12:03.351][1500003340000][WARN][2283013][INDEX][gc_worker.cc,6179,CheckIsShouldRevertToList]print: 47 messages suppressed.CheckIsShouldRevertToList,line=6179.",
			expected: "WARN",
		},
		{
			line:     "[2026-06-03 00:12:03.351][1500003340000][WARN][2283013][INDEX][gc_worker.cc,6179,CheckIsShouldRevertToList](T:0 INDEX_PELAGODB) record keyindexSize(362) ratio(58-57) free(57000-57606) plogId(402715676) db(kvs_db_k12_p1) mormalEC(1) StripSize(131072)",
			expected: "WARN",
		},
		{
			line:     "[2026-06-03 00:12:03.351][1500003340000][INFO][2283013][INDEX][gc_task.cc,1971,OpenPlogAndCalsWorkerNumber](T:0 INDEX_PELAGODB) pre do failed, plog_index:[402715676]",
			expected: "INFO",
		},
		{
			line:     "[2026-06-03 00:12:03.352][1500003340000][ERR][2283013][INDEX][gc_task.cc,2102,GeneralSceneBigPlogGcHandle](T:0 INDEX_PELAGODB) fail to create migrate id=402715676, type=5, sum_=0.",
			expected: "ERROR",
		},
		{
			line:     "[2026-06-03 00:12:03.351] [INFO] operation succeeded without error, error_code=0",
			expected: "INFO",
		},
		{
			line:     "[2026-06-03 00:12:03.351] [INFO] current status is active, carrier=eth0",
			expected: "INFO",
		},
	}

	for _, c := range cases {
		lvlBytes := detectLogLevelBytes([]byte(c.line))
		if lvlBytes != c.expected {
			t.Errorf("detectLogLevelBytes(%q) = %s, expected %s", c.line, lvlBytes, c.expected)
		}
		lvlStr := detectLogLevel(c.line)
		if lvlStr != c.expected {
			t.Errorf("detectLogLevel(%q) = %s, expected %s", c.line, lvlStr, c.expected)
		}
	}
}

func TestSingleFileUnlimitedSearchAndPagination(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "test_unlimited_search_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	targetFile := filepath.Join(tmpDir, "huge_service.log")
	f, err := os.Create(targetFile)
	if err != nil {
		t.Fatalf("创建大日志文件失败: %v", err)
	}

	w := bufio.NewWriterSize(f, 256*1024)
	totalTargetHits := 25000
	for i := 1; i <= totalTargetHits; i++ {
		fmt.Fprintf(w, "[2026-09-28 10:00:00.000] [INFO] Request id=%d processed successfully with keyword TARGET_KEYWORD\n", i)
	}
	w.Flush()
	f.Close()

	// 1. 查询第 1 页，每页 2000 条
	q1 := &model.SearchQuery{
		ArchiveID:    "test_archive",
		FilePath:     "huge_service.log",
		Keyword:      "TARGET_KEYWORD",
		Page:         1,
		PageSize:     2000,
		ContextLines: 0,
	}

	resp1, err := SearchLogsContext(context.Background(), tmpDir, q1)
	if err != nil {
		t.Fatalf("检索第 1 页失败: %v", err)
	}

	if resp1.TotalHits != int64(totalTargetHits) {
		t.Fatalf("单文件全量检索预期总命中数 %d，实际得到: %d (可能仍被旧限制截断)", totalTargetHits, resp1.TotalHits)
	}
	if len(resp1.Hits) != 2000 {
		t.Fatalf("第 1 页预期切片 2000 条，实际得到: %d", len(resp1.Hits))
	}
	if resp1.Hits[0].LineNumber != 1 {
		t.Errorf("第 1 页首项预期行号 1，实际: %d", resp1.Hits[0].LineNumber)
	}
	if resp1.Hits[1999].LineNumber != 2000 {
		t.Errorf("第 1 页末项预期行号 2000，实际: %d", resp1.Hits[1999].LineNumber)
	}

	// 2. 查询第 2 页，验证 10 分钟缓存与精准切片 (耗时应近乎 0ms)
	q2 := &model.SearchQuery{
		ArchiveID:    "test_archive",
		FilePath:     "huge_service.log",
		Keyword:      "TARGET_KEYWORD",
		Page:         2,
		PageSize:     2000,
		ContextLines: 0,
	}
	resp2, err := SearchLogsContext(context.Background(), tmpDir, q2)
	if err != nil {
		t.Fatalf("检索第 2 页失败: %v", err)
	}
	if resp2.TotalHits != int64(totalTargetHits) {
		t.Errorf("第 2 页缓存命中后 TotalHits 预期 %d，实际得到: %d", totalTargetHits, resp2.TotalHits)
	}
	if len(resp2.Hits) != 2000 {
		t.Fatalf("第 2 页预期切片 2000 条，实际得到: %d", len(resp2.Hits))
	}
	if resp2.Hits[0].LineNumber != 2001 {
		t.Errorf("第 2 页首项预期行号 2001，实际: %d", resp2.Hits[0].LineNumber)
	}
	if resp2.Hits[1999].LineNumber != 4000 {
		t.Errorf("第 2 页末项预期行号 4000，实际: %d", resp2.Hits[1999].LineNumber)
	}

	// 3. 查询最后一页 (第 13 页，剩余 1000 条)
	q13 := &model.SearchQuery{
		ArchiveID:    "test_archive",
		FilePath:     "huge_service.log",
		Keyword:      "TARGET_KEYWORD",
		Page:         13,
		PageSize:     2000,
		ContextLines: 0,
	}
	resp13, err := SearchLogsContext(context.Background(), tmpDir, q13)
	if err != nil {
		t.Fatalf("检索第 13 页失败: %v", err)
	}
	if len(resp13.Hits) != 1000 {
		t.Fatalf("第 13 页预期切片 1000 条，实际得到: %d", len(resp13.Hits))
	}
	if resp13.Hits[999].LineNumber != int64(totalTargetHits) {
		t.Errorf("最后一页末项预期行号 %d，实际: %d", totalTargetHits, resp13.Hits[999].LineNumber)
	}
}

func TestSearchLogsGlobalArchiveUnlimitedHits(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_unlimited_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 创建 4 个日志文件，每个文件包含 3,000 条匹配行，总共 12,000 条命中 (原上限为 5,000 条)
	totalFiles := 4
	linesPerFile := 3000
	expectedTotalHits := totalFiles * linesPerFile // 12,000

	for i := 0; i < totalFiles; i++ {
		filePath := filepath.Join(tempDir, fmt.Sprintf("cluster_node_%d.log", i))
		f, err := os.Create(filePath)
		if err != nil {
			t.Fatalf("创建测试文件失败: %v", err)
		}
		w := bufio.NewWriterSize(f, 64*1024)
		for j := 1; j <= linesPerFile; j++ {
			fmt.Fprintf(w, "[2026-10-09 10:%02d:%02d.000] [ERROR] node=%d disk_slow_heartbeat req_id=REQ_%d_%d\n",
				(j/60)%60, j%60, i, i, j)
		}
		w.Flush()
		f.Close()
	}

	// 1. 全包检索（FilePath 为空），请求第 1 页，每页 50 条
	query := &model.SearchQuery{
		ArchiveID:    "archive_unlimited",
		Keyword:      "disk_slow_heartbeat",
		Page:         1,
		PageSize:     50,
		ContextLines: 0,
	}

	resp, err := SearchLogsContext(context.Background(), tempDir, query)
	if err != nil {
		t.Fatalf("全包全量检索执行失败: %v", err)
	}

	if resp.TotalHits != int64(expectedTotalHits) {
		t.Fatalf("全包检索总命中数期望 %d，实际得到: %d (不应被旧 5000 限制截断)", expectedTotalHits, resp.TotalHits)
	}

	if len(resp.Hits) != 50 {
		t.Fatalf("第 1 页预期返回 50 条，实际得到: %d", len(resp.Hits))
	}

	if len(resp.FileSummaries) != totalFiles {
		t.Fatalf("预期 4 个文件摘要全部完整保留，实际得到: %d", len(resp.FileSummaries))
	}

	for _, fs := range resp.FileSummaries {
		if fs.TotalHits != int64(linesPerFile) {
			t.Errorf("文件 %s 命中数期望 %d，实际: %d", fs.FilePath, linesPerFile, fs.TotalHits)
		}
	}

	// 2. 验证时序直方图覆盖全量 12,000 条
	var histTotal int64 = 0
	for _, b := range resp.Histogram {
		histTotal += b.TotalCount
	}
	if histTotal != int64(expectedTotalHits) {
		t.Errorf("时序直方图总数期望 %d，实际: %d", expectedTotalHits, histTotal)
	}

	// 3. 验证翻页缓存有效性 (第 100 页，偏移量 4950~5000，跨过旧 5000 阈值)
	queryPage100 := &model.SearchQuery{
		ArchiveID:    "archive_unlimited",
		Keyword:      "disk_slow_heartbeat",
		Page:         100,
		PageSize:     50,
		ContextLines: 0,
	}
	respPage100, err := SearchLogsContext(context.Background(), tempDir, queryPage100)
	if err != nil {
		t.Fatalf("全包检索翻页失败: %v", err)
	}
	if respPage100.TotalHits != int64(expectedTotalHits) {
		t.Errorf("翻页 TotalHits 期望 %d，实际: %d", expectedTotalHits, respPage100.TotalHits)
	}
	if len(respPage100.Hits) != 50 {
		t.Fatalf("第 100 页预期返回 50 条，实际得到: %d", len(respPage100.Hits))
	}
	if respPage100.CostMS > 50 {
		t.Logf("缓存切片翻页耗时 %d ms (预期近乎 0ms)", respPage100.CostMS)
	}
}

func TestSearchLogs_BooleanTerms(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_bool_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	testFilePath := filepath.Join(tempDir, "cluster.log")
	content := "2026-09-09 10:00:01 [INFO] heartbeat normal node-1\n" +
		"2026-09-09 10:00:02 [ERROR] connection timeout detected on port 8080\n" +
		"2026-09-09 10:00:03 [WARN] heartbeat check failed due to timeout in worker-2\n" +
		"2026-09-09 10:00:04 [INFO] system running normally all ok\n"

	if err := os.WriteFile(testFilePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. 验证结构化 OR 检索: Terms ["heartbeat", "timeout"] -> 命中 L1(heartbeat), L2(timeout), L3(heartbeat & timeout)
	orQuery := &model.SearchQuery{
		ArchiveID: "test_bool",
		Terms:     []string{"heartbeat", "timeout"},
		Operator:  "OR",
		Page:      1,
		PageSize:  10,
	}
	orResp, err := SearchLogsContext(context.Background(), tempDir, orQuery)
	if err != nil {
		t.Fatalf("OR 检索失败: %v", err)
	}
	if orResp.TotalHits != 3 {
		t.Fatalf("OR 检索期望命中 3 行，实际命中 %d 行", orResp.TotalHits)
	}

	// 2. 验证字符串模拟 OR: Keyword "heartbeat | timeout" (is_regex: false) 兼容提取为 OR
	compatOrQuery := &model.SearchQuery{
		ArchiveID: "test_bool",
		Keyword:   "heartbeat | timeout",
		IsRegex:   false,
		Page:      1,
		PageSize:  10,
	}
	compatOrResp, err := SearchLogsContext(context.Background(), tempDir, compatOrQuery)
	if err != nil {
		t.Fatalf("兼容 OR 检索失败: %v", err)
	}
	if compatOrResp.TotalHits != 3 {
		t.Fatalf("兼容 OR 检索期望命中 3 行，实际命中 %d 行", compatOrResp.TotalHits)
	}

	// 3. 验证结构化 AND 检索: 两个词分隔出现 -> 仅命中 L3
	andQuery := &model.SearchQuery{
		ArchiveID: "test_bool",
		Terms:     []string{"heartbeat", "timeout"},
		Operator:  "AND",
		Page:      1,
		PageSize:  10,
	}
	andResp, err := SearchLogsContext(context.Background(), tempDir, andQuery)
	if err != nil {
		t.Fatalf("AND 检索失败: %v", err)
	}
	if andResp.TotalHits != 1 {
		t.Fatalf("AND 检索期望命中 1 行，实际命中 %d 行", andResp.TotalHits)
	}
	if len(andResp.Hits) > 0 && andResp.Hits[0].LineNumber != 3 {
		t.Errorf("AND 检索期望命中第 3 行，实际第 %d 行", andResp.Hits[0].LineNumber)
	}
}

// TestSearchLogs_CacheKeyUnambiguous 验证包含逗号、分号的词组在连续查询时生成独立缓存键，绝不发生命中篡改
func TestSearchLogs_CacheKeyUnambiguous(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_cache_unambig_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	testFilePath := filepath.Join(tempDir, "service.log")
	content := "2026-09-09 10:00:01 [INFO] alpha,beta delimiter test line with gamma\n" +
		"2026-09-09 10:00:02 [ERROR] alpha separate line with beta,gamma item\n"

	if err := os.WriteFile(testFilePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// 查询 1: terms = ["alpha,beta", "gamma"] -> 应当仅命中第 1 行
	q1 := &model.SearchQuery{
		ArchiveID: "cache_unambig_test",
		Terms:     []string{"alpha,beta", "gamma"},
		Operator:  "AND",
		Page:      1,
		PageSize:  10,
	}
	resp1, err := SearchLogsContext(context.Background(), tempDir, q1)
	if err != nil {
		t.Fatalf("查询 1 执行失败: %v", err)
	}
	if resp1.TotalHits != 1 {
		t.Fatalf("查询 1 期望命中 1 行，实际命中 %d 行", resp1.TotalHits)
	}
	if len(resp1.Hits) > 0 && resp1.Hits[0].LineNumber != 1 {
		t.Errorf("查询 1 期望命中第 1 行，实际为第 %d 行", resp1.Hits[0].LineNumber)
	}

	// 查询 2: terms = ["alpha", "beta,gamma"] -> 应当仅命中第 2 行，绝不能从缓存误返回查询 1 的结果
	q2 := &model.SearchQuery{
		ArchiveID: "cache_unambig_test",
		Terms:     []string{"alpha", "beta,gamma"},
		Operator:  "AND",
		Page:      1,
		PageSize:  10,
	}
	resp2, err := SearchLogsContext(context.Background(), tempDir, q2)
	if err != nil {
		t.Fatalf("查询 2 执行失败: %v", err)
	}
	if resp2.TotalHits != 1 {
		t.Fatalf("查询 2 期望命中 1 行，实际命中 %d 行 (可能发生了缓存键碰撞)", resp2.TotalHits)
	}
	if len(resp2.Hits) > 0 && resp2.Hits[0].LineNumber != 2 {
		t.Errorf("查询 2 期望命中第 2 行，实际为第 %d 行", resp2.Hits[0].LineNumber)
	}
}

// TestSearchLogs_MultiFilesPrecedenceAndTimeRange 验证多文件限定不被旧单文件字段截断，并准确应用时间范围
func TestSearchLogs_MultiFilesPrecedenceAndTimeRange(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "search_multifile_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	fileA := filepath.Join(tempDir, "node-a.log")
	contentA := "2026-09-09 10:00:10 [ERROR] disk timeout in node-a\n" +
		"2026-09-09 10:00:50 [ERROR] disk timeout out of range in node-a\n"
	if err := os.WriteFile(fileA, []byte(contentA), 0644); err != nil {
		t.Fatal(err)
	}

	fileB := filepath.Join(tempDir, "node-b.log")
	contentB := "2026-09-09 10:00:15 [ERROR] disk timeout in node-b\n"
	if err := os.WriteFile(fileB, []byte(contentB), 0644); err != nil {
		t.Fatal(err)
	}

	// 模拟前端既传了 FilePaths = [node-a.log, node-b.log]，又传了首文件 FilePath = node-a.log
	// 后端必须以 FilePaths 为准，同时搜索两份文件，且时间限制在 10:00:00 ~ 10:00:30
	query := &model.SearchQuery{
		ArchiveID: "test_multi",
		FilePath:  "node-a.log", // 模拟首文件兼容字段
		FilePaths: []string{"node-a.log", "node-b.log"},
		Keyword:   "disk timeout",
		StartTime: "2026-09-09 10:00:00",
		EndTime:   "2026-09-09 10:00:30",
		Page:      1,
		PageSize:  10,
	}

	resp, err := SearchLogsContext(context.Background(), tempDir, query)
	if err != nil {
		t.Fatalf("多文件检索失败: %v", err)
	}

	// 期望在时间范围内 node-a (10:00:10) 和 node-b (10:00:15) 各命中 1 条，共 2 条；node-a 的 10:00:50 超出时间范围被过滤
	if resp.TotalHits != 2 {
		t.Fatalf("多文件检索期望命中 2 条，实际命中 %d 条", resp.TotalHits)
	}
	if len(resp.FileSummaries) != 2 {
		t.Fatalf("多文件检索期望涉及 2 个文件，实际涉及 %d 个文件 (node-b 不应被排除)", len(resp.FileSummaries))
	}
}

func TestSearchLogs_ExplicitTimezoneAndExcludedNoTimeCount(t *testing.T) {
	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "cluster.log")
	content := `2026-10-17 10:30:00+08:00 [ERROR] timeout in storage pool-a
2026-10-17 11:30:00+08:00 [ERROR] timeout in storage pool-b
[worker-1] 2026-10-17 10:30:00+08:00 [ERROR] timeout in storage pool-c
[ERROR] timeout without timestamp
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	query := &model.SearchQuery{
		ArchiveID: "test_tz",
		FilePath:  "cluster.log",
		Keyword:   "timeout",
		StartTime: "2026-10-17 02:00:00Z",
		EndTime:   "2026-10-17 03:00:00Z",
		Page:      1,
		PageSize:  10,
	}

	// 1. 首次查询 (执行真实分块与匹配器扫描)
	resp, err := SearchLogsContext(context.Background(), tempDir, query)
	if err != nil {
		t.Fatalf("SearchLogsContext 失败: %v", err)
	}

	// 10:30:00+08:00 相当于 UTC 02:30:00，刚好在 02:00-03:00Z 窗口内！
	// 期望 pool-a 和 pool-c 命中 (共 2 条)；pool-b (UTC 03:30) 超出范围；无时间戳行被排除
	if resp.TotalHits != 2 {
		t.Fatalf("期望命中 2 条，实际命中 %d 条", resp.TotalHits)
	}
	if resp.ExcludedNoTimeCount != 1 {
		t.Fatalf("期望因时间未知排除数 ExcludedNoTimeCount 为 1，实际为: %d", resp.ExcludedNoTimeCount)
	}

	// 2. 二次查询 (测试命中短期结果缓存，验证缓存层同样完整保留 ExcludedNoTimeCount)
	respCached, err := SearchLogsContext(context.Background(), tempDir, query)
	if err != nil {
		t.Fatalf("二次查询失败: %v", err)
	}
	if respCached.TotalHits != 2 {
		t.Fatalf("缓存层期望命中 2 条，实际为: %d", respCached.TotalHits)
	}
	if respCached.ExcludedNoTimeCount != 1 {
		t.Fatalf("缓存层期望保留 ExcludedNoTimeCount 为 1，实际为: %d", respCached.ExcludedNoTimeCount)
	}
}

func TestSearchLogs_HistogramBucketTimeWindowAndDrilldown(t *testing.T) {
	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "service.log")
	content := `2026-10-18 10:00:00 [ERROR] disk alert in node-1
2026-10-18 10:00:15 [ERROR] disk alert in node-2
2026-10-18 10:00:30 [WARN] disk slow in node-3
2026-10-18 10:00:45 [ERROR] disk alert in node-4
2026-10-18 10:01:00 [ERROR] disk alert in node-5
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. 全量关键字检索
	query := &model.SearchQuery{
		ArchiveID: "test_hist_zoom",
		FilePath:  "service.log",
		Keyword:   "disk alert",
		Page:      1,
		PageSize:  10,
	}

	resp, err := SearchLogsContext(context.Background(), tempDir, query)
	if err != nil {
		t.Fatalf("全量检索失败: %v", err)
	}
	if resp.TotalHits != 4 {
		t.Fatalf("期望命中 4 条，实际命中 %d 条", resp.TotalHits)
	}
	if len(resp.Histogram) == 0 {
		t.Fatalf("期望直方图分桶不为空")
	}

	// 验证每个桶都精准填充了 StartTime 和 EndTime
	var hitBucket *model.TimeHistogramBucket
	for i := range resp.Histogram {
		b := &resp.Histogram[i]
		if b.StartTime == "" || b.EndTime == "" {
			t.Fatalf("直方图桶 [%d] 未正确填充 StartTime (%s) 或 EndTime (%s)", i, b.StartTime, b.EndTime)
		}
		if b.TotalCount > 0 && hitBucket == nil {
			hitBucket = b
		}
	}
	if hitBucket == nil {
		t.Fatalf("未找到命中事件的直方图分桶")
	}

	// 2. 模拟前端点击该波峰直方图分桶进行聚焦下钻检索 (保持原关键字不变，仅传入桶的 start_time 和 end_time)
	drillQuery := &model.SearchQuery{
		ArchiveID: "test_hist_zoom",
		FilePath:  "service.log",
		Keyword:   "disk alert",
		StartTime: hitBucket.StartTime,
		EndTime:   hitBucket.EndTime,
		Page:      1,
		PageSize:  10,
	}

	drillResp, err := SearchLogsContext(context.Background(), tempDir, drillQuery)
	if err != nil {
		t.Fatalf("时段下钻检索失败: %v", err)
	}
	if drillResp.TotalHits != hitBucket.TotalCount {
		t.Fatalf("时段下钻期望命中 %d 条 (桶 TotalCount)，实际命中 %d 条", hitBucket.TotalCount, drillResp.TotalHits)
	}

	// 3. 测试单秒/极端小时间跨度日志的单桶模式
	singleSecFile := filepath.Join(tempDir, "burst.log")
	burstContent := `2026-10-18 12:00:00.100 [ERROR] burst error a
2026-10-18 12:00:00.500 [ERROR] burst error b
`
	if err := os.WriteFile(singleSecFile, []byte(burstContent), 0644); err != nil {
		t.Fatal(err)
	}

	burstQuery := &model.SearchQuery{
		ArchiveID: "test_burst",
		FilePath:  "burst.log",
		Keyword:   "burst error",
		Page:      1,
		PageSize:  10,
	}
	burstResp, err := SearchLogsContext(context.Background(), tempDir, burstQuery)
	if err != nil {
		t.Fatalf("突发日志检索失败: %v", err)
	}
	if len(burstResp.Histogram) != 1 {
		t.Fatalf("期望单秒内聚合为 1 个桶，实际为 %d 个", len(burstResp.Histogram))
	}
	sb := burstResp.Histogram[0]
	if sb.StartTime == "" || sb.EndTime == "" {
		t.Fatalf("单桶模式未填充 StartTime 或 EndTime")
	}
	// 下钻单桶
	sbDrillQuery := &model.SearchQuery{
		ArchiveID: "test_burst",
		FilePath:  "burst.log",
		Keyword:   "burst error",
		StartTime: sb.StartTime,
		EndTime:   sb.EndTime,
		Page:      1,
		PageSize:  10,
	}
	sbDrillResp, err := SearchLogsContext(context.Background(), tempDir, sbDrillQuery)
	if err != nil {
		t.Fatalf("单桶下钻失败: %v", err)
	}
	if sbDrillResp.TotalHits != 2 {
		t.Fatalf("单桶下钻期望命中 2 条，实际命中 %d 条", sbDrillResp.TotalHits)
	}
}

func TestSearchLogs_SyslogMessagesYearInference(t *testing.T) {
	tempDir := t.TempDir()
	msgPath := filepath.Join(tempDir, "messages")
	content := strings.Join([]string{
		"Dec 31 23:59:50 host1 kernel: [ERROR] disk timeout on sda",
		"Jan  5 09:00:00 host1 kernel: [ERROR] disk timeout recovered",
	}, "\n") + "\n"
	if err := os.WriteFile(msgPath, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile 失败: %v", err)
	}
	modTime := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(msgPath, modTime, modTime); err != nil {
		t.Fatalf("Chtimes 失败: %v", err)
	}

	// 1. 全局检索 (FilePath 为空): 验证无年份 messages 日志自动推测出年份并构建真实年份直方图
	globalResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID: "test_messages_year",
		Keyword:   "disk timeout",
		Page:      1,
		PageSize:  20,
	})
	if err != nil {
		t.Fatalf("全局检索失败: %v", err)
	}
	if globalResp.TotalHits != 2 {
		t.Fatalf("期望命中 2 条，实际 %d 条", globalResp.TotalHits)
	}
	if globalResp.Hits[0].Timestamp != "2025-12-31 23:59:50" {
		t.Fatalf("跨年记录期望推测为 2025-12-31 23:59:50，实际 %q", globalResp.Hits[0].Timestamp)
	}
	if globalResp.Hits[1].Timestamp != "2026-01-05 09:00:00" {
		t.Fatalf("同年记录期望推测为 2026-01-05 09:00:00，实际 %q", globalResp.Hits[1].Timestamp)
	}
	if len(globalResp.Histogram) == 0 || !strings.HasPrefix(globalResp.Histogram[0].StartTime, "2025-12-31") {
		t.Fatalf("直方图首桶应包含推测后的 2025-12-31 年份，实际: %+v", globalResp.Histogram)
	}

	// 2. 单日志检索 + 时间范围过滤: 仅匹配 2026-01-05 时段
	singleResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID: "test_messages_year",
		FilePath:  "messages",
		Keyword:   "disk timeout",
		StartTime: "2026-01-05 00:00:00",
		EndTime:   "2026-01-05 23:59:59",
		Page:      1,
		PageSize:  20,
	})
	if err != nil {
		t.Fatalf("单日志时间范围检索失败: %v", err)
	}
	if singleResp.TotalHits != 1 || singleResp.Hits[0].Timestamp != "2026-01-05 09:00:00" {
		t.Fatalf("单日志时间过滤期望仅命中 2026-01-05 09:00:00，实际: %+v", singleResp.Hits)
	}
}

// pushToRing supports the independent reference search used by tests.
func pushToRing(ring *[]string, line string, maxCap int) {
	if maxCap <= 0 {
		return
	}
	if len(*ring) < maxCap {
		*ring = append(*ring, line)
	} else {
		copy((*ring)[0:], (*ring)[1:])
		(*ring)[maxCap-1] = line
	}
}

func TestSearchLogs_GroupByFile_PreviewAndPerFileOffsetPagination(t *testing.T) {
	tempDir := t.TempDir()

	writeFileLines := func(name, level string, count int) {
		p := filepath.Join(tempDir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		w := bufio.NewWriterSize(f, 64*1024)
		for i := 1; i <= count; i++ {
			fmt.Fprintf(w, "[2026-12-17 10:00:%02d.000] [%s] target_err_kw line=%d\n", i%60, level, i)
		}
		w.Flush()
		f.Close()
	}

	writeFileLines("a_noisy.log", "WARN", 3200)
	writeFileLines("b_critical.log", "ERROR", 15)
	writeFileLines("c_info.log", "INFO", 25)

	// 1. 首屏按文件分组 + 严重度排序：虽然 a_noisy.log 有 3200 条，仍能立即看见 b_critical.log 和 a_noisy.log 各自 10 条预览
	resp1, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_grouped_preview",
		Keyword:        "target_err_kw",
		GroupByFile:    true,
		PerFilePreview: 10,
		FilePage:       1,
		FilePageSize:   2,
		FileSort:       "severity",
	})
	if err != nil {
		t.Fatalf("SearchLogsContext page 1 failed: %v", err)
	}
	if resp1.TotalFiles != 3 || len(resp1.FileSummaries) != 3 {
		t.Fatalf("expected 3 total files and summaries, got total=%d summaries=%d", resp1.TotalFiles, len(resp1.FileSummaries))
	}
	if resp1.TotalHits != 3240 {
		t.Fatalf("expected 3240 total hits, got %d", resp1.TotalHits)
	}
	if len(resp1.FileGroups) != 2 {
		t.Fatalf("expected 2 file groups on page 1, got %d", len(resp1.FileGroups))
	}
	if resp1.FileGroups[0].FilePath != "b_critical.log" || len(resp1.FileGroups[0].Hits) != 10 || !resp1.FileGroups[0].HasMore {
		t.Fatalf("expected b_critical.log (ERROR) first with 10 preview hits, got %+v", resp1.FileGroups[0])
	}
	if resp1.FileGroups[1].FilePath != "a_noisy.log" || len(resp1.FileGroups[1].Hits) != 10 || resp1.FileGroups[1].TotalHits != 3200 || !resp1.FileGroups[1].HasMore {
		t.Fatalf("expected a_noisy.log second with 10 preview hits out of 3200, got %+v", resp1.FileGroups[1])
	}

	// 2. 加载第 2 批文件：直接返回 c_info.log
	resp2, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_grouped_preview",
		Keyword:        "target_err_kw",
		GroupByFile:    true,
		PerFilePreview: 10,
		FilePage:       2,
		FilePageSize:   2,
		FileSort:       "severity",
	})
	if err != nil {
		t.Fatalf("SearchLogsContext page 2 failed: %v", err)
	}
	if len(resp2.FileGroups) != 1 || resp2.FileGroups[0].FilePath != "c_info.log" || len(resp2.FileGroups[0].Hits) != 10 {
		t.Fatalf("expected c_info.log on file page 2, got %+v", resp2.FileGroups)
	}

	// 3. 单文件内使用 Offset=10 精确续拉第 11~60 条（复用父缓存，不跳行不重复）
	moreResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_grouped_preview",
		Keyword:        "target_err_kw",
		FilePaths:      []string{"a_noisy.log"},
		ExactFilePaths: true,
		Offset:         10,
		Page:           1,
		PageSize:       50,
	})
	if err != nil {
		t.Fatalf("single-file offset pagination failed: %v", err)
	}
	if moreResp.TotalHits != 3200 || len(moreResp.Hits) != 50 {
		t.Fatalf("expected 50 hits out of 3200, got total=%d len=%d", moreResp.TotalHits, len(moreResp.Hits))
	}
	if moreResp.Hits[0].LineNumber != 11 || moreResp.Hits[49].LineNumber != 60 {
		t.Fatalf("expected exact lines 11..60, got %d..%d", moreResp.Hits[0].LineNumber, moreResp.Hits[49].LineNumber)
	}
}

func TestSearchLogs_ArchiveWidePerFileQuotaPreventsStarvation(t *testing.T) {
	tempDir := t.TempDir()

	// 1. 刷屏文件命中 12,000 条 (> archiveWidePerFileHitCap=10000)
	noisyPath := filepath.Join(tempDir, "01_flood.log")
	fNoisy, err := os.Create(noisyPath)
	if err != nil {
		t.Fatal(err)
	}
	wn := bufio.NewWriterSize(fNoisy, 64*1024)
	for i := 1; i <= 12000; i++ {
		fmt.Fprintf(wn, "[2026-12-17 11:00:00.000] [WARN] flood_kw seq=%d\n", i)
	}
	wn.Flush()
	fNoisy.Close()

	// 2. 关键报错文件命中 5 条 ERROR
	critPath := filepath.Join(tempDir, "99_root_cause.log")
	fCrit, err := os.Create(critPath)
	if err != nil {
		t.Fatal(err)
	}
	wc := bufio.NewWriterSize(fCrit, 4096)
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(wc, "[2026-12-17 11:00:01.000] [ERROR] flood_kw panic=%d\n", i)
	}
	wc.Flush()
	fCrit.Close()

	// 全包检索：刷屏文件必须受公平上限约束且不饿死 99_root_cause.log
	wideResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:    "arc_quota",
		Keyword:      "flood_kw",
		GroupByFile:  true,
		FilePage:     1,
		FilePageSize: 10,
		FileSort:     "severity",
	})
	if err != nil {
		t.Fatalf("archive-wide search failed: %v", err)
	}
	if wideResp.TotalFiles != 2 || len(wideResp.FileGroups) != 2 {
		t.Fatalf("expected both files in response without starvation, got totalFiles=%d groups=%+v", wideResp.TotalFiles, wideResp.FileGroups)
	}
	if wideResp.FileGroups[0].FilePath != "99_root_cause.log" || wideResp.FileGroups[0].TotalHits != 5 {
		t.Fatalf("expected 99_root_cause.log prioritized first, got %+v", wideResp.FileGroups[0])
	}
	if wideResp.FileGroups[1].FilePath != "01_flood.log" || !wideResp.FileGroups[1].Truncated || wideResp.FileGroups[1].TotalHits != archiveWidePerFileHitCap {
		t.Fatalf("expected 01_flood.log capped at %d with Truncated=true, got %+v", archiveWidePerFileHitCap, wideResp.FileGroups[1])
	}

	// 单文件精确深挖：必须跳过全包截断缓存并读取全部 12,000 条
	deepResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_quota",
		Keyword:        "flood_kw",
		FilePaths:      []string{"01_flood.log"},
		ExactFilePaths: true,
		Page:           1,
		PageSize:       50,
	})
	if err != nil {
		t.Fatalf("single-file deep search failed: %v", err)
	}
	if deepResp.TotalHits != 12000 {
		t.Fatalf("expected full 12000 hits in single-file search, got %d", deepResp.TotalHits)
	}
}

func TestSearchLogs_LoadMoreReusesTruncatedParentCacheAndDirectExactLookup(t *testing.T) {
	tempDir := t.TempDir()

	// 1. 创建刷屏文件 (> archiveWidePerFileHitCap)、常规文件、根路径点文件及外部符号链接
	floodPath := filepath.Join(tempDir, "flood.log")
	fFlood, err := os.Create(floodPath)
	if err != nil {
		t.Fatal(err)
	}
	wf := bufio.NewWriterSize(fFlood, 64*1024)
	for i := 1; i <= 12000; i++ {
		fmt.Fprintf(wf, "[2026-12-17 12:00:00.000] [ERROR] needle_loadmore line=%d\n", i)
	}
	wf.Flush()
	fFlood.Close()

	if err := os.WriteFile(filepath.Join(tempDir, ".env"), []byte("ERROR=needle_loadmore\nWARN=needle_loadmore\n"), 0644); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(t.TempDir(), "secret.log")
	if err := os.WriteFile(outsideFile, []byte("2026-12-17 12:00:00 [ERROR] needle_loadmore secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	symlinkErr := os.Symlink(outsideFile, filepath.Join(tempDir, "link.log"))

	// 2. 先执行全包分组检索，触发 flood.log 在父缓存中被公平截断到 archiveWidePerFileHitCap (10000)
	parentResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_loadmore_cache",
		Keyword:        "needle_loadmore",
		GroupByFile:    true,
		PerFilePreview: 10,
		FilePage:       1,
		FilePageSize:   10,
		FileSort:       "hits",
	})
	if err != nil {
		t.Fatalf("parent grouped search failed: %v", err)
	}
	if len(parentResp.FileGroups) == 0 || !parentResp.FileGroups[0].Truncated {
		t.Fatalf("expected truncated parent group for flood.log, got %+v", parentResp.FileGroups)
	}

	// 3. 在父缓存窗口内调用单文件“加载本文件更多”(Offset=10)：必须直接复用截断父缓存（返回第 11..60 行且保留 Truncated=true）
	moreResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_loadmore_cache",
		Keyword:        "needle_loadmore",
		FilePaths:      []string{"flood.log"},
		ExactFilePaths: true,
		Offset:         10,
		Page:           1,
		PageSize:       50,
	})
	if err != nil {
		t.Fatalf("incremental loadMore failed: %v", err)
	}
	if !moreResp.Truncated || moreResp.TotalHits != archiveWidePerFileHitCap || len(moreResp.Hits) != 50 {
		t.Fatalf("expected 50 cached hits out of %d with Truncated=true, got total=%d len=%d truncated=%v",
			archiveWidePerFileHitCap, moreResp.TotalHits, len(moreResp.Hits), moreResp.Truncated)
	}
	if moreResp.Hits[0].LineNumber != 11 || moreResp.Hits[49].LineNumber != 60 {
		t.Fatalf("expected exact cached lines 11..60, got %d..%d", moreResp.Hits[0].LineNumber, moreResp.Hits[49].LineNumber)
	}

	// 4. 明确单文件全量深挖 (Offset=0)：必须绕过截断父缓存并走 O(1) 精确文件直达返回全部 12,000 条
	deepResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_loadmore_cache",
		Keyword:        "needle_loadmore",
		FilePaths:      []string{"flood.log"},
		ExactFilePaths: true,
		Offset:         0,
		Page:           1,
		PageSize:       50,
	})
	if err != nil {
		t.Fatalf("deep exact search failed: %v", err)
	}
	if deepResp.TotalHits != 12000 || deepResp.Truncated {
		t.Fatalf("expected uncapped 12000 hits in deep search, got total=%d truncated=%v", deepResp.TotalHits, deepResp.Truncated)
	}

	// 5. 精确直达根路径点文件 (.env)，且拒绝越界路径与符号链接
	dotResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_loadmore_cache",
		Keyword:        "needle_loadmore",
		FilePaths:      []string{".env"},
		ExactFilePaths: true,
		Page:           1,
		PageSize:       10,
	})
	if err != nil || dotResp.TotalHits != 2 {
		t.Fatalf("expected exact lookup on .env to return 2 hits, got %+v err=%v", dotResp, err)
	}

	travResp, err := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
		ArchiveID:      "arc_loadmore_cache",
		Keyword:        "needle_loadmore",
		FilePaths:      []string{"../secret.log"},
		ExactFilePaths: true,
		Page:           1,
		PageSize:       10,
	})
	if err != nil || travResp.TotalHits != 0 {
		t.Fatalf("expected path traversal in ExactFilePaths to return 0 hits, got %+v err=%v", travResp, err)
	}

	if symlinkErr == nil {
		symResp, symSearchErr := SearchLogsContext(context.Background(), tempDir, &model.SearchQuery{
			ArchiveID:      "arc_loadmore_cache",
			Keyword:        "needle_loadmore",
			FilePaths:      []string{"link.log"},
			ExactFilePaths: true,
			Page:           1,
			PageSize:       10,
		})
		if symSearchErr != nil || symResp.TotalHits != 0 {
			t.Fatalf("expected symlink in ExactFilePaths to be skipped (0 hits), got %+v err=%v", symResp, symSearchErr)
		}
	}
}
