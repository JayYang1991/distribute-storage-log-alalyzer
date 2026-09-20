package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestNativeMpstatParser(t *testing.T) {
	// 构造一份真实场景中由 periodic shell 打印并夹杂杂质日志的 mpstat 输出
	sampleLog := `Linux 5.15.0-89-generic (storage-node-01) 	09/17/2026 	_x86_64_	(4 CPU)

[2026-09-17 09:10:00] Starting CPU monitoring loop...
kern.info kernel: [12345.678] eth0: link up, 10000Mbps, full-duplex

09:10:05 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:05 AM  all    5.20    0.00    3.10    1.50    0.00    0.80    0.00    0.00    0.00   89.40
09:10:05 AM    0    4.10    0.00    2.50    0.50    0.00    0.20    0.00    0.00    0.00   92.70
09:10:05 AM    1   12.30    0.00    6.20    4.10    0.00    2.50    0.00    0.00    0.00   74.90
09:10:05 AM    2    2.10    0.00    1.50    0.80    0.00    0.10    0.00    0.00    0.00   95.50
09:10:05 AM    3    2.30    0.00    2.20    0.60    0.00    0.40    0.00    0.00    0.00   94.50

# 混入的 syslog 和 shell echo
Sep 17 09:10:08 storage-node-01 systemd[1]: Started Periodic Background Scan.
Warning: Disk /dev/sda1 temperature 48C normal

09:10:10 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:10 AM  all   85.50    0.00   10.20    1.10    0.00    0.50    0.00    0.00    0.00    2.70
09:10:10 AM    0   92.00    0.00    5.00    0.50    0.00    0.10    0.00    0.00    0.00    2.40
09:10:10 AM    1   95.00    0.00    4.00    0.20    0.00    0.10    0.00    0.00    0.00    0.70
09:10:10 AM    2   75.00    0.00   15.00    1.80    0.00    0.80    0.00    0.00    0.00    7.40
09:10:10 AM    3   80.00    0.00   16.80    1.90    0.00    1.00    0.00    0.00    0.00    0.30

# 混入带有高 iowait 和软中断的时刻
09:10:15 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:15 AM  all   10.00    0.00   15.00   45.00    0.00   25.00    0.00    0.00    0.00    5.00
09:10:15 AM    0    8.00    0.00   12.00   55.00    0.00   22.00    0.00    0.00    0.00    3.00
09:10:15 AM    1   12.00    0.00   18.00   35.00    0.00   28.00    0.00    0.00    0.00    7.00
09:10:15 AM    2   10.00    0.00   14.00   40.00    0.00   24.00    0.00    0.00    0.00   12.00
09:10:15 AM    3   10.00    0.00   16.00   50.00    0.00   26.00    0.00    0.00    0.00    8.00

# 混入的 Average 汇总统计（必须严格过滤掉！）
Average:     CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
Average:     all   33.57    0.00    9.43   15.87    0.00    8.77    0.00    0.00    0.00   32.37
Average:       0   34.70    0.00    6.50   18.67    0.00    7.43    0.00    0.00    0.00   32.70
Average:       1   39.77    0.00    9.40   13.10    0.00   10.20    0.00    0.00    0.00   27.53
Average:       2   29.03    0.00   10.17   14.20    0.00    8.30    0.00    0.00    0.00   38.30
Average:       3   30.77    0.00   11.67   17.50    0.00    9.13    0.00    0.00    0.00   30.93
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "mpstat.log")
	if err := os.WriteFile(logPath, []byte(sampleLog), 0644); err != nil {
		t.Fatalf("write sample log failed: %v", err)
	}

	parser := GetNativeParser("native:mpstat")
	if parser == nil {
		t.Fatalf("native:mpstat parser not registered")
	}

	// 1. 验证 Match 规则
	rule := &model.ChartScriptRule{
		ID:          "chart_script_mpstat_default",
		Interpreter: "native:mpstat",
	}
	if !parser.Match(rule, "/var/log/cpu_mpstat.log") {
		t.Errorf("parser should match mpstat rule")
	}

	// 2. 执行解析
	ctx := context.Background()
	resp, err := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp == nil {
		t.Fatalf("response is nil")
	}

	// 3. 验证采样时间点数（应该精确为 3 个时刻：09:10:05, 09:10:10, 09:10:15，Average 必须被排除）
	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	expectedTimestamps := []string{
		"2026-09-17 09:10:05",
		"2026-09-17 09:10:10",
		"2026-09-17 09:10:15",
	}
	for i, exp := range expectedTimestamps {
		if resp.XAxis.Data[i] != exp {
			t.Errorf("timestamp[%d] expected %s, got %s", i, exp, resp.XAxis.Data[i])
		}
	}

	// 4. 验证 CPU 核心数量与顺序 (all 应在最前，随后为 cpu0, cpu1, cpu2, cpu3)
	seenTargets := make(map[string]bool)
	var targetsInOrder []string
	for _, s := range resp.Series {
		if !seenTargets[s.Target] {
			seenTargets[s.Target] = true
			targetsInOrder = append(targetsInOrder, s.Target)
		}
	}

	expectedTargets := []string{"all", "cpu0", "cpu1", "cpu2", "cpu3"}
	if len(targetsInOrder) != len(expectedTargets) {
		t.Fatalf("expected targets %v, got %v", expectedTargets, targetsInOrder)
	}
	for i, exp := range expectedTargets {
		if targetsInOrder[i] != exp {
			t.Errorf("target[%d] expected %s, got %s", i, exp, targetsInOrder[i])
		}
	}

	// 5. 验证派生利用率指标 %util (时刻 1: all idle 89.40 => util 10.60; 时刻 2: all idle 2.70 => util 97.30)
	var allUtilSeries *model.ChartSeries
	for i := range resp.Series {
		if resp.Series[i].Target == "all" && resp.Series[i].Metric == "%util" {
			allUtilSeries = &resp.Series[i]
			break
		}
	}
	if allUtilSeries == nil {
		t.Fatalf("all %%util series not found")
	}
	if len(allUtilSeries.Data) != 3 {
		t.Fatalf("expected 3 data points in all %%util, got %d", len(allUtilSeries.Data))
	}
	if allUtilSeries.Data[0] != 10.60 {
		t.Errorf("all %%util[0] expected 10.60, got %.2f", allUtilSeries.Data[0])
	}
	if allUtilSeries.Data[1] != 97.30 {
		t.Errorf("all %%util[1] expected 97.30, got %.2f", allUtilSeries.Data[1])
	}

	if resp.TimeFormat != "12h" {
		t.Errorf("expected TimeFormat 12h, got %s", resp.TimeFormat)
	}

	// 6. 验证异常告警检测
	// 仅利用率 > 95% 触发告警，突变告警（如 iowait, softirq）已按需求移除
	if len(resp.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected for >95%% utilization, got 0")
	}
	hasHighUtil := false
	hasHighIOWait := false
	hasHighSoft := false

	for _, a := range resp.Anomalies {
		if a.Severity == "CRITICAL" && a.Value > 95.0 {
			hasHighUtil = true
		}
		if a.Severity == "WARNING" && a.Value >= 30.0 {
			hasHighIOWait = true
		}
		if a.Severity == "WARNING" && a.Value >= 20.0 {
			hasHighSoft = true
		}
	}

	if !hasHighUtil {
		t.Errorf("expected high util (>95%%) CRITICAL anomaly")
	}
	if hasHighIOWait {
		t.Errorf("expected no iowait anomaly since mutation alerts are removed")
	}
	if hasHighSoft {
		t.Errorf("expected no softirq anomaly since mutation alerts are removed")
	}

	// 7. 验证目标分组切片投影过滤
	respGroupFiltered, err := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "CPU综合利用率",
	})
	if err != nil {
		t.Fatalf("ParseStream with TargetGroup failed: %v", err)
	}
	for _, s := range respGroupFiltered.Series {
		if s.Group != "CPU综合利用率" {
			t.Errorf("unexpected series group %s in filtered response", s.Group)
		}
	}
}

func TestNativeMpstatChineseLocale(t *testing.T) {
	sampleChineseLog := `Linux 6.6.0-generic (node-cn) 2026年09月17日 _x86_64_ (2 CPU)

09时10分24秒  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09时10分24秒  all    8.50    0.00    4.20    0.10    0.00    0.50    0.00    0.00    0.00   86.70
09时10分24秒    0    9.10    0.00    4.50    0.10    0.00    0.60    0.00    0.00    0.00   85.70
09时10分24秒    1    7.90    0.00    3.90    0.10    0.00    0.40    0.00    0.00    0.00   87.70

平均时间:     CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
平均时间:     all    8.50    0.00    4.20    0.10    0.00    0.50    0.00    0.00    0.00   86.70
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "mpstat_cn.log")
	if err := os.WriteFile(logPath, []byte(sampleChineseLog), 0644); err != nil {
		t.Fatalf("write sample log failed: %v", err)
	}

	parser := GetNativeParser("native:mpstat")
	ctx := context.Background()
	resp, err := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 1 {
		t.Fatalf("expected 1 timestamp, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	expected := "2026-09-17 09:10:24"
	if resp.XAxis.Data[0] != expected {
		t.Errorf("expected %s, got %s", expected, resp.XAxis.Data[0])
	}
}

func TestNativeMpstatCrossMidnightCalibration(t *testing.T) {
	sampleLog := `Linux 5.10.0 (storage-node) 	06/02/2026 	_x86_64_	(2 CPU)

11:31:58 PM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
11:31:58 PM  all    2.35    0.00    1.10    0.00    0.00    0.15    0.00    0.00    0.00   96.40
11:31:58 PM    0    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
11:31:58 PM    1    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
11:31:59 PM  all    2.35    0.00    1.10    0.00    0.00    0.15    0.00    0.00    0.00   96.40
11:31:59 PM    0    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
11:31:59 PM    1    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
04:20:10 AM  all    3.10    0.00    1.50    0.00    0.00    0.20    0.00    0.00    0.00   95.20
04:20:10 AM    0    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
04:20:10 AM    1    1.00    0.00    0.50    0.00    0.00    0.10    0.00    0.00    0.00   98.40
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "mpstat_midnight.log")
	if err := os.WriteFile(logPath, []byte(sampleLog), 0644); err != nil {
		t.Fatalf("write sample log failed: %v", err)
	}

	parser := GetNativeParser("native:mpstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		BucketCount:    3,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Heatmap == nil {
		t.Fatalf("expected heatmap, got nil")
	}

	expectedTimestamps := []string{
		"2026-06-02 23:31:58",
		"2026-06-02 23:31:59",
		"2026-06-03 04:20:10",
	}
	for i, exp := range expectedTimestamps {
		if resp.Heatmap.Timestamps[i] != exp {
			t.Errorf("idx %d: expected %s, got %s", i, exp, resp.Heatmap.Timestamps[i])
		}
	}
}

func TestNativeMpstatConsecutiveHighUtil(t *testing.T) {
	// 构造多点连续 >95% 利用率的日志
	sampleLog := `Linux 5.15.0-89-generic (storage-node-01) 	09/17/2026 	_x86_64_	(1 CPU)

09:10:01 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:01 AM  all   96.00    0.00    2.00    0.00    0.00    0.00    0.00    0.00    0.00    2.00
09:10:02 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:02 AM  all   97.00    0.00    2.00    0.00    0.00    0.00    0.00    0.00    0.00    1.00
09:10:03 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:03 AM  all   98.00    0.00    2.00    0.00    0.00    0.00    0.00    0.00    0.00    0.00
09:10:04 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:04 AM  all   50.00    0.00    2.00    0.00    0.00    0.00    0.00    0.00    0.00   48.00
09:10:05 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
09:10:05 AM  all   96.00    0.00    2.00    0.00    0.00    0.00    0.00    0.00    0.00    2.00
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "mpstat_consec.log")
	if err := os.WriteFile(logPath, []byte(sampleLog), 0644); err != nil {
		t.Fatalf("write sample log failed: %v", err)
	}

	parser := GetNativeParser("native:mpstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 09:10:01, 09:10:02, 09:10:03 连续3秒 >95%，只应记录最开始的一个 09:10:01
	// 09:10:04 降为 52%
	// 09:10:05 再次 >95%，应记录 09:10:05
	// 总共应该只有 2 个高利用率标记点
	if len(resp.Anomalies) != 2 {
		t.Fatalf("expected exactly 2 anomalies for consecutive streaks, got %d: %+v", len(resp.Anomalies), resp.Anomalies)
	}
	if resp.Anomalies[0].Index != 0 {
		t.Errorf("expected first anomaly at index 0, got %d", resp.Anomalies[0].Index)
	}
	if resp.Anomalies[0].LineNumber != 4 {
		t.Errorf("expected first anomaly at LineNumber 4, got %d", resp.Anomalies[0].LineNumber)
	}
	if resp.Anomalies[1].Index != 4 {
		t.Errorf("expected second anomaly at index 4, got %d", resp.Anomalies[1].Index)
	}
	if resp.Anomalies[1].LineNumber != 12 {
		t.Errorf("expected second anomaly at LineNumber 12, got %d", resp.Anomalies[1].LineNumber)
	}
}
