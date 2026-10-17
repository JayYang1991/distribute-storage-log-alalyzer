package ai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dist-log-analyzer/internal/model"
)

// TestTailSampling_OriginalLineMapping 验证 >1k 行文件尾部采样准确映射到物理原行号，且合法尾部引用不被误杀
func TestTailSampling_OriginalLineMapping(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "large_tail.log")

	// 生成 1500 行日志，前 1400 行为正常运行，后 100 行包含异常
	f, err := os.Create(logFile)
	if err != nil {
		t.Fatalf("failed to create log file: %v", err)
	}
	for i := 1; i <= 1400; i++ {
		_, _ = f.WriteString(fmt.Sprintf("2026-03-29 10:00:%02d [INFO] healthy cluster heartbeat node=%d\n", i%60, i%10))
	}
	for i := 1401; i <= 1500; i++ {
		if i == 1450 {
			_, _ = f.WriteString("2026-03-29 10:05:00 [ERROR] disk i/o timeout on device /dev/nvme0n1\n")
		} else {
			_, _ = f.WriteString(fmt.Sprintf("2026-03-29 10:05:%02d [WARN] connection slow retry count=%d\n", i%60, i-1400))
		}
	}
	_ = f.Close()

	// 触发尾部 100 行快速扫描
	opts := model.SingleFileAIScanOptions{
		TailLines: 100,
	}
	stats, events, err := ScanAndFilterSingleFileWithOptions(context.Background(), logFile, "large_tail.log", []string{"WARN", "ERROR"}, nil, 50, opts)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	// 1. 验证物理总行数与采样行数区分
	if stats.FileTotalLines != 1500 {
		t.Errorf("expected FileTotalLines=1500, got %d", stats.FileTotalLines)
	}
	if stats.ScannedStartLine != 1401 {
		t.Errorf("expected ScannedStartLine=1401, got %d", stats.ScannedStartLine)
	}
	if stats.ScannedEndLine != 1500 {
		t.Errorf("expected ScannedEndLine=1500, got %d", stats.ScannedEndLine)
	}
	if stats.TotalLinesScanned != 100 {
		t.Errorf("expected TotalLinesScanned=100, got %d", stats.TotalLinesScanned)
	}

	// 2. 验证检出的事件行号为物理原行号 (1450) 而非从 1 开始的相对行号
	var found1450 *SingleFileEvent
	for i := range events {
		if events[i].LineNumber == 1450 {
			found1450 = &events[i]
			break
		}
	}
	if found1450 == nil {
		t.Fatalf("event at original line 1450 not found in scanned events: %+v", events)
	}
	if found1450.EvidenceID == "" {
		t.Errorf("expected EvidenceID to be set on event")
	}

	// 3. 验证引用核验器对合法尾部引用 (L1450) 不会误判为虚构 (不被扫描总行数 100 误杀)
	citationText := "由于磁盘发生严重故障 [出处: L1450]，导致节点被摘除。"
	annotated, report := VerifyAndAnnotateCitations(citationText, stats, events)
	if report.HallucinatedCitations != 0 {
		t.Errorf("legitimate tail citation L1450 was falsely marked as hallucinated: %+v", report)
	}
	if report.ValidCitations != 1 {
		t.Errorf("expected ValidCitations=1, got %d", report.ValidCitations)
	}
	if !strings.Contains(annotated, "[出处: L1450]") {
		t.Errorf("expected [出处: L1450] in annotated output, got: %s", annotated)
	}
}

// TestPreIncidentSaliency_SurvivesLongHealthyOutput 验证事故前序高熵 INFO 诱因在成千上万行正常日志冲刷后仍能被捕获
func TestPreIncidentSaliency_SurvivesLongHealthyOutput(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "pre_incident.log")

	f, err := os.Create(logFile)
	if err != nil {
		t.Fatalf("failed to create log file: %v", err)
	}

	// Line 1: 早期正常
	_, _ = f.WriteString("2026-03-29 09:00:00 [INFO] service startup completed\n")
	// Line 2: 关键配置变更诱因 (高熵 INFO)
	_, _ = f.WriteString("2026-03-29 09:00:05 [INFO] admin execute config reload dynamic_threads=256\n")
	// Line 3: 触发重大故障
	_, _ = f.WriteString("2026-03-29 09:00:08 [CRITICAL] thread pool exhausted deadlock detected\n")

	// 随后写入 3000 行看似正常健康的常规心跳日志 (足以把普通内存尾部缓冲刷爆)
	for i := 4; i <= 3000; i++ {
		_, _ = f.WriteString(fmt.Sprintf("2026-03-29 09:10:%02d [INFO] worker heartbeat status ok ping=%dms\n", i%60, i%10))
	}
	_ = f.Close()

	// 扫描全文件
	stats, _, err := ScanAndFilterSingleFileWithOptions(context.Background(), logFile, "pre_incident.log", []string{"CRITICAL"}, nil, 50, model.SingleFileAIScanOptions{})
	if err != nil {
		t.Fatalf("scan failed: %v", err)
	}

	// 验证 Line 2 的配置变更诱因成功被捕获在 SaliencyInfoEvents 中
	foundConfigReload := false
	for _, sie := range stats.SaliencyInfoEvents {
		if sie.LineNumber == 2 && strings.Contains(sie.Content, "config reload") {
			foundConfigReload = true
			break
		}
	}

	if !foundConfigReload {
		t.Errorf("pre-incident config change at Line 2 was lost after 3000 subsequent healthy lines; saliency: %+v", stats.SaliencyInfoEvents)
	}
}

// TestTimeWindowFilter_ExcludesOutsideAndRejectsReversed 验证时间过滤排外性与逆向时间窗口严格拒绝
func TestTimeWindowFilter_ExcludesOutsideAndRejectsReversed(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "time_filter.log")

	content := `2026-03-29T10:00:00Z [ERROR] early error at 10:00:00
2026-03-29T10:00:15Z [ERROR] target error inside window at 10:00:15
2026-03-29T10:00:30Z [ERROR] late error at 10:00:30
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write log file: %v", err)
	}

	// 1. 合法时间窗口：仅选取 10:00:10 ~ 10:00:20 之间的日志
	opts := model.SingleFileAIScanOptions{
		StartTime: "2026-03-29T10:00:10Z",
		EndTime:   "2026-03-29T10:00:20Z",
	}
	_, events, err := ScanAndFilterSingleFileWithOptions(context.Background(), logFile, "time_filter.log", []string{"ERROR"}, nil, 50, opts)
	if err != nil {
		t.Fatalf("valid time window scan failed: %v", err)
	}

	if len(events) != 1 {
		t.Fatalf("expected exactly 1 event inside window, got %d: %+v", len(events), events)
	}
	if !strings.Contains(events[0].Content, "target error inside window") {
		t.Errorf("unexpected event content: %s", events[0].Content)
	}

	// 2. 逆向时间窗口：EndTime 早于 StartTime，必须严格拒绝
	optsReversed := model.SingleFileAIScanOptions{
		StartTime: "2026-03-29T10:00:20Z",
		EndTime:   "2026-03-29T10:00:10Z",
	}
	_, _, errRev := ScanAndFilterSingleFileWithOptions(context.Background(), logFile, "time_filter.log", []string{"ERROR"}, nil, 50, optsReversed)
	if errRev == nil {
		t.Fatalf("expected error for reversed time window, but got nil")
	}
	if !strings.Contains(errRev.Error(), "早于") && !strings.Contains(errRev.Error(), "逆向") {
		t.Errorf("error message does not indicate reversed time: %v", errRev)
	}
}

// TestMultilineSpan_CitationProvenance 验证连续多行堆栈行跨度出处校验
func TestMultilineSpan_CitationProvenance(t *testing.T) {
	stats := &model.SingleFileAIScanStats{
		FileTotalLines:    500,
		TotalLinesScanned: 500,
	}

	// 定义一段第 50 行到第 55 行的连续堆栈事件
	events := []model.SingleFileEvent{
		{
			EvidenceID:    "ev_stack_1",
			LineNumber:    50,
			SampleEndLine: 55,
			LastLine:      55,
			Level:         "ERROR",
			Content:       "runtime panic: nil pointer dereference\ngoroutine 1 [running]:\nmain.doWork(0x0)\nmain.main()",
		},
		// 一个跨越很长统计周期的独立事件 (从 100 行到 400 行)
		{
			EvidenceID:    "ev_isolated_2",
			LineNumber:    100,
			SampleEndLine: 100, // 样本仅 1 行
			LastLine:      400, // 聚合统计最后出现在 400
			Level:         "WARN",
			Content:       "connection retry",
		},
	}

	// 1. 引述堆栈连续捕获样本内的第 53 行 [出处: L53]：有效，且杜绝静默扩充为完整区间 L50-L55
	input1 := "程序在执行时发生空指针崩溃 [出处: L53]。"
	annotated1, rep1 := VerifyAndAnnotateCitations(input1, stats, events)
	if rep1.ValidCitations != 1 || rep1.HallucinatedCitations != 0 {
		t.Errorf("expected stack middle line to be valid, got %+v", rep1)
	}
	if !strings.Contains(annotated1, "[出处: L53]") {
		t.Errorf("expected annotated output to retain [出处: L53] without silent expansion, got: %s", annotated1)
	}

	// 2. 引述与聚合事件无关的第 250 行：虽然落在 100~400 的 LastLine 之间，但绝不得作为连续样本匹配，应显式判定为疑似虚构
	input2 := "在 L250 也发生了网络超时 [出处: L250]。"
	annotated2, rep2 := VerifyAndAnnotateCitations(input2, stats, events)
	if rep2.HallucinatedCitations != 1 {
		t.Errorf("expected L250 to be detected as hallucinated, got: %+v", rep2)
	}
	if !strings.Contains(annotated2, "⚠️[出处疑似虚构: L250]") {
		t.Errorf("expected hallucination warning in annotated output, got: %s", annotated2)
	}
}

// TestParallelReduction_Deterministic 验证高并发与多核归约下的确定性
func TestParallelReduction_Deterministic(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "parallel_test.log")

	f, err := os.Create(logFile)
	if err != nil {
		t.Fatalf("failed to create log file: %v", err)
	}
	// 写入多模式混合的 2000 行日志
	for i := 1; i <= 2000; i++ {
		lvl := "INFO"
		if i%7 == 0 {
			lvl = "WARN"
		} else if i%13 == 0 {
			lvl = "ERROR"
		}
		_, _ = f.WriteString(fmt.Sprintf("2026-03-29 10:%02d:%02d [%s] cluster message event type=%d id=%d\n", (i/60)%60, i%60, lvl, i%5, i))
	}
	_ = f.Close()

	var firstPrompt string
	var firstEventsCount int
	var lock sync.Mutex

	// 并行发起 5 次扫描与 Prompt 生成
	var wg sync.WaitGroup
	for run := 0; run < 5; run++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			stats, events, sErr := ScanAndFilterSingleFileWithOptions(context.Background(), logFile, "parallel_test.log", []string{"WARN", "ERROR"}, nil, 50, model.SingleFileAIScanOptions{})
			if sErr != nil {
				t.Errorf("run %d scan failed: %v", r, sErr)
				return
			}
			// 抹平动态物理执行耗时波动，聚焦验证聚类、排序、EvidenceID与事件语义确定性
			stats.DurationMs = 10
			prompt := RenderSingleFilePromptWithBudget("parallel_test.log", stats, events, nil, nil, "qwen2.5-coder", GetDefaultTokenSpecManager())

			lock.Lock()
			defer lock.Unlock()
			if firstPrompt == "" {
				firstPrompt = prompt
				firstEventsCount = len(events)
			} else {
				if len(events) != firstEventsCount {
					t.Errorf("run %d events count mismatch: %d vs %d", r, len(events), firstEventsCount)
				}
				if prompt != firstPrompt {
					t.Errorf("run %d prompt is not deterministic compared to run 0", r)
				}
			}
		}(run)
	}
	wg.Wait()
}
