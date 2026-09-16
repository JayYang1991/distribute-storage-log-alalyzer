package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestMeminfo_StandardPeriodicWithTimestamp(t *testing.T) {
	logContent := `
timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables
2026-09-16 10:00:00 16384000 8192000 12288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
2026-09-16 10:05:00 16384000 2048000 4096000 512000 4096000 4096000 4096000 1024000 204800 8192000 1024000 2048000 1024000 1024000 163840
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_test.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	p := &meminfoNativeParser{}
	rule := &model.ChartScriptRule{
		ID:          "chart_script_meminfo_default",
		Interpreter: "native:meminfo",
	}
	if !p.Match(rule, logPath) {
		t.Fatalf("expected Match to return true")
	}

	resp, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:00" || resp.XAxis.Data[1] != "2026-09-16 10:05:00" {
		t.Fatalf("unexpected timestamps: %v", resp.XAxis.Data)
	}

	// 验证 6 大性能分组
	if len(resp.Groups) == 0 {
		t.Fatalf("expected groups to exist, got 0")
	}

	seriesMap := make(map[string][]float64)
	for _, s := range resp.Series {
		seriesMap[s.Metric] = s.Data
	}

	// 验证核心指标与单位折算 (KB -> MB)
	memTotal, ok := seriesMap["mem_total_mb"]
	if !ok || memTotal[0] != 16000.0 { // 16384000 / 1024 = 16000 MB
		t.Fatalf("unexpected mem_total_mb: %v", memTotal)
	}

	memAvail, ok := seriesMap["mem_avail_mb"]
	if !ok || memAvail[0] != 12000.0 || memAvail[1] != 4000.0 {
		t.Fatalf("unexpected mem_avail_mb: %v", memAvail)
	}

	// 验证使用率 (16000 - 12000)/16000 = 25%, (16000 - 4000)/16000 = 75%
	memUtil, ok := seriesMap["mem_util_pct"]
	if !ok || memUtil[0] != 25.0 || memUtil[1] != 75.0 {
		t.Fatalf("unexpected mem_util_pct: %v", memUtil)
	}

	// 验证脏页激增 (102400 / 1024 = 100 MB -> 1024000 / 1024 = 1000 MB)
	dirty, ok := seriesMap["dirty_mb"]
	if !ok || dirty[0] != 100.0 || dirty[1] != 1000.0 {
		t.Fatalf("unexpected dirty_mb: %v", dirty)
	}

	// 验证异常检测
	if len(resp.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected on memory pressure spike, got 0")
	}
	t.Logf("Detected %d anomalies:", len(resp.Anomalies))
	for _, a := range resp.Anomalies {
		t.Logf("  [%s] metric=%s diff=%.2f reason=%s", a.Time, a.Metric, a.Diff, a.Reason)
	}
}

func TestMeminfo_IntermingledNoiseFiltering(t *testing.T) {
	logContent := `
while true; do echo "timestamp $(awk '{print $1}' /proc/meminfo | tr -d ':' | xargs)"; sleep 300; done
Sep 16 10:00:00 host kernel: [ 12345.678] Out of memory: Kill process 1234 (mysqld) score 900
Sep 16 10:00:00 host kernel: [ 12345.679] Call Trace:
Sep 16 10:00:00 host kernel: [ 12345.680]  [<ffffffff8116b4e0>] ? out_of_memory+0x220/0x320
timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables
2026-09-16 10:00:00 16384000 8192000 12288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
Sep 16 10:00:01 host systemd[1]: Starting Daily apt download activities...
root@server1:~# ps -ef | grep mysql
ERROR: Connection to database failed!
2026-09-16 10:05:00 16384000 2048000 4096000 512000 4096000 4096000 4096000 1024000 204800 8192000 1024000 2048000 1024000 1024000 163840
sleep 300
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_noisy.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	p := &meminfoNativeParser{}
	resp, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected exactly 2 data points after filtering, got %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
}

func TestMeminfo_ChineseLocaleDate(t *testing.T) {
	logContent := `
timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables
2026年 09月 16日 星期三 17:46:30 CST 16384000 8192000 12288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
2026年 09月 16日 星期三 17:47:00 CST 16384000 7192000 11288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_cn.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	p := &meminfoNativeParser{}
	resp, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 17:46:30" || resp.XAxis.Data[1] != "2026-09-16 17:47:00" {
		t.Fatalf("unexpected timestamps: %v", resp.XAxis.Data)
	}
}

func TestMeminfo_ProjectionFilter(t *testing.T) {
	logContent := `
timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables
2026-09-16 10:00:00 16384000 8192000 12288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_proj.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	p := &meminfoNativeParser{}
	resp, err := p.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "页面缓存与脏页刷盘",
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	for _, s := range resp.Series {
		if s.Group != "页面缓存与脏页刷盘" {
			t.Fatalf("expected only 页面缓存与脏页刷盘, got %s", s.Group)
		}
	}
}
