package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSarDev_Standard24Hour(t *testing.T) {
	parser := GetNativeParser("native:sar_dev")
	if parser == nil {
		t.Fatalf("native:sar_dev parser not found in registry")
	}

	sarContent := `Linux 5.4.0-80-generic (node-1) 	09/16/2026 	_x86_64_	(16 CPU)

12:00:01 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
12:00:05 AM        lo      5.00      5.00      0.40      0.40      0.00      0.00      0.00      0.00
12:00:05 AM      eth0    100.00    200.00     50.00    120.00      0.00      0.00      2.00      1.25
12:00:05 AM      eth1     10.00     15.00      2.00      3.50      0.00      0.00      0.00      0.05

12:00:10 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
12:00:10 AM        lo      6.00      6.00      0.50      0.50      0.00      0.00      0.00      0.00
12:00:10 AM      eth0   5000.00   8000.00   2500.00   6000.00      0.00      0.00     50.00     55.00
12:00:10 AM      eth1     12.00     18.00      2.50      4.00      0.00      0.00      0.00      0.06

Average:        IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
Average:           lo      5.50      5.50      0.45      0.45      0.00      0.00      0.00      0.00
Average:         eth0   2550.00   4100.00   1275.00   3060.00      0.00      0.00     26.00     28.12
Average:         eth1     11.00     16.50      2.25      3.75      0.00      0.00      0.00      0.05
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sar_dev.log")
	if err := os.WriteFile(logPath, []byte(sarContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		MaxPoints:      500,
	})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if len(resp.Groups) != 6 {
		t.Fatalf("expected 6 groups, got %d", len(resp.Groups))
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}

	// Verify series
	seriesMap := make(map[string][]float64)
	for _, s := range resp.Series {
		if s.Metric == "rxMB/s" || s.Metric == "txMB/s" {
			t.Fatalf("metric %s should NOT be displayed when not present in log", s.Metric)
		}
		seriesMap[s.Group+":"+s.Target+":"+s.Metric] = s.Data
	}

	eth0Rx, ok := seriesMap["接收吞吐:eth0:rxkB/s"]
	if !ok {
		t.Fatalf("missing eth0 rxkB/s series in 接收吞吐")
	}
	if len(eth0Rx) != 2 {
		t.Fatalf("expected 2 values for eth0 rxkB/s, got %d", len(eth0Rx))
	}
	if eth0Rx[0] != 50.0 || eth0Rx[1] != 2500.0 {
		t.Fatalf("unexpected eth0 rxkB/s values: %v", eth0Rx)
	}

	// Verify anomalies detected
	if len(resp.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected on spike, got 0")
	}
	t.Logf("Detected %d anomalies", len(resp.Anomalies))
	for _, an := range resp.Anomalies {
		t.Logf("Anomaly: time=%s line=%d metric=%s diff=%.2f reason=%s", an.Time, an.LineNumber, an.Metric, an.Diff, an.Reason)
		if an.LineNumber <= 0 {
			t.Errorf("anomaly %s expected valid LineNumber > 0, got %d", an.Metric, an.LineNumber)
		}
	}
	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
}

func TestSarDev_IntermingledNoise(t *testing.T) {
	parser := GetNativeParser("native:sar_dev")
	if parser == nil {
		t.Fatalf("native:sar_dev parser not found in registry")
	}

	// Log with intermingled syslog, dmesg, shell outputs, and noise
	sarContent := `Linux 5.15.0-72-generic (server-a) 	2026-09-16 	_x86_64_	(32 CPU)
# Running sar periodically
+ sar -n DEV 2 3
Sep 16 14:00:01 server-a systemd[1]: Starting Daily apt upgrade and clean activities...
kernel: [12345.678] eth0: link up, 10000Mbps, full-duplex

14:00:02        IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
14:00:04           lo      2.00      2.00      0.10      0.10      0.00      0.00      0.00      0.00
14:00:04         eth0    500.00    600.00    200.00    300.00      0.00      0.00      0.00      2.50
[ERROR] Database connection pool exhausted at /var/log/app.log:452
Some random stdout line from background worker 1234

14:00:06        IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
14:00:06           lo      3.00      3.00      0.15      0.15      0.00      0.00      0.00      0.00
14:00:06         eth0    520.00    610.00    210.00    305.00      0.00      0.00      0.00      2.55
Sep 16 14:00:07 server-a CRON[9999]: (root) CMD (test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.daily ))

14:00:08        IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
14:00:08           lo      2.50      2.50      0.12      0.12      0.00      0.00      0.00      0.00
14:00:08         eth0  15000.00  20000.00  10000.00  18000.00      0.00      0.00      5.00     85.00

Average:        IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
Average:           lo      2.50      2.50      0.12      0.12      0.00      0.00      0.00      0.00
Average:         eth0   5340.00   7070.00   3470.00   6201.67      0.00      0.00      1.67     30.02
command exited with return code 0
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sar_noise.log")
	if err := os.WriteFile(logPath, []byte(sarContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps despite noise, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}

	seriesMap := make(map[string][]float64)
	for _, s := range resp.Series {
		seriesMap[s.Group+":"+s.Target+":"+s.Metric] = s.Data
	}

	eth0Util, ok := seriesMap["网卡利用率:eth0:%ifutil"]
	if !ok {
		t.Fatalf("missing eth0 %%ifutil series in 网卡利用率")
	}
	if len(eth0Util) != 3 {
		t.Fatalf("expected 3 points for eth0 if_util, got %d", len(eth0Util))
	}
	if eth0Util[2] != 85.0 {
		t.Fatalf("expected 85.0 on 3rd point for eth0 if_util, got %f", eth0Util[2])
	}
}

func TestSarDev_ProjectionFilter(t *testing.T) {
	parser := GetNativeParser("native:sar_dev")
	if parser == nil {
		t.Fatalf("native:sar_dev parser not found in registry")
	}

	sarContent := `10:00:01     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
10:00:01      eth0    100.00    200.00     50.00    120.00      0.00      0.00      2.00      1.25
10:00:02      eth0    200.00    300.00    100.00    240.00      0.00      0.00      4.00      2.50
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sar_proj.log")
	if err := os.WriteFile(logPath, []byte(sarContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// Request only tx_throughput ("发送吞吐")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "发送吞吐",
	})
	if err != nil {
		t.Fatalf("Parse with projection failed: %v", err)
	}

	for _, s := range resp.Series {
		if s.Group != "发送吞吐" {
			t.Fatalf("expected only group 发送吞吐, found series in %s", s.Group)
		}
	}

	var foundEth0Tx bool
	for _, s := range resp.Series {
		if s.Target == "eth0" && s.Metric == "txkB/s" {
			foundEth0Tx = true
			if len(s.Data) != 2 || s.Data[1] != 240.0 {
				t.Fatalf("unexpected data: %v", s.Data)
			}
		}
	}
	if !foundEth0Tx {
		t.Fatalf("expected eth0 txkB/s series")
	}
}

func TestSarDev_FilterAbsentMetricsAndGroups(t *testing.T) {
	parser := GetNativeParser("native:sar_dev")
	if parser == nil {
		t.Fatalf("native:sar_dev parser not found in registry")
	}

	// 仅包含 rxpck/s, txpck/s, rxkB/s, txkB/s 4项指标，缺失 %ifutil 以及 rxcmp/s 等
	sarContent := `15:00:01     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s
15:00:01      eth0     10.00     20.00     50.00    100.00
15:00:02      eth0     15.00     25.00     60.00    110.00
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sar_minimal.log")
	if err := os.WriteFile(logPath, []byte(sarContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	// 验证未出现的指标未生成 Series (总共只有 4 条 series: eth0 的 rxpck/s, txpck/s, rxkB/s, txkB/s)
	if len(resp.Series) != 4 {
		t.Fatalf("expected exactly 4 series for eth0, got %d", len(resp.Series))
	}

	for _, s := range resp.Series {
		if s.Metric == "rxMB/s" || s.Metric == "txMB/s" || s.Metric == "%ifutil" ||
			s.Metric == "rxcmp/s" || s.Metric == "txcmp/s" || s.Metric == "rxmcst/s" {
			t.Fatalf("absent metric %s unexpectedly appeared in series", s.Metric)
		}
	}

	// 验证未出现指标的分组（如“网卡利用率”和“其他网络指标”）已被彻底修剪移除
	if len(resp.Groups) != 4 {
		t.Fatalf("expected 4 active groups, got %d", len(resp.Groups))
	}
	for _, g := range resp.Groups {
		if g.Name == "网卡利用率" || g.Name == "其他网络指标" {
			t.Fatalf("empty group %s should not be displayed", g.Name)
		}
	}
}

func TestSarDev_ExecuteScriptNoRxMB(t *testing.T) {
	sarContent := `15:00:01     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
15:00:01      eth0     10.00     20.00     50.00    100.00      0.00      0.00      0.00       0.0
15:00:02      eth0     15.00     25.00     60.00    110.00      0.00      0.00      0.00       0.0
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "sar_exec.log")
	if err := os.WriteFile(logPath, []byte(sarContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_sar_dev_default",
		Name:        "Linux sar -n DEV",
		Interpreter: "native:sar_dev",
		Enabled:     true,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logPath, "", "", "", 1500)
	if err != nil {
		t.Fatalf("ExecuteScript failed: %v", err)
	}

	for _, s := range resp.Series {
		t.Logf("Found Series: %s (Group: %s, Metric: %s)", s.Name, s.Group, s.Metric)
		if s.Metric == "rxMB/s" || s.Metric == "txMB/s" {
			t.Fatalf("ExecuteScript returned metric %s which should NOT exist", s.Metric)
		}
	}

	for _, g := range resp.Groups {
		t.Logf("Group Meta: Name=%s, Desc=%s", g.Name, g.Description)
		if strings.Contains(g.Description, "rxMB/s") || strings.Contains(g.Description, "txMB/s") {
			t.Fatalf("group description %q should NOT mention rxMB/s or txMB/s when absent", g.Description)
		}
	}
}


