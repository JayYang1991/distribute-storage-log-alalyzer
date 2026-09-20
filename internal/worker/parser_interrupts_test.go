package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestNativeInterruptsParser(t *testing.T) {
	// 模拟 periodic echo "[ date: $(date) ]"; cat /proc/interrupts
	sampleLog := `[ date: Thu Sep 17 10:00:00 CST 2026 ]
            CPU0       CPU1
   1:          0          0   IR-IO-APIC    1-edge      i8042
 158:       1000       2000   IR-PCI-MSIX-0000:01:00.0    1-edge      nvme0q1
 196:        500        500   IR-PCI-MSIX-0000:00:14.3    0-edge      iwlwifi:default_queue
 RES:        100        200   Rescheduling interrupts
 CAL:        300        400   Function call interrupts
 TLB:        200        300   TLB shootdowns
 LOC:       5000       5000   Local timer interrupts
 ERR:          0
 MIS:          0

# 混入的 syslog 和 dmesg 日志（必须过滤！）
[ 1234.5678 ] kernel: nvme0: completed reset
Sep 17 10:00:02 node-01 systemd[1]: Started Service.
while true; do echo "tick"; sleep 5; done

[ date: Thu Sep 17 10:00:05 CST 2026 ]
            CPU0       CPU1
   1:          0          0   IR-IO-APIC    1-edge      i8042
 158:       6000       2000   IR-PCI-MSIX-0000:01:00.0    1-edge      nvme0q1
 196:       1000       1000   IR-PCI-MSIX-0000:00:14.3    0-edge      iwlwifi:default_queue
 RES:        600        700   Rescheduling interrupts
 CAL:       1300       1400   Function call interrupts
 TLB:       1200       1300   TLB shootdowns
 LOC:      10000      10000   Local timer interrupts
 ERR:          0
 MIS:          0

# 第三次采样：测试中断风暴与单核倾斜 (CPU0 爆发 100,000 中断)
[ date: Thu Sep 17 10:00:10 CST 2026 ]
            CPU0       CPU1
   1:          0          0   IR-IO-APIC    1-edge      i8042
 158:     306000       2000   IR-PCI-MSIX-0000:01:00.0    1-edge      nvme0q1
 196:       1500       1500   IR-PCI-MSIX-0000:00:14.3    0-edge      iwlwifi:default_queue
 RES:       1100       1200   Rescheduling interrupts
 CAL:       2300       2400   Function call interrupts
 TLB:       2200       2300   TLB shootdowns
 LOC:      15000      15000   Local timer interrupts
 ERR:          0
 MIS:          0
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "interrupts.log")
	if err := os.WriteFile(logPath, []byte(sampleLog), 0644); err != nil {
		t.Fatalf("write sample log failed: %v", err)
	}

	parser := GetNativeParser("native:interrupts")
	if parser == nil {
		t.Fatalf("native:interrupts parser not registered")
	}

	// 1. 匹配规则测试
	rule := &model.ChartScriptRule{
		ID:          "chart_script_interrupts_default",
		Interpreter: "native:interrupts",
	}
	if !parser.Match(rule, "/var/log/proc_interrupts.log") {
		t.Errorf("parser should match interrupts rule")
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

	// 3. 验证采样点数 (3 个快照点，产生 2 个速率采样点：10:00:05 与 10:00:10)
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 rate points, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-17 10:00:05" || resp.XAxis.Data[1] != "2026-09-17 10:00:10" {
		t.Errorf("unexpected timestamps: %v", resp.XAxis.Data)
	}

	// 4. 验证 nvme0q1 速率计算 (时间间隔 5s)
	// 点 1 (10:00:05): (8000 - 3000) / 5s = 1000 IRQs/s
	// 点 2 (10:00:10): (308000 - 8000) / 5s = 60000 IRQs/s (风暴)
	var nvmeSeries *model.ChartSeries
	for i := range resp.Series {
		if resp.Series[i].Target == "nvme0q1" {
			nvmeSeries = &resp.Series[i]
			break
		}
	}
	if nvmeSeries == nil {
		t.Fatalf("nvme0q1 series not found")
	}
	if len(nvmeSeries.Data) != 2 {
		t.Fatalf("expected 2 points for nvme0q1, got %d", len(nvmeSeries.Data))
	}
	if nvmeSeries.Data[0] != 1000.0 {
		t.Errorf("nvme0q1[0] expected 1000.0, got %.2f", nvmeSeries.Data[0])
	}
	if nvmeSeries.Data[1] != 60000.0 {
		t.Errorf("nvme0q1[1] expected 60000.0, got %.2f", nvmeSeries.Data[1])
	}

	// 5. 验证异常突变告警
	// nvme0q1 在 10:00:10 达到 60000 IRQs/s (> 50000)，应触发 CRITICAL 中断风暴
	// CPU0 在 10:00:10 承担了 300000 / 5s = 60000 IRQs/s，占总中断的 >90%，应触发单核倾斜告警
	if len(resp.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected, got 0")
	}
	hasStorm := false
	hasImbalance := false
	for _, a := range resp.Anomalies {
		if a.LineNumber <= 0 {
			t.Errorf("anomaly %s expected valid LineNumber > 0, got %d", a.Metric, a.LineNumber)
		}
		if a.Severity == "CRITICAL" && a.Value >= 50000.0 {
			hasStorm = true
		}
		if a.Severity == "CRITICAL" && (a.Metric == "cpu0 中断负荷" || a.Metric == "cpu0") {
			hasImbalance = true
		}
	}
	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
	if !hasStorm {
		t.Errorf("expected storm CRITICAL anomaly")
	}
	if !hasImbalance {
		t.Errorf("expected cpu0 imbalance CRITICAL anomaly")
	}

	// 6. 验证分组切片投影过滤
	respFiltered, err := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "CPU核心间中断(IPI)",
	})
	if err != nil {
		t.Fatalf("ParseStream with TargetGroup failed: %v", err)
	}
	for _, s := range respFiltered.Series {
		if s.Group != "CPU核心间中断(IPI)" {
			t.Errorf("unexpected series group %s in filtered response", s.Group)
		}
	}
}
