package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMpstatHeatmap128CoresAndDrilldown 验证 128 核 mpstat 高性能解析、分桶保峰降采样与单核下钻
func TestMpstatHeatmap128CoresAndDrilldown(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "mpstat_128cores.log")

	f, err := os.Create(logFile)
	if err != nil {
		t.Fatalf("failed to create temp mpstat log: %v", err)
	}

	// 1. 生成带有 128 个核心 (cpu0 ~ cpu127) 与 50 个采样时刻的 mpstat -P ALL 日志
	_, _ = f.WriteString("Linux 5.15.0-78-generic (node-storage-128c) \t2026年09月18日 \t_x86_64_\t(128 CPU)\n\n")

	numCores := 128
	numTimestamps := 50

	for s := 0; s < numTimestamps; s++ {
		sec := s % 60
		min := s / 60
		timeStr := fmt.Sprintf("09:%02d:%02d AM", min, sec)
		_, _ = f.WriteString(fmt.Sprintf("%s  CPU    %%usr   %%nice    %%sys %%iowait    %%irq   %%soft  %%steal  %%guest  %%gnice   %%idle\n", timeStr))

		// all
		_, _ = f.WriteString(fmt.Sprintf("%s  all    10.00    0.00    5.00    1.00    0.00    0.50    0.00    0.00    0.00   83.50\n", timeStr))

		// cpu0 ~ cpu127
		for c := 0; c < numCores; c++ {
			usr := 5.0
			sys := 2.0
			idle := 93.0

			// 模拟突变：在第 25 个时间点，核心 cpu37 发生 100% 满载突变激光线！
			if s == 25 && c == 37 {
				usr = 85.0
				sys = 15.0
				idle = 0.0 // 100% 利用率
			}

			_, _ = f.WriteString(fmt.Sprintf("%s  %d    %.2f    0.00    %.2f    0.00    0.00    0.00    0.00    0.00    0.00   %.2f\n",
				timeStr, c, usr, sys, idle))
		}
	}
	f.Close()

	parser := &mpstatNativeParser{}

	// 2. 测试默认主视图：128 核热力图生成 (BucketCount = 20)
	t.Run("Heatmap Generation with 128 Cores", func(t *testing.T) {
		startT := time.Now()
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			BucketCount:    20,
		})
		elapsed := time.Since(startT)
		if err != nil {
			t.Fatalf("ParseStream failed: %v", err)
		}

		t.Logf("128 cores mpstat parsed in %v", elapsed)
		if elapsed > 1*time.Second {
			t.Errorf("expected execution within 1s, took %v", elapsed)
		}

		if resp.Heatmap == nil {
			t.Fatalf("expected Heatmap to be populated, got nil")
		}

		// 验证核心列表
		if len(resp.Heatmap.Cores) != numCores {
			t.Fatalf("expected %d cores in heatmap, got %d", numCores, len(resp.Heatmap.Cores))
		}
		if resp.Heatmap.Cores[0] != "cpu0" || resp.Heatmap.Cores[127] != "cpu127" {
			t.Errorf("core order mismatch: first=%s, last=%s", resp.Heatmap.Cores[0], resp.Heatmap.Cores[127])
		}

		// 验证矩阵维度: 128 行 × 20 列
		if len(resp.Heatmap.Matrix) != numCores {
			t.Fatalf("matrix rows expected %d, got %d", numCores, len(resp.Heatmap.Matrix))
		}
		for rIdx, row := range resp.Heatmap.Matrix {
			if len(row) != 20 {
				t.Fatalf("matrix row %d cols expected 20, got %d", rIdx, len(row))
			}
		}

		// 验证分位数序列
		if len(resp.Heatmap.Quantiles.Max) != 20 ||
			len(resp.Heatmap.Quantiles.P95) != 20 ||
			len(resp.Heatmap.Quantiles.Avg) != 20 ||
			len(resp.Heatmap.Quantiles.Min) != 20 {
			t.Fatalf("quantiles length mismatch, expected 20")
		}

		// 验证保峰降采样：第 25 个采样点对应的分桶 (25*20/50 = 桶 10)
		// 核心 cpu37 的峰值利用率必须是 100%，且全核 Max 也必须是 100%
		targetBucket := (25 * 20) / numTimestamps
		core37Peak := resp.Heatmap.Matrix[37][targetBucket]
		if core37Peak < 99.9 {
			t.Errorf("expected cpu37 peak utilization 100%% in bucket %d, got %.1f%%", targetBucket, core37Peak)
		}
		bucketMax := resp.Heatmap.Quantiles.Max[targetBucket]
		if bucketMax < 99.9 {
			t.Errorf("expected bucket max 100%%, got %.1f%%", bucketMax)
		}

		// 验证传输瘦身：在 128 核热力图主视图下，仅返回 'all' 汇总系列 (瘦身至 <500KB)
		for _, s := range resp.Series {
			if s.Target != "all" {
				t.Errorf("expected only 'all' series in slim heatmap response, got target %s", s.Target)
			}
		}
		// 验证 CoreSummaries 汇总与智能定性推断
		if len(resp.Heatmap.CoreSummaries) != numCores {
			t.Fatalf("expected %d core summaries, got %d", numCores, len(resp.Heatmap.CoreSummaries))
		}
		found37 := false
		for _, cs := range resp.Heatmap.CoreSummaries {
			if cs.Core == "cpu37" {
				found37 = true
				if cs.PeakUtil < 99.0 {
					t.Errorf("expected cpu37 peak util >= 99.0, got %.1f", cs.PeakUtil)
				}
				if cs.PeakUsr < 80.0 {
					t.Errorf("expected cpu37 peak usr >= 80.0, got %.1f", cs.PeakUsr)
				}
				if cs.DominantCause != "usr" {
					t.Errorf("expected cpu37 dominant cause 'usr', got '%s'", cs.DominantCause)
				}
			}
		}
		if !found37 {
			t.Errorf("cpu37 summary missing from Heatmap.CoreSummaries")
		}

		if resp.ViewMode != "heatmap" {
			t.Errorf("expected ViewMode heatmap, got %s", resp.ViewMode)
		}
	})

	// 3. 测试指标维度透视：切换到 "kernel" 内核态与中断维度
	t.Run("Metric Dimension kernel (%sys + %irq + %soft)", func(t *testing.T) {
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath:  logFile,
			BucketCount:     20,
			MetricDimension: "kernel",
		})
		if err != nil {
			t.Fatalf("ParseStream kernel dimension failed: %v", err)
		}
		if resp.Heatmap == nil {
			t.Fatalf("expected Heatmap to be populated, got nil")
		}
		if resp.Heatmap.Metric != "%kernel_irq" {
			t.Errorf("expected metric '%%kernel_irq', got '%s'", resp.Heatmap.Metric)
		}
		if resp.Heatmap.MetricDimension != "kernel" {
			t.Errorf("expected metric dimension 'kernel', got '%s'", resp.Heatmap.MetricDimension)
		}

		// 验证第 37 号核心在第 25 个时间点发生 15% 的内核态峰值 (sys=15.0)
		has15Sys := false
		for _, row := range resp.Heatmap.Matrix[37] {
			if row >= 15.0 {
				has15Sys = true
				break
			}
		}
		if !has15Sys {
			t.Errorf("expected cpu37 to reflect >=15.0%% in kernel dimension matrix")
		}
	})

	// 4. 测试指标维度透视：切换到 "io" I/O等待与窃取维度
	t.Run("Metric Dimension io (%iowait + %steal)", func(t *testing.T) {
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath:  logFile,
			BucketCount:     20,
			MetricDimension: "io",
		})
		if err != nil {
			t.Fatalf("ParseStream io dimension failed: %v", err)
		}
		if resp.Heatmap.Metric != "%iowait_steal" {
			t.Errorf("expected metric '%%iowait_steal', got '%s'", resp.Heatmap.Metric)
		}
	})

	// 5. 测试单核下钻：指定 CoreDrilldown = "cpu37"
	t.Run("Single Core Drilldown cpu37", func(t *testing.T) {
		drillStart := time.Now()
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			CoreDrilldown:  "cpu37",
			BucketCount:    20,
		})
		if err != nil {
			t.Fatalf("ParseStream drilldown failed: %v", err)
		}
		t.Logf("Single Core Drilldown cpu37 completed in %v", time.Since(drillStart))

		if resp.SelectedCore != "cpu37" {
			t.Errorf("expected SelectedCore cpu37, got %s", resp.SelectedCore)
		}
		if resp.ViewMode != "line" {
			t.Errorf("expected ViewMode line in drilldown, got %s", resp.ViewMode)
		}

		// 验证返回的系列仅包含 cpu37 与 all
		seenTargets := make(map[string]bool)
		for _, s := range resp.Series {
			seenTargets[s.Target] = true
			if s.Target != "cpu37" && s.Target != "all" {
				t.Errorf("unexpected series target %s in drilldown", s.Target)
			}
		}
		if !seenTargets["cpu37"] {
			t.Errorf("cpu37 series missing in drilldown")
		}
		if !seenTargets["all"] {
			t.Errorf("all comparison series missing in drilldown")
		}

		// 验证 cpu37 指标齐全 (%util, %usr, %sys 等)
		metricsMap := make(map[string]bool)
		for _, s := range resp.Series {
			if s.Target == "cpu37" {
				metricsMap[s.Metric] = true
			}
		}
		for _, m := range []string{"%util", "%usr", "%sys"} {
			if !metricsMap[m] {
				t.Errorf("metric %s missing for drilled-down cpu37", m)
			}
		}

		// 验证单核下钻模式下仅有 1 个全量指标分组，所有系列均挂载在该分组下
		if len(resp.Groups) != 1 {
			t.Errorf("expected exactly 1 group in drilldown, got %d", len(resp.Groups))
		} else if resp.Groups[0].Name != "单核全量指标" {
			t.Errorf("expected group name '单核全量指标', got '%s'", resp.Groups[0].Name)
		}
		for _, s := range resp.Series {
			if s.Group != "单核全量指标" {
				t.Errorf("expected series %s to have group '单核全量指标', got '%s'", s.Name, s.Group)
			}
		}

		// 验证携带任意 TargetGroup 时下钻依然保留全部指标（不被单一分组过滤截断）
		respWithGroup, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			CoreDrilldown:  "cpu37",
			TargetGroup:    "内核系统态与中断",
			BucketCount:    20,
		})
		if err != nil {
			t.Fatalf("ParseStream with TargetGroup drilldown failed: %v", err)
		}
		if len(respWithGroup.Groups) != 1 || respWithGroup.Groups[0].Name != "单核全量指标" {
			t.Errorf("expected 1 group '单核全量指标' even with TargetGroup, got %+v", respWithGroup.Groups)
		}
		seenWithGroup := make(map[string]bool)
		for _, s := range respWithGroup.Series {
			if s.Target == "cpu37" {
				seenWithGroup[s.Metric] = true
			}
		}
		for _, m := range []string{"%util", "%usr", "%sys"} {
			if !seenWithGroup[m] {
				t.Errorf("metric %s missing for drilled-down cpu37 when TargetGroup was set", m)
			}
		}
	})

	// 6. 验证已彻底移除 "空闲率" (cpu_idle) 重复分组
	t.Run("Verify idle group is removed", func(t *testing.T) {
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			BucketCount:    20,
		})
		if err != nil {
			t.Fatalf("ParseStream failed: %v", err)
		}
		for _, g := range resp.Groups {
			if g.ID == "cpu_idle" || g.Name == "空闲率" {
				t.Errorf("expected cpu_idle group to be removed, but found: %+v", g)
			}
		}
		for _, s := range resp.Series {
			if s.Metric == "%idle" {
				t.Errorf("expected %%idle metric to be removed, but found series: %+v", s)
			}
		}
	})

	// 7. 测试通过 TargetGroup 自适应推断热力图维度
	t.Run("TargetGroup auto-maps to Heatmap Dimension", func(t *testing.T) {
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			BucketCount:    20,
			TargetGroup:    "内核系统态与中断",
		})
		if err != nil {
			t.Fatalf("ParseStream TargetGroup mapping failed: %v", err)
		}
		if resp.Heatmap == nil {
			t.Fatalf("expected Heatmap to be populated, got nil")
		}
		if resp.Heatmap.MetricDimension != "kernel" {
			t.Errorf("expected TargetGroup '内核系统态与中断' to map to 'kernel', got '%s'", resp.Heatmap.MetricDimension)
		}
	})

	// 8. 测试多核下钻与全量可用点位名录 (AvailablePoints)
	t.Run("Multi Core Drilldown and AvailablePoints", func(t *testing.T) {
		resp, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			CoreDrilldown:  "cpu37,cpu38",
			BucketCount:    20,
		})
		if err != nil {
			t.Fatalf("ParseStream multi-core drilldown failed: %v", err)
		}

		if resp.SelectedCore != "cpu37,cpu38" {
			t.Errorf("expected SelectedCore 'cpu37,cpu38', got '%s'", resp.SelectedCore)
		}
		if len(resp.AvailablePoints) != numCores {
			t.Errorf("expected %d available cores in AvailablePoints, got %d", numCores, len(resp.AvailablePoints))
		}

		// 验证返回的系列精确包含 cpu37, cpu38 和 all
		seenTargets := make(map[string]bool)
		for _, s := range resp.Series {
			seenTargets[s.Target] = true
			if s.Target != "cpu37" && s.Target != "cpu38" && s.Target != "all" {
				t.Errorf("unexpected series target %s in multi-core drilldown", s.Target)
			}
		}
		if !seenTargets["cpu37"] {
			t.Errorf("cpu37 series missing in multi-core drilldown")
		}
		if !seenTargets["cpu38"] {
			t.Errorf("cpu38 series missing in multi-core drilldown")
		}
		if !seenTargets["all"] {
			t.Errorf("all comparison series missing in multi-core drilldown")
		}

		// 验证也支持数字简写 "37, 38"
		respNum, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: logFile,
			CoreDrilldown:  "37, 38",
			BucketCount:    20,
		})
		if err != nil {
			t.Fatalf("ParseStream numeric multi-core drilldown failed: %v", err)
		}
		if respNum.SelectedCore != "cpu37,cpu38" {
			t.Errorf("expected SelectedCore 'cpu37,cpu38' from numeric input, got '%s'", respNum.SelectedCore)
		}
	})
}

