package indexer

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

type testFilterDelegate struct {
	noises   map[string]bool
	faults   map[string]*RuleHitData
	params   map[string][]string
	levelMap map[string]string
}

func (d *testFilterDelegate) IsNoise(relPath, content string) bool {
	for n := range d.noises {
		if strings.Contains(content, n) {
			return true
		}
	}
	return false
}

func (d *testFilterDelegate) MatchFault(relPath, content string) (bool, *RuleHitData) {
	for pattern, data := range d.faults {
		if strings.Contains(content, pattern) {
			return true, data
		}
	}
	return false, nil
}

func (d *testFilterDelegate) ExtractParams(clusterID, content string) {
	if d.params != nil {
		d.params[clusterID] = append(d.params[clusterID], content)
	}
}

func (d *testFilterDelegate) DetectLevel(lineBytes []byte) string {
	s := string(lineBytes)
	for kw, lvl := range d.levelMap {
		if strings.Contains(s, kw) {
			return lvl
		}
	}
	if strings.Contains(s, "[ERROR]") || strings.Contains(s, "ERROR") {
		return "ERROR"
	}
	if strings.Contains(s, "[WARN]") || strings.Contains(s, "WARN") {
		return "WARN"
	}
	return "INFO"
}

func (d *testFilterDelegate) ParseTimestamp(lineStr string) (string, time.Time, bool) {
	if len(lineStr) >= 19 && lineStr[4] == '-' && lineStr[7] == '-' {
		ts := lineStr[:19]
		t, err := time.Parse("2006-01-02 15:04:05", ts)
		return ts, t, err == nil
	}
	return "", time.Time{}, false
}

func isTestContinuation(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	b := line[0]
	return b == ' ' || b == '\t' || bytes.HasPrefix(line, []byte("at ")) || bytes.HasPrefix(line, []byte("Caused by:"))
}

func TestExecuteChunkedPipeline_ConsistencyAndAccuracy(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pipeline_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	filePath := filepath.Join(tmpDir, "sample_large.log")
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("创建测试文件失败: %v", err)
	}

	// 构造 5MB 大小的结构化日志，包含正常 INFO、警告 WARN、错误 ERROR、已知故障、误报以及多行堆栈
	totalLines := 35000
	for i := 1; i <= totalLines; i++ {
		sec := (i % 60)
		min := (i / 60) % 60
		hour := (i / 3600) % 24
		ts := fmt.Sprintf("2026-10-16 %02d:%02d:%02d", hour, min, sec)

		switch {
		case i%100 == 0:
			// 故障规则匹配
			fmt.Fprintf(f, "%s [ERROR] Connection timeout to storage node ip=192.168.1.%d port=9000 err=E_TIMEOUT\n", ts, i%250)
		case i%150 == 0:
			// 误报日志
			fmt.Fprintf(f, "%s [WARN] Normal expected health check probe failed retry_count=%d\n", ts, i%5)
		case i%500 == 0:
			// 多行异常堆栈
			fmt.Fprintf(f, "%s [ERROR] Unexpected panic in worker thread id=%d\n", ts, i)
			fmt.Fprintf(f, "    at com.storage.cluster.ReplicationManager.sync(ReplicationManager.java:105)\n")
			fmt.Fprintf(f, "    at com.storage.cluster.ReplicationManager.run(ReplicationManager.java:42)\n")
			fmt.Fprintf(f, "Caused by: java.io.IOException: disk write failure\n")
		default:
			fmt.Fprintf(f, "%s [INFO] Regular background operation processed task=%d status=OK duration_ms=%d\n", ts, i, i%100)
		}
	}
	f.Close()

	fi, _ := os.Stat(filePath)
	t.Logf("构造测试文件大小: %d 字节 (%.2f MB)", fi.Size(), float64(fi.Size())/(1024*1024))

	delegate := &testFilterDelegate{
		noises: map[string]bool{
			"Normal expected health check": true,
		},
		faults: map[string]*RuleHitData{
			"Connection timeout to storage node": {
				RuleID:   "RULE_STORAGE_TIMEOUT",
				RuleName: "存储节点连接超时告警",
				Desc:     "节点心跳网络超时",
			},
		},
		levelMap: map[string]string{
			"[ERROR]": "ERROR",
			"[WARN]":  "WARN",
			"[INFO]":  "INFO",
		},
	}

	optsBase := ChunkedPipelineOptions{
		MinChunkSize:       1 * 1024 * 1024, // 1MB 分块下限
		TargetLevels:       map[string]bool{"WARN": true, "ERROR": true},
		DrainSimThreshold:  0.55,
		DrainMaxDepth:      4,
		IsContinuationLine: isTestContinuation,
	}

	ctx := context.Background()

	// 1. 单线程串行基准执行 (MaxWorkers = 1)
	optsSingle := optsBase
	optsSingle.MaxWorkers = 1
	resSingle, err := ExecuteChunkedPipeline(ctx, filePath, "sample_large.log", optsSingle, delegate)
	if err != nil {
		t.Fatalf("单线程模式执行失败: %v", err)
	}

	// 2. 多核并发切片执行 (MaxWorkers = 8)
	optsMulti := optsBase
	optsMulti.MaxWorkers = 8
	resMulti, err := ExecuteChunkedPipeline(ctx, filePath, "sample_large.log", optsMulti, delegate)
	if err != nil {
		t.Fatalf("多核并发模式执行失败: %v", err)
	}

	// 3. 严格对比两者指标与结果的 100% 等价性
	t.Logf("单线程 vs 多核并发统计:")
	t.Logf("TotalLines: %d vs %d", resSingle.Stats.TotalLinesScanned, resMulti.Stats.TotalLinesScanned)
	t.Logf("MatchedLevelLines: %d vs %d", resSingle.Stats.MatchedLevelLines, resMulti.Stats.MatchedLevelLines)
	t.Logf("SuppressedNoises: %d vs %d", resSingle.Stats.SuppressedNoises, resMulti.Stats.SuppressedNoises)
	t.Logf("MatchedKnownFaults: %d vs %d", resSingle.Stats.MatchedKnownFaults, resMulti.Stats.MatchedKnownFaults)
	t.Logf("ClustersCount: %d vs %d", len(resSingle.Clusters), len(resMulti.Clusters))

	if resSingle.Stats.TotalLinesScanned != resMulti.Stats.TotalLinesScanned {
		t.Errorf("扫描总行数不一致: 单线程=%d, 多核=%d", resSingle.Stats.TotalLinesScanned, resMulti.Stats.TotalLinesScanned)
	}
	if resSingle.Stats.MatchedLevelLines != resMulti.Stats.MatchedLevelLines {
		t.Errorf("命中级别行数不一致: 单线程=%d, 多核=%d", resSingle.Stats.MatchedLevelLines, resMulti.Stats.MatchedLevelLines)
	}
	if resSingle.Stats.SuppressedNoises != resMulti.Stats.SuppressedNoises {
		t.Errorf("误报过滤数不一致: 单线程=%d, 多核=%d", resSingle.Stats.SuppressedNoises, resMulti.Stats.SuppressedNoises)
	}
	if resSingle.Stats.MatchedKnownFaults != resMulti.Stats.MatchedKnownFaults {
		t.Errorf("故障规则命中数不一致: 单线程=%d, 多核=%d", resSingle.Stats.MatchedKnownFaults, resMulti.Stats.MatchedKnownFaults)
	}
	if len(resSingle.LineRuleHits) != len(resMulti.LineRuleHits) {
		t.Errorf("规则命中映射条数不一致: 单线程=%d, 多核=%d", len(resSingle.LineRuleHits), len(resMulti.LineRuleHits))
	}
	if len(resSingle.Clusters) != len(resMulti.Clusters) {
		t.Errorf("聚类簇数量不一致: 单线程=%d, 多核=%d", len(resSingle.Clusters), len(resMulti.Clusters))
	}

	// 4. 验证行号升序保全性
	for i := 1; i < len(resMulti.Clusters); i++ {
		if resMulti.Clusters[i].SampleLine < resMulti.Clusters[i-1].SampleLine {
			t.Errorf("聚类簇行号未按升序保序: index %d line %d < index %d line %d",
				i, resMulti.Clusters[i].SampleLine, i-1, resMulti.Clusters[i-1].SampleLine)
		}
	}
}

func BenchmarkExecuteChunkedPipeline(b *testing.B) {
	tmpDir := b.TempDir()
	filePath := filepath.Join(tmpDir, "bench_pipeline.log")

	f, err := os.Create(filePath)
	if err != nil {
		b.Fatalf("创建临时文件失败: %v", err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 256*1024)
	for i := 1; i <= 60000; i++ {
		fmt.Fprintf(w, "2026-10-15 12:00:00 [ERROR] Connection reset by peer from 192.168.1.%d:6800 to dev /dev/nvme0n1 op_seq=%d\n", i%250, i)
	}
	_ = w.Flush()

	ctx := context.Background()
	delegate := &testFilterDelegate{
		levelMap: map[string]string{"ERROR": "ERROR"},
	}
	optsBase := ChunkedPipelineOptions{
		MinChunkSize:       1024 * 1024,
		MaxEvents:          150,
		TargetLevels:       map[string]bool{"ERROR": true},
		DrainSimThreshold:  0.55,
		DrainMaxDepth:      4,
		DrainAllowedLevels: map[string]bool{"ERROR": true},
	}

	b.Run("SingleWorker_1Core", func(b *testing.B) {
		opts := optsBase
		opts.MaxWorkers = 1
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _ = ExecuteChunkedPipeline(ctx, filePath, "bench_pipeline.log", opts, delegate)
		}
	})

	b.Run("MultiWorker_MultiCore", func(b *testing.B) {
		opts := optsBase
		opts.MaxWorkers = runtime.NumCPU()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _ = ExecuteChunkedPipeline(ctx, filePath, "bench_pipeline.log", opts, delegate)
		}
	})
}

func TestSearchLineMatcher_PrefixedLogAndTimeFiltering(t *testing.T) {
	// 针对审查意见中发现的边界问题：
	// [worker-1] 2026-10-17 01:00:00 ERROR timeout
	// 查询 02:00:00 - 03:00:00 时必须被精确拦截！
	q := &model.SearchQuery{
		Keyword:   "timeout",
		StartTime: "2026-10-17 02:00:00",
		EndTime:   "2026-10-17 03:00:00",
	}
	matcher, err := NewSearchLineMatcher(q)
	if err != nil {
		t.Fatalf("NewSearchLineMatcher failed: %v", err)
	}

	// 1. 带前缀且在时间范围之外的日志行 -> 必须不命中！
	lineOutOfRange := []byte("[worker-1] 2026-10-17 01:00:00 ERROR timeout")
	if matcher.Match(lineOutOfRange) {
		t.Fatalf("带前缀且不在时间范围内的日志行不应被命中: %s", lineOutOfRange)
	}

	// 2. 带前缀且在时间范围之内的日志行 -> 必须精准命中！
	lineInRange := []byte("[worker-1] 2026-10-17 02:30:00 ERROR timeout")
	if !matcher.Match(lineInRange) {
		t.Fatalf("带前缀且在时间范围内的日志行应当命中: %s", lineInRange)
	}

	// 3. 完全无时间戳的日志行 -> 在明确指定时间范围过滤时，时间未知策略应当拒绝，不能当作范围内记录
	lineNoTime := []byte("ERROR timeout without any timestamp")
	if matcher.Match(lineNoTime) {
		t.Fatalf("无时间戳日志在指定了时间窗口时，不应被无条件当作在范围内: %s", lineNoTime)
	}

	// 4. 当未指定时间范围时，关键词仍正常匹配无时间戳日志
	qNoTime := &model.SearchQuery{Keyword: "timeout"}
	mNoTime, err := NewSearchLineMatcher(qNoTime)
	if err != nil {
		t.Fatalf("NewSearchLineMatcher failed: %v", err)
	}
	if !mNoTime.Match(lineNoTime) {
		t.Fatalf("未指定时间范围时，无时间戳日志应正常命中关键词")
	}
}

