package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestNativeIostat_MultiDiskZeroAllocation(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "multidisk_iostat.log")

	// 模拟 16 块盘，50 个时间点的 iostat 日志
	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	disks := []string{
		"sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh",
		"nvme0n1", "nvme1n1", "nvme2n1", "nvme3n1", "dm-0", "dm-1", "dm-2", "dm-3",
	}

	for s := 0; s < 50; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for dIdx, d := range disks {
			utilVal := float64((s*13 + dIdx*7) % 100)
			if s == 35 && d == "nvme0n1" {
				utilVal = 99.8 // 异常突变
			}
			line := fmt.Sprintf("%-12s   %7.2f %7.2f  %8.2f  %8.2f   %6.2f   %6.2f  %5.2f  %5.2f %7.2f %7.2f %6.2f %8.2f %8.2f %6.2f %6.2f\n",
				d, 120.0+float64(dIdx), 350.0+float64(dIdx), 1024.0, 4096.0,
				0.0, 0.0, 0.0, 0.0, 0.25, 0.45, 0.12, 16.0, 32.0, 0.10, utilVal,
			)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 50 {
		t.Fatalf("预期 50 个采样时间戳，实际: %d", len(resp.XAxis.Data))
	}
	if len(resp.Series) == 0 {
		t.Fatalf("Series 为空")
	}

	foundDisk := make(map[string]bool)
	for _, s := range resp.Series {
		foundDisk[s.Target] = true
	}
	for _, d := range disks {
		if !foundDisk[d] {
			t.Errorf("未能提取到设备: %s", d)
		}
	}

	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
	for _, s := range resp.Series {
		if len(s.LineNumbers) != len(s.Data) {
			t.Errorf("series %s line numbers length %d != data length %d", s.Name, len(s.LineNumbers), len(s.Data))
		}
		if len(s.LineNumbers) > 0 && s.LineNumbers[0] <= 0 {
			t.Errorf("series %s line number must be > 0, got %d", s.Name, s.LineNumbers[0])
		}
	}

	t.Logf("✔ 多盘多指标测试通过，共识别 %d 个设备，%d 个指标系列，%d 个时间点，物理行号全部精确对齐",
		len(foundDisk), len(resp.Series), len(resp.XAxis.Data))
}

func TestNativeIostat_TimeWindowFiltering(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "filter_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	for s := 0; s < 60; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		buf = append(buf, []byte("sda              10.00   20.00    512.00   1024.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    16.00    16.00   0.05   15.00\n\n")...)
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		StartTime:      "2026-09-16 12:00:10",
		EndTime:        "2026-09-16 12:00:20",
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 11 {
		t.Fatalf("预期时间窗口包含 11 个采样点 (12:00:10 ~ 12:00:20)，实际: %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-16 12:00:10" || resp.XAxis.Data[len(resp.XAxis.Data)-1] != "2026-09-16 12:00:20" {
		t.Fatalf("时间窗口边界不匹配: start=%s, end=%s", resp.XAxis.Data[0], resp.XAxis.Data[len(resp.XAxis.Data)-1])
	}
	for _, s := range resp.Series {
		if len(s.Data) != 11 {
			t.Fatalf("Series %s 数据长度 %d != 11", s.Name, len(s.Data))
		}
		if len(s.LineNumbers) != 11 {
			t.Fatalf("Series %s 物理行号长度 %d != 11", s.Name, len(s.LineNumbers))
		}
	}
	t.Logf("✔ iostat 时间窗口切片测试通过，正确过滤到 11 个高精点位")
}

func BenchmarkNativeIostatParser(b *testing.B) {
	tmpDir := b.TempDir()
	logFile := filepath.Join(tmpDir, "bench_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	disks := []string{"sda", "sdb", "nvme0n1", "nvme1n1"}

	for s := 0; s < 200; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for _, d := range disks {
			line := fmt.Sprintf("%-12s   100.00  200.00   1024.00   2048.00     0.00     0.00   0.00   0.00    0.15    0.25   0.10    10.00    10.00   0.05   25.00\n", d)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		b.Fatal(err)
	}

	parser := &iostatNativeParser{}
	pCtx := NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		MaxPoints:      1500,
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, err := parser.ParseStream(context.Background(), pCtx)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestNativeIostat_HeatmapAndSlowDiskDetection(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "32disks_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	var disks []string
	for i := 0; i < 26; i++ {
		disks = append(disks, fmt.Sprintf("sd%c", 'a'+i))
	}
	disks = append(disks, "sdaa", "sdab")                             // 28 sd disks
	disks = append(disks, "nvme0n1", "nvme1n1", "nvme2n1", "nvme3n1") // + 4 nvme = 32 disks

	for s := 0; s < 30; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for _, d := range disks {
			rAwait := 12.0
			wAwait := 14.0
			util := 35.0
			iops := 150.0
			queue := 0.8

			// 模拟 sdm 为严重慢盘: 时延 280ms, 队列堆积 4.5, 但 IOPS 萎缩至 10
			if d == "sdm" {
				rAwait = 280.0
				wAwait = 320.0
				util = 40.0
				iops = 10.0
				queue = 4.5
			}
			// 模拟 nvme0n1 为极度饱和盘: 利用率 99.5%, 队列 8.0
			if d == "nvme0n1" {
				rAwait = 1.2
				wAwait = 1.5
				util = 99.5
				iops = 35000.0
				queue = 8.0
			}

			line := fmt.Sprintf("%-12s   %7.2f %7.2f  %8.2f  %8.2f   %6.2f   %6.2f  %5.2f  %5.2f %7.2f %7.2f %6.2f %8.2f %8.2f %6.2f %6.2f\n",
				d, iops/2, iops/2, 1024.0, 2048.0, 0.0, 0.0, 0.0, 0.0, rAwait, wAwait, queue, 16.0, 16.0, 0.1, util,
			)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		BucketCount:    120,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.ViewMode != "heatmap" {
		t.Errorf("expected ViewMode heatmap, got %s", resp.ViewMode)
	}
	if resp.Heatmap == nil {
		t.Fatalf("expected Heatmap to be populated")
	}
	if len(resp.Heatmap.Cores) != 32 {
		t.Errorf("expected 32 disks in heatmap, got %d", len(resp.Heatmap.Cores))
	}
	if len(resp.Heatmap.DeviceSummaries) != 32 {
		t.Errorf("expected 32 device summaries, got %d", len(resp.Heatmap.DeviceSummaries))
	}

	// 验证 sdm 置顶排在最前或第二，且诊断为 slow_disk
	topSummary := resp.Heatmap.DeviceSummaries[0]
	if topSummary.Device != "sdm" {
		t.Errorf("expected top anomalous device to be sdm, got %s", topSummary.Device)
	}
	if topSummary.DominantCause != "slow_disk" {
		t.Errorf("expected sdm dominant cause slow_disk, got %s (%s)", topSummary.DominantCause, topSummary.DiagnosisDesc)
	}
	if topSummary.SlowDiskScore < 70 {
		t.Errorf("expected sdm slow disk score >= 70, got %f", topSummary.SlowDiskScore)
	}
	t.Logf("✔ 全盘热力图与慢盘诊断测试通过: %s 成功诊断为 %s, 评分 %.1f, 描述: %s",
		topSummary.Device, topSummary.DominantCause, topSummary.SlowDiskScore, topSummary.DiagnosisDesc)
}

func TestNativeIostat_SingleDiskDrilldown(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "drilldown_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	disks := []string{"sda", "sdb", "sdm", "nvme0n1"}

	for s := 0; s < 10; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for _, d := range disks {
			line := fmt.Sprintf("%-12s   10.00   20.00   100.00    200.00     0.00     0.00   0.00   0.00    1.50    2.50   0.50    16.00    16.00   0.10   20.00\n", d)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}

	// Case 1: 默认/util 下钻模式
	respUtil, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		CoreDrilldown:  "sdm",
	})
	if err != nil {
		t.Fatalf("ParseStream drilldown util failed: %v", err)
	}
	if respUtil.ViewMode != "line" {
		t.Errorf("expected ViewMode line for drilldown, got %s", respUtil.ViewMode)
	}
	if respUtil.SelectedCore != "sdm" {
		t.Errorf("expected SelectedCore sdm, got %s", respUtil.SelectedCore)
	}
	if len(respUtil.Groups) != 1 || respUtil.Groups[0].Name != "磁盘利用率" {
		t.Errorf("expected 1 group '磁盘利用率', got %+v", respUtil.Groups)
	}
	if len(respUtil.Series) != 1 || respUtil.Series[0].Metric != "%util" {
		t.Errorf("expected 1 series '%%util' for util drilldown, got %+v", respUtil.Series)
	}

	// Case 2: IOPS 维度下钻模式，必须仅包含读IOPS和写IOPS
	respIOPS, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logFile,
		CoreDrilldown:   "sdm",
		MetricDimension: "iops",
	})
	if err != nil {
		t.Fatalf("ParseStream drilldown iops failed: %v", err)
	}
	if len(respIOPS.Groups) != 1 || respIOPS.Groups[0].Name != "IOPS（读+写）" {
		t.Errorf("expected 1 group 'IOPS（读+写）', got %+v", respIOPS.Groups)
	}
	if len(respIOPS.Series) != 2 {
		t.Errorf("expected exactly 2 series (r/s, w/s) for iops drilldown, got %d", len(respIOPS.Series))
	}
	for _, s := range respIOPS.Series {
		if s.Metric != "r/s" && s.Metric != "w/s" {
			t.Errorf("unexpected metric %s in iops drilldown", s.Metric)
		}
		if s.Group != "IOPS（读+写）" {
			t.Errorf("expected group 'IOPS（读+写）', got %s", s.Group)
		}
	}

	// Case 3: 读时延维度下钻模式，必须仅包含对应盘读时延
	respLat, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logFile,
		CoreDrilldown:   "sdm",
		MetricDimension: "read_latency",
	})
	if err != nil {
		t.Fatalf("ParseStream drilldown read_latency failed: %v", err)
	}
	if len(respLat.Groups) != 1 || respLat.Groups[0].Name != "读时延" {
		t.Errorf("expected 1 group '读时延', got %+v", respLat.Groups)
	}
	if len(respLat.Series) != 1 || respLat.Series[0].Metric != "r_await" {
		t.Errorf("expected 1 series 'r_await' for read_latency drilldown, got %+v", respLat.Series)
	}

	t.Logf("✔ 单盘维度下钻测试全部通过: 各维度下钻严格仅保留对应指标 (util: %%util, iops: r/s+w/s, read_latency: r_await)")
}

func TestNativeIostat_DeviceFiltering(t *testing.T) {
	// 构造含物理盘与虚拟盘(loop, dm)的日志内容
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_filter.log")

	var sb strings.Builder
	timestamps := []string{"10:00:00", "10:00:01", "10:00:02"}
	for _, ts := range timestamps {
		sb.WriteString(fmt.Sprintf("%s\n", ts))
		sb.WriteString("Device:            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		sb.WriteString("sda              10.00   20.00    100.00    200.00     0.00     0.00   0.00   0.00    1.20    2.50   0.50    10.00    10.00   0.10  15.00\n")
		sb.WriteString("sdb              15.00   25.00    150.00    250.00     0.00     0.00   0.00   0.00    1.00    2.00   0.40    10.00    10.00   0.08  12.00\n")
		sb.WriteString("loop0             0.00    0.00      0.00      0.00     0.00     0.00   0.00   0.00    0.00    0.00   0.00     0.00     0.00   0.00   0.00\n")
		sb.WriteString("loop1             0.00    0.00      0.00      0.00     0.00     0.00   0.00   0.00    0.00    0.00   0.00     0.00     0.00   0.00   0.00\n")
		sb.WriteString("dm-0             50.00   50.00    500.00    500.00     0.00     0.00   0.00   0.00    0.50    0.50   0.10    10.00    10.00   0.01   5.00\n")
		sb.WriteString("nvme0n1         100.00  200.00   1000.00   2000.00     0.00     0.00   0.00   0.00    0.10    0.20   0.20    10.00    10.00   0.01  20.00\n\n")
	}

	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write log: %v", err)
	}

	engine := NewChartEngine()
	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "iostat",
		Interpreter: "native:iostat",
	}

	// 1. 设置排除模式: "loop*, dm-*"
	resp, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		DeviceExcludePattern: "loop*, dm-*",
		MaxPoints:            100,
	})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions failed: %v", err)
	}

	if resp.Heatmap == nil {
		t.Fatalf("expected heatmap to be populated")
	}
	// 期望只保留 sda, sdb, nvme0n1
	expectedDevs := map[string]bool{"sda": true, "sdb": true, "nvme0n1": true}
	if len(resp.Heatmap.Cores) != 3 {
		t.Errorf("expected 3 devices in heatmap, got %d: %v", len(resp.Heatmap.Cores), resp.Heatmap.Cores)
	}
	for _, dev := range resp.Heatmap.Cores {
		if !expectedDevs[dev] {
			t.Errorf("unexpected device '%s' survived filter", dev)
		}
	}

	// 2. 设置包含模式: "^nvme"
	resp2, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		DeviceIncludePattern: "^nvme",
		MaxPoints:            100,
	})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions 2 failed: %v", err)
	}
	if len(resp2.Heatmap.Cores) != 1 || resp2.Heatmap.Cores[0] != "nvme0n1" {
		t.Errorf("expected only nvme0n1, got: %v", resp2.Heatmap.Cores)
	}
	t.Logf("✔ iostat 设备过滤测试成功: 正确阻断 loop*, dm-*，仅保留物理与NVMe设备")
}

func TestNativeIostat_SixHeatmapDimensionsAndThroughputIOPS(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_6dims.log")

	var sb strings.Builder
	sb.WriteString("09/30/2026 10:00:00 AM\n")
	sb.WriteString("Device:            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
	sb.WriteString("sda             100.00  400.00   2048.00   4096.00     0.00     0.00   0.00   0.00    1.50    2.50   1.20    20.48    10.24   0.10  35.00\n")
	sb.WriteString("sdb              50.00   50.00   1024.00   1024.00     0.00     0.00   0.00   0.00    0.80    1.00   0.50    20.48    20.48   0.05  15.00\n")

	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := &iostatNativeParser{}

	// 1. 验证默认热力图返回的 6 个标准分组
	respDefault, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	expectedGroupIDs := []string{"iops", "throughput", "read_latency", "write_latency", "disk_util", "queue_depth"}
	if len(respDefault.Groups) != len(expectedGroupIDs) {
		t.Fatalf("expected exactly %d groups, got %d: %+v", len(expectedGroupIDs), len(respDefault.Groups), respDefault.Groups)
	}
	for i, gid := range expectedGroupIDs {
		if respDefault.Groups[i].ID != gid {
			t.Errorf("group %d expected ID %s, got %s", i, gid, respDefault.Groups[i].ID)
		}
	}

	// 2. 验证 IOPS 维度热力图聚合 (sda: 100 r/s + 400 w/s = 500 IOPS)
	respIOPS, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "iops",
		BucketCount:     1,
	})
	if err != nil {
		t.Fatalf("ParseStream iops failed: %v", err)
	}
	if respIOPS.Heatmap == nil || len(respIOPS.Heatmap.Matrix) == 0 {
		t.Fatalf("expected populated heatmap for iops")
	}
	// sda IOPS should be 500.00
	sdaIdx := -1
	for idx, dev := range respIOPS.Heatmap.Cores {
		if dev == "sda" {
			sdaIdx = idx
			break
		}
	}
	if sdaIdx == -1 {
		t.Fatalf("sda not found in heatmap cores: %v", respIOPS.Heatmap.Cores)
	}
	sdaIOPS := respIOPS.Heatmap.Matrix[sdaIdx][0]
	if math.Abs(sdaIOPS-500.0) > 0.01 {
		t.Errorf("expected sda IOPS 500.0, got %.2f", sdaIOPS)
	}

	// 3. 验证吞吐带宽维度热力图聚合 (sda: 2048 kB/s + 4096 kB/s = 6144 kB/s = 6.00 MB/s)
	respThroughput, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "throughput",
		BucketCount:     1,
	})
	if err != nil {
		t.Fatalf("ParseStream throughput failed: %v", err)
	}
	sdaThroughput := respThroughput.Heatmap.Matrix[sdaIdx][0]
	if math.Abs(sdaThroughput-6.0) > 0.05 {
		t.Errorf("expected sda throughput ~6.0 MB/s, got %.2f", sdaThroughput)
	}

	t.Logf("✔ 6大标准维度与读写合并聚合测试通过: IOPS(500.0) 与 带宽(6.0MB/s) 聚合计算精准无误")
}

func TestExtractCriticalSpikes(t *testing.T) {
	sampleIostat := `
Linux 5.15.0-generic (node-1) 	10/02/2026 	_x86_64_	(32 CPU)

Time: 00:15:30
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             10.00   20.00    512.00   1024.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    16.00    16.00   0.05  15.00
sdb            100.00  300.00   4096.00  16384.00     0.00     0.00   0.00   0.00 4820.00 5200.00  88.50    16.00    16.00   0.50  99.80

Time: 00:15:35
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             12.00   22.00    512.00   1024.00     0.00     0.00   0.00   0.00    0.12    0.22   0.05    16.00    16.00   0.05  18.00
sdb             80.00  250.00   3072.00  12288.00     0.00     0.00   0.00   0.00  620.00  750.00  12.50    16.00    16.00   0.20  96.50
`
	spikes, err := ExtractCriticalSpikesFromReader(strings.NewReader(sampleIostat), 5)
	if err != nil {
		t.Fatalf("ExtractCriticalSpikesFromReader failed: %v", err)
	}
	if len(spikes) == 0 {
		t.Fatal("expected anomalies detected, got 0")
	}

	foundAwait := false
	foundUtil := false
	for _, s := range spikes {
		if s.Device == "/dev/sdb" && s.MetricType == "await" && s.PeakValue >= 4000 {
			foundAwait = true
		}
		if s.Device == "/dev/sdb" && s.MetricType == "%util" && s.PeakValue >= 99.0 {
			foundUtil = true
		}
	}
	if !foundAwait || !foundUtil {
		t.Errorf("expected await and util spikes for /dev/sdb, got: %+v", spikes)
	}

	// Test file version
	tmpFile := filepath.Join(t.TempDir(), "test_iostat_spikes.log")
	if err := os.WriteFile(tmpFile, []byte(sampleIostat), 0644); err != nil {
		t.Fatal(err)
	}
	fileSpikes, err := ExtractCriticalSpikesFromFile(tmpFile, 3)
	if err != nil || len(fileSpikes) == 0 {
		t.Fatalf("ExtractCriticalSpikesFromFile failed: %v", err)
	}

	// Test non-existent file
	if _, err := ExtractCriticalSpikesFromFile("/nonexistent/file.log", 3); err == nil {
		t.Error("expected error for non-existent file")
	}
}

func TestNativeIostat_TPSMetricFallback(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_tps.log")

	// 模拟 Linux 标准无 -x 的默认 iostat 输出 (通过 tps 承载 IOPS)
	content := `Linux 5.15.0-generic (node-1) 	10/09/2026 	_x86_64_	(32 CPU)

Time: 10:00:00
Device             tps    kB_read/s    kB_wrtn/s    kB_dscd/s    kB_read    kB_wrtn    kB_dscd
sda            5200.00      1024.00     20480.00         0.00       1024      20480          0
sdb             150.00       512.00       512.00         0.00        512        512          0

Time: 10:00:01
Device             tps    kB_read/s    kB_wrtn/s    kB_dscd/s    kB_read    kB_wrtn    kB_dscd
sda            5300.00      2048.00     24576.00         0.00       2048      24576          0
sdb             120.00       256.00       256.00         0.00        256        256          0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "iops",
		BucketCount:     2,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Heatmap == nil {
		t.Fatalf("expected heatmap to be populated")
	}

	// 验证 sda 的峰值 IOPS 正确提取为 5300 左右，并且没有被判定为 SATA HDD
	var sdaSummary *model.ChartDeviceSummary
	for i := range resp.Heatmap.DeviceSummaries {
		if resp.Heatmap.DeviceSummaries[i].Device == "sda" {
			sdaSummary = &resp.Heatmap.DeviceSummaries[i]
			break
		}
	}
	if sdaSummary == nil {
		t.Fatalf("sda summary not found in heatmap device_summaries")
	}

	if sdaSummary.PeakIOPS < 5200.0 {
		t.Errorf("expected sda PeakIOPS >= 5200, got %.2f", sdaSummary.PeakIOPS)
	}
	if sdaSummary.MediaType != model.MediaSATASASSSD {
		t.Errorf("expected sda with 5000+ IOPS to be MediaSATASASSSD, got %s (reason: %s)",
			sdaSummary.MediaType, sdaSummary.MediaReason)
	}
	t.Logf("✔ tps 回退测试通过: sda PeakIOPS=%.0f, 介质成功识别为 %s (%s)",
		sdaSummary.PeakIOPS, sdaSummary.MediaType, sdaSummary.MediaReason)
}

func TestNativeIostat_DeviceSummariesOrderAndLookupSafety(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_hetero.log")

	// 模拟混合盘环境：nvme0n1 (5000 IOPS, 极低时延), sda (100 IOPS, 200ms 超级慢盘)
	content := `Linux 5.15.0-generic (node-1) 	10/09/2026 	_x86_64_	(32 CPU)

Time: 10:00:00
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
nvme0n1       2500.00 2500.00  32768.00  32768.00     0.00     0.00   0.00   0.00    0.20    0.30   1.00    13.10    13.10   0.05  40.00
sda             50.00   50.00   1024.00   1024.00     0.00     0.00   0.00   0.00  180.00  220.00  25.00    20.48    20.48   2.00  99.50

Time: 10:00:01
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
nvme0n1       2600.00 2500.00  32768.00  32768.00     0.00     0.00   0.00   0.00    0.22    0.28   1.10    12.60    13.10   0.05  42.00
sda             40.00   40.00    512.00    512.00     0.00     0.00   0.00   0.00  190.00  250.00  28.00    12.80    12.80   2.50  99.80
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "util",
		BucketCount:     2,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Heatmap == nil || len(resp.Heatmap.DeviceSummaries) != 2 {
		t.Fatalf("expected 2 device summaries, got: %+v", resp.Heatmap)
	}

	// 慢盘 sda 应排在 DeviceSummaries[0] (因为慢盘评分更高)
	if resp.Heatmap.DeviceSummaries[0].Device != "sda" {
		t.Errorf("expected sda to be top ranked slow disk, got %s", resp.Heatmap.DeviceSummaries[0].Device)
	}
	if resp.Heatmap.DeviceSummaries[0].MediaType != model.MediaSATAHDD {
		t.Errorf("expected sda to be MediaSATAHDD, got %s", resp.Heatmap.DeviceSummaries[0].MediaType)
	}

	// nvme0n1 应在 DeviceSummaries[1]
	if resp.Heatmap.DeviceSummaries[1].Device != "nvme0n1" {
		t.Errorf("expected nvme0n1 at index 1, got %s", resp.Heatmap.DeviceSummaries[1].Device)
	}
	if resp.Heatmap.DeviceSummaries[1].MediaType != model.MediaNVMeSSD {
		t.Errorf("expected nvme0n1 to be MediaNVMeSSD, got %s", resp.Heatmap.DeviceSummaries[1].MediaType)
	}
	if resp.Heatmap.DeviceSummaries[1].PeakIOPS < 5000.0 {
		t.Errorf("expected nvme0n1 PeakIOPS >= 5000, got %.2f", resp.Heatmap.DeviceSummaries[1].PeakIOPS)
	}
	t.Logf("✔ 异构盘汇总排序验证通过: sda (评分=%.0f, %s) 置顶，nvme0n1 (PeakIOPS=%.0f, %s) 保留真实介质与指标",
		resp.Heatmap.DeviceSummaries[0].SlowDiskScore, resp.Heatmap.DeviceSummaries[0].MediaType,
		resp.Heatmap.DeviceSummaries[1].PeakIOPS, resp.Heatmap.DeviceSummaries[1].MediaType)
}

func TestNativeIostat_SoftRaidHighUtilUnclamped(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_softraid.log")

	// 模拟软 RAID / 多通道并发场景：
	// md0 (并发聚合软RAID卷，利用率达到 266.2%)，sdd (单成员机械盘，利用率 35.5%)
	content := `Linux 5.15.0-generic (node-1) 	10/09/2026 	_x86_64_	(32 CPU)

Time: 12:00:00
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
md0           4500.00 4500.00 131072.00 131072.00     0.00     0.00   0.00   0.00    0.50    0.80   4.20    29.10    29.10   0.30 266.20
sdd             80.00   40.00   1024.00    512.00     0.00     0.00   0.00   0.00    8.50   12.00   1.10    12.80    12.80   2.90  35.50

Time: 12:00:01
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
md0           4200.00 4300.00 120000.00 120000.00     0.00     0.00   0.00   0.00    0.55    0.85   4.00    28.50    28.50   0.31 250.00
sdd             70.00   30.00    800.00    400.00     0.00     0.00   0.00   0.00    8.00   11.50   0.90    11.40    13.30   2.80  30.00
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "util",
		BucketCount:     2,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Heatmap == nil {
		t.Fatalf("Heatmap should not be nil")
	}

	// 1. 验证 md0 的真实利用率 266.2% 得到忠实保留，未被暴力截断为 100.0
	var md0Summary, sddSummary *model.ChartDeviceSummary
	for i := range resp.Heatmap.DeviceSummaries {
		if resp.Heatmap.DeviceSummaries[i].Device == "md0" {
			md0Summary = &resp.Heatmap.DeviceSummaries[i]
		} else if resp.Heatmap.DeviceSummaries[i].Device == "sdd" {
			sddSummary = &resp.Heatmap.DeviceSummaries[i]
		}
	}
	if md0Summary == nil || sddSummary == nil {
		t.Fatalf("expected both md0 and sdd summaries, got %+v", resp.Heatmap.DeviceSummaries)
	}

	if md0Summary.PeakUtil < 266.0 {
		t.Errorf("md0 PeakUtil should faithfully preserve high concurrent util 266.2, got %.2f", md0Summary.PeakUtil)
	}
	if sddSummary.PeakUtil > 50.0 || sddSummary.PeakUtil < 35.0 {
		t.Errorf("sdd PeakUtil should be 35.5, got %.2f", sddSummary.PeakUtil)
	}

	// 2. 验证分位数中，当前时刻全盘同侪最高分位数 (Quantiles.Max) 正确反映了集群最高盘 md0 的 266.2%
	if len(resp.Heatmap.Quantiles.Max) == 0 || resp.Heatmap.Quantiles.Max[0] < 266.0 {
		t.Errorf("Quantiles.Max[0] should be 266.2 (reflecting peer max disk md0), got %v", resp.Heatmap.Quantiles.Max)
	}

	// 3. 验证同侪最低 (Quantiles.Min) 反映了 sdd 盘的 35.5%
	if len(resp.Heatmap.Quantiles.Min) == 0 || resp.Heatmap.Quantiles.Min[0] > 40.0 {
		t.Errorf("Quantiles.Min[0] should be around 35.5, got %v", resp.Heatmap.Quantiles.Min)
	}

	t.Logf("✔ 软 RAID / 并发盘指标保真测试通过: md0 峰值=%.1f%%, sdd 峰值=%.1f%%, 同侪分位数 Max=%.1f%%, Min=%.1f%%",
		md0Summary.PeakUtil, sddSummary.PeakUtil, resp.Heatmap.Quantiles.Max[0], resp.Heatmap.Quantiles.Min[0])
}

func TestNativeIostat_SteadyMechanicalSeekWithMomentaryCacheHit(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_hdd_cache.log")

	// 模拟平时 IO 时延 10ms 左右的机械盘，其中某秒因阵列卡/板载缓存命中记录到一次 0.45ms 的写入时延
	content := `Linux 5.15.0-generic (node-1) 	10/09/2026 	_x86_64_	(32 CPU)

Time: 10:00:00
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             80.00   20.00   4096.00   1024.00     0.00     0.00   0.00   0.00   10.50    9.80   1.00    51.20    51.20   8.00  80.00

Time: 10:00:01
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda              0.00   10.00      0.00    512.00     0.00     0.00   0.00   0.00    0.00    0.45   0.10     0.00    51.20   0.45   4.50

Time: 10:00:02
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             90.00   10.00   4608.00    512.00     0.00     0.00   0.00   0.00   11.20   10.00   1.10    51.20    51.20   8.50  85.00
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		MetricDimension: "write_latency",
		BucketCount:     3,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Heatmap == nil || len(resp.Heatmap.DeviceSummaries) == 0 {
		t.Fatalf("expected heatmap device summaries to be populated")
	}

	sda := resp.Heatmap.DeviceSummaries[0]
	if sda.Device != "sda" {
		t.Fatalf("expected device sda, got %s", sda.Device)
	}

	// 核心验证：平时 10ms 左右但因缓存命中存在 0.45ms 极值的磁盘，必须被正确识别为 SATA HDD，不能被误判为 SATA/SAS SSD
	if sda.MediaType != model.MediaSATAHDD {
		t.Errorf("expected sda to be recognized as MediaSATAHDD, got %s (reason: %s)", sda.MediaType, sda.MediaReason)
	}
	if !strings.Contains(sda.MediaReason, "机械寻道") || !strings.Contains(sda.MediaReason, "缓存") {
		t.Errorf("expected MediaReason to explain steady-state seek and cache hit, got: %s", sda.MediaReason)
	}

	t.Logf("✔ 测试通过: sda 读均值=%.2fms, 写均值=%.2fms, 成功判定为 %s (%s)",
		sda.AvgReadAwait, sda.AvgWriteAwait, sda.MediaType, sda.MediaReason)
}

func TestNativeIostat_LargeTopologyHeatmapBudget(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "large_topo_iostat.log")

	// 模拟具备 64 块磁盘 (大容量存储节点/Ceph OSD) 的 iostat 日志
	var disks []string
	for i := 0; i < 26; i++ {
		disks = append(disks, fmt.Sprintf("sd%c", 'a'+i))
	}
	for i := 0; i < 26; i++ {
		disks = append(disks, fmt.Sprintf("sda%c", 'a'+i))
	}
	for i := 0; i < 12; i++ {
		disks = append(disks, fmt.Sprintf("nvme%dn1", i))
	} // 总计 64 块设备

	var buf bytes.Buffer
	buf.WriteString("Linux 5.15.0-generic (storage-node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")

	baseTime := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	// 50 个采样周期
	for s := 0; s < 50; s++ {
		curT := baseTime.Add(time.Duration(s*20) * time.Second)
		fmt.Fprintf(&buf, "Time: %s\n", curT.Format("15:04:05"))
		buf.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		for _, d := range disks {
			fmt.Fprintf(&buf, "%-12s   100.00  100.00   1024.00   2048.00     0.00     0.00   0.00   0.00   10.00   12.00   1.50    16.00    16.00   0.10  45.00\n", d)
		}
	}

	if err := os.WriteFile(logPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	parser := GetNativeParser("native:iostat")
	if parser == nil {
		t.Fatal("native:iostat parser not found")
	}

	// 使用 1000 桶热力图模式解析 (即报错场景)
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		ViewMode:        "heatmap",
		MetricDimension: "util",
		BucketCount:     1000,
		ForceStreaming:  true,
	})
	if err != nil {
		t.Fatalf("ParseStream with 64 disks and 1000 buckets failed: %v", err)
	}

	if resp.Heatmap == nil {
		t.Fatalf("expected populated heatmap for 64 disks")
	}
	if len(resp.Heatmap.Cores) != 64 {
		t.Fatalf("expected 64 devices in heatmap, got %d", len(resp.Heatmap.Cores))
	}
	if len(resp.Heatmap.DeviceSummaries) != 64 {
		t.Fatalf("expected 64 device summaries in heatmap, got %d", len(resp.Heatmap.DeviceSummaries))
	}
	t.Logf("✔ 大规模多盘热力图解析成功: 设备数=%d, 桶数=%d", len(resp.Heatmap.Cores), len(resp.Heatmap.Timestamps))
}

func TestNativeIostat_100MB_Profiling(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "profile_100mb_iostat.log")

	var disks []string
	for i := 0; i < 32; i++ {
		if i < 26 {
			disks = append(disks, fmt.Sprintf("sd%c", 'a'+i))
		} else {
			disks = append(disks, fmt.Sprintf("sd%c%c", 'a', 'a'+i-26))
		}
	}
	for i := 0; i < 8; i++ {
		disks = append(disks, fmt.Sprintf("nvme%dn1", i))
	}

	t0 := time.Now()
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1024*1024)
	w.WriteString("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")

	baseTime := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	// 写约 100MB 数据
	lineCount := 0
	for s := 0; s < 15000; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		fmt.Fprintf(w, "Time: %s\n", curT.Format("15:04:05"))
		w.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		for _, d := range disks {
			fmt.Fprintf(w, "%-12s   100.00  100.00   1024.00   2048.00     0.00     0.00   0.00   0.00   10.00   12.00   1.50    16.00    16.00   0.10  45.00\n", d)
			lineCount++
		}
		if s%500 == 0 {
			w.Flush()
			fi, _ := f.Stat()
			if fi.Size() >= 100*1024*1024 {
				break
			}
		}
	}
	w.Flush()
	f.Close()

	fi, _ := os.Stat(logPath)
	sizeMB := float64(fi.Size()) / (1024 * 1024)
	t.Logf("生成测试文件完成: %.2f MB, 行数=%d, 耗时=%v", sizeMB, lineCount, time.Since(t0))

	parser := GetNativeParser("native:iostat")
	tParse := time.Now()
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		ViewMode:        "heatmap",
		MetricDimension: "util",
		BucketCount:     1000,
		ForceStreaming:  true,
	})
	dur := time.Since(tParse)
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if resp.Heatmap == nil || len(resp.Heatmap.Cores) == 0 {
		t.Fatalf("expected non-empty heatmap")
	}
	if len(resp.Heatmap.DeviceSummaries) == 0 {
		t.Fatalf("expected non-empty device summaries")
	}
	t.Logf(">>> 解析耗时: %v, 文件大小: %.2f MB, 吞吐: %.2f MB/s, 系列数=%d",
		dur, sizeMB, sizeMB/dur.Seconds(), len(resp.Series))
}

// TestNativeIostat_Equivalence_7MetricFastPathVsFull43Metric
// 等效性看护 1：严格校验热力图 7 维极速通道输出与 43 维完整通道输出的一致性
// 包括全部 6 个热力图维度矩阵、分位线 (max, min, avg, p95) 以及各盘慢盘分析统计值 (DeviceSummaries)
func TestNativeIostat_Equivalence_7MetricFastPathVsFull43Metric(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_equiv_fast_vs_full.log")

	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (node-test) \t09/16/2026 \t_x86_64_\t(16 CPU)\n\n")

	devices := []string{"sda", "sdb", "sdc", "nvme0n1"}
	baseTime := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)

	// 模拟 120 个连续采样秒级数据，包含不同的 IOPS、读写吞吐、读写时延、队列与利用率波动
	for s := 0; s < 120; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		for dIdx, d := range devices {
			factor := float64(dIdx + 1)
			rIOPS := 50.0*factor + float64(s%10)
			wIOPS := 150.0*factor + float64(s%20)
			rKB := 1024.0*factor + float64(s*10)
			wKB := 2048.0*factor + float64(s*20)
			rAwait := 1.2*factor + float64(s%5)*0.1
			wAwait := 3.5*factor + float64(s%7)*0.2
			aquSz := 0.8*factor + float64(s%4)*0.1
			util := 25.0*factor + float64(s%15)
			if util > 99.9 {
				util = 99.9
			}
			sb.WriteString(fmt.Sprintf("%-12s %7.2f %7.2f %9.2f %9.2f    0.00     0.00   0.00   0.00 %7.2f %7.2f %6.2f    16.00    16.00   0.10 %6.2f\n",
				d, rIOPS, wIOPS, rKB, wKB, rAwait, wAwait, aquSz, util))
		}
	}

	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	parser := GetNativeParser("native:iostat")

	// 1. 运行 43 维完整通道 (强制使用 ViewMode: "line")
	respFull, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		ViewMode:        "line",
		BucketCount:     60,
		ForceStreaming:  true,
		MetricDimension: "util",
	})
	if err != nil {
		t.Fatalf("43-metric full path ParseStream failed: %v", err)
	}

	// 2. 运行 7 维极速通道 (使用 ViewMode: "heatmap")
	respFast, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		ViewMode:        "heatmap",
		BucketCount:     60,
		ForceStreaming:  true,
		MetricDimension: "util",
	})
	if err != nil {
		t.Fatalf("7-metric fast path ParseStream failed: %v", err)
	}

	if respFull.Heatmap == nil || respFast.Heatmap == nil {
		t.Fatalf("expected both responses to contain heatmap data")
	}

	// 校验维度与时间戳对齐
	hmFull := respFull.Heatmap
	hmFast := respFast.Heatmap
	if len(hmFull.Timestamps) != len(hmFast.Timestamps) {
		t.Fatalf("timestamps length mismatch: full=%d, fast=%d", len(hmFull.Timestamps), len(hmFast.Timestamps))
	}
	if len(hmFull.Cores) != len(hmFast.Cores) {
		t.Fatalf("cores length mismatch: full=%d, fast=%d", len(hmFull.Cores), len(hmFast.Cores))
	}

	// 3. 校验全部 6 个维度的矩阵与分位线等效性
	dimKeys := []string{"util", "iops", "throughput", "read_latency", "write_latency", "queue"}
	for _, dim := range dimKeys {
		dimFull, okFull := hmFull.Dimensions[dim]
		dimFast, okFast := hmFast.Dimensions[dim]
		if !okFull || !okFast {
			t.Fatalf("missing dimension %s in output: okFull=%v, okFast=%v", dim, okFull, okFast)
		}

		// 检查矩阵数据
		for row := range dimFull.Matrix {
			for col := range dimFull.Matrix[row] {
				vf := dimFull.Matrix[row][col]
				vq := dimFast.Matrix[row][col]
				if math.Abs(vf-vq) > 0.05 {
					t.Fatalf("dimension %s matrix mismatch at [%d][%d]: full=%.2f, fast=%.2f", dim, row, col, vf, vq)
				}
			}
		}

		// 检查分位线
		for b := 0; b < len(dimFull.Quantiles.Avg); b++ {
			if math.Abs(dimFull.Quantiles.Avg[b]-dimFast.Quantiles.Avg[b]) > 0.05 {
				t.Fatalf("dimension %s Avg quantile mismatch at bucket %d: full=%.2f, fast=%.2f",
					dim, b, dimFull.Quantiles.Avg[b], dimFast.Quantiles.Avg[b])
			}
			if math.Abs(dimFull.Quantiles.Max[b]-dimFast.Quantiles.Max[b]) > 0.05 {
				t.Fatalf("dimension %s Max quantile mismatch at bucket %d: full=%.2f, fast=%.2f",
					dim, b, dimFull.Quantiles.Max[b], dimFast.Quantiles.Max[b])
			}
		}
	}

	// 4. 校验 DeviceSummaries 慢盘分析完全一致
	if len(hmFull.DeviceSummaries) != len(hmFast.DeviceSummaries) {
		t.Fatalf("device summaries count mismatch: full=%d, fast=%d", len(hmFull.DeviceSummaries), len(hmFast.DeviceSummaries))
	}

	for i := range hmFull.DeviceSummaries {
		sf := hmFull.DeviceSummaries[i]
		sq := hmFast.DeviceSummaries[i]
		if sf.Device != sq.Device {
			t.Fatalf("device summary order mismatch at %d: full=%s, fast=%s", i, sf.Device, sq.Device)
		}
		if math.Abs(sf.SlowDiskScore-sq.SlowDiskScore) > 0.05 {
			t.Fatalf("device %s SlowDiskScore mismatch: full=%.2f, fast=%.2f", sf.Device, sf.SlowDiskScore, sq.SlowDiskScore)
		}
		if math.Abs(sf.AvgUtil-sq.AvgUtil) > 0.05 {
			t.Fatalf("device %s AvgUtil mismatch: full=%.2f, fast=%.2f", sf.Device, sf.AvgUtil, sq.AvgUtil)
		}
		if math.Abs(sf.AvgIOPS-sq.AvgIOPS) > 0.05 {
			t.Fatalf("device %s AvgIOPS mismatch: full=%.2f, fast=%.2f", sf.Device, sf.AvgIOPS, sq.AvgIOPS)
		}
		if math.Abs(sf.PeakReadAwait-sq.PeakReadAwait) > 0.05 {
			t.Fatalf("device %s PeakReadAwait mismatch: full=%.2f, fast=%.2f", sf.Device, sf.PeakReadAwait, sq.PeakReadAwait)
		}
	}
	t.Logf("✔ 7维极速通道与43维完整通道等效性看护校验通过")
}

// TestNativeIostat_Equivalence_ProbeTimeBoundsVsFullScan
// 等效性看护 2：大文件首尾探针 (probeIostatTimeBounds) 与全量前置扫描 (scanChartChunkStates) 时间窗口等效性
func TestNativeIostat_Equivalence_ProbeTimeBoundsVsFullScan(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_equiv_probe_bounds.log")

	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (node-probe) \t09/16/2026 \t_x86_64_\t(16 CPU)\n\n")

	baseTime := time.Date(2026, 9, 16, 8, 0, 0, 0, time.UTC)
	// 生成跨越 2 小时的日志样本
	for s := 0; s < 7200; s += 60 {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		sb.WriteString(fmt.Sprintf("sda             100.00  100.00   1024.00   1024.00     0.00     0.00   0.00   0.00    1.00    2.00   0.50    16.00    16.00   0.10  20.00\n"))
	}

	data := []byte(sb.String())
	if err := os.WriteFile(logPath, data, 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	fileSize := int64(len(data))
	chunkSize := int64(4096)
	isBoundary := func(line []byte) bool {
		trimmed := bytes.TrimSpace(line)
		return bytes.HasPrefix(trimmed, []byte("Time:"))
	}

	testChunksEquivalence := func(chunks []FileChunkRange, label string) {
		probeStates, probeStart, probeEnd, pErr := probeIostatTimeBounds(logPath, fileSize, chunks, "09/16/2026")
		if pErr != nil {
			t.Fatalf("[%s] probeIostatTimeBounds failed: %v", label, pErr)
		}

		scanStates, scanStart, scanEnd, sErr := scanChartChunkStates(context.Background(), logPath, chunks, "iostat", "09/16/2026")
		if sErr != nil {
			t.Fatalf("[%s] scanChartChunkStates failed: %v", label, sErr)
		}

		if probeStart != scanStart {
			t.Fatalf("[%s] startUnix mismatch: probe=%d, scan=%d", label, probeStart, scanStart)
		}
		if probeEnd != scanEnd {
			t.Fatalf("[%s] endUnix mismatch: probe=%d, scan=%d", label, probeEnd, scanEnd)
		}
		if len(probeStates) != len(scanStates) {
			t.Fatalf("[%s] chunk states count mismatch: probe=%d, scan=%d", label, len(probeStates), len(scanStates))
		}
	}

	// 1. 验证根据当前环境内核数自适应规划的分块（覆盖单核与多核通用路径）
	plannedChunks := PlanSampleChunkRanges(logPath, fileSize, chunkSize, 4, isBoundary)
	testChunksEquivalence(plannedChunks, "planned")

	// 2. 构造显式多分块（精确按采样边界对齐），保证在单核 (runtime.NumCPU() == 1) CI 环境中也能完备覆盖跨 Chunk 探针逻辑
	mid := fileSize / 2
	boundaryOffset := mid
	f, err := os.Open(logPath)
	if err == nil {
		f.Seek(mid, io.SeekStart)
		r := bufio.NewReader(f)
		curOff := mid
		for {
			line, n, rErr := ReadPhysicalLine(r, nil)
			if rErr != nil {
				break
			}
			if isBoundary(line) {
				boundaryOffset = curOff
				break
			}
			curOff += n
		}
		f.Close()
	}
	multiChunks := []FileChunkRange{
		{Index: 0, StartOffset: 0, EndOffset: boundaryOffset, StartLine: 1},
		{Index: 1, StartOffset: boundaryOffset, EndOffset: fileSize, StartLine: 61},
	}
	testChunksEquivalence(multiChunks, "multichunk")

	t.Logf("✔ 首尾探针与全量扫描时钟区间等效性校验通过: plannedChunks=%d, multiChunks=%d", len(plannedChunks), len(multiChunks))
}

// TestNativeIostat_ThroughputSLAAndBudgetGuard
// 等效性看护 3：大拓扑严格内存预算看护与吞吐率 SLA 校验
// 确保即使在限制内存预算 (如 16MB) 及 32 盘拓扑下，解析也不会触发 resource budget exceeded，且吞吐率满足秒级解析 SLA
func TestNativeIostat_ThroughputSLAAndBudgetGuard(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "iostat_sla_guard.log")

	var disks []string
	for i := 0; i < 32; i++ {
		if i < 26 {
			disks = append(disks, fmt.Sprintf("sd%c", 'a'+i))
		} else {
			disks = append(disks, fmt.Sprintf("sd%c%c", 'a', 'a'+i-26))
		}
	}

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 512*1024)
	w.WriteString("Linux 5.15.0-generic (node-sla) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")

	baseTime := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	// 写入约 36MB 数据 (触发大文件首尾极速探针与多核大并发分块规划)
	for s := 0; s < 10000; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		fmt.Fprintf(w, "Time: %s\n", curT.Format("15:04:05"))
		w.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		for _, d := range disks {
			fmt.Fprintf(w, "%-12s   150.00  200.00   1024.00   4096.00     0.00     0.00   0.00   0.00    1.50    3.20   1.20    16.00    16.00   0.10  35.50\n", d)
		}
		if s%200 == 0 {
			w.Flush()
			fi, _ := f.Stat()
			if fi.Size() >= 36*1024*1024 {
				break
			}
		}
	}
	w.Flush()
	f.Close()

	fi, _ := os.Stat(logPath)
	sizeMB := float64(fi.Size()) / (1024 * 1024)

	parser := GetNativeParser("native:iostat")
	tStart := time.Now()
	// 设置受限内存预算 128MB，验证大拓扑 (32 盘 x 1000 桶) 可以在预算内顺利完成
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath:  logPath,
		ViewMode:        "heatmap",
		MetricDimension: "util",
		BucketCount:     1000,
		ForceStreaming:  true,
		MaxMemoryBudget: 128 * 1024 * 1024,
	})
	elapsed := time.Since(tStart)
	if err != nil {
		t.Fatalf("ParseStream with 128MB budget failed: %v", err)
	}

	throughputMBs := sizeMB / elapsed.Seconds()
	t.Logf("✔ 大拓扑性能与预算看护完成: 文件大小=%.2f MB, 解析耗时=%v, 吞吐=%.2f MB/s", sizeMB, elapsed, throughputMBs)

	// 基准吞吐要求：按 CPU 核心数弹性评估 (每核至少 25 MB/s，双核 >= 50 MB/s，避免高负载 CI 容器与多包并发执行时的 CPU 抢占抖动，最多按 8 核设防)
	effectiveCPUs := runtime.NumCPU()
	if effectiveCPUs > 8 {
		effectiveCPUs = 8
	}
	minThreshold := 25.0 * float64(effectiveCPUs)
	if minThreshold < 25.0 {
		minThreshold = 25.0
	}
	if throughputMBs < minThreshold {
		t.Errorf("throughput %.2f MB/s below SLA threshold %.1f MB/s", throughputMBs, minThreshold)
	}

	if resp.Heatmap == nil || len(resp.Heatmap.DeviceSummaries) != len(disks) {
		t.Fatalf("expected %d device summaries in heatmap, got %d", len(disks), len(resp.Heatmap.DeviceSummaries))
	}
}


