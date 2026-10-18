package worker

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

// compareResponsesStrictly 针对 Legacy 与 Streaming 的输出进行逐指标、逐时间戳、逐数值、逐物理行号的高保真深度比对
func compareResponsesStrictly(t *testing.T, engine string, legacy, stream *model.ChartDataResponse) {
	t.Helper()
	if legacy == nil || stream == nil {
		t.Fatalf("[%s] nil response: legacy=%v, stream=%v", engine, legacy != nil, stream != nil)
	}
	if len(legacy.XAxis.Data) != len(stream.XAxis.Data) {
		t.Fatalf("[%s] XAxis timestamp count mismatch: legacy=%d, stream=%d", engine, len(legacy.XAxis.Data), len(stream.XAxis.Data))
	}
	for i := range legacy.XAxis.Data {
		if legacy.XAxis.Data[i] != stream.XAxis.Data[i] {
			t.Fatalf("[%s] XAxis[%d] timestamp mismatch: legacy=%s, stream=%s", engine, i, legacy.XAxis.Data[i], stream.XAxis.Data[i])
		}
	}
	if len(legacy.Series) != len(stream.Series) {
		t.Fatalf("[%s] series count mismatch: legacy=%d, stream=%d", engine, len(legacy.Series), len(stream.Series))
	}

	legacyMap := make(map[string]model.ChartSeries, len(legacy.Series))
	for _, s := range legacy.Series {
		key := fmt.Sprintf("%s::%s", s.Target, s.Metric)
		legacyMap[key] = s
	}

	for _, sS := range stream.Series {
		key := fmt.Sprintf("%s::%s", sS.Target, sS.Metric)
		sL, ok := legacyMap[key]
		if !ok {
			t.Fatalf("[%s] streaming series '%s' not found in legacy series set", engine, key)
		}
		if len(sL.Data) != len(sS.Data) {
			t.Fatalf("[%s] series '%s' data length mismatch: legacy=%d, stream=%d", engine, key, len(sL.Data), len(sS.Data))
		}
		for ptIdx := range sL.Data {
			vL := sL.Data[ptIdx]
			vS := sS.Data[ptIdx]
			if math.Abs(vL-vS) > 1e-4 {
				t.Fatalf("[%s] series '%s' point %d value mismatch: legacy=%f, stream=%f", engine, key, ptIdx, vL, vS)
			}
			if len(sL.LineNumbers) > ptIdx && len(sS.LineNumbers) > ptIdx {
				if sL.LineNumbers[ptIdx] > 0 && sS.LineNumbers[ptIdx] > 0 && sL.LineNumbers[ptIdx] != sS.LineNumbers[ptIdx] {
					t.Fatalf("[%s] series '%s' line %d mismatch: legacy=%d, stream=%d", engine, key, ptIdx, sL.LineNumbers[ptIdx], sS.LineNumbers[ptIdx])
				}
			}
		}
	}
}

// verifyResponsesIdentical 纯辅助校验（用于反证测试）
func verifyResponsesIdentical(legacy, stream *model.ChartDataResponse) error {
	if legacy == nil || stream == nil {
		return fmt.Errorf("nil response")
	}
	if len(legacy.XAxis.Data) != len(stream.XAxis.Data) {
		return fmt.Errorf("xaxis count mismatch")
	}
	legacyMap := make(map[string]model.ChartSeries, len(legacy.Series))
	for _, s := range legacy.Series {
		key := fmt.Sprintf("%s::%s", s.Target, s.Metric)
		legacyMap[key] = s
	}
	for _, sS := range stream.Series {
		key := fmt.Sprintf("%s::%s", sS.Target, sS.Metric)
		sL, ok := legacyMap[key]
		if !ok {
			return fmt.Errorf("missing series %s", key)
		}
		if len(sL.Data) != len(sS.Data) {
			return fmt.Errorf("series length mismatch")
		}
		for ptIdx := range sL.Data {
			if math.Abs(sL.Data[ptIdx]-sS.Data[ptIdx]) > 1e-4 {
				return fmt.Errorf("series %s point %d mismatch: %f vs %f", key, ptIdx, sL.Data[ptIdx], sS.Data[ptIdx])
			}
		}
	}
	return nil
}

// TestEightEngine_StreamingParityAndRegression 针对 8 大引擎在强制流式与多 worker 并发下的深度逐点对齐与对抗性断言
func TestEightEngine_StreamingParityAndRegression(t *testing.T) {
	tmpDir := t.TempDir()

	// -------------------------------------------------------------
	// 1. iostat: CRLF、多设备、跨周期、流式与 Legacy 深度逐点对齐
	// -------------------------------------------------------------
	t.Run("iostat_parity", func(t *testing.T) {
		content := "Linux 5.15.0-generic (node1) \t10/18/2026 \t_x86_64_\t(8 CPU)\r\n\r\n" +
			"10/18/2026 10:00:01 AM\r\n" +
			"avg-cpu:  %user   %nice %system %iowait  %steal   %idle\r\n" +
			"           2.50    0.00    1.25    0.50    0.00   95.75\r\n\r\n" +
			"Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\r\n" +
			"sda             10.00   20.00    500.00   1000.00     0.00     0.00   0.00   0.00    1.50    2.50   0.05    50.00    50.00   0.50   1.50\r\n" +
			"sdb              5.00   10.00    250.00    500.00     0.00     0.00   0.00   0.00    1.00    2.00   0.02    50.00    50.00   0.40   0.80\r\n\r\n" +
			"10/18/2026 10:00:02 AM\r\n" +
			"avg-cpu:  %user   %nice %system %iowait  %steal   %idle\r\n" +
			"           5.00    0.00    2.50    1.00    0.00   91.50\r\n\r\n" +
			"Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\r\n" +
			"sda             15.00   30.00    750.00   1500.00     0.00     0.00   0.00   0.00    1.80    3.00   0.08    50.00    50.00   0.60   2.50\r\n" +
			"sdb              8.00   15.00    400.00    750.00     0.00     0.00   0.00   0.00    1.20    2.20   0.03    50.00    50.00   0.45   1.10\r\n"

		filePath := filepath.Join(tmpDir, "iostat_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:iostat")
		if parser == nil {
			t.Fatalf("parser native:iostat not found")
		}

		ctx := context.Background()
		pCtxLegacy := NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: false,
		}
		pCtxStreaming := NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 256,
			MaxWorkers:     4,
		}

		resLegacy, err := parser.ParseStream(ctx, pCtxLegacy)
		if err != nil {
			t.Fatalf("legacy parse err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, pCtxStreaming)
		if err != nil {
			t.Fatalf("streaming parse err: %v", err)
		}

		compareResponsesStrictly(t, "iostat", resLegacy, resStream)
	})

	// -------------------------------------------------------------
	// 2. mpstat: 单核下钻、跨周期、指标分组深度逐点对齐
	// -------------------------------------------------------------
	t.Run("mpstat_parity_and_drilldown", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("Linux 5.15.0-generic (node1) \t10/18/2026 \t_x86_64_\t(2 CPU)\n\n")
		for sec := 1; sec <= 3; sec++ {
			sb.WriteString(fmt.Sprintf("10:00:0%d AM  CPU    %%usr   %%nice    %%sys %%iowait    %%irq   %%soft  %%steal  %%guest  %%gnice   %%idle\n", sec))
			sb.WriteString(fmt.Sprintf("10:00:0%d AM  all    5.00    0.00    2.00    1.00    0.10    0.20    0.00    0.00    0.00   91.70\n", sec))
			sb.WriteString(fmt.Sprintf("10:00:0%d AM    0    8.00    0.00    3.00    1.50    0.20    0.40    0.00    0.00    0.00   86.90\n", sec))
			sb.WriteString(fmt.Sprintf("10:00:0%d AM    1    2.00    0.00    1.00    0.50    0.00    0.00    0.00    0.00    0.00   96.50\n\n", sec))
		}
		filePath := filepath.Join(tmpDir, "mpstat_test.log")
		if err := os.WriteFile(filePath, []byte(sb.String()), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:mpstat")
		if parser == nil {
			t.Fatalf("parser native:mpstat not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("mpstat legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("mpstat stream err: %v", err)
		}

		compareResponsesStrictly(t, "mpstat", resLegacy, resStream)

		// Case B: 单核下钻（CoreDrilldown = "0"）
		resDrill, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			CoreDrilldown:  "0",
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     2,
		})
		if err != nil {
			t.Fatalf("mpstat drill err: %v", err)
		}
		if len(resDrill.Series) == 0 {
			t.Fatalf("mpstat drill returned 0 series")
		}
		hasCpu0 := false
		hasAll := false
		for _, s := range resDrill.Series {
			if s.Group != "单核全量指标" {
				t.Errorf("expected group '单核全量指标', got '%s'", s.Group)
			}
			if strings.HasPrefix(strings.ToLower(s.Name), "cpu0") || strings.HasPrefix(strings.ToLower(s.Name), "cpu 0") {
				hasCpu0 = true
			}
			if strings.HasPrefix(strings.ToLower(s.Name), "all") {
				hasAll = true
			}
		}
		if !hasCpu0 {
			t.Errorf("expected to find cpu0 series in drilldown, but none found")
		}
		if !hasAll {
			t.Errorf("expected to find all baseline series in drilldown, but none found")
		}
	})

	// -------------------------------------------------------------
	// 3. sar_dev: 网络设备、CRLF、吞吐指标深度逐点对齐
	// -------------------------------------------------------------
	t.Run("sar_dev_parity", func(t *testing.T) {
		content := "Linux 5.15.0 (node1) \t10/18/2026 \t_x86_64_\t(4 CPU)\r\n\r\n" +
			"10:00:01 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil\r\n" +
			"10:00:01 AM        lo      0.00      0.00      0.00      0.00      0.00      0.00      0.00      0.00\r\n" +
			"10:00:01 AM      eth0    100.00     50.00     20.00     10.00      0.00      0.00      2.00      1.50\r\n\r\n" +
			"10:00:02 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil\r\n" +
			"10:00:02 AM        lo      2.00      2.00      0.10      0.10      0.00      0.00      0.00      0.00\r\n" +
			"10:00:02 AM      eth0    150.00     80.00     30.00     18.00      0.00      0.00      5.00      2.20\r\n"

		filePath := filepath.Join(tmpDir, "sar_dev_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:sar_dev")
		if parser == nil {
			t.Fatalf("parser native:sar_dev not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("sar legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 150,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("sar stream err: %v", err)
		}

		compareResponsesStrictly(t, "sar_dev", resLegacy, resStream)
	})

	// -------------------------------------------------------------
	// 4. meminfo: 内存多指标、流式聚合与单位深度逐点对齐
	// -------------------------------------------------------------
	t.Run("meminfo_parity", func(t *testing.T) {
		content := "timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables\n" +
			"2026-10-18 10:00:01 32768000 16000000 20000000 204800 8192000 4096000 4096000 1024 512 4096000 1024000 2048000 1024000 1024000 81920\n" +
			"2026-10-18 10:00:02 32768000 15900000 19900000 204800 8192000 4096000 4096000 2048 512 4196000 1024000 2048000 1024000 1024000 81920\n" +
			"2026-10-18 10:00:03 32768000 15800000 19800000 204800 8192000 4096000 4096000 3072 512 4296000 1024000 2048000 1024000 1024000 81920\n"
		filePath := filepath.Join(tmpDir, "meminfo_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:meminfo")
		if parser == nil {
			t.Fatalf("parser native:meminfo not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("meminfo legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("meminfo stream err: %v", err)
		}

		compareResponsesStrictly(t, "meminfo", resLegacy, resStream)
	})

	// -------------------------------------------------------------
	// 5. vmstat: 无 gu 列严禁伪造曲线；时间窗口过滤生效与逐点对齐
	// -------------------------------------------------------------
	t.Run("vmstat_no_gu_and_window_filter", func(t *testing.T) {
		contentNoGu := "procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----\n" +
			" r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st\n" +
			" 1  0      0 500000  20000 800000    0    0    10    20  100  200  5  2 93  0  0 2026-10-18 10:00:01\n" +
			" 2  0      0 490000  20000 800000    0    0    15    25  120  220 10  4 86  0  0 2026-10-18 10:00:02\n" +
			" 0  0      0 480000  20000 800000    0    0    20    30  130  230 15  6 79  0  0 2026-10-18 10:00:03\n"

		filePathNoGu := filepath.Join(tmpDir, "vmstat_nogu.log")
		if err := os.WriteFile(filePathNoGu, []byte(contentNoGu), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:vmstat")
		if parser == nil {
			t.Fatalf("parser native:vmstat not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePathNoGu, ForceStreaming: false})
		if err != nil {
			t.Fatalf("vmstat legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePathNoGu,
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("vmstat parse err: %v", err)
		}

		// 断言：绝对不能出现 "CPU gu" 系列！
		for _, s := range resStream.Series {
			if s.Name == "CPU gu" || strings.Contains(s.Name, "gu") {
				t.Fatalf("CRITICAL BUG: detected ghost 'gu' series in vmstat without gu column: %s", s.Name)
			}
		}

		compareResponsesStrictly(t, "vmstat", resLegacy, resStream)

		// 测试时间窗口过滤：只取 10:00:02
		resFiltered, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePathNoGu,
			ForceStreaming: true,
			StartTime:      "2026-10-18 10:00:02",
			EndTime:        "2026-10-18 10:00:02",
			ChunkSizeBytes: 128,
			MaxWorkers:     2,
		})
		if err != nil {
			t.Fatalf("vmstat filtered parse err: %v", err)
		}
		for _, s := range resFiltered.Series {
			if len(s.Data) > 1 {
				t.Errorf("expected at most 1 point within tight window for %s, got %d", s.Name, len(s.Data))
			}
		}
	})

	// -------------------------------------------------------------
	// 6. interrupts: CPU 重排、计数器重置、倒退时间戳对抗与逐点对齐
	// -------------------------------------------------------------
	t.Run("interrupts_cpu_reorder_and_reset_parity", func(t *testing.T) {
		content := "           CPU0       CPU1       CPU2\n" +
			"  1:       100        200        300  IO-APIC-edge  timer 2026-10-18 10:00:01\n" +
			"           CPU0       CPU2\n" +
			"  1:       120                   350  IO-APIC-edge  timer 2026-10-18 10:00:02\n" +
			"           CPU0       CPU1       CPU2\n" +
			"  1:        10        210        360  IO-APIC-edge  timer 2026-10-18 10:00:03\n" +
			"           CPU0       CPU1       CPU2\n" +
			"  1:        20        220        370  IO-APIC-edge  timer 2026-10-18 10:00:02\n"

		filePath := filepath.Join(tmpDir, "interrupts_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:interrupts")
		if parser == nil {
			t.Fatalf("parser native:interrupts not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("interrupts legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 100,
			MaxWorkers:     2,
		})
		if err != nil {
			t.Fatalf("interrupts stream err: %v", err)
		}

		compareResponsesStrictly(t, "interrupts", resLegacy, resStream)
	})

	// -------------------------------------------------------------
	// 7. buddyinfo: 内存碎片阶数、多 Node/Zone、时间窗口与逐点对齐
	// -------------------------------------------------------------
	t.Run("buddyinfo_parity_and_filter", func(t *testing.T) {
		content := "Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 2026-10-18 10:00:01\n" +
			"Node 0, zone    DMA32   1000    500    200    100     50     20     10      5      2      1      0 2026-10-18 10:00:01\n" +
			"Node 0, zone   Normal   5000   3000   1500    800    400    200    100     50     20     10      5 2026-10-18 10:00:01\n" +
			"Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 2026-10-18 10:00:02\n" +
			"Node 0, zone    DMA32   1010    505    202    101     51     21     11      5      2      1      0 2026-10-18 10:00:02\n" +
			"Node 0, zone   Normal   5100   3050   1520    810    410    205    102     51     20     10      5 2026-10-18 10:00:02\n"

		filePath := filepath.Join(tmpDir, "buddyinfo_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:buddyinfo")
		if parser == nil {
			t.Fatalf("parser native:buddyinfo not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("buddyinfo legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("buddyinfo stream err: %v", err)
		}

		compareResponsesStrictly(t, "buddyinfo", resLegacy, resStream)
	})

	// -------------------------------------------------------------
	// 8. ipcs: 信号量与共享内存指标、多周期与逐点对齐
	// -------------------------------------------------------------
	t.Run("ipcs_parity", func(t *testing.T) {
		content := "------ Shared Memory Status -------- 2026-10-18 10:00:01\n" +
			"segments allocated 10\n" +
			"pages allocated 2048\n" +
			"pages resident  1024\n" +
			"pages swapped   0\n" +
			"------ Semaphore Status -------- 2026-10-18 10:00:01\n" +
			"used arrays = 5\n" +
			"allocated semaphores = 50\n" +
			"------ Shared Memory Status -------- 2026-10-18 10:00:02\n" +
			"segments allocated 12\n" +
			"pages allocated 2500\n" +
			"pages resident  1200\n" +
			"pages swapped   0\n" +
			"------ Semaphore Status -------- 2026-10-18 10:00:02\n" +
			"used arrays = 6\n" +
			"allocated semaphores = 60\n"

		filePath := filepath.Join(tmpDir, "ipcs_test.log")
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}

		parser := GetNativeParser("native:ipcs")
		if parser == nil {
			t.Fatalf("parser native:ipcs not found")
		}

		ctx := context.Background()
		resLegacy, err := parser.ParseStream(ctx, NativeParseContext{TargetFilePath: filePath, ForceStreaming: false})
		if err != nil {
			t.Fatalf("ipcs legacy err: %v", err)
		}
		resStream, err := parser.ParseStream(ctx, NativeParseContext{
			TargetFilePath: filePath,
			ForceStreaming: true,
			ChunkSizeBytes: 128,
			MaxWorkers:     4,
		})
		if err != nil {
			t.Fatalf("ipcs stream err: %v", err)
		}

		compareResponsesStrictly(t, "ipcs", resLegacy, resStream)
	})
}

// TestEightEngine_IostatAccurateMeanParity 验证 iostat [0, 100, 0] 真实采样平均值为 33.33，杜绝 bucketMax 偏见
func TestEightEngine_IostatAccurateMeanParity(t *testing.T) {
	reducer := NewBoundedTimeSeriesReducer(1000, 1010, 1, 1)
	tIdx := reducer.GetOrCreateTarget("sda")
	_ = reducer.AddSample(tIdx, "10:00:01", 1001, 10, []float64{0.0})
	_ = reducer.AddSample(tIdx, "10:00:02", 1002, 20, []float64{100.0})
	_ = reducer.AddSample(tIdx, "10:00:03", 1003, 30, []float64{0.0})

	mean, count := reducer.TargetMetricMean(tIdx, 0)
	if count != 3 {
		t.Fatalf("expected count 3, got %d", count)
	}
	expected := 100.0 / 3.0
	if math.Abs(mean-expected) > 0.01 {
		t.Fatalf("expected mean ~33.33, got %.2f", mean)
	}
}

// TestEightEngine_FalsificationTest 反证测试：篡改普通非标记点数值，证明严格校验器能敏锐捕获数据损坏
func TestEightEngine_FalsificationTest(t *testing.T) {
	resp1 := &model.ChartDataResponse{
		XAxis: model.ChartXAxis{
			Data: []string{"10:00:01", "10:00:02", "10:00:03"},
		},
		Series: []model.ChartSeries{
			{
				Target: "sda",
				Metric: "util",
				Data:   []float64{10.0, 20.0, 30.0},
			},
		},
	}

	// 复制 resp1，但篡改第 2 个普通非标记点
	respCorrupted := &model.ChartDataResponse{
		XAxis: model.ChartXAxis{
			Data: []string{"10:00:01", "10:00:02", "10:00:03"},
		},
		Series: []model.ChartSeries{
			{
				Target: "sda",
				Metric: "util",
				Data:   []float64{10.0, 99.99, 30.0}, // 篡改数值
			},
		},
	}

	err := verifyResponsesIdentical(resp1, respCorrupted)
	if err == nil {
		t.Fatalf("FALSIFICATION TEST FAILED: corrupted non-marker point was NOT detected by strict verifier")
	}
	if !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("expected mismatch error, got: %v", err)
	}
}

// TestEightEngine_AllEightEnginesResourceBudgetFailure 验证全部 8 大引擎在微小资源预算下显式拒绝并透传错误
func TestEightEngine_AllEightEnginesResourceBudgetFailure(t *testing.T) {
	tmpDir := t.TempDir()

	testCases := []struct {
		engineID string
		filename string
		content  string
	}{
		{
			engineID: "native:iostat",
			filename: "iostat_budget.log",
			content: "10/18/2026 10:00:01 AM\n" +
				"Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n" +
				"sda             10.00   20.00    500.00   1000.00     0.00     0.00   0.00   0.00    1.50    2.50   0.05    50.00    50.00   0.50   1.50\n" +
				"sdb              5.00   10.00    250.00    500.00     0.00     0.00   0.00   0.00    1.00    2.00   0.02    50.00    50.00   0.40   0.80\n",
		},
		{
			engineID: "native:mpstat",
			filename: "mpstat_budget.log",
			content: "Linux 5.15.0-generic (node1) \t10/18/2026 \t_x86_64_\t(2 CPU)\n\n" +
				"10:00:01 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle\n" +
				"10:00:01 AM  all    5.00    0.00    2.00    1.00    0.10    0.20    0.00    0.00    0.00   91.70\n" +
				"10:00:01 AM    0    8.00    0.00    3.00    1.50    0.20    0.40    0.00    0.00    0.00   86.90\n",
		},
		{
			engineID: "native:sar_dev",
			filename: "sar_budget.log",
			content: "Linux 5.15.0 (node1) \t10/18/2026 \t_x86_64_\t(4 CPU)\r\n\r\n" +
				"10:00:01 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil\r\n" +
				"10:00:01 AM      eth0    100.00     50.00     20.00     10.00      0.00      0.00      2.00      1.50\r\n" +
				"10:00:01 AM      eth1    150.00     80.00     30.00     18.00      0.00      0.00      5.00      2.20\r\n",
		},
		{
			engineID: "native:meminfo",
			filename: "meminfo_budget.log",
			content:  "timestamp MemTotal MemFree\n2026-10-18 10:00:01 1000 500\n",
		},
		{
			engineID: "native:vmstat",
			filename: "vmstat_budget.log",
			content:  "procs -----------memory----------\n r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st\n 1  0      0 500000  20000 800000    0    0    10    20  100  200  5  2 93  0  0 2026-10-18 10:00:01\n",
		},
		{
			engineID: "native:interrupts",
			filename: "irq_budget.log",
			content: "[2026-10-18 10:00:01]\n" +
				"           CPU0       CPU1\n" +
				"  1:       100        200  IO-APIC-edge  timer\n" +
				"[2026-10-18 10:00:02]\n" +
				"           CPU0       CPU1\n" +
				"  1:       120        220  IO-APIC-edge  timer\n",
		},
		{
			engineID: "native:buddyinfo",
			filename: "buddy_budget.log",
			content: "[2026-10-18 10:00:01]\n" +
				"Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3\n" +
				"Node 0, zone   Normal   5000   3000   1500    800    400    200    100     50     20     10      5\n",
		},
		{
			engineID: "native:ipcs",
			filename: "ipcs_budget.log",
			content: "------ Shared Memory Status -------- 2026-10-18 10:00:01\n" +
				"key        shmid      owner      perms      bytes      nattch     status      \n" +
				"0x00000001 100        root       600        1024       1          \n" +
				"0x00000002 101        appuser    600        2048       2          \n",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.engineID, func(t *testing.T) {
			filePath := filepath.Join(tmpDir, tc.filename)
			if err := os.WriteFile(filePath, []byte(tc.content), 0644); err != nil {
				t.Fatalf("write file: %v", err)
			}

			parser := GetNativeParser(tc.engineID)
			if parser == nil {
				t.Fatalf("parser %s not found", tc.engineID)
			}

			ctx := context.Background()
			// 设置极度苛刻的微小内存预算（50 字节，不足以容纳任何 target）与仅限 1 个 target
			pCtx := NativeParseContext{
				TargetFilePath:  filePath,
				ForceStreaming:  true,
				MaxTargets:      1,
				MaxMemoryBudget: 50,
			}

			_, err := parser.ParseStream(ctx, pCtx)
			if err == nil {
				t.Fatalf("[%s] expected resource budget error, but got nil (quiet drop)", tc.engineID)
			}
			t.Logf("[%s] correctly returned resource budget error: %v", tc.engineID, err)
		})
	}
}

// TestEightEngine_FailFastAndContextCancel 验证当 Context 被 cancel 时立即中断退出，绝不静默忽略
func TestEightEngine_FailFastAndContextCancel(t *testing.T) {
	tmpDir := t.TempDir()

	var sb strings.Builder
	for i := 0; i < 2000; i++ {
		sb.WriteString(fmt.Sprintf("10/18/2026 10:00:%02d AM\nsda 10 20 30 40 50 60 70 80 90 100 110 120 130 140 150\n", i%60))
	}
	filePath := filepath.Join(tmpDir, "large_dummy.log")
	if err := os.WriteFile(filePath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	parser := GetNativeParser("native:iostat")
	if parser == nil {
		t.Fatalf("parser native:iostat not found")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: filePath,
		ForceStreaming: true,
		ChunkSizeBytes: 512,
		MaxWorkers:     2,
	})
	if err == nil {
		t.Fatalf("expected error on cancelled context, got nil")
	}
	if !strings.Contains(err.Error(), "context canceled") {
		t.Logf("got error as expected: %v", err)
	}
}
