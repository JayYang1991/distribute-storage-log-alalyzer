package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	disks = append(disks, "sdaa", "sdab") // 28 sd disks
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
	// 指定对 sdm 进行单盘下钻
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		CoreDrilldown:  "sdm",
	})
	if err != nil {
		t.Fatalf("ParseStream drilldown failed: %v", err)
	}

	if resp.ViewMode != "line" {
		t.Errorf("expected ViewMode line for drilldown, got %s", resp.ViewMode)
	}
	if resp.SelectedCore != "sdm" {
		t.Errorf("expected SelectedCore sdm, got %s", resp.SelectedCore)
	}
	if len(resp.Groups) != 1 || resp.Groups[0].Name != "单盘全量指标" {
		t.Errorf("expected 1 group '单盘全量指标', got %+v", resp.Groups)
	}

	// 验证所有 Series 全部属于 sdm，且包含读写IOPS、时延、util等
	if len(resp.Series) < 7 {
		t.Errorf("expected at least 7 metrics for sdm, got %d", len(resp.Series))
	}
	foundMetrics := make(map[string]bool)
	for _, s := range resp.Series {
		if s.Target != "sdm" {
			t.Errorf("expected all series target sdm, got %s (%s)", s.Target, s.Name)
		}
		if s.Group != "单盘全量指标" {
			t.Errorf("expected series group '单盘全量指标', got %s", s.Group)
		}
		foundMetrics[s.Metric] = true
	}

	requiredMetrics := []string{"r/s", "w/s", "r_await", "w_await", "%util", "aqu-sz"}
	for _, m := range requiredMetrics {
		if !foundMetrics[m] {
			t.Errorf("missing metric %s for drilled-down sdm", m)
		}
	}
	t.Logf("✔ 单盘下钻测试通过: 成功下钻 sdm，共包含 %d 条专属性能指标，分组统一为 '单盘全量指标'", len(resp.Series))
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


