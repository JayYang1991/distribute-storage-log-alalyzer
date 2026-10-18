package worker

import (
	"context"
	"math"
	"testing"
	"time"
)

// TestStreamingReducer_DataIntegrityAndNoGhostValues 验证 #2: 缺失 target 严格输出 0，绝不用异构时间戳的 LastVals 捏造数据
func TestStreamingReducer_DataIntegrityAndNoGhostValues(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1020, 20, 2)
	tA := reducer.GetOrCreateTarget("devA")
	tB := reducer.GetOrCreateTarget("devB")

	// devA 在 1002, 1005 采样
	_ = reducer.AddSample(tA, "10:00:02", 1002, 2, []float64{50.0, 10.0})
	_ = reducer.AddSample(tA, "10:00:05", 1005, 5, []float64{90.0, 20.0})

	// devB 仅在 1008 采样
	_ = reducer.AddSample(tB, "10:00:08", 1008, 8, []float64{75.0, 15.0})

	timeline, _ := reducer.BuildReducedTimeline(100)
	// 验证 timeline 包含了 1002, 1005, 1008
	bMetrics, bLines := reducer.ExtractTargetSeries(tB, timeline)

	for i, ts := range timeline {
		if ts == "10:00:08" {
			if bMetrics[0][i] != 75.0 || bLines[i] != 8 {
				t.Errorf("expected devB at 10:00:08 to be 75.0 line 8, got %.1f line %d", bMetrics[0][i], bLines[i])
			}
		} else {
			// 在 1002 和 1005 处，devB 没有采样，必须是 0.0 与行号 0，绝不能挪用 75.0
			if bMetrics[0][i] != 0.0 || bLines[i] != 0 {
				t.Errorf("ghost value corruption at %s: expected 0.0 line 0, got %.1f line %d", ts, bMetrics[0][i], bLines[i])
			}
		}
	}
}

// TestStreamingReducer_NearZeroExtremaPreservation 验证 #3: 0.01 极小值与 100 竞争时得到独立保全，不被绝对值排序吞噬
func TestStreamingReducer_NearZeroExtremaPreservation(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1100, 10, 1)
	tIdx := reducer.GetOrCreateTarget("core0")

	// 注入大基线 100.0，并在其中注入 0.01 极小值
	_ = reducer.AddSample(tIdx, "10:00:01", 1001, 1, []float64{100.0})
	_ = reducer.AddSample(tIdx, "10:00:05", 1005, 5, []float64{0.01})
	_ = reducer.AddSample(tIdx, "10:00:09", 1009, 9, []float64{99.9})

	timeline, _ := reducer.BuildReducedTimeline(5)
	metrics, lines := reducer.ExtractTargetSeries(tIdx, timeline)

	foundNearZero := false
	for i, ts := range timeline {
		if ts == "10:00:05" && metrics[0][i] == 0.01 && lines[i] == 5 {
			foundNearZero = true
		}
	}
	if !foundNearZero {
		t.Errorf("0.01 minimum was suppressed or dropped from timeline: %v", timeline)
	}
}

// TestStreamingReducer_OnlineTransientAnomalyAnchors 验证 #3: 在线瞬态突变锚点跟踪
func TestStreamingReducer_OnlineTransientAnomalyAnchors(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1100, 10, 1)
	tIdx := reducer.GetOrCreateTarget("cpu0")

	// 基线 10 -> 陡增 40 -> 陡降 10 (突变幅度 30，且峰值 40)
	_ = reducer.AddSample(tIdx, "10:00:01", 1001, 10, []float64{10.0})
	_ = reducer.AddSample(tIdx, "10:00:02", 1002, 11, []float64{40.0})
	_ = reducer.AddSample(tIdx, "10:00:03", 1003, 12, []float64{10.0})

	if len(reducer.anomalyAnchors) == 0 {
		t.Fatalf("expected online transient anomaly anchor to be recorded")
	}
	foundAnchor := false
	for _, a := range reducer.anomalyAnchors {
		if a.Timestamp == "10:00:02" && a.LineNumber == 11 && a.Value == 40.0 {
			foundAnchor = true
		}
	}
	if !foundAnchor {
		t.Errorf("transient anomaly anchor at line 11 (40.0) not captured: %+v", reducer.anomalyAnchors)
	}
}

// TestStreamingReducer_AccurateMeanStatistics 验证 #4: 真实累加和与均值统计 (消除 bucketMax * count 偏差)
func TestStreamingReducer_AccurateMeanStatistics(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1010, 1, 1) // 单桶
	tIdx := reducer.GetOrCreateTarget("disk0")

	// 桶内样本: 0, 100, 0。真实平均值为 33.33，而如果用 max*count 会误报 100
	_ = reducer.AddSample(tIdx, "10:00:01", 1001, 1, []float64{0.0})
	_ = reducer.AddSample(tIdx, "10:00:02", 1002, 2, []float64{100.0})
	_ = reducer.AddSample(tIdx, "10:00:03", 1003, 3, []float64{0.0})

	mean, count := reducer.TargetMetricMean(tIdx, 0)
	if count != 3 {
		t.Errorf("expected count 3, got %d", count)
	}
	expectedMean := 100.0 / 3.0
	if math.Abs(mean-expectedMean) > 0.01 {
		t.Errorf("expected mean ~33.33, got %.2f", mean)
	}
}

// TestStreamingReducer_MergeParity 验证两个 Worker 分段归约合并后与单 Worker 连续归约完全等价
func TestStreamingReducer_MergeParity(t *testing.T) {
	rSingle := NewBoundedTimeSeriesReducer(1000, 1020, 10, 2)
	rW1 := NewBoundedTimeSeriesReducer(1000, 1020, 10, 2)
	rW2 := NewBoundedTimeSeriesReducer(1000, 1020, 10, 2)

	target := "eth0"
	sIdx := rSingle.GetOrCreateTarget(target)
	w1Idx := rW1.GetOrCreateTarget(target)
	w2Idx := rW2.GetOrCreateTarget(target)

	// 样本 1
	_ = rSingle.AddSample(sIdx, "10:00:02", 1002, 2, []float64{10.0, 5.0})
	_ = rW1.AddSample(w1Idx, "10:00:02", 1002, 2, []float64{10.0, 5.0})

	// 样本 2
	_ = rSingle.AddSample(sIdx, "10:00:08", 1008, 8, []float64{80.0, 40.0})
	_ = rW1.AddSample(w1Idx, "10:00:08", 1008, 8, []float64{80.0, 40.0})

	// 样本 3 (W2 处理)
	_ = rSingle.AddSample(sIdx, "10:00:15", 1015, 15, []float64{30.0, 15.0})
	_ = rW2.AddSample(w2Idx, "10:00:15", 1015, 15, []float64{30.0, 15.0})

	// 合并 W2 到 W1
	if err := rW1.Merge(rW2); err != nil {
		t.Fatalf("merge failed: %v", err)
	}

	tlSingle, _ := rSingle.BuildReducedTimeline(100)
	tlMerged, _ := rW1.BuildReducedTimeline(100)

	if len(tlSingle) != len(tlMerged) {
		t.Fatalf("timeline length mismatch: single=%d, merged=%d", len(tlSingle), len(tlMerged))
	}
	for i := range tlSingle {
		if tlSingle[i] != tlMerged[i] {
			t.Errorf("timeline[%d] mismatch: %s vs %s", i, tlSingle[i], tlMerged[i])
		}
	}

	mSingle, _ := rSingle.ExtractTargetSeries(sIdx, tlSingle)
	mMerged, _ := rW1.ExtractTargetSeries(w1Idx, tlMerged)

	for m := 0; m < 2; m++ {
		for i := range tlSingle {
			if mSingle[m][i] != mMerged[m][i] {
				t.Errorf("metric[%d][%d] mismatch: single=%.2f, merged=%.2f", m, i, mSingle[m][i], mMerged[m][i])
			}
		}
	}
}

// TestStreamingReducer_NonFiniteAndResourceBounds 验证 #8: 严格拒绝 NaN/Inf 与资源边界保护
func TestStreamingReducer_NonFiniteAndResourceBounds(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1010, 5, 2)
	reducer.MaxTargets = 2
	t0 := reducer.GetOrCreateTarget("t0")
	t1 := reducer.GetOrCreateTarget("t1")
	t2 := reducer.GetOrCreateTarget("t2")
	if t2 != -1 {
		t.Errorf("expected t2 to be rejected due to MaxTargets budget, got %d", t2)
	}

	// 注入 NaN
	errNaN := reducer.AddSample(t0, "10:00:01", 1001, 1, []float64{math.NaN(), 10.0})
	if errNaN != ErrNonFiniteValue {
		t.Errorf("expected ErrNonFiniteValue on NaN, got %v", errNaN)
	}

	// 注入 +Inf
	errInf := reducer.AddSample(t1, "10:00:02", 1002, 2, []float64{10.0, math.Inf(1)})
	if errInf != ErrNonFiniteValue {
		t.Errorf("expected ErrNonFiniteValue on +Inf, got %v", errInf)
	}

	// 注入不匹配的向量长度
	errLen := reducer.AddSample(t0, "10:00:03", 1003, 3, []float64{1.0})
	if errLen != ErrInvalidVectorLength {
		t.Errorf("expected ErrInvalidVectorLength, got %v", errLen)
	}
}

// TestStreamingReducer_AllNegativeValues 验证全负数极端场景正常入桶
func TestStreamingReducer_AllNegativeValues(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1010, 5, 1)
	tIdx := reducer.GetOrCreateTarget("temp")

	_ = reducer.AddSample(tIdx, "10:00:01", 1001, 1, []float64{-50.0})
	_ = reducer.AddSample(tIdx, "10:00:05", 1005, 5, []float64{-20.0})
	_ = reducer.AddSample(tIdx, "10:00:08", 1008, 8, []float64{-80.0})

	timeline, _ := reducer.BuildReducedTimeline(10)
	metrics, _ := reducer.ExtractTargetSeries(tIdx, timeline)

	minVal := 1e9
	maxVal := -1e9
	for _, v := range metrics[0] {
		if v < minVal {
			minVal = v
		}
		if v > maxVal {
			maxVal = v
		}
	}
	if minVal != -80.0 || maxVal != -20.0 {
		t.Errorf("expected min=-80, max=-20, got min=%.1f, max=%.1f", minVal, maxVal)
	}
}

// TestStreamingReducer_ZeroFillCorruptionExactOneBucketCase 验证 #1:
// A 在单桶内有 t1=1, t2=2, t3=3; B 在 t2 突变至 100。
// 全局 timeline 因 B 选中 t2 时，A 绝不能被 zero-fill 误判为 0，必须精确返回原始值 2.0 与物理行号。
func TestStreamingReducer_ZeroFillCorruptionExactOneBucketCase(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1010, 1, 1) // 明确设定为单桶
	tA := reducer.GetOrCreateTarget("devA")
	tB := reducer.GetOrCreateTarget("devB")

	// Target A: t1=1.0 (行10), t2=2.0 (行20), t3=3.0 (行30)
	if err := reducer.AddSample(tA, "10:00:01", 1001, 10, []float64{1.0}); err != nil {
		t.Fatalf("AddSample tA t1: %v", err)
	}
	if err := reducer.AddSample(tA, "10:00:02", 1002, 20, []float64{2.0}); err != nil {
		t.Fatalf("AddSample tA t2: %v", err)
	}
	if err := reducer.AddSample(tA, "10:00:03", 1003, 30, []float64{3.0}); err != nil {
		t.Fatalf("AddSample tA t3: %v", err)
	}

	// Target B: t1=10.0 (行11), t2=100.0 (尖峰，行21), t3=10.0 (行31)
	if err := reducer.AddSample(tB, "10:00:01", 1001, 11, []float64{10.0}); err != nil {
		t.Fatalf("AddSample tB t1: %v", err)
	}
	if err := reducer.AddSample(tB, "10:00:02", 1002, 21, []float64{100.0}); err != nil {
		t.Fatalf("AddSample tB t2: %v", err)
	}
	if err := reducer.AddSample(tB, "10:00:03", 1003, 31, []float64{10.0}); err != nil {
		t.Fatalf("AddSample tB t3: %v", err)
	}

	timeline, _ := reducer.BuildReducedTimeline(10)
	if err := reducer.CompleteSelectedSamples(context.Background(), timeline, nil, func(ctx context.Context) error {
		replay := newReducerForContext(ctx, 1000, 1010, 1, 1)
		for _, sample := range []struct {
			target, ts string
			value      float64
			line       int
		}{
			{"devA", "10:00:01", 1, 10}, {"devA", "10:00:02", 2, 20}, {"devA", "10:00:03", 3, 30},
			{"devB", "10:00:01", 10, 11}, {"devB", "10:00:02", 100, 21}, {"devB", "10:00:03", 10, 31},
		} {
			if err := replay.AddSample(replay.GetOrCreateTarget(sample.target), sample.ts, 0, sample.line, []float64{sample.value}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	aMetrics, aLines := reducer.ExtractTargetSeries(tA, timeline)
	bMetrics, bLines := reducer.ExtractTargetSeries(tB, timeline)

	t2Idx := -1
	for idx, ts := range timeline {
		if ts == "10:00:02" {
			t2Idx = idx
			break
		}
	}
	if t2Idx < 0 {
		t.Fatalf("expected t2 (10:00:02) to be in reduced timeline, got %v", timeline)
	}

	// 关键断言: Target A 在 t2 处的实际值是 2.0，行号是 20，绝不可被归约器 zero-fill 为 0.0！
	if aMetrics[0][t2Idx] != 2.0 {
		t.Errorf("ZERO-FILL CORRUPTION DETECTED: target A at t2 expected 2.0, got %.2f", aMetrics[0][t2Idx])
	}
	if aLines[t2Idx] != 20 {
		t.Errorf("target A at t2 line number mismatch: expected 20, got %d", aLines[t2Idx])
	}

	// 验证 Target B 在 t2 处为 100.0，行号 21
	if bMetrics[0][t2Idx] != 100.0 || bLines[t2Idx] != 21 {
		t.Errorf("target B at t2 mismatch: expected 100.0 line 21, got %.2f line %d", bMetrics[0][t2Idx], bLines[t2Idx])
	}
}

// TestStreamingReducer_SeverityAwareAnomalyAnchorPreservation 验证 #4:
// 注入 >200 个早期的低严重度瞬态扰动，随后注入一个真实的尾部关键突变 (非全局/桶极值)。
// 验证严重度感知淘汰算法保全该尾部关键异常，不被前部噪音淹没淘汰。
func TestStreamingReducer_SeverityAwareAnomalyAnchorPreservation(t *testing.T) {
	type rawSample struct {
		ts    string
		unix  int64
		line  int
		value float64
	}
	samples := []rawSample{}
	add := func(second int64, line int, value float64) {
		samples = append(samples, rawSample{time.Unix(second, 0).UTC().Format("2006-01-02 15:04:05"), second, line, value})
	}
	// One bucket: the tail event must not be a first/last/global/bucket extremum.
	add(1000, 1, 0)
	add(1001, 2, 1000)
	add(1002, 3, 100)
	for i := 0; i < 300; i++ {
		add(1003+int64(2*i), 100+2*i, 121)
		add(1004+int64(2*i), 101+2*i, 100)
	}
	add(1799, 4999, 10)
	add(1800, 5000, 95)
	add(1801, 5001, 10)
	reducer := NewBoundedTimeSeriesReducer(1000, 2000, 1, 1)
	feed := func(r *BoundedTimeSeriesReducer) error {
		target := r.GetOrCreateTarget("cpu0")
		for _, s := range samples {
			if err := r.AddSample(target, s.ts, s.unix, s.line, []float64{s.value}); err != nil {
				return err
			}
		}
		return nil
	}
	if err := feed(reducer); err != nil {
		t.Fatal(err)
	}
	if len(reducer.anomalyAnchors) != 500 {
		t.Fatal("test did not saturate the anchor budget")
	}
	timeline, lines := reducer.BuildReducedTimeline(1000)
	if err := reducer.CompleteSelectedSamples(context.Background(), timeline, lines, func(ctx context.Context) error { return feed(newReducerForContext(ctx, 1000, 2000, 1, 1)) }); err != nil {
		t.Fatal(err)
	}
	values, sourceLines := reducer.ExtractTargetSeries(0, timeline)
	for i, line := range sourceLines {
		if line == 5000 {
			if values[0][i] != 95 {
				t.Fatalf("tail anchor became %v", values[0][i])
			}
			return
		}
	}
	t.Fatal("tail anchor was lost after earlier lower-severity noise")
}

// TestStreamingReducer_MemoryBudgetEnforcement 验证 #3:
// 验证设置微小内存预算时，GetOrCreateTarget 显式拒绝并返回 -1，杜绝 O(B*M*M*T) 隐式内存泄漏。
func TestStreamingReducer_MemoryBudgetEnforcement(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1020, 100, 10)
	// 桶指针、目标元数据及上个样本的预算可容纳一个目标，但不能容纳两个。
	reducer.SetMaxMemoryBudget(2000)

	t0 := reducer.GetOrCreateTarget("dev0")
	if t0 < 0 {
		t.Fatalf("expected dev0 to succeed within budget, got %d", t0)
	}

	t1 := reducer.GetOrCreateTarget("dev1")
	if t1 != -1 {
		t.Fatalf("expected dev1 to be rejected with -1 due to memory budget exceeded, got %d", t1)
	}
}

// First, last, extrema, and exact samples must not share a mutable last-value buffer.
func TestStreamingReducer_SnapshotValuesRemainImmutable(t *testing.T) {
	r := NewBoundedTimeSeriesReducer(0, 100, 1, 2)
	target := r.GetOrCreateTarget("disk")
	for i, values := range [][]float64{{10, 90}, {90, 10}, {50, 50}} {
		if err := r.AddSample(target, []string{"00:00:01", "00:00:02", "00:00:03"}[i], int64(i+1), i+1, values); err != nil {
			t.Fatal(err)
		}
	}
	metrics, lines := r.ExtractTargetSeries(target, []string{"00:00:01", "00:00:02", "00:00:03"})
	want := [][]float64{{10, 90, 50}, {90, 10, 50}}
	for metric, values := range want {
		for i, value := range values {
			if metrics[metric][i] != value || lines[i] != i+1 {
				t.Fatalf("metric %d sample %d: value=%v line=%d; want value=%v line=%d", metric, i, metrics[metric][i], lines[i], value, i+1)
			}
		}
	}
}

func TestStreamingReducer_SharedRequestBudgetIncludesEnvelopes(t *testing.T) {
	ctx := withChartReducerBudget(context.Background(), 3000)
	first := newReducerForContext(ctx, 0, 10, 2, 4)
	second := newReducerForContext(ctx, 0, 10, 2, 4)
	a, b := first.GetOrCreateTarget("a"), second.GetOrCreateTarget("b")
	if a < 0 || b < 0 {
		t.Fatal("target metadata should fit")
	}
	if err := first.AddSample(a, "00:00:01", 1, 1, []float64{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	// Each reducer separately fits 3000 bytes. Their combined envelope storage does not.
	if err := second.AddSample(b, "00:00:02", 2, 2, []float64{1, 2, 3, 4}); err != ErrResourceBudgetExceeded {
		t.Fatalf("shared envelope budget was ignored: %v", err)
	}
}
