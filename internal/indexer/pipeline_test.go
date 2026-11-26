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

	// 5. 验证因时间未知被排除的记录数计数 (ExcludedNoTimeCount)
	if matcher.ExcludedNoTimeCount != 1 {
		t.Fatalf("预期 ExcludedNoTimeCount 为 1，实际为: %d", matcher.ExcludedNoTimeCount)
	}
}

func TestExtractSearchTimestamp_ConsistencyAndPrecision(t *testing.T) {
	// 所有样例如同同一时间瞬间: 2026-10-17 02:30:00 UTC (或毫秒内)
	expectedUTC := time.Date(2026, 10, 17, 2, 30, 0, 0, time.UTC)

	timeFormats := []struct {
		formatName string
		tsPart     string
		hasMilli   bool
	}{
		{"无时区默认UTC", "2026-10-17 02:30:00", false},
		{"标准带时区+08:00", "2026-10-17 10:30:00+08:00", false},
		{"带空格时区+08:00", "2026-10-17 10:30:00 +08:00", false},
		{"无冒号时区+0800", "2026-10-17 10:30:00+0800", false},
		{"带空格无冒号时区+0800", "2026-10-17 10:30:00 +0800", false},
		{"标准UTC Z", "2026-10-17 02:30:00Z", false},
		{"跨日负时区-05:00", "2026-10-16 21:30:00-05:00", false},
		{"跨日负时区-0500", "2026-10-16 21:30:00-0500", false},
		{"毫秒小数+时区", "2026-10-17 10:30:00.500+08:00", true},
		{"逗号小数秒+时区", "2026-10-17 10:30:00,500+08:00", true},
		{"命名时区UTC", "2026-10-17 02:30:00 UTC", false},
	}

	prefixes := []struct {
		prefixName string
		prefix     string
	}{
		{"行首(无前缀)", ""},
		{"节点前缀", "[worker-1] "},
		{"守护进程前缀", "systemd-storage[2048]: "},
	}

	levelsAndBodies := []struct {
		bodyName string
		body     string
	}{
		{"INFO级别", "INFO timeout in storage pool"},
		{"WARN级别", "WARN timeout in storage pool"},
		{"ERROR级别", "ERROR timeout in storage pool"},
		{"DEBUG级别", "DEBUG timeout in storage pool"},
		{"方括号INFO", "[INFO] timeout in storage pool"},
		{"方括号WARN", "[WARN] timeout in storage pool"},
		{"无级别直接正文", "timeout occurred without level"},
	}

	for _, tf := range timeFormats {
		for _, pfx := range prefixes {
			for _, lb := range levelsAndBodies {
				testName := fmt.Sprintf("%s_%s_%s", tf.formatName, pfx.prefixName, lb.bodyName)
				rawLine := fmt.Sprintf("%s%s %s", pfx.prefix, tf.tsPart, lb.body)

				t.Run(testName, func(t *testing.T) {
					parsedTime, extractedStr, ok := ExtractSearchTimestamp(rawLine)
					if !ok {
						t.Fatalf("时间提取失败: %s", rawLine)
					}

					// 1. 验证提取的时间戳字符串没有多吞后随的 INFO/WARN/ERROR 等级别
					if strings.Contains(extractedStr, "INFO") || strings.Contains(extractedStr, "WARN") ||
						strings.Contains(extractedStr, "ERROR") || strings.Contains(extractedStr, "DEBUG") {
						t.Fatalf("时间提取误将日志级别包含为时区: %q (原始日志: %s)", extractedStr, rawLine)
					}

					// 2. 验证无论有无前缀，解析出的绝对时间统一为 UTC 2026-10-17 02:30:00 (毫秒误差在 1s 内)
					diff := parsedTime.UTC().Sub(expectedUTC)
					if tf.hasMilli {
						if diff < 0 || diff > time.Second {
							t.Fatalf("毫秒时间戳偏差过大: 得到 %v，期望基准 %v (diff=%v)", parsedTime.UTC(), expectedUTC, diff)
						}
					} else {
						if !parsedTime.UTC().Equal(expectedUTC) {
							t.Fatalf("期望得到绝对 UTC 时间 %v，实际为 %v (提取字符串: %q)", expectedUTC, parsedTime.UTC(), extractedStr)
						}
					}
				})
			}
		}
	}
}

func TestSearchLineMatcher_TimezoneAndWindowMatrix(t *testing.T) {
	// 查询窗口: 2026-10-17 02:00:00Z 至 2026-10-17 03:00:00Z
	q := &model.SearchQuery{
		Keyword:   "timeout",
		StartTime: "2026-10-17 02:00:00Z",
		EndTime:   "2026-10-17 03:00:00Z",
	}
	matcher, err := NewSearchLineMatcher(q)
	if err != nil {
		t.Fatalf("NewSearchLineMatcher failed: %v", err)
	}

	testMatrix := []struct {
		name       string
		logLine    string
		shouldHit  bool
		reasonDesc string
	}{
		// 审查重点用例：前缀 + INFO / WARN / ERROR 绝不能被误判为时区导致解析失败！
		{
			name:       "审查用例: [worker-1] 2026-10-17 02:30:00 INFO timeout",
			logLine:    "[worker-1] 2026-10-17 02:30:00 INFO timeout",
			shouldHit:  true,
			reasonDesc: "带前缀且后随 INFO 级别，时间在窗口内，必须命中",
		},
		{
			name:       "审查用例: [worker-1] 2026-10-17 02:30:00 WARN timeout",
			logLine:    "[worker-1] 2026-10-17 02:30:00 WARN timeout",
			shouldHit:  true,
			reasonDesc: "带前缀且后随 WARN 级别，时间在窗口内，必须命中",
		},
		{
			name:       "审查用例: 10:30:00+08:00 (UTC 02:30:00)",
			logLine:    "2026-10-17 10:30:00+08:00 ERROR timeout",
			shouldHit:  true,
			reasonDesc: "等价于 UTC 02:30，在 02:00-03:00 窗口内，必须命中",
		},
		{
			name:       "审查用例前缀+时区+INFO: [worker-1] 10:30:00+08:00 INFO timeout",
			logLine:    "[worker-1] 2026-10-17 10:30:00+08:00 INFO timeout",
			shouldHit:  true,
			reasonDesc: "带前缀、带显式时区且后随 INFO，等价于 UTC 02:30，必须命中",
		},
		{
			name:       "跨日跨时区: 2026-10-16 21:30:00-05:00",
			logLine:    "2026-10-16 21:30:00-05:00 ERROR timeout",
			shouldHit:  true,
			reasonDesc: "前一日 21:30 -05:00 等价于 UTC 02:30，跨日窗口内，必须命中",
		},
		{
			name:       "毫秒小数+时区: 10:30:00.500+08:00",
			logLine:    "2026-10-17 10:30:00.500+08:00 ERROR timeout",
			shouldHit:  true,
			reasonDesc: "带小数秒且等价于 UTC 02:30:00.5，在窗口内，必须命中",
		},
		{
			name:       "正时区范围外: 11:30:00+08:00 (UTC 03:30:00)",
			logLine:    "2026-10-17 11:30:00+08:00 ERROR timeout",
			shouldHit:  false,
			reasonDesc: "等价于 UTC 03:30，超出 03:00 截止，必须排除",
		},
		{
			name:       "负时区范围外: 2026-10-16 20:30:00-05:00 (UTC 01:30:00)",
			logLine:    "2026-10-16 20:30:00-05:00 ERROR timeout",
			shouldHit:  false,
			reasonDesc: "等价于 UTC 01:30，早于 02:00 起始，必须排除",
		},
		{
			name:       "无时间戳但命中关键词",
			logLine:    "ERROR timeout without any timestamp",
			shouldHit:  false,
			reasonDesc: "在指定时间过滤时，时间未知策略予以拦截，且计入 ExcludedNoTimeCount",
		},
		{
			name:       "未映射缩写时区: 2026-10-17 10:30:00 PST",
			logLine:    "2026-10-17 10:30:00 PST ERROR timeout",
			shouldHit:  false,
			reasonDesc: "PST 时区未配置显式映射时，严禁静默赋予零偏移，必须判定为时间未知予以拦截",
		},
		{
			name:       "未映射缩写时区前缀: [worker-1] 2026-10-17 10:30:00 PST",
			logLine:    "[worker-1] 2026-10-17 10:30:00 PST ERROR timeout",
			shouldHit:  false,
			reasonDesc: "带前缀且带 PST 缩写，必须判定为时间未知予以拦截",
		},
	}

	for _, item := range testMatrix {
		t.Run(item.name, func(t *testing.T) {
			hit := matcher.Match([]byte(item.logLine))
			if hit != item.shouldHit {
				t.Fatalf("用例 [%s] 判定错误: 预期命中=%v, 实际=%v (%s)", item.name, item.shouldHit, hit, item.reasonDesc)
			}
		})
	}

	// 预期因时间未知被拦截的记录数: 3 (无时间戳、PST、带前缀PST)
	if matcher.ExcludedNoTimeCount != 3 {
		t.Fatalf("预期排除无时间戳/未知时区记录数 3，实际为: %d", matcher.ExcludedNoTimeCount)
	}
}

func TestParseLogTimeToTime_DeploymentTimezoneIndependence(t *testing.T) {
	// 针对审查中发现的环境依赖问题：
	// 2026-10-17 10:30:00 PST 在 UTC 等环境下绝不能被 Go time.Parse 赋予虚拟零偏移解析为 10:30Z！
	// 第一阶段保守策略：未映射缩写必须明确返回时间未知 (ok = false)
	ambiguousCases := []string{
		"2026-10-17 10:30:00 PST",
		"2026-10-17 10:30:00 PDT",
		"2026-10-17 10:30:00 CST", // CST 具有地域歧义 (China/Central/Cuba)，不宜自动推断
		"2026-10-17 10:30:00 EST",
		"2026-10-17 10:30:00 MST",
	}

	for _, s := range ambiguousCases {
		t.Run("歧义缩写拦截_"+s, func(t *testing.T) {
			parsedTime, ok := ParseLogTimeToTime(s)
			if ok {
				t.Fatalf("安全性缺陷：存在歧义的未映射缩写 %q 不应被解析成功 (解析得到 %v, UTC: %v)，应返回时间未知", s, parsedTime, parsedTime.UTC())
			}

			// 同时验证从日志行文本中提取时，也不能被误解析
			line := fmt.Sprintf("[worker-1] %s ERROR timeout", s)
			tLine, _, okLine := ExtractSearchTimestamp(line)
			if okLine {
				t.Fatalf("安全性缺陷：带歧义缩写的日志行不应解析出时间: %s (得到 %v)", line, tLine)
			}
		})
	}

	// 验证确定性绝对时区在任何环境下均稳定解析为相同绝对时刻
	exactCases := []struct {
		input       string
		expectedUTC time.Time
	}{
		{
			input:       "2026-10-17 10:30:00 UTC",
			expectedUTC: time.Date(2026, 10, 17, 10, 30, 0, 0, time.UTC),
		},
		{
			input:       "2026-10-17 10:30:00 GMT",
			expectedUTC: time.Date(2026, 10, 17, 10, 30, 0, 0, time.UTC),
		},
		{
			input:       "2026-10-17 10:30:00+08:00",
			expectedUTC: time.Date(2026, 10, 17, 2, 30, 0, 0, time.UTC),
		},
		{
			input:       "2026-10-17 10:30:00-07:00",
			expectedUTC: time.Date(2026, 10, 17, 17, 30, 0, 0, time.UTC),
		},
		{
			input:       "2026-10-17 10:30:00Z",
			expectedUTC: time.Date(2026, 10, 17, 10, 30, 0, 0, time.UTC),
		},
	}

	for _, ec := range exactCases {
		t.Run("确定性时区_"+ec.input, func(t *testing.T) {
			parsed, ok := ParseLogTimeToTime(ec.input)
			if !ok {
				t.Fatalf("预期确定性时区解析成功，实际失败: %s", ec.input)
			}
			if !parsed.UTC().Equal(ec.expectedUTC) {
				t.Fatalf("时区解析偏差: 输入 %s，期望 UTC %v，实际得到 %v", ec.input, ec.expectedUTC, parsed.UTC())
			}
		})
	}
}

// TestClusterRanking_RetainFatalLateIncident 验证全量 180 组聚类在 150 组精炼缩减时不会丢弃末尾致命/确诊故障
func TestClusterRanking_RetainFatalLateIncident(t *testing.T) {
	totalClusters := 180
	clusters := make([]*Cluster, totalClusters)
	for i := 0; i < totalClusters; i++ {
		clusters[i] = &Cluster{
			ID:         fmt.Sprintf("cl_%d", i+1),
			Level:      "WARN",
			Tokens:     []string{"routine", "benign", "cluster", "notice", "<*>"},
			Sample:     fmt.Sprintf("routine benign cluster notice %d", i+1),
			SampleLine: int64(i + 1),
			LastLine:   int64(i + 1),
			Count:      1,
		}
	}

	// 在末尾第 175 处注入已知确诊故障
	lineRuleHits := make(map[int64]*RuleHitData)
	lineRuleHits[175] = &RuleHitData{
		RuleID:   "DATA_CORRUPTION_DETECTED",
		RuleName: "DATA_CORRUPTION_DETECTED",
	}

	// 在末尾第 180 处注入突发雪崩 FATAL 故障
	clusters[179].Level = "FATAL"
	clusters[179].Count = 500
	clusters[179].Sample = "FATAL: osd kernel panic out of memory segment fault"

	ranked := RankAndSelectClusters(clusters, 150, lineRuleHits, nil, "osd.log")
	if len(ranked) > 150 {
		t.Fatalf("ranked clusters count exceeds 150: got %d", len(ranked))
	}

	foundKF := false
	foundFatal := false
	for _, c := range ranked {
		if c.ID == "cl_175" {
			foundKF = true
		}
		if c.ID == "cl_180" && c.Level == "FATAL" {
			foundFatal = true
		}
	}

	if !foundKF {
		t.Errorf("critical late known fault (cluster 175) was improperly dropped during 150-event reduction")
	}
	if !foundFatal {
		t.Errorf("fatal late incident (cluster 180) was improperly dropped during 150-event reduction")
	}
}

// TestExecuteChunkedPipeline_ByteOffsetsExactEquality 验证在 LF、CRLF、无末尾换行以及多行异常堆栈下，
// 聚类提取出的 [StartByte:EndByte] 严格等于源文件原始字节切片 (零偏移漂移)
func TestExecuteChunkedPipeline_ByteOffsetsExactEquality(t *testing.T) {
	testCases := []struct {
		name       string
		content    string
		isCRLF     bool
		hasFinalNL bool
	}{
		{
			name: "Unix_LF_WithFinalNL",
			content: "[2026-10-17 12:00:00] [INFO] cluster daemon boot initialized\n" +
				"[2026-10-17 12:00:01] [ERROR] connection reset by peer on socket 10\n" +
				"\tat net.Socket.read(Socket.java:45)\n" +
				"\tat net.Cluster.sync(Cluster.java:120)\n" +
				"[2026-10-17 12:00:02] [WARN] slow response detected on peer 2\n",
			isCRLF:     false,
			hasFinalNL: true,
		},
		{
			name: "Windows_CRLF_WithFinalNL",
			content: "[2026-10-17 12:00:00] [INFO] cluster daemon boot initialized\r\n" +
				"[2026-10-17 12:00:01] [ERROR] disk I/O stalled on controller 0\r\n" +
				"  Caused by: hardware timeout error 0x45\r\n" +
				"  Caused by: physical sector unreadable\r\n" +
				"[2026-10-17 12:00:02] [WARN] retry limit reached\r\n",
			isCRLF:     true,
			hasFinalNL: true,
		},
		{
			name: "Windows_CRLF_WithoutFinalNL",
			content: "[2026-10-17 12:00:00] [INFO] cluster daemon boot initialized\r\n" +
				"[2026-10-17 12:00:01] [ERROR] memory allocation failure in slab allocator\r\n" +
				"  Caused by: OutOfMemoryError in pool 3",
			isCRLF:     true,
			hasFinalNL: false,
		},
		{
			name: "Unix_LF_WithoutFinalNL",
			content: "[2026-10-17 12:00:00] [INFO] cluster daemon boot initialized\n" +
				"[2026-10-17 12:00:01] [ERROR] disk write failed on dev sd1\n" +
				"\tat disk.Writer.flush(Writer.go:88)",
			isCRLF:     false,
			hasFinalNL: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir, err := os.MkdirTemp("", "pipe_byte_test_*")
			if err != nil {
				t.Fatalf("创建临时目录失败: %v", err)
			}
			defer os.RemoveAll(tmpDir)

			filePath := filepath.Join(tmpDir, "test.log")
			rawBytes := []byte(tc.content)
			if err := os.WriteFile(filePath, rawBytes, 0644); err != nil {
				t.Fatalf("写入测试文件失败: %v", err)
			}

			targetLevels := map[string]bool{"ERROR": true, "WARN": true}
			opts := ChunkedPipelineOptions{
				MinChunkSize:       1024 * 1024,
				MaxWorkers:         1,
				MaxEvents:          50,
				TargetLevels:       targetLevels,
				DrainSimThreshold:  0.55,
				DrainMaxDepth:      4,
				IsContinuationLine: isTestContinuation,
			}

			delegate := &testFilterDelegate{}
			res, err := ExecuteChunkedPipeline(context.Background(), filePath, "test.log", opts, delegate)
			if err != nil {
				t.Fatalf("ExecuteChunkedPipeline 失败: %v", err)
			}

			if len(res.Clusters) == 0 {
				t.Fatalf("未提取到聚类簇")
			}

			for _, c := range res.Clusters {
				if c.StartByte < 0 || c.EndByte > int64(len(rawBytes)) || c.StartByte >= c.EndByte {
					t.Fatalf("非法的字节偏移范围: [%d, %d], 文件总长度 %d", c.StartByte, c.EndByte, len(rawBytes))
				}

				actualSlice := rawBytes[c.StartByte:c.EndByte]
				cleanActual := strings.ReplaceAll(string(actualSlice), "\r", "")
				cleanSample := strings.ReplaceAll(c.Sample, "\r", "")

				if strings.TrimSpace(cleanActual) != strings.TrimSpace(cleanSample) {
					t.Errorf("物理切片内容与聚类样本不符:\n切片: %q\n样本: %q", string(actualSlice), c.Sample)
				}
			}
		})
	}
}

func TestExtractSearchTimestampWithRef_SyslogYearInference(t *testing.T) {
	refJan2026 := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)

	// 1. 同年日志: Jan  5 08:01:02 -> 2026-01-05 08:01:02
	tSame, rawSame, ok := ExtractSearchTimestampWithRef("Jan  5 08:01:02 node1 kernel: link up", refJan2026)
	if !ok || rawSame != "Jan  5 08:01:02" {
		t.Fatalf("syslog 单日格式提取失败: ok=%v raw=%q", ok, rawSame)
	}
	if tSame.Year() != 2026 || tSame.Month() != time.January || tSame.Day() != 5 {
		t.Fatalf("同年年份推测错误: %v", tSame)
	}

	// 2. 跨年回绕: 2026-01-05 采集的文件里包含 Dec 31 23:59:50 -> 2025-12-31 23:59:50
	tWrap, rawWrap, ok := ExtractSearchTimestampWithRef("Dec 31 23:59:50 node1 kernel: link down", refJan2026)
	if !ok || rawWrap != "Dec 31 23:59:50" {
		t.Fatalf("跨年 syslog 提取失败: ok=%v raw=%q", ok, rawWrap)
	}
	if tWrap.Year() != 2025 || tWrap.Month() != time.December || tWrap.Day() != 31 {
		t.Fatalf("跨年年份推测错误: 期望 2025-12-31，实际 %v", tWrap)
	}

	// 3. SearchLineMatcher.MatchWithRef 时间窗口过滤
	lm, err := NewSearchLineMatcher(&model.SearchQuery{
		Keyword:   "kernel",
		StartTime: "2025-12-31 23:59:00",
		EndTime:   "2026-01-01 00:05:00",
	})
	if err != nil {
		t.Fatalf("NewSearchLineMatcher 失败: %v", err)
	}
	if !lm.MatchWithRef([]byte("Dec 31 23:59:50 node1 kernel: link down"), refJan2026) {
		t.Error("跨年窗口内 syslog 应命中")
	}
	if lm.MatchWithRef([]byte("Jan  5 08:01:02 node1 kernel: link up"), refJan2026) {
		t.Error("窗口外 syslog 不应命中")
	}
}
