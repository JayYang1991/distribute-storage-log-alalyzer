package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBuddyInfo_StandardPeriodic(t *testing.T) {
	parser := GetNativeParser("native:buddyinfo")
	if parser == nil {
		t.Fatalf("native:buddyinfo parser not found in registry")
	}

	content := `[ date: 2026-09-16 10:00:00 ]
Node 0, zone      DMA      0      0      0      0      0      0      0      0      1      2      2 
Node 0, zone    DMA32      9     11      8      4      4      5      5      8      6      8    224 
Node 0, zone   Normal  32064  18872  11801   6201   2828    789    302    127     57     14    457 

[ date: 2026-09-16 10:05:00 ]
Node 0, zone      DMA      0      0      0      0      0      0      0      0      1      2      2 
Node 0, zone    DMA32      9     11      8      4      4      5      5      8      6      8    224 
Node 0, zone   Normal  45000  25000  15000   1000    100      0      0      0      0      0      0 
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "buddyinfo.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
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

	// 验证 5 大性能分组
	if len(resp.Groups) != 5 {
		t.Fatalf("expected 5 groups, got %d", len(resp.Groups))
	}

	seriesMap := make(map[string][]float64)
	for _, s := range resp.Series {
		seriesMap[s.Group+":"+s.Target+":"+s.Metric] = s.Data
	}

	// 检查 Node 0 Normal 的 Order 10 (4MB) 变化
	ord10, ok := seriesMap["高阶连续内存:Node 0 Normal:order_10"]
	if !ok {
		t.Fatalf("missing order_10 series for Node 0 Normal")
	}
	if len(ord10) != 2 || ord10[0] != 457 || ord10[1] != 0 {
		t.Fatalf("unexpected order_10 values: %v", ord10)
	}

	// 检查碎片化比率
	frag, ok := seriesMap["内存碎片化比率:Node 0 Normal:frag_ratio"]
	if !ok {
		t.Fatalf("missing frag_ratio series for Node 0 Normal")
	}
	if len(frag) != 2 {
		t.Fatalf("expected 2 frag_ratio points, got %d", len(frag))
	}
	t.Logf("Node 0 Normal frag_ratio: %v", frag)
	if frag[1] <= frag[0] {
		t.Fatalf("expected frag_ratio to jump when high orders drop to 0, got %v", frag)
	}

	// 验证突变识别：高阶连续内存归零触发告警
	if len(resp.Anomalies) == 0 {
		t.Fatalf("expected anomalies detected on high order collapse, got 0")
	}
	t.Logf("Detected %d anomalies:", len(resp.Anomalies))
	for _, a := range resp.Anomalies {
		t.Logf("  [%s] line=%d metric=%s diff=%.2f reason=%s", a.Time, a.LineNumber, a.Metric, a.Diff, a.Reason)
		if a.LineNumber <= 0 {
			t.Errorf("anomaly %s expected valid LineNumber > 0, got %d", a.Metric, a.LineNumber)
		}
	}
	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
}

func TestBuddyInfo_IntermingledNoiseFiltering(t *testing.T) {
	parser := GetNativeParser("native:buddyinfo")
	if parser == nil {
		t.Fatalf("native:buddyinfo parser not found in registry")
	}

	// 夹杂 shell 循环命令输出、systemd、dmesg、报错及各种噪音
	content := `# Script execution log
+ while true; do echo "[ date: $(date) ]"; cat /proc/buddyinfo; sleep 300; done
Sep 16 14:00:00 server-1 systemd[1]: Starting Daily apt upgrade...
[ date: 2026年 09月 16日 星期三 14:00:01 CST ]
Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 
Node 0, zone   Normal   1000    500    200    100     50     20     10      5      2      1     10 
[ERROR] 2026-09-16 14:02:00 connection reset by peer
kernel: [12345.67] out of memory: Kill process 5678 (java)
command exited with status 0

+ sleep 300
[ date: Wed Sep 16 14:05:01 CST 2026 ]
Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 
Node 0, zone   Normal   1200    600    220    110     55     22     11      6      3      2     12 
`

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "buddyinfo_noise.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected exactly 2 timestamps despite noise, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}

	if resp.XAxis.Data[0] != "2026-09-16 14:00:01" || resp.XAxis.Data[1] != "2026-09-16 14:05:01" {
		t.Fatalf("unexpected timestamps: %v", resp.XAxis.Data)
	}

	// 确认 Node 0 Normal 正常提取
	var foundNormal bool
	for _, s := range resp.Series {
		if s.Target == "Node 0 Normal" && s.Metric == "free_mb" {
			foundNormal = true
			if len(s.Data) != 2 {
				t.Fatalf("expected 2 points for free_mb, got %d", len(s.Data))
			}
			t.Logf("Node 0 Normal free_mb = %v", s.Data)
		}
	}
	if !foundNormal {
		t.Fatalf("expected Node 0 Normal free_mb series to be extracted")
	}
}

func TestBuddyInfo_ProjectionFilter(t *testing.T) {
	parser := GetNativeParser("native:buddyinfo")
	if parser == nil {
		t.Fatalf("native:buddyinfo parser not found in registry")
	}

	content := `[ date: 2026-09-16 12:00:00 ]
Node 0, zone   Normal   1000    500    200    100     50     20     10      5      2      1     10 
[ date: 2026-09-16 12:05:00 ]
Node 0, zone   Normal   1100    520    210    105     52     21     11      5      2      1     10 
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "buddyinfo_proj.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		TargetGroup:    "高阶连续内存",
	})
	if err != nil {
		t.Fatalf("Parse with TargetGroup failed: %v", err)
	}

	for _, s := range resp.Series {
		if s.Group != "高阶连续内存" {
			t.Fatalf("expected only group '高阶连续内存', got %s", s.Group)
		}
	}
	if len(resp.Series) == 0 {
		t.Fatalf("expected series in '高阶连续内存'")
	}
}
