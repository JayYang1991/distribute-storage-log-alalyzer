package ai

import (
	"math"
	"testing"
)

func TestParamAccumulator_PhysicalEntities(t *testing.T) {
	pa := newParamAccumulator(0)

	lines := []string{
		"failed writing to disk /dev/nvme0n1p2: timeout took 4500ms",
		"flush journal to /dev/sda1 and dm-0 failed: elapsed 120ms",
		"connect to peer 192.168.10.50:6800 from node osd.12 broken",
		"sync to mount /data1/cephfs/meta took 1500ms",
	}

	for _, line := range lines {
		pa.ExtractParamsFromLine(line)
	}

	entities, metrics := pa.GetSummary()

	// Check entity detection
	hasNVMe := false
	hasSDA := false
	hasDM := false
	hasIP := false
	hasOSD := false
	hasMount := false

	for _, ent := range entities {
		if ent == "/dev/nvme0n1p2" {
			hasNVMe = true
		}
		if ent == "/dev/sda1" {
			hasSDA = true
		}
		if ent == "dm-0" {
			hasDM = true
		}
		if ent == "192.168.10.50:6800" {
			hasIP = true
		}
		if ent == "osd.12" {
			hasOSD = true
		}
		if ent == "/data1" {
			hasMount = true
		}
	}

	if !hasNVMe {
		t.Errorf("expected NVMe device /dev/nvme0n1p2 in entities, got: %v", entities)
	}
	if !hasSDA {
		t.Errorf("expected /dev/sda1 in entities, got: %v", entities)
	}
	if !hasDM {
		t.Errorf("expected dm-0 in entities, got: %v", entities)
	}
	if !hasIP {
		t.Errorf("expected 192.168.10.50:6800 in entities, got: %v", entities)
	}
	if !hasOSD {
		t.Errorf("expected osd.12 in entities, got: %v", entities)
	}
	if !hasMount {
		t.Errorf("expected /data1 in entities, got: %v", entities)
	}

	// Check latency & spike metrics
	if metrics == nil {
		t.Fatalf("expected metrics, got nil")
	}
	if metrics.Count != 3 {
		t.Errorf("expected 3 latency measurements, got %d", metrics.Count)
	}
	if metrics.Min != 120.0 {
		t.Errorf("expected min latency 120.0ms, got %f", metrics.Min)
	}
	if metrics.Max != 4500.0 {
		t.Errorf("expected max latency 4500.0ms, got %f", metrics.Max)
	}
	if metrics.Sum != 6120.0 {
		t.Errorf("expected sum latency 6120.0ms, got %f", metrics.Sum)
	}
	if metrics.IsP95Approx {
		t.Errorf("样本量 <= 256 时 IsP95Approx 预期为 false")
	}
	// 4500ms and 1500ms are both >= 1000ms => 2 spikes
	if metrics.SpikeCount != 2 {
		t.Errorf("expected 2 tail latency spikes, got %d", metrics.SpikeCount)
	}
	// P95 among [120, 1500, 4500] should be 4500
	if metrics.P95 != 4500.0 {
		t.Errorf("expected P95 latency 4500.0ms, got %f", metrics.P95)
	}
}

func TestParamAccumulator_ReservoirMathematicalUnbiased(t *testing.T) {
	// 测试 Bottom-k 蓄水池采样的数学正确性、精确 Sum 与近似分位数标志
	pa := newParamAccumulator(42)

	// 注入 1000 条数据 (值 1.0 至 1000.0)
	var expectedSum float64
	for i := 1; i <= 1000; i++ {
		val := float64(i)
		expectedSum += val
		pa.recordMetric("latency(ms)", val)
	}

	_, metrics := pa.GetSummary()
	if metrics == nil {
		t.Fatalf("metrics 为空")
	}

	if metrics.Count != 1000 {
		t.Errorf("预期 Count 1000，实际: %d", metrics.Count)
	}
	if metrics.SampleCount != 256 {
		t.Errorf("预期蓄水池样本容量 256，实际: %d", metrics.SampleCount)
	}
	if !metrics.IsP95Approx {
		t.Errorf("样本超过 256 时 IsP95Approx 预期为 true")
	}
	if metrics.Min != 1.0 {
		t.Errorf("预期 Min 1.0，实际: %f", metrics.Min)
	}
	if metrics.Max != 1000.0 {
		t.Errorf("预期 Max 1000.0，实际: %f", metrics.Max)
	}
	if math.Abs(metrics.Sum-expectedSum) > 0.1 {
		t.Errorf("预期 Sum %f，实际: %f", expectedSum, metrics.Sum)
	}

	// 理论 P95 约为 950，允许蓄水池抽样统计波动 (900 ~ 990)
	if metrics.P95 < 900.0 || metrics.P95 > 990.0 {
		t.Errorf("P95 近似值偏差过大: %f (预期在 900~990 之间)", metrics.P95)
	}

	// 验证蓄水池中同时存在早期的低值 (1~200) 与晚期的高值 (800~1000)，杜绝首部/尾部单边偏置
	hasEarly := false
	hasLate := false
	for _, it := range pa.reservoir {
		if it.val <= 200.0 {
			hasEarly = true
		}
		if it.val >= 800.0 {
			hasLate = true
		}
	}
	if !hasEarly || !hasLate {
		t.Errorf("蓄水池采样发生严重分布偏置: hasEarly=%v, hasLate=%v", hasEarly, hasLate)
	}
}

func TestParamAccumulator_SingleVsMultiChunkConsistency(t *testing.T) {
	// 对比单分块处理 vs 3 个极不均匀分块合并处理
	// 分块 A: 50 项; 分块 B: 800 项; 分块 C: 150 项
	singlePA := newParamAccumulator(100)

	chunkA := newParamAccumulator(201)
	chunkB := newParamAccumulator(202)
	chunkC := newParamAccumulator(203)

	for i := 1; i <= 1000; i++ {
		val := float64(i)
		singlePA.recordMetric("latency(ms)", val)

		if i <= 50 {
			chunkA.recordMetric("latency(ms)", val)
		} else if i <= 850 {
			chunkB.recordMetric("latency(ms)", val)
		} else {
			chunkC.recordMetric("latency(ms)", val)
		}
	}

	// 合并分块 A, B, C
	mergedPA := newParamAccumulator(300)
	mergedPA.Merge(chunkA)
	mergedPA.Merge(chunkB)
	mergedPA.Merge(chunkC)

	_, singleMetrics := singlePA.GetSummary()
	_, multiMetrics := mergedPA.GetSummary()

	// 1. 精确值必须完全一致
	if singleMetrics.Count != multiMetrics.Count {
		t.Errorf("Count 不一致: single=%d, multi=%d", singleMetrics.Count, multiMetrics.Count)
	}
	if singleMetrics.Sum != multiMetrics.Sum {
		t.Errorf("Sum 不一致: single=%f, multi=%f", singleMetrics.Sum, multiMetrics.Sum)
	}
	if singleMetrics.Min != multiMetrics.Min {
		t.Errorf("Min 不一致: single=%f, multi=%f", singleMetrics.Min, multiMetrics.Min)
	}
	if singleMetrics.Max != multiMetrics.Max {
		t.Errorf("Max 不一致: single=%f, multi=%f", singleMetrics.Max, multiMetrics.Max)
	}
	if singleMetrics.SpikeCount != multiMetrics.SpikeCount {
		t.Errorf("SpikeCount 不一致: single=%d, multi=%d", singleMetrics.SpikeCount, multiMetrics.SpikeCount)
	}

	// 2. 多分块合并后的 P95 近似值应保持在合理区间
	if multiMetrics.P95 < 900.0 || multiMetrics.P95 > 990.0 {
		t.Errorf("多分块合并后 P95 异常: %f", multiMetrics.P95)
	}
}

func TestClusterParamManager_RemapAndMerge_DiscardedClusters(t *testing.T) {
	cpm := NewClusterParamManager()

	// 构造 3 个局部簇
	acc0 := cpm.GetOrCreate("0:tpl_common")
	acc0.recordMetric("latency(ms)", 100.0)

	acc1 := cpm.GetOrCreate("1:tpl_common")
	acc1.recordMetric("latency(ms)", 200.0)

	accDiscarded := cpm.GetOrCreate("1:tpl_discarded")
	accDiscarded.recordMetric("latency(ms)", 9999.0)

	// clusterMap 仅包含 tpl_common 的映射，tpl_discarded 因超限未入选
	clusterMap := map[string]string{
		"0:tpl_common": "global_common",
		"1:tpl_common": "global_common",
	}

	merged := cpm.RemapAndMerge(clusterMap)

	// 验证 global_common 成功聚合了 0 与 1 的数据
	mergedAcc := merged.GetOrCreate("global_common")
	_, stats := mergedAcc.GetSummary()
	if stats == nil {
		t.Fatalf("global_common stats 为空")
	}
	if stats.Count != 2 {
		t.Errorf("预期合并 2 条记录，实际: %d", stats.Count)
	}
	if stats.Min != 100.0 || stats.Max != 200.0 || stats.Sum != 300.0 {
		t.Errorf("合并后统计值异常: min=%f, max=%f, sum=%f", stats.Min, stats.Max, stats.Sum)
	}

	// 验证已被丢弃的 tpl_discarded 绝对不会残留在合并后的管理器中
	merged.mu.Lock()
	if len(merged.accumulators) != 1 {
		t.Errorf("预期仅有 1 个聚类累加器，实际存在: %d", len(merged.accumulators))
	}
	if _, exists := merged.accumulators["global_discarded"]; exists {
		t.Errorf("已淘汰的聚类不应出现在 merged accumulators 中")
	}
	if _, exists := merged.accumulators["tpl_discarded"]; exists {
		t.Errorf("已淘汰的聚类不应剥离前缀死灰复燃")
	}
	merged.mu.Unlock()
}
