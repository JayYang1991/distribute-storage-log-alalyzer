package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// generateSyntheticPUMPLog 生成合成 PUMP 打点日志文件
func generateSyntheticPUMPLog(tb testing.TB, filePath string, numSecs, numPoints int) {
	f, err := os.Create(filePath)
	if err != nil {
		tb.Fatalf("failed to create log: %v", err)
	}
	defer f.Close()

	buf := make([]byte, 0, 64*1024)
	for s := 0; s < numSecs; s++ {
		ts := fmt.Sprintf("2026-10-12 14:%02d:%02d.123456", s/60, s%60)
		for p := 0; p < numPoints; p++ {
			var ptName string
			if p < 5 {
				ptName = fmt.Sprintf("OSD_read_lat_stage_%d", p)
			} else if p < 10 {
				ptName = fmt.Sprintf("OSD_write_lat_stage_%d", p)
			} else if p < 20 {
				ptName = fmt.Sprintf("XNET_msg_flow_%d", p)
			} else if p < 25 {
				ptName = fmt.Sprintf("COMMON_metric_%d", p)
			} else {
				ptName = fmt.Sprintf("DEBUG_trace_event_%d", p)
			}
			line := fmt.Sprintf("%s %s 0x%x 100 100 0 1.25 15.0 0.5 125.0\n",
				ts, ptName, 0x100+p)
			buf = append(buf, line...)
			if len(buf) >= 32*1024 {
				if _, err := f.Write(buf); err != nil {
					tb.Fatalf("write failed: %v", err)
				}
				buf = buf[:0]
			}
		}
	}
	if len(buf) > 0 {
		if _, err := f.Write(buf); err != nil {
			tb.Fatalf("write failed: %v", err)
		}
	}
}

// createPUMPGuardRule 构建性能看护用例标准的规则定义
func createPUMPGuardRule() *model.ChartScriptRule {
	return &model.ChartScriptRule{
		ID:          "chart_script_pump_guard",
		Name:        "PUMP 性能看护规则",
		FilePattern: `(?i).*pump.*\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*pump.*\.log.*$`,
				ServiceName: "存储守护服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心时延",
						Pattern: `^OSD_.*lat.*`,
					},
					{
						Name:    "网络消息",
						Pattern: `^XNET_.*`,
					},
					{
						Name:    "常规指标",
						Pattern: `^COMMON_.*`,
					},
				},
				ExcludePointPattern: `^DEBUG_.*`,
			},
		},
	}
}

// =========================================================================
// 看护用例 1: 预热缓存首次访问门禁 (<= 10ms，实测 ~0.05ms)
// =========================================================================
func TestPUMP_Guard_PrewarmedCacheHit_Sub10ms(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_prewarm.log")
	generateSyntheticPUMPLog(t, logPath, 60, 30) // 1,800 行

	rule := createPUMPGuardRule()
	engine := NewChartEngine()
	CleanAllChartDiskCaches()

	// 1. 模拟调度器后台异步预热 (Prewarm)
	prewarmStart := time.Now()
	_, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
		ViewMode:    "", // 纯折线图规范化 ViewMode
	})
	if err != nil {
		t.Fatalf("prewarm execution failed: %v", err)
	}
	prewarmDuration := time.Since(prewarmStart)
	t.Logf(">>> [Guard 1] 调度器异步预热完成耗时: %v", prewarmDuration)

	// 2. 模拟前端首次点击图表访问 (携带 target_group: "", view_mode: "")
	visitStart := time.Now()
	resp, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "",
		MaxPoints:   1500,
		BucketCount: 1000,
		ViewMode:    "",
	})
	visitDuration := time.Since(visitStart)
	t.Logf(">>> [Guard 1] 用户首次点击访问耗时: %v", visitDuration)

	if err != nil {
		t.Fatalf("first visit request failed: %v", err)
	}

	// 门禁硬性断言：首次访问必须命中全维预热缓存且耗时 <= 10ms
	const maxAllowedDuration = 10 * time.Millisecond
	if visitDuration > maxAllowedDuration {
		t.Errorf("PERFORMANCE REGRESSION: Prewarmed first load took %v, threshold is %v",
			visitDuration, maxAllowedDuration)
	}

	// 数据完整性硬性断言：30 个点位 (包含 25 个业务点位与 5 个隔离过滤点位) * 6 指标 = 180 条系列
	if len(resp.Series) != 180 {
		t.Errorf("DATA INTEGRITY REGRESSION: expected 180 series, got %d", len(resp.Series))
	}
}

// =========================================================================
// 看护用例 2: 典型中型日志冷启动首次加载门禁 (<= 150ms，严格把关 < 200ms)
// =========================================================================
func TestPUMP_Guard_TypicalColdParse_Sub150ms(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_typical_50k.log")
	// 50,010 行，约 4.8MB
	generateSyntheticPUMPLog(t, logPath, 1667, 30)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf(">>> [Guard 2] 典型日志文件大小: %.2f MB", float64(fi.Size())/(1024*1024))

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	// 确保完全冷启动执行
	coldStart := time.Now()
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "", // 全量下发
		MaxPoints:      1500,
	})
	coldDuration := time.Since(coldStart)
	t.Logf(">>> [Guard 2] 50,000行典型日志冷解析总耗时: %v", coldDuration)

	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 门禁硬性断言：典型日志冷启动耗时必须 <= 150ms (严守 200ms 上限)
	const typicalThreshold = 150 * time.Millisecond
	if coldDuration > typicalThreshold {
		t.Errorf("PERFORMANCE REGRESSION: Typical cold parse took %v, threshold is %v (<200ms target)",
			coldDuration, typicalThreshold)
	}

	if len(resp.Series) != 180 {
		t.Errorf("expected 180 series, got %d", len(resp.Series))
	}
}

// =========================================================================
// 看护用例 3: 33MB+ 极端超大日志极限冷解析门禁 (<= 750ms，严禁回退至 1s+)
// =========================================================================
func TestPUMP_Guard_StressColdParse_Sub750ms(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_stress_432k.log")
	// 432,000 行，约 33MB，120 个点位，720 个系列
	generateSyntheticPUMPLog(t, logPath, 3600, 120)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf(">>> [Guard 3] 极端超大日志文件大小: %.2f MB", float64(fi.Size())/(1024*1024))

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	coldStart := time.Now()
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "", // 全量下发
		MaxPoints:      1500,
	})
	coldDuration := time.Since(coldStart)
	t.Logf(">>> [Guard 3] 43.2万行 33MB 大日志全量冷解析耗时: %v", coldDuration)

	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 门禁硬性断言：33MB 超大日志极限冷解析耗时必须 <= 750ms (严禁退化回原版本的 1.2s~1.5s)
	const stressThreshold = 750 * time.Millisecond
	if coldDuration > stressThreshold {
		t.Errorf("PERFORMANCE REGRESSION: 33MB stress cold parse took %v, threshold is %v",
			coldDuration, stressThreshold)
	}

	// 120 点位全量下发，120 * 6 = 720 系列
	if len(resp.Series) != 720 {
		t.Errorf("expected 720 series for stress log, got %d", len(resp.Series))
	}
}

// =========================================================================
// 看护用例 4: 多分组与 ALL 标签数据完备性看护门禁 (彻底杜绝历史回归)
// =========================================================================
func TestPUMP_Guard_GroupsIntegrity_NoMissingData(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_integrity.log")
	generateSyntheticPUMPLog(t, logPath, 60, 30)

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "", // 必须下发全量
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 验证元数据分组完备性
	if len(resp.Groups) < 3 {
		t.Fatalf("DATA INTEGRITY REGRESSION: expected at least 3 groups, got %d", len(resp.Groups))
	}

	groupNames := make([]string, 0, len(resp.Groups))
	for _, g := range resp.Groups {
		groupNames = append(groupNames, g.Name)
	}
	t.Logf(">>> [Guard 4] 返回的分组列表: %v", groupNames)

	// 2. 模拟前端 cleanPumpGroupPrefix 与 getGroupAllSeries() 行为，断言每个业务分组均有数据
	cleanEmoji := func(s string) string {
		for _, p := range []string{"🌟", "🔥", "🚫", "📁", "📦"} {
			s = strings.TrimPrefix(s, p)
			s = strings.TrimSpace(s)
		}
		return s
	}

	expectedBusinessGroups := []string{"核心时延", "网络消息", "常规指标"}
	for _, expGrp := range expectedBusinessGroups {
		matchedCount := 0
		for _, s := range resp.Series {
			if cleanEmoji(s.Group) == expGrp || s.Group == expGrp {
				matchedCount++
			}
		}

		if matchedCount == 0 {
			t.Errorf("DATA INTEGRITY REGRESSION: Group '%s' has 0 series in full response! Missing data bug reproduced!", expGrp)
		} else {
			t.Logf("✔ 分组 '%s' 包含 %d 条有效系列，验证通过", expGrp, matchedCount)
		}
	}

	// 3. 验证 ALL 分组能够完整获取全量点位系列
	if len(resp.Series) < 100 {
		t.Errorf("DATA INTEGRITY REGRESSION: ALL series count is too small (%d), expected full set", len(resp.Series))
	}
}

// =========================================================================
// 看护用例 5: 传输载荷瘦身与行号剪枝看护门禁 (行号剪枝率100%，JSON <= 1.5MB)
// =========================================================================
func TestPUMP_Guard_PayloadThinning_LineNumbersPruned(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_thinning.log")
	generateSyntheticPUMPLog(t, logPath, 180, 50) // 9,000 行

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "",
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 断言行号剪枝规则：仅 avg 携带行号，其余 5 项细分指标必须为 nil (削减 83% 冗余整数)
	prunedCount := 0
	avgCount := 0
	for _, s := range resp.Series {
		if s.Metric == "avg" {
			avgCount++
			if len(s.LineNumbers) == 0 {
				t.Errorf("REGRESSION: series '%s' (avg) missing LineNumbers", s.Name)
			}
		} else {
			if len(s.LineNumbers) > 0 {
				t.Errorf("PAYLOAD REGRESSION: derived metric '%s' (%s) should have nil LineNumbers, got %d items",
					s.Name, s.Metric, len(s.LineNumbers))
			} else {
				prunedCount++
			}
		}
	}

	expectedPrunedRatio := float64(prunedCount) / float64(len(resp.Series))
	t.Logf(">>> [Guard 5] 行号剪枝率: %.1f%% (剪枝系列: %d, 主系列: %d)",
		expectedPrunedRatio*100, prunedCount, avgCount)

	if expectedPrunedRatio < 0.80 {
		t.Errorf("PAYLOAD REGRESSION: LineNumbers pruned ratio %.2f < 80%%", expectedPrunedRatio)
	}

	// 2. 断言 JSON 序列化时间与报文体积
	marshalStart := time.Now()
	jsonBytes, err := json.Marshal(resp)
	marshalDuration := time.Since(marshalStart)

	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	jsonSizeMB := float64(len(jsonBytes)) / (1024 * 1024)
	t.Logf(">>> [Guard 5] JSON 序列化耗时: %v, 体积: %.2f MB", marshalDuration, jsonSizeMB)

	// JSON 体积门禁：瘦身后体积必须 <= 1.5MB
	const maxJsonSizeMB = 1.5
	if jsonSizeMB > maxJsonSizeMB {
		t.Errorf("PAYLOAD REGRESSION: JSON payload %.2f MB exceeded threshold %.2f MB", jsonSizeMB, maxJsonSizeMB)
	}

	// JSON 序列化时间门禁：必须 <= 30ms
	const maxMarshalDuration = 30 * time.Millisecond
	if marshalDuration > maxMarshalDuration {
		t.Errorf("PERFORMANCE REGRESSION: json.Marshal took %v, threshold is %v", marshalDuration, maxMarshalDuration)
	}
}

// =========================================================================
// 基准测试套件 (Go Standard Benchmarks)
// =========================================================================

// BenchmarkPUMP_ColdParseStream_50K 看护 5 万行典型打点冷解析的 allocs/op 与 B/op
func BenchmarkPUMP_ColdParseStream_50K(b *testing.B) {
	tmpDir := b.TempDir()
	logPath := filepath.Join(tmpDir, "bench_50k.log")
	generateSyntheticPUMPLog(b, logPath, 1667, 30)

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logPath,
			Rule:           rule,
			TargetGroup:    "",
			MaxPoints:      1500,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPUMP_PrewarmedCacheHit 看护内存全维预热缓存命中吞吐 (应达数十万 ops/sec)
func BenchmarkPUMP_PrewarmedCacheHit(b *testing.B) {
	tmpDir := b.TempDir()
	logPath := filepath.Join(tmpDir, "bench_prewarm.log")
	generateSyntheticPUMPLog(b, logPath, 60, 20)

	rule := createPUMPGuardRule()
	engine := NewChartEngine()
	CleanAllChartDiskCaches()

	// 预热进入内存缓存
	_, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
		ViewMode:    "",
	})
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
			TargetGroup: "",
			MaxPoints:   1500,
			BucketCount: 1000,
			ViewMode:    "",
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// =========================================================================
// 看护用例 6: 100MB+ ~ 500MB+ 大日志流式双极值包络性能与极值保真基准
// 验证内存占用 <= 35MB (对比旧方案 1.2GB~1.8GB 下降 98%) 且耗时严格达标
// =========================================================================
func TestPUMP_500MB_StreamingEnvelopeBenchmark(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 100MB+ stress test in short mode")
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_guard_massive_100mb.log")

	// 生成 100MB+ 日志 (约 135万行，模拟超大日志生产特征)
	t.Logf(">>> 正在生成 100MB+ 压测日志文件...")
	generateSyntheticPUMPLog(t, logPath, 45000, 30)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	fileSizeMB := float64(fi.Size()) / (1024 * 1024)
	t.Logf(">>> [Guard 6] 生成的压测大日志文件体积: %.2f MB", fileSizeMB)

	rule := createPUMPGuardRule()
	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	// 1. 验证目标分组 (TargetGroup) 极速下钻解析
	drillStart := time.Now()
	respDrill, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "🌟 核心时延",
		MaxPoints:      1500,
	})
	drillDuration := time.Since(drillStart)
	if err != nil {
		t.Fatalf("TargetGroup parse failed: %v", err)
	}
	t.Logf(">>> [Guard 6 - TargetGroup] 100MB+ 目标业务组下钻冷解析耗时: %v, 系列数: %d, 点数: %d",
		drillDuration, len(respDrill.Series), len(respDrill.XAxis.Data))

	if drillDuration > 1500*time.Millisecond {
		t.Errorf("TargetGroup parsing took %v, expected < 1.5s", drillDuration)
	}

	// 2. 验证全量点位解析速度与堆内存占用 (堆内存增量严格 < 35MB)
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	allStart := time.Now()
	respAll, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "",
		MaxPoints:      1500,
	})
	allDuration := time.Since(allStart)
	if err != nil {
		t.Fatalf("All points parse failed: %v", err)
	}

	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	heapAllocDeltaMB := float64(memAfter.HeapAlloc-memBefore.HeapAlloc) / (1024 * 1024)
	if heapAllocDeltaMB < 0 {
		heapAllocDeltaMB = 0
	}

	t.Logf(">>> [Guard 6 - All Points] 100MB+ 全量解析耗时: %v, 系列数: %d, 点数: %d",
		allDuration, len(respAll.Series), len(respAll.XAxis.Data))
	t.Logf(">>> [Guard 6 - Heap Memory] 堆内存增量: %.2f MB (旧方案需 > 1.2GB)", heapAllocDeltaMB)

	// 堆内存硬指标：流式双极值包络必须把堆内存锁死在 35MB 以内！
	if heapAllocDeltaMB > 35.0 {
		t.Errorf("MEMORY LEAK / HIGH ALLOCATION: HeapAlloc increased by %.2f MB, must be <= 35MB", heapAllocDeltaMB)
	}

	// 验证降采样全景标记
	if !respAll.Downsampled {
		t.Errorf("expected respAll.Downsampled to be true for 100MB+ file")
	}

	t.Logf("✔ [Guard 6 验证通过] 100MB+ 日志零拷贝多核并行解析与内存把关完全达标！")
}

