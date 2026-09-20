package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestVmstat_StandardPeriodicWithTimestamp(t *testing.T) {
	logContent := `[ date: 2026年 09月 16日 星期三 10:00:00 CST ]
procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu------- -----timestamp-----
 r  b 交换 空闲 缓冲 缓存   si   so    bi    bo   in   cs us sy id wa st gu                 CST
 1  0      0 3424064 525984 5813168    0    0   573   282 3144    3  3  1 93  0  0  0 2026-09-16 10:00:00
 2  0      0 3408352 525984 5814116    0    0     0     0 5479 10761  5  1 94  0  0  0 2026-09-16 10:00:01
 8  6      0 3422508 525992 5799528  150    0   100  5000 8200 60000 45 40 10  5  0  0 2026-09-16 10:00:02
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "vmstat_test.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	p := &vmstatNativeParser{}
	rule := &model.ChartScriptRule{
		ID:          "chart_script_vmstat_default",
		Interpreter: "native:vmstat",
	}
	if !p.Match(rule, logPath) {
		t.Fatalf("expected Match to return true")
	}

	pCtx := NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      1000,
	}
	res, err := p.ParseStream(context.Background(), pCtx)
	if err != nil {
		t.Fatalf("ParseStream returned error: %v", err)
	}

	if len(res.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d", len(res.XAxis.Data))
	}
	if res.XAxis.Data[0] != "2026-09-16 10:00:00" || res.XAxis.Data[2] != "2026-09-16 10:00:02" {
		t.Fatalf("unexpected timestamps: %v", res.XAxis.Data)
	}

	// 验证各分组指标 Series
	seriesMap := make(map[string]model.ChartSeries)
	for _, s := range res.Series {
		seriesMap[s.Metric] = s
	}

	// 验证 CPU利用率
	cpuUtil, ok := seriesMap["cpu_util"]
	if !ok {
		t.Fatalf("expected cpu_util metric to exist")
	}
	if cpuUtil.Data[0] != 7.0 || cpuUtil.Data[2] != 90.0 {
		t.Fatalf("unexpected cpu_util values: %v", cpuUtil.Data)
	}

	// 验证进程队列 (r 与 b)
	rMetric, ok := seriesMap["r"]
	if !ok || rMetric.Data[2] != 8 {
		t.Fatalf("unexpected r metric: %v", rMetric.Data)
	}
	bMetric, ok := seriesMap["b"]
	if !ok || bMetric.Data[2] != 6 {
		t.Fatalf("unexpected b metric: %v", bMetric.Data)
	}

	// 验证 Swap 换入 (si)
	siMetric, ok := seriesMap["si"]
	if !ok || siMetric.Data[2] != 150 {
		t.Fatalf("unexpected si metric: %v", siMetric.Data)
	}

	// 验证异常告警感知
	if len(res.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected on spike, got 0")
	}
	t.Logf("Detected %d anomalies:", len(res.Anomalies))
	for _, a := range res.Anomalies {
		t.Logf("  [%s] line=%d metric=%s diff=%.2f reason=%s", a.Time, a.LineNumber, a.Metric, a.Diff, a.Reason)
		if a.LineNumber <= 0 {
			t.Errorf("anomaly %s expected valid LineNumber > 0, got %d", a.Metric, a.LineNumber)
		}
	}
	if len(res.XAxis.LineNumbers) != len(res.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(res.XAxis.Data), len(res.XAxis.LineNumbers))
	}
}

func TestVmstat_IntermingledNoiseFiltering(t *testing.T) {
	logContent := `
while true; do echo "[ date: $(date) ]"; vmstat -t 1 15; sleep 300; done
Sep 16 10:00:00 host kernel: [ 100.123456] Out of memory: Kill process 1234 (mysqld) score 900
Sep 16 10:00:00 host kernel: [ 100.123457] Call Trace:
Sep 16 10:00:00 host kernel: [ 100.123458]  [<ffffffff8116b4e0>] ? out_of_memory+0x220/0x320
[ date: Wed Sep 16 10:00:00 CST 2026 ]
procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu------- -----timestamp-----
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st gu                 CST
 1  0      0 3528108 525812 5750168    0    0   582   284 3141    3  3  1 93  0  0  0 2026-09-16 10:00:00
 2  0      0 3502452 525812 5751148    0    0     0     0 7514 10708  9  2 89  0  0  0 2026-09-16 10:00:01
Sep 16 10:00:01 host systemd[1]: Starting Daily apt download activities...
root@server1:~# ps -ef | grep mysql
ERROR: Connection to database failed!
 1  0      0 3519632 525812 5755716    0    0     0    32 7420 12642  9  2 89  0  0  0 2026-09-16 10:00:02
sleep 300
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "vmstat_noisy.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	p := &vmstatNativeParser{}
	res, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      1000,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(res.XAxis.Data) != 3 {
		t.Fatalf("expected exactly 3 data points after noise filtering, got %d (%v)", len(res.XAxis.Data), res.XAxis.Data)
	}
}

func TestVmstat_NoTimestampFlag(t *testing.T) {
	logContent := `
[ date: 2026-09-16 12:00:00 ]
procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu-------
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st
 2  0      0 3500000 500000 5000000    0    0     0     0 1000 2000  5  2 93  0  0
 3  1      0 3490000 500000 5000000    0    0     0     0 1100 2100  6  2 92  0  0
 4  2      0 3480000 500000 5000000    0    0     0     0 1200 2200  7  2 91  0  0
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "vmstat_no_t.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	p := &vmstatNativeParser{}
	res, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      1000,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(res.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d", len(res.XAxis.Data))
	}
	// 验证递增时间戳
	expectedTimes := []string{
		"2026-09-16 12:00:00",
		"2026-09-16 12:00:01",
		"2026-09-16 12:00:02",
	}
	for i, exp := range expectedTimes {
		if res.XAxis.Data[i] != exp {
			t.Errorf("timestamp [%d] expected %s, got %s", i, exp, res.XAxis.Data[i])
		}
	}
}

func TestVmstat_ProjectionFilter(t *testing.T) {
	logContent := `
[ date: 2026-09-16 14:00:00 ]
procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu------- -----timestamp-----
 r  b 交换 空闲 缓冲 缓存   si   so    bi    bo   in   cs us sy id wa st gu                 CST
 1  0      0 3424064 525984 5813168    0    0   573   282 3144    3  3  1 93  0  0  0 2026-09-16 14:00:00
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "vmstat_proj.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	p := &vmstatNativeParser{}
	res, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "CPU利用率分布",
		StartTime:      "2026-09-16 14:00:00",
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	for _, s := range res.Series {
		if s.Group != "CPU利用率分布" {
			t.Fatalf("expected only CPU利用率分布, got %s", s.Group)
		}
	}
}
