package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestChartSeries_ColorPreservationInDownsampler(t *testing.T) {
	origResp := model.ChartDataResponse{
		XAxis: model.ChartXAxis{
			Data: []string{
				"2026-09-16 10:00:01", "2026-09-16 10:00:02", "2026-09-16 10:00:03",
				"2026-09-16 10:00:04", "2026-09-16 10:00:05", "2026-09-16 10:00:06",
				"2026-09-16 10:00:07", "2026-09-16 10:00:08", "2026-09-16 10:00:09",
				"2026-09-16 10:00:10",
			},
		},
		Series: []model.ChartSeries{
			{
				Name:   "disk_read",
				Metric: "r_await",
				Color:  "#0284c7",
				Data:   []float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100},
			},
			{
				Name:   "disk_write",
				Metric: "w_await",
				Color:  "#f59e0b",
				Data:   []float64{100, 90, 80, 70, 60, 50, 40, 30, 20, 10},
			},
		},
	}

	// 1. 测试 downsampleMinMax 是否保留 Color
	downsampled := downsampleMinMax(origResp, 4)
	if len(downsampled.Series) != 2 {
		t.Fatalf("expected 2 downsampled series, got %d", len(downsampled.Series))
	}
	if downsampled.Series[0].Color != "#0284c7" {
		t.Errorf("expected series[0].Color '#0284c7', got '%s'", downsampled.Series[0].Color)
	}
	if downsampled.Series[1].Color != "#f59e0b" {
		t.Errorf("expected series[1].Color '#f59e0b', got '%s'", downsampled.Series[1].Color)
	}

	// 2. 测试 sliceByTimeWindow 是否保留 Color
	sliced := sliceByTimeWindow(origResp, "2026-09-16 10:00:03", "2026-09-16 10:00:07")
	if len(sliced.Series) != 2 {
		t.Fatalf("expected 2 sliced series, got %d", len(sliced.Series))
	}
	if sliced.Series[0].Color != "#0284c7" {
		t.Errorf("expected sliced.Series[0].Color '#0284c7', got '%s'", sliced.Series[0].Color)
	}
	if sliced.Series[1].Color != "#f59e0b" {
		t.Errorf("expected sliced.Series[1].Color '#f59e0b', got '%s'", sliced.Series[1].Color)
	}
}

func TestChartSeries_DistinctColorsAcrossParsers(t *testing.T) {
	ctx := context.Background()
	tmpDir, err := os.MkdirTemp("", "chart_color_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// ==========================================
	// 1. PUMP 解析器色彩测试
	// ==========================================
	t.Run("PUMP_DistinctColors", func(t *testing.T) {
		pumpLog := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 80 80 0 3.50 25.0 1.0 280.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x102 90 90 0 4.20 30.0 1.2 378.0
`
		pumpFile := filepath.Join(tmpDir, "pump.log")
		if err := os.WriteFile(pumpFile, []byte(pumpLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:pump")
		if p == nil {
			t.Fatalf("native:pump not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: pumpFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:pump"},
		})
		if err != nil {
			t.Fatalf("pump parse error: %v", err)
		}
		if len(resp.Series) == 0 {
			t.Fatalf("expected pump series, got 0")
		}

		// 1. 检查不同点位 (如读 vs 写) 的 avg 指标色彩互不相同，杜绝分组内撞色
		var readAvgColor, writeAvgColor string
		for _, s := range resp.Series {
			if s.Target == "OSD_read_lat" && s.Metric == "avg" {
				readAvgColor = s.Color
			}
			if s.Target == "OSD_write_lat" && s.Metric == "avg" {
				writeAvgColor = s.Color
			}
		}
		if readAvgColor == "" || writeAvgColor == "" {
			t.Fatalf("expected non-empty colors for read and write avg, got read=%q, write=%q", readAvgColor, writeAvgColor)
		}
		if readAvgColor == writeAvgColor {
			t.Errorf("expected different colors for OSD_read_lat (avg) and OSD_write_lat (avg), but both are %q", readAvgColor)
		}

		// 2. 检查读点位使用冷色调(蓝)，写点位使用暖色调(橙黄)
		if !strings.HasPrefix(readAvgColor, "#0") && !strings.HasPrefix(readAvgColor, "#3") {
			t.Errorf("expected read avg color to be blue-ish spectrum, got %s", readAvgColor)
		}
		if !strings.HasPrefix(writeAvgColor, "#f") && !strings.HasPrefix(writeAvgColor, "#e") && !strings.HasPrefix(writeAvgColor, "#d") {
			t.Errorf("expected write avg color to be warm orange/amber spectrum, got %s", writeAvgColor)
		}

		// 3. 检查同一个 point 下，不同指标维度的系列色彩互不相同 (支持单点位全指标剖析)
		for _, targetName := range []string{"OSD_read_lat", "OSD_write_lat"} {
			colorByMetric := make(map[string]string)
			for _, s := range resp.Series {
				if s.Target == targetName {
					if s.Color == "" {
						t.Errorf("pump series %s has empty color", s.Name)
					}
					colorByMetric[s.Metric] = s.Color
				}
			}

			// 确认 6 项指标两两互不相同
			metrics := []string{"avg", "max", "min", "sum", "req", "fail"}
			for i := 0; i < len(metrics); i++ {
				for j := i + 1; j < len(metrics); j++ {
					m1, m2 := metrics[i], metrics[j]
					c1, c2 := colorByMetric[m1], colorByMetric[m2]
					if c1 != "" && c2 != "" && c1 == c2 {
						t.Errorf("PUMP target %s metrics %s and %s have same color: %s", targetName, m1, m2, c1)
					}
				}
			}
		}
	})

	// ==========================================
	// 2. iostat 解析器色彩测试
	// ==========================================
	t.Run("iostat_DistinctColors", func(t *testing.T) {
		iostatLog := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(16 CPU)

09/16/2026 10:00:01 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm  r_await  w_await   aqu-sz  rareq-sz  wareq-sz  svctm  %util
sda             10.00   20.00    100.00    200.00     0.00     0.00   0.00   0.00     1.20     3.40     0.05     10.00     10.00   0.50  15.00

09/16/2026 10:00:02 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm  r_await  w_await   aqu-sz  rareq-sz  wareq-sz  svctm  %util
sda             12.00   25.00    120.00    250.00     0.00     0.00   0.00   0.00     1.50     4.10     0.06     10.00     10.00   0.60  18.00
`
		iostatFile := filepath.Join(tmpDir, "iostat.log")
		if err := os.WriteFile(iostatFile, []byte(iostatLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:iostat")
		if p == nil {
			t.Fatalf("native:iostat not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: iostatFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:iostat"},
		})
		if err != nil {
			t.Fatalf("iostat parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Target == "sda" {
				if s.Color == "" {
					t.Errorf("iostat series %s has empty color", s.Name)
				}
				colorByMetric[s.Metric] = s.Color
			}
		}

		// 确认 r_await 与 w_await 颜色不同
		if colorByMetric["r_await"] == colorByMetric["w_await"] && colorByMetric["r_await"] != "" {
			t.Errorf("iostat r_await and w_await should have different colors, but got same %s", colorByMetric["r_await"])
		}
		// 确认 r/s 与 w/s 颜色不同
		if colorByMetric["r/s"] == colorByMetric["w/s"] && colorByMetric["r/s"] != "" {
			t.Errorf("iostat r/s and w/s should have different colors, but got same %s", colorByMetric["r/s"])
		}
	})

	// ==========================================
	// 3. mpstat 解析器色彩测试
	// ==========================================
	t.Run("mpstat_DistinctColors", func(t *testing.T) {
		mpstatLog := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(4 CPU)

10:00:01 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
10:00:01 AM  all   10.00    0.00    5.00    2.00    0.10    0.50    0.00    0.00    0.00   82.40
10:00:02 AM  all   15.00    0.00    8.00    4.00    0.20    0.80    0.00    0.00    0.00   72.00
`
		mpstatFile := filepath.Join(tmpDir, "mpstat.log")
		if err := os.WriteFile(mpstatFile, []byte(mpstatLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:mpstat")
		if p == nil {
			t.Fatalf("native:mpstat not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: mpstatFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:mpstat"},
		})
		if err != nil {
			t.Fatalf("mpstat parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Target == "all" {
				if s.Color == "" {
					t.Errorf("mpstat series %s has empty color", s.Name)
				}
				colorByMetric[s.Metric] = s.Color
			}
		}

		// 确认 %usr, %sys, %iowait, %idle 拥有各不相同的颜色
		if colorByMetric["%usr"] == colorByMetric["%sys"] && colorByMetric["%usr"] != "" {
			t.Errorf("mpstat %%usr and %%sys should have different colors, got same %s", colorByMetric["%usr"])
		}
		if colorByMetric["%usr"] == colorByMetric["%iowait"] && colorByMetric["%usr"] != "" {
			t.Errorf("mpstat %%usr and %%iowait should have different colors, got same %s", colorByMetric["%usr"])
		}
		if colorByMetric["%sys"] == colorByMetric["%iowait"] && colorByMetric["%sys"] != "" {
			t.Errorf("mpstat %%sys and %%iowait should have different colors, got same %s", colorByMetric["%sys"])
		}
	})

	// ==========================================
	// 4. vmstat 解析器色彩测试
	// ==========================================
	t.Run("vmstat_DistinctColors", func(t *testing.T) {
		vmstatLog := `procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu----- -----timestamp-----
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st   2026-09-16 10:00:01
 1  0      0 3422472 526016 5814144    0    0     0     0 5479 10761  5  1 94  0  0   2026-09-16 10:00:02
 2  0      0 3422000 526016 5814144    0    0    50   100 6000 12000 10  5 85  0  0   2026-09-16 10:00:03
`
		vmstatFile := filepath.Join(tmpDir, "vmstat.log")
		if err := os.WriteFile(vmstatFile, []byte(vmstatLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:vmstat")
		if p == nil {
			t.Fatalf("native:vmstat not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: vmstatFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:vmstat"},
		})
		if err != nil {
			t.Fatalf("vmstat parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Color == "" {
				t.Errorf("vmstat series %s has empty color", s.Name)
			}
			colorByMetric[s.Metric] = s.Color
		}

		// 确认 bi 和 bo 颜色不同
		if colorByMetric["bi"] == colorByMetric["bo"] && colorByMetric["bi"] != "" {
			t.Errorf("vmstat bi and bo should have different colors, got same %s", colorByMetric["bi"])
		}
		// 确认 in 和 cs 颜色不同
		if colorByMetric["in"] == colorByMetric["cs"] && colorByMetric["in"] != "" {
			t.Errorf("vmstat in and cs should have different colors, got same %s", colorByMetric["in"])
		}
	})

	// ==========================================
	// 5. meminfo 解析器色彩测试
	// ==========================================
	t.Run("meminfo_DistinctColors", func(t *testing.T) {
		meminfoLog := `2026-09-16 10:00:01
MemTotal:       32768000 kB
MemFree:        16384000 kB
MemAvailable:   24576000 kB
Buffers:         1048576 kB
Cached:          8388608 kB
Dirty:             10240 kB
Writeback:             0 kB

2026-09-16 10:00:02
MemTotal:       32768000 kB
MemFree:        15384000 kB
MemAvailable:   23576000 kB
Buffers:         1048576 kB
Cached:          8388608 kB
Dirty:             20480 kB
Writeback:             0 kB
`
		meminfoFile := filepath.Join(tmpDir, "meminfo.log")
		if err := os.WriteFile(meminfoFile, []byte(meminfoLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:meminfo")
		if p == nil {
			t.Fatalf("native:meminfo not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: meminfoFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:meminfo"},
		})
		if err != nil {
			t.Fatalf("meminfo parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Color == "" {
				t.Errorf("meminfo series %s has empty color", s.Name)
			}
			colorByMetric[s.Metric] = s.Color
		}

		// 确认 MemTotal, MemFree, MemAvailable, Dirty 互不相同
		if colorByMetric["MemTotal"] == colorByMetric["MemFree"] && colorByMetric["MemTotal"] != "" {
			t.Errorf("meminfo MemTotal and MemFree should have different colors, got same %s", colorByMetric["MemTotal"])
		}
		if colorByMetric["MemFree"] == colorByMetric["MemAvailable"] && colorByMetric["MemFree"] != "" {
			t.Errorf("meminfo MemFree and MemAvailable should have different colors, got same %s", colorByMetric["MemFree"])
		}
	})

	// ==========================================
	// 6. sar_dev 解析器色彩测试
	// ==========================================
	t.Run("sar_dev_DistinctColors", func(t *testing.T) {
		sarLog := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(16 CPU)

10:00:01 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
10:00:01 AM      eth0    100.00    200.00     50.00    120.00      0.00      0.00      2.00      5.00
10:00:02 AM      eth0    150.00    250.00     80.00    160.00      0.00      0.00      3.00      8.00
`
		sarFile := filepath.Join(tmpDir, "sar_dev.log")
		if err := os.WriteFile(sarFile, []byte(sarLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:sar_dev")
		if p == nil {
			t.Fatalf("native:sar_dev not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: sarFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:sar_dev"},
		})
		if err != nil {
			t.Fatalf("sar dev parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Target == "eth0" {
				if s.Color == "" {
					t.Errorf("sar_dev series %s has empty color", s.Name)
				}
				colorByMetric[s.Metric] = s.Color
			}
		}

		// 确认 rxkB/s 与 txkB/s 颜色不同 (入向天蓝 vs 出向琥珀橙)
		if colorByMetric["rxkB/s"] == colorByMetric["txkB/s"] && colorByMetric["rxkB/s"] != "" {
			t.Errorf("sar_dev rxkB/s and txkB/s should have different colors, got same %s", colorByMetric["rxkB/s"])
		}
		// 确认 rxpck/s 与 txpck/s 颜色不同
		if colorByMetric["rxpck/s"] == colorByMetric["txpck/s"] && colorByMetric["rxpck/s"] != "" {
			t.Errorf("sar_dev rxpck/s and txpck/s should have different colors, got same %s", colorByMetric["rxpck/s"])
		}
	})

	// ==========================================
	// 7. buddyinfo 解析器色彩测试
	// ==========================================
	t.Run("buddyinfo_DistinctColors", func(t *testing.T) {
		buddyLog := `2026-09-16 10:00:01
Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 
Node 0, zone   Normal   1000    500    250    120     60     30     15      8      4      2      1 

2026-09-16 10:00:02
Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      3 
Node 0, zone   Normal   1200    600    300    150     70     35     20     10      5      3      2 
`
		buddyFile := filepath.Join(tmpDir, "buddyinfo.log")
		if err := os.WriteFile(buddyFile, []byte(buddyLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:buddyinfo")
		if p == nil {
			t.Fatalf("native:buddyinfo not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: buddyFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:buddyinfo"},
		})
		if err != nil {
			t.Fatalf("buddyinfo parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if strings.Contains(s.Target, "Normal") {
				if s.Color == "" {
					t.Errorf("buddyinfo series %s has empty color", s.Name)
				}
				colorByMetric[s.Metric] = s.Color
			}
		}

		// 确认 free_mb, high_order_mb, frag_ratio 互不相同
		if colorByMetric["free_mb"] == colorByMetric["frag_ratio"] && colorByMetric["free_mb"] != "" {
			t.Errorf("buddyinfo free_mb and frag_ratio should have different colors, got same %s", colorByMetric["free_mb"])
		}
		// 确认 order_0 (低阶红) 与 order_10 (高阶蓝) 颜色不同
		if colorByMetric["order_0"] == colorByMetric["order_10"] && colorByMetric["order_0"] != "" {
			t.Errorf("buddyinfo order_0 and order_10 should have different colors, got same %s", colorByMetric["order_0"])
		}
	})

	// ==========================================
	// 8. ipcs 解析器色彩测试
	// ==========================================
	t.Run("ipcs_DistinctColors", func(t *testing.T) {
		ipcsLog := `2026-09-16 10:00:01
------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    
0x00000000 0          root       644        2048         10          

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 65536      root       600        10485760   2                       

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 131072     root       666        250       

2026-09-16 10:00:02
------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    
0x00000000 0          root       644        4096         20          

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 65536      root       600        10485760   3                       

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 131072     root       666        250       
`
		ipcsFile := filepath.Join(tmpDir, "ipcs.log")
		if err := os.WriteFile(ipcsFile, []byte(ipcsLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:ipcs")
		if p == nil {
			t.Fatalf("native:ipcs not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: ipcsFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:ipcs"},
		})
		if err != nil {
			t.Fatalf("ipcs parse error: %v", err)
		}

		colorByMetric := make(map[string]string)
		for _, s := range resp.Series {
			if s.Color == "" {
				t.Errorf("ipcs series %s has empty color", s.Name)
			}
			colorByMetric[s.Metric] = s.Color
		}

		// 确认共享内存各维度颜色不同
		if colorByMetric["shm_mb"] == colorByMetric["segments"] && colorByMetric["shm_mb"] != "" {
			t.Errorf("ipcs shm_mb and segments should have different colors, got same %s", colorByMetric["shm_mb"])
		}
		if colorByMetric["shm_mb"] == colorByMetric["nattch"] && colorByMetric["shm_mb"] != "" {
			t.Errorf("ipcs shm_mb and nattch should have different colors, got same %s", colorByMetric["shm_mb"])
		}
	})

	// ==========================================
	// 9. interrupts 解析器色彩测试
	// ==========================================
	t.Run("interrupts_DistinctColors", func(t *testing.T) {
		irqLog := `2026-09-16 10:00:01
           CPU0       CPU1       
  0:         50          0   IO-APIC   2-edge      timer
120:       1000        500   PCI-MSI 524288-edge   nvme0q0

2026-09-16 10:00:02
           CPU0       CPU1       
  0:        100          0   IO-APIC   2-edge      timer
120:       3000       1500   PCI-MSI 524288-edge   nvme0q0
`
		irqFile := filepath.Join(tmpDir, "interrupts.log")
		if err := os.WriteFile(irqFile, []byte(irqLog), 0644); err != nil {
			t.Fatal(err)
		}

		p := GetNativeParser("native:interrupts")
		if p == nil {
			t.Fatalf("native:interrupts not registered")
		}
		resp, err := p.ParseStream(ctx, NativeParseContext{
			TargetFilePath: irqFile,
			Rule:           &model.ChartScriptRule{Interpreter: "native:interrupts"},
		})
		if err != nil {
			t.Fatalf("interrupts parse error: %v", err)
		}

		for _, s := range resp.Series {
			if s.Target == "total" {
				if s.Color != "#ef4444" {
					t.Errorf("expected interrupts Total color '#ef4444', got '%s'", s.Color)
				}
			}
		}
	})
}

// TestPUMP_GroupDistinctColors_MultipleReadPoints 验证同一组内包含多个读点位时分配高对比度色彩，杜绝全蓝
func TestPUMP_GroupDistinctColors_MultipleReadPoints(t *testing.T) {
	ctx := context.Background()
	tmpDir, err := os.MkdirTemp("", "pump_color_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	pumpLog := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 BDEV_read_lat 0x102 80 80 0 2.50 25.0 1.0 200.0
2026-10-12 14:00:01.000000 CLIENT_read_lat 0x103 120 120 0 3.50 30.0 1.5 420.0
2026-10-12 14:00:01.000000 CACHE_read_lat 0x104 200 200 0 0.45 5.0 0.1 90.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 110 110 0 1.30 16.0 0.6 143.0
2026-10-12 14:00:02.000000 BDEV_read_lat 0x102 90 90 0 2.60 26.0 1.1 234.0
2026-10-12 14:00:02.000000 CLIENT_read_lat 0x103 130 130 0 3.60 31.0 1.6 468.0
2026-10-12 14:00:02.000000 CACHE_read_lat 0x104 210 210 0 0.50 6.0 0.2 105.0
`
	pumpFile := filepath.Join(tmpDir, "pump_multi_read.log")
	if err := os.WriteFile(pumpFile, []byte(pumpLog), 0644); err != nil {
		t.Fatal(err)
	}

	p := GetNativeParser("native:pump")
	if p == nil {
		t.Fatalf("native:pump parser not registered")
	}

	resp, err := p.ParseStream(ctx, NativeParseContext{
		TargetFilePath: pumpFile,
		Rule:           &model.ChartScriptRule{Interpreter: "native:pump"},
	})
	if err != nil {
		t.Fatalf("pump parse error: %v", err)
	}

	readPoints := []string{"OSD_read_lat", "BDEV_read_lat", "CLIENT_read_lat", "CACHE_read_lat"}
	colorByPoint := make(map[string]string)
	for _, s := range resp.Series {
		if s.Metric == "avg" {
			for _, pt := range readPoints {
				if s.Target == pt {
					colorByPoint[pt] = s.Color
				}
			}
		}
	}

	// 1. 断言所有 4 个读点位均被赋予有效非空颜色
	for _, pt := range readPoints {
		col := colorByPoint[pt]
		if col == "" {
			t.Errorf("expected non-empty color for point %s", pt)
		}
	}

	// 2. 断言 4 个读点位两两互不相同，杜绝同一组内读点位撞色
	seenColors := make(map[string]string)
	for _, pt := range readPoints {
		col := colorByPoint[pt]
		if priorPt, exists := seenColors[col]; exists {
			t.Errorf("collision detected in same group: point %s and %s share same color %s", pt, priorPt, col)
		}
		seenColors[col] = pt
	}

	// 3. 断言不仅限于同色系（杜绝 4 个点位全是蓝色 #0...），至少跨越 3 种不同色相谱系
	colorPrefixes := make(map[string]bool)
	for _, pt := range readPoints {
		col := colorByPoint[pt]
		if len(col) >= 2 {
			colorPrefixes[col[:2]] = true
		}
	}
	if len(colorPrefixes) < 3 {
		t.Errorf("expected at least 3 distinct color spectrum families for 4 read points, got %d prefixes: %+v", len(colorPrefixes), colorByPoint)
	}
}

// TestPUMP_GroupDistinctColors_MultipleWritePoints 验证同一组内包含多个写点位时分配高对比度色彩，杜绝全橙
func TestPUMP_GroupDistinctColors_MultipleWritePoints(t *testing.T) {
	ctx := context.Background()
	tmpDir, err := os.MkdirTemp("", "pump_write_color_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	pumpLog := `2026-10-12 14:00:01.000000 OSD_write_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 BDEV_write_lat 0x102 80 80 0 2.50 25.0 1.0 200.0
2026-10-12 14:00:01.000000 CLIENT_write_lat 0x103 120 120 0 3.50 30.0 1.5 420.0
2026-10-12 14:00:01.000000 WAL_write_lat 0x104 200 200 0 0.45 5.0 0.1 90.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x101 110 110 0 1.30 16.0 0.6 143.0
2026-10-12 14:00:02.000000 BDEV_write_lat 0x102 90 90 0 2.60 26.0 1.1 234.0
2026-10-12 14:00:02.000000 CLIENT_write_lat 0x103 130 130 0 3.60 31.0 1.6 468.0
2026-10-12 14:00:02.000000 WAL_write_lat 0x104 210 210 0 0.50 6.0 0.2 105.0
`
	pumpFile := filepath.Join(tmpDir, "pump_multi_write.log")
	if err := os.WriteFile(pumpFile, []byte(pumpLog), 0644); err != nil {
		t.Fatal(err)
	}

	p := GetNativeParser("native:pump")
	if p == nil {
		t.Fatalf("native:pump parser not registered")
	}

	resp, err := p.ParseStream(ctx, NativeParseContext{
		TargetFilePath: pumpFile,
		Rule:           &model.ChartScriptRule{Interpreter: "native:pump"},
	})
	if err != nil {
		t.Fatalf("pump parse error: %v", err)
	}

	writePoints := []string{"OSD_write_lat", "BDEV_write_lat", "CLIENT_write_lat", "WAL_write_lat"}
	colorByPoint := make(map[string]string)
	for _, s := range resp.Series {
		if s.Metric == "avg" {
			for _, pt := range writePoints {
				if s.Target == pt {
					colorByPoint[pt] = s.Color
				}
			}
		}
	}

	// 1. 断言所有 4 个写点位均被赋予有效非空颜色且互不碰撞
	seenColors := make(map[string]string)
	for _, pt := range writePoints {
		col := colorByPoint[pt]
		if col == "" {
			t.Errorf("expected non-empty color for point %s", pt)
		}
		if priorPt, exists := seenColors[col]; exists {
			t.Errorf("collision detected in same group: point %s and %s share same color %s", pt, priorPt, col)
		}
		seenColors[col] = pt
	}

	// 2. 断言不仅限于暖色系 (不全为 #f...)
	colorPrefixes := make(map[string]bool)
	for _, pt := range writePoints {
		col := colorByPoint[pt]
		if len(col) >= 2 {
			colorPrefixes[col[:2]] = true
		}
	}
	if len(colorPrefixes) < 3 {
		t.Errorf("expected at least 3 distinct color spectrum families for 4 write points, got %d prefixes: %+v", len(colorPrefixes), colorByPoint)
	}
}

// TestPUMP_GroupDistinctColors_UserClusterGrouping 验证在用户显式聚类配置下，各分组内点位折线具备大色相差
func TestPUMP_GroupDistinctColors_UserClusterGrouping(t *testing.T) {
	ctx := context.Background()
	tmpDir, err := os.MkdirTemp("", "pump_cluster_color_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	pumpLog := `2026-10-12 14:00:01.000000 read_stage1 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 read_stage2 0x102 80 80 0 2.50 25.0 1.0 200.0
2026-10-12 14:00:01.000000 read_stage3 0x103 120 120 0 3.50 30.0 1.5 420.0
2026-10-12 14:00:01.000000 commit_sync 0x104 200 200 0 0.45 5.0 0.1 90.0
2026-10-12 14:00:02.000000 read_stage1 0x101 110 110 0 1.30 16.0 0.6 143.0
2026-10-12 14:00:02.000000 read_stage2 0x102 90 90 0 2.60 26.0 1.1 234.0
2026-10-12 14:00:02.000000 read_stage3 0x103 130 130 0 3.60 31.0 1.6 468.0
2026-10-12 14:00:02.000000 commit_sync 0x104 210 210 0 0.50 6.0 0.2 105.0
`
	pumpFile := filepath.Join(tmpDir, "osd_pump.log")
	if err := os.WriteFile(pumpFile, []byte(pumpLog), 0644); err != nil {
		t.Fatal(err)
	}

	p := GetNativeParser("native:pump")
	if p == nil {
		t.Fatalf("native:pump parser not registered")
	}

	rule := &model.ChartScriptRule{
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*osd.*pump\.log$`,
				ServiceName: "OSD服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "读路径阶段时延",
						Pattern: `^read_stage.*$`,
						Metrics: []string{"avg"},
					},
				},
			},
		},
	}

	// 1. 全量解析模式
	resp, err := p.ParseStream(ctx, NativeParseContext{
		TargetFilePath: pumpFile,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("pump parse error: %v", err)
	}

	stageColors := make(map[string]string)
	for _, s := range resp.Series {
		if strings.HasPrefix(s.Target, "read_stage") && s.Metric == "avg" {
			stageColors[s.Target] = s.Color
		}
	}
	if len(stageColors) != 3 {
		t.Fatalf("expected 3 stage colors, got %d", len(stageColors))
	}
	c1, c2, c3 := stageColors["read_stage1"], stageColors["read_stage2"], stageColors["read_stage3"]
	if c1 == c2 || c2 == c3 || c1 == c3 {
		t.Errorf("expected distinct colors for all 3 read stages in same cluster group, got: %s, %s, %s", c1, c2, c3)
	}

	// 2. 指定 TargetGroup 局部投影解析模式
	targetGroupResp, err := p.ParseStream(ctx, NativeParseContext{
		TargetFilePath: pumpFile,
		Rule:           rule,
		TargetGroup:    "ug_读路径阶段时延",
	})
	if err != nil {
		t.Fatalf("pump target group parse error: %v", err)
	}
	projColors := make(map[string]string)
	for _, s := range targetGroupResp.Series {
		if strings.HasPrefix(s.Target, "read_stage") && s.Metric == "avg" {
			projColors[s.Target] = s.Color
		}
	}
	if len(projColors) != 3 {
		t.Fatalf("expected 3 projected stage colors, got %d", len(projColors))
	}
	pc1, pc2, pc3 := projColors["read_stage1"], projColors["read_stage2"], projColors["read_stage3"]
	if pc1 == pc2 || pc2 == pc3 || pc1 == pc3 {
		t.Errorf("expected distinct projected colors for read stages in cluster, got: %s, %s, %s", pc1, pc2, pc3)
	}
}
